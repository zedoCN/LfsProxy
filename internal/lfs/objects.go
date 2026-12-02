package lfs

import (
	"context"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/zedoCN/LfsProxy/internal/config"
)

type object struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

func (o object) valid() bool {
	if len(o.OID) != 64 || o.Size < 0 {
		return false
	}
	_, err := hex.DecodeString(o.OID)
	return err == nil
}

type action struct {
	Href      string `json:"href"`
	ExpiresIn int    `json:"expires_in"`
}
type objectError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type objectResult struct {
	object
	Actions map[string]action `json:"actions,omitempty"`
	Error   *objectError      `json:"error,omitempty"`
}

func (s *server) batch(w http.ResponseWriter, r *http.Request, repo string, _ config.User) {
	var req struct {
		Operation string
		Objects   []object
	}
	if !readBody(w, r, &req, false) {
		return
	}
	upload := strings.EqualFold(req.Operation, "upload")
	if !upload && !strings.EqualFold(req.Operation, "download") {
		message(w, 422, "Unsupported operation")
		return
	}
	results := make([]objectResult, len(req.Objects))
	verify := s.verifyURL(r)
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(16, len(results)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				results[i] = s.processObject(r.Context(), repo, req.Objects[i], upload, verify)
			}
		}()
	}
	for i := range results {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	reply(w, 200, map[string]any{"objects": results})
}

func (s *server) processObject(ctx context.Context, repo string, obj object, upload bool, verify string) objectResult {
	result := objectResult{object: obj, Actions: map[string]action{}}
	if !obj.valid() {
		result.Error = &objectError{422, "Invalid object OID or size"}
		return result
	}
	key := s.storage.Key(repo, obj.OID)
	actual, exists, err := s.storage.Size(ctx, key)
	if err == nil {
		switch {
		case upload && exists:
			if actual != obj.Size {
				result.Error = &objectError{422, fmt.Sprintf("Size mismatch. Expected: %d, Actual: %d", obj.Size, actual)}
			}
			return result
		case !upload && !exists:
			result.Error = &objectError{404, "Object not found"}
			return result
		}
		var href string
		href, err = s.storage.Presign(ctx, key, upload)
		if err == nil {
			if upload {
				result.Actions["upload"] = action{href, s.config.Expiry}
				result.Actions["verify"] = action{verify, s.config.Expiry}
			} else {
				result.Size = actual
				result.Actions["download"] = action{href, s.config.Expiry}
			}
			return result
		}
	}
	log.Printf("processing object %s: %v", obj.OID, err)
	result.Error = &objectError{500, "Internal server error while processing object."}
	return result
}

func (s *server) verifyObject(w http.ResponseWriter, r *http.Request, repo string, _ config.User) {
	var obj object
	if !readBody(w, r, &obj, false) {
		return
	}
	if !obj.valid() {
		message(w, 422, "Invalid object OID or size")
		return
	}
	actual, exists, err := s.storage.Size(r.Context(), s.storage.Key(repo, obj.OID))
	switch {
	case err != nil:
		internalError(w, err)
	case !exists:
		message(w, 404, "Object not found during verification.")
	case actual != obj.Size:
		message(w, 422, fmt.Sprintf("Size mismatch. Expected: %d, Actual: %d", obj.Size, actual))
	default:
		w.WriteHeader(http.StatusOK)
	}
}
