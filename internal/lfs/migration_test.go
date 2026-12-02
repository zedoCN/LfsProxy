package lfs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zedoCN/LfsProxy/internal/config"
	"github.com/zedoCN/LfsProxy/internal/s3store"
)

func apiRequest(t *testing.T, h http.Handler, method, path, body string, u config.User) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Forwarded-Proto", "https")
	if u.Username != "" {
		r.SetBasicAuth(u.Username, u.Password)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestLockMigration(t *testing.T) {
	a, b := config.User{UID: "old-id", Username: "a", Password: "pw"}, config.User{UID: "other-id", Username: "b", Password: "pw"}
	s := server{config: config.Config{Users: []config.User{a, b}}, locks: lockStore{dir: t.TempDir()}}
	h := s.routes()
	const base = "/lfs/a_b/c/locks"
	file := filepath.Join(s.locks.dir, "a_b_c.json")
	legacy := `[{"Id":"old","Path":"Assets/树.png","Repository":"a_b/c","OwnerId":"old-id","OwnerName":"a","LockedAt":"2024-02-01T12:00:00.1234567Z"}]`
	if err := os.WriteFile(file, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	req := func(method, path, body string, u config.User, status int) string {
		w := apiRequest(t, h, method, path, body, u)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if !strings.Contains(req("POST", base+"/verify", "{}", b, 200), `"theirs":[{"id":"old"`) {
		t.Fatal("legacy owner lost")
	}
	req("POST", base+"/old/unlock", "{}", b, 403)
	req("POST", base, `{"path":"Assets/树.png"}`, a, 409)
	req("POST", "/lfs/a/b_c/locks/old/unlock", `{"force":true}`, b, 404)
	req("POST", "/lfs/a/b_c/locks", `{"path":"Assets/树.png"}`, b, 201)
	var wg sync.WaitGroup
	statuses := make(chan int, 12)
	for range cap(statuses) {
		wg.Add(1)
		go func() { defer wg.Done(); statuses <- apiRequest(t, h, "POST", base, `{"path":"new"}`, a).Code }()
	}
	wg.Wait()
	close(statuses)
	created := 0
	for status := range statuses {
		switch status {
		case 201:
			created++
		case 409:
		default:
			t.Fatalf("unexpected status %d", status)
		}
	}
	if created != 1 {
		t.Fatalf("created %d duplicate locks", created)
	}
	if page := req("GET", base+"?limit=1", "", a, 200); !strings.Contains(page, `"next_cursor":"1"`) || strings.Contains(page, `"path":"new"`) {
		t.Fatal("first page did not honor limit")
	}
	if page := req("GET", base+"?cursor=&path=new", "", a, 200); strings.Contains(page, "Assets/") || !strings.Contains(page, `"path":"new"`) {
		t.Fatal("cursor lost path filter")
	}
	if page := req("POST", base+"/verify", `{"limit":1}`, b, 200); !strings.Contains(page, `"next_cursor":"1"`) || strings.Contains(page, `"path":"new"`) {
		t.Fatal("verification ignored limit")
	}
	if page := req("POST", base+"/verify", `{"limit":1,"cursor":"1"}`, b, 200); strings.Contains(page, "Assets/") || !strings.Contains(page, `"theirs":[{`) || strings.Contains(page, "next_cursor") {
		t.Fatal("incorrect second verification page")
	}
	if !strings.Contains(req("GET", base+"?cursor=&limit=1", "", a, 200), `"next_cursor":"1"`) {
		t.Fatal("missing next page")
	}
	if strings.Contains(req("GET", base+"?path=new", "", a, 200), "Assets/") {
		t.Fatal("path filter ignored")
	}
	req("POST", base+"/old/unlock", `{"force":true}`, b, 200)
	if err := os.WriteFile(file, []byte("invalid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	req("POST", base, `{"path":"new"}`, a, 500)
	if after, err := os.ReadFile(file); err != nil || string(after) != "invalid JSON" {
		t.Fatal("corrupted lock file was overwritten")
	}
}

func TestObjects(t *testing.T) {
	a := config.User{UID: "id", Username: "a", Password: "pw"}
	present, absent := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "HEAD" || !strings.HasPrefix(r.URL.Path, "/test/prefix/team/demo/") {
			http.Error(w, "unexpected request", 400)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, present):
			w.Header().Set("Content-Length", "0")
		case strings.HasSuffix(r.URL.Path, absent):
			w.WriteHeader(404)
		default:
			w.WriteHeader(403)
		}
	}))
	defer mock.Close()
	sc := config.S3{BucketName: "test", Endpoint: mock.URL, AccessKey: "example", SecretKey: "test", ForcePathStyle: true, RootPathPrefix: "prefix", PerRepoStorage: true}
	store, err := s3store.New(sc, 300)
	if err != nil {
		t.Fatal(err)
	}
	s := server{config: config.Config{BasePath: "/svc", Users: []config.User{a}, Expiry: 300}, storage: store}
	h := s.routes()
	const base = "/svc/lfs/team/demo/objects"
	body := func(op string) string {
		return fmt.Sprintf(`{"operation":%q,"objects":[{"oid":%q},{"oid":"bad"},{"oid":%q},{"oid":%q}]}`, op, present, absent, strings.Repeat("c", 64))
	}
	batch := func(op string) []objectResult {
		w := apiRequest(t, h, "POST", base+"/batch", body(op), a)
		var resp struct{ Objects []objectResult }
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != 200 || len(resp.Objects) != 4 {
			t.Fatalf("batch: %v %s", err, w.Body.String())
		}
		return resp.Objects
	}
	up := batch("upload")
	if up[0].OID != present || up[0].Error != nil || up[0].Actions != nil || up[1].Error.Code != 422 || up[2].Actions["verify"].Href != "https://example.com"+base+"/verify" || up[3].Error.Code != 500 {
		t.Fatalf("upload results: %+v", up)
	}
	u, err := url.Parse(up[2].Actions["upload"].Href)
	if err != nil || u.Path != "/test/prefix/team/demo/bb/bb/"+absent || u.Query().Get("X-Amz-Signature") == "" || u.Query().Get("X-Amz-Expires") != "300" {
		t.Fatal("incorrect upload URL")
	}
	mismatch := func(op string) objectResult {
		payload := fmt.Sprintf(`{"operation":%q,"objects":[{"oid":%q,"size":99}]}`, op, present)
		w := apiRequest(t, h, "POST", base+"/batch", payload, a)
		var response struct{ Objects []objectResult }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 200 || len(response.Objects) != 1 {
			t.Fatal("invalid mismatch response", w.Body.String())
		}
		return response.Objects[0]
	}
	if obj := mismatch("upload"); obj.Error == nil || obj.Error.Code != 422 || len(obj.Actions) != 0 {
		t.Fatal("wrong-size object reported as uploaded")
	}
	if obj := mismatch("download"); obj.Error != nil || obj.Size != 0 || obj.Actions["download"].Href == "" {
		t.Fatal("download size differs from stored size")
	}
	down := batch("download")
	if down[0].Actions["download"].Href == "" || down[2].Error.Code != 404 {
		t.Fatal("incorrect download result")
	}
	for _, tc := range []struct {
		oid          string
		size, status int
	}{{present, 0, 200}, {present, 1, 422}, {absent, 0, 404}} {
		w := apiRequest(t, h, "POST", base+"/verify", fmt.Sprintf(`{"oid":%q,"size":%d}`, tc.oid, tc.size), a)
		if w.Code != tc.status {
			t.Fatalf("verify: %d %s", w.Code, w.Body.String())
		}
	}
	if w := apiRequest(t, h, "POST", base+"/batch", "{}", config.User{}); w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("missing basic auth challenge")
	}
	if w := apiRequest(t, h, "POST", strings.TrimPrefix(base, "/svc")+"/batch", "{}", a); w.Code != 404 {
		t.Fatal("accepted missing BasePath")
	}
	s.config.Users = nil
	if w := apiRequest(t, h, "POST", base+"/batch", "{}", a); w.Code != 500 || !bytes.Contains(w.Body.Bytes(), []byte("Authentication")) {
		t.Fatal("empty user list accepted")
	}
}
