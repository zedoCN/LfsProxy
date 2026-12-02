package lfs

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/zedoCN/LfsProxy/internal/config"
	"github.com/zedoCN/LfsProxy/internal/s3store"
)

type server struct {
	config  config.Config
	storage *s3store.Store
	locks   lockStore
}

// NewHandler serves LFS requests using the configured object and lock stores.
func NewHandler(c config.Config, store *s3store.Store) http.Handler {
	app := server{config: c, storage: store, locks: lockStore{dir: c.StoragePath}}
	return app.routes()
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/vnd.git-lfs+json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}
func message(w http.ResponseWriter, status int, text string) {
	reply(w, status, map[string]string{"message": text})
}

func readBody(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	reader := json.NewDecoder(http.MaxBytesReader(w, r.Body, 30_000_000))
	err := reader.Decode(v)
	if optional && errors.Is(err, io.EOF) {
		return true
	}
	if err == nil && errors.Is(reader.Decode(new(any)), io.EOF) {
		return true
	}
	message(w, 400, "Invalid JSON request")
	return false
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	type endpoint func(http.ResponseWriter, *http.Request, string, config.User)
	handle := func(pattern string, fn endpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			owner, repo := r.PathValue("user"), r.PathValue("repo")
			for _, part := range []string{owner, repo} {
				if !filepath.IsLocal(part) || part == "." || strings.ContainsAny(part, "/\\:\x00") {
					message(w, 400, "Invalid repository")
					return
				}
			}
			u := r.Context().Value(principalKey{}).(config.User)
			fn(w, r, owner+"/"+repo, u)
		})
	}
	handle("POST /lfs/{user}/{repo}/objects/batch", s.batch)
	handle("POST /lfs/{user}/{repo}/objects/verify", s.verifyObject)
	handle("GET /lfs/{user}/{repo}/locks", s.listLocks)
	handle("POST /lfs/{user}/{repo}/locks", s.createLock)
	handle("POST /lfs/{user}/{repo}/locks/verify", s.verifyLocks)
	handle("POST /lfs/{user}/{repo}/locks/{id}/unlock", s.unlock)
	var handler http.Handler = s.authenticate(mux)
	if s.config.Development {
		dev := http.NewServeMux()
		mountSwagger(dev)
		dev.Handle("/", handler)
		handler = dev
	}
	if s.config.BasePath != "" {
		handler = http.StripPrefix(s.config.BasePath, handler)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(s.config.AllowedHosts, r.Host) {
			message(w, 400, "Invalid Host")
			return
		}
		if base := s.config.BasePath; base != "" && r.URL.Path != base && !strings.HasPrefix(r.URL.Path, base+"/") {
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
}

func hostAllowed(allowed, host string) bool {
	if allowed == "" || allowed == "*" {
		return true
	}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	for _, pattern := range strings.Split(strings.ToLower(allowed), ";") {
		pattern = strings.TrimSpace(pattern)
		if pattern == "*" || host == strings.Trim(pattern, "[]") || (strings.HasPrefix(pattern, "*.") && strings.HasSuffix(host, pattern[1:])) {
			return true
		}
	}
	return false
}

type principalKey struct{}

func (s *server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(s.config.Users) == 0 {
			message(w, 500, "Authentication is not configured on the server.")
			return
		}
		name, password, ok := r.BasicAuth()
		if ok {
			for _, u := range s.config.Users {
				if u.Username == name && subtle.ConstantTimeCompare([]byte(u.Password), []byte(password)) == 1 {
					next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, u)))
					return
				}
			}
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="Git LFS Server"`)
		message(w, 401, "Unauthorized")
	})
}

func (s *server) verifyURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")
	if forwarded := strings.TrimSpace(parts[len(parts)-1]); forwarded == "http" || forwarded == "https" {
		scheme = forwarded
	}
	u := url.URL{Scheme: scheme, Host: r.Host, Path: s.config.BasePath + "/lfs/" + r.PathValue("user") + "/" + r.PathValue("repo") + "/objects/verify"}
	return u.String()
}

func internalError(w http.ResponseWriter, err error) {
	log.Printf("request failed: %v", err)
	message(w, 500, "Internal server error")
}
