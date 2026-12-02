package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyConfig(t *testing.T) {
	d := t.TempDir()
	file := filepath.Join(d, "appsettings.json")
	data := `{"BasePath":"lfs-server","Kestrel":{"Endpoints":{"Http":{"Url":"http://+:7983"}}},
	"Lfs":{"StoragePath":"./locks","S3":{"BucketName":"test","AccessKey":"test","SecretKey":"local"},
	"Users":[{"Uid":"id","Username":"user","Password":"pw"}],}, /* old settings */ }`
	if err := os.WriteFile(file, append([]byte{0xef, 0xbb, 0xbf}, data...), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOTNET_ENVIRONMENT", "Development")
	if err := os.WriteFile(filepath.Join(d, "appsettings.Development.json"), []byte(`{"lfs":{"users":[{"Password":"override"}],"S3":{"PerRepoStorage":false}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("Lfs__S3__BucketName", "override-test")
	c, err := Load(file, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.BasePath != "/lfs-server" || c.Listeners[0] != ":7983" || c.Users[0] != (User{"id", "user", "override"}) || c.S3.BucketName != "override-test" || c.S3.PerRepoStorage || !c.S3.UseSSL || c.Expiry != 3600 {
		t.Fatal("configuration mismatch")
	}
}
