package lfs

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zedoCN/LfsProxy/internal/config"
)

// Field names and filename match the original on-disk format.
type fileLock struct {
	ID               string `json:"Id"`
	Path, Repository string
	OwnerID          string `json:"OwnerId"`
	OwnerName        string
	LockedAt         time.Time
}
type lockStore struct {
	dir string
	mu  sync.Mutex
}

func (s *lockStore) filename(repo string) string {
	return filepath.Join(s.dir, strings.ReplaceAll(repo, "/", "_")+".json")
}
func (s *lockStore) read(repo string) ([]fileLock, error) {
	b, err := os.ReadFile(s.filename(repo))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var locks []fileLock
	err = json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), &locks)
	return locks, err
}
func (s *lockStore) save(repo string, locks []fileLock) error {
	file, err := os.CreateTemp(s.dir, ".locks-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(locks)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), s.filename(repo))
}

type lockOwner struct {
	Name string `json:"name"`
}
type publicLock struct {
	ID       string    `json:"id"`
	Path     string    `json:"path"`
	LockedAt time.Time `json:"locked_at"`
	Owner    lockOwner `json:"owner"`
}

func (f fileLock) public() publicLock {
	return publicLock{f.ID, f.Path, f.LockedAt, lockOwner{f.OwnerName}}
}

func (s *lockStore) snapshot(repo, path, id string) ([]fileLock, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	locks, err := s.read(repo)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(locks, func(lock fileLock) bool {
		return lock.Repository != repo || (path != "" && lock.Path != path) || (id != "" && lock.ID != id)
	}), nil
}

// An unpaged request retains the original service's full-list response.
func lockPage(locks []fileLock, cursor string, limit int) ([]fileLock, string, error) {
	start := 0
	if cursor != "" {
		var err error
		start, err = strconv.Atoi(cursor)
		if err != nil || start < 0 {
			return nil, "", errors.New("Invalid cursor")
		}
		start = min(start, len(locks))
		if limit == 0 {
			limit = 100
		}
	}
	if limit < 0 {
		return nil, "", errors.New("Invalid limit")
	}
	if limit == 0 || limit >= len(locks)-start {
		return locks[start:], "", nil
	}
	end := start + limit
	return locks[start:end], strconv.Itoa(end), nil
}

func (s *server) listLocks(w http.ResponseWriter, r *http.Request, repo string, _ config.User) {
	q := r.URL.Query()
	limit := 0
	if q.Has("cursor") {
		limit = 100
	}
	if raw := q.Get("limit"); raw != "" {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil || limit <= 0 {
			message(w, 400, "Invalid limit")
			return
		}
	}
	all, err := s.locks.snapshot(repo, q.Get("path"), q.Get("id"))
	if err != nil {
		internalError(w, err)
		return
	}
	page, next, err := lockPage(all, q.Get("cursor"), limit)
	if err != nil {
		message(w, 400, err.Error())
		return
	}
	result := make([]publicLock, 0, len(page))
	for _, lock := range page {
		result = append(result, lock.public())
	}
	reply(w, 200, struct {
		Locks []publicLock `json:"locks"`
		Next  string       `json:"next_cursor,omitempty"`
	}{result, next})
}

func (s *server) verifyLocks(w http.ResponseWriter, r *http.Request, repo string, u config.User) {
	var req struct {
		Cursor string
		Limit  int
	}
	if !readBody(w, r, &req, true) {
		return
	}
	all, err := s.locks.snapshot(repo, "", "")
	if err != nil {
		internalError(w, err)
		return
	}
	page, next, err := lockPage(all, req.Cursor, req.Limit)
	if err != nil {
		message(w, 400, err.Error())
		return
	}
	ours, theirs := []publicLock{}, []publicLock{}
	for _, lock := range page {
		if lock.OwnerID == u.UID {
			ours = append(ours, lock.public())
		} else {
			theirs = append(theirs, lock.public())
		}
	}
	reply(w, 200, struct {
		Ours   []publicLock `json:"ours"`
		Theirs []publicLock `json:"theirs"`
		Next   string       `json:"next_cursor,omitempty"`
	}{ours, theirs, next})
}

func newLockID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (s *lockStore) create(repo, path string, u config.User) (fileLock, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	locks, err := s.read(repo)
	if err != nil {
		return fileLock{}, false, err
	}
	for _, lock := range locks {
		if lock.Repository == repo && lock.Path == path {
			return lock, false, nil
		}
	}
	lock := fileLock{ID: newLockID(), Path: path, Repository: repo, OwnerID: u.UID, OwnerName: u.Username, LockedAt: time.Now().UTC()}
	return lock, true, s.save(repo, append(locks, lock))
}

func (s *server) createLock(w http.ResponseWriter, r *http.Request, repo string, u config.User) {
	var req struct{ Path string }
	if !readBody(w, r, &req, false) {
		return
	}
	if req.Path == "" {
		message(w, 422, "Lock path is required")
		return
	}
	lock, created, err := s.locks.create(repo, req.Path, u)
	switch {
	case err != nil:
		internalError(w, err)
	case !created:
		reply(w, 409, map[string]any{"message": "the file is already locked", "lock": lock.public()})
	default:
		reply(w, 201, map[string]publicLock{"lock": lock.public()})
	}
}

func (s *lockStore) remove(repo, id string, u config.User, force bool) (fileLock, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	locks, err := s.read(repo)
	if err != nil {
		return fileLock{}, 500, err
	}
	for i, lock := range locks {
		if lock.Repository != repo || lock.ID != id {
			continue
		}
		if !force && lock.OwnerID != u.UID {
			return lock, 403, nil
		}
		return lock, 200, s.save(repo, slices.Delete(locks, i, i+1))
	}
	return fileLock{}, 404, nil
}

func (s *server) unlock(w http.ResponseWriter, r *http.Request, repo string, u config.User) {
	var req struct{ Force bool }
	if !readBody(w, r, &req, true) {
		return
	}
	lock, status, err := s.locks.remove(repo, r.PathValue("id"), u, req.Force)
	switch {
	case err != nil:
		internalError(w, err)
	case status == 403:
		message(w, 403, "Lock is owned by another user")
	case status == 404:
		message(w, 404, "lock not found")
	default:
		reply(w, 200, map[string]publicLock{"lock": lock.public()})
	}
}
