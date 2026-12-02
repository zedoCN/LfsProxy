package s3store

import (
	"strings"
	"testing"

	"github.com/zedoCN/LfsProxy/internal/config"
)

func TestSharedObjectKey(t *testing.T) {
	store := Store{config: config.S3{RootPathPrefix: "prefix", PerRepoStorage: false}}
	oid := strings.Repeat("a", 64)
	if key := store.Key("other/repo", oid); key != "prefix/aa/aa/"+oid {
		t.Fatal(key)
	}
}
