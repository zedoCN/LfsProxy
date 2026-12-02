package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/jsonc"
)

type user struct{ UID, Username, Password string }
type s3Config struct {
	Endpoint, Region, AccessKey, SecretKey, BucketName, RootPathPrefix string
	UseSSL, PerRepoStorage, ForcePathStyle                             bool
}
type config struct {
	BasePath, StoragePath, AllowedHosts string
	Users                               []user
	Listeners                           []string
	Expiry                              int
	S3                                  s3Config
	Development                         bool
}

// appsettings providers merge individual keys, including indexed array items.
type settings map[string]string

func (s settings) flatten(key string, v any) {
	switch value := v.(type) {
	case map[string]any:
		for k, child := range value {
			s.flatten(strings.TrimPrefix(key+":"+strings.ToLower(k), ":"), child)
		}
	case []any:
		for i, child := range value {
			s.flatten(key+":"+strconv.Itoa(i), child)
		}
	case nil:
		s[key] = ""
	default:
		s[key] = fmt.Sprint(value)
	}
}

func (s settings) load(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var root map[string]any
	if err := json.Unmarshal(jsonc.ToJSON(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})), &root); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	s.flatten("", root)
	return nil
}

func (s settings) children(prefix string) []string {
	keys := map[string]bool{}
	for key := range s {
		if tail, ok := strings.CutPrefix(key, prefix+":"); ok {
			first, _, _ := strings.Cut(tail, ":")
			keys[first] = true
		}
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func loadConfig(file, listen string) (config, error) {
	var c config
	s := settings{"lfs:presignedurlexpiryseconds": "3600", "lfs:s3:usessl": "true", "lfs:s3:perrepostorage": "true", "lfs:s3:s3forcepathstyle": "false"}
	if err := s.load(file); err != nil {
		return c, err
	}
	env := os.Getenv("DOTNET_ENVIRONMENT")
	if env == "" {
		env = os.Getenv("ASPNETCORE_ENVIRONMENT")
	}
	if env == "" {
		env = "Production"
	}
	if filepath.Base(env) == env {
		extra := strings.TrimSuffix(file, filepath.Ext(file)) + "." + env + ".json"
		if err := s.load(extra); err != nil && !errors.Is(err, os.ErrNotExist) {
			return c, err
		}
	}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		key = strings.ToLower(strings.ReplaceAll(key, "__", ":"))
		if strings.HasPrefix(key, "lfs:") || strings.HasPrefix(key, "kestrel:") || key == "basepath" || key == "allowedhosts" {
			s[key] = value
		}
	}
	c.Development = strings.EqualFold(env, "Development")
	c.AllowedHosts = s["allowedhosts"]
	if base := strings.Trim(s["basepath"], "/"); base != "" {
		c.BasePath = "/" + base
	}
	c.StoragePath = s["lfs:storagepath"]
	sc := &c.S3
	sc.Endpoint, sc.Region = s["lfs:s3:endpoint"], s["lfs:s3:region"]
	sc.BucketName = s["lfs:s3:bucketname"]
	sc.AccessKey, sc.SecretKey = s["lfs:s3:accesskey"], s["lfs:s3:secretkey"]
	sc.RootPathPrefix = strings.ReplaceAll(s["lfs:s3:rootpathprefix"], "\\", "/")
	for key, target := range map[string]*bool{"usessl": &sc.UseSSL, "perrepostorage": &sc.PerRepoStorage, "s3forcepathstyle": &sc.ForcePathStyle} {
		b, err := strconv.ParseBool(s["lfs:s3:"+key])
		if err != nil {
			return c, fmt.Errorf("invalid boolean Lfs.S3.%s", key)
		}
		*target = b
	}
	c.Expiry, _ = strconv.Atoi(s["lfs:presignedurlexpiryseconds"])
	if c.Expiry < 60 || c.Expiry > 86400 {
		return c, errors.New("Lfs.PresignedUrlExpirySeconds must be 60..86400")
	}
	if c.StoragePath == "" || sc.BucketName == "" || sc.AccessKey == "" || sc.SecretKey == "" {
		return c, errors.New("configure Lfs.StoragePath and Lfs.S3 BucketName, AccessKey and SecretKey")
	}
	for _, i := range s.children("lfs:users") {
		prefix := "lfs:users:" + i + ":"
		u := user{s[prefix+"uid"], s[prefix+"username"], s[prefix+"password"]}
		if u.UID == "" || u.Username == "" || u.Password == "" {
			return c, fmt.Errorf("configure Uid, Username and Password for Lfs.Users[%s]", i)
		}
		c.Users = append(c.Users, u)
	}
	if listen != "" {
		c.Listeners = []string{listen}
		return c, nil
	}
	var urls []string
	for _, name := range s.children("kestrel:endpoints") {
		urls = append(urls, s["kestrel:endpoints:"+name+":url"])
	}
	if len(urls) == 0 {
		addresses := os.Getenv("ASPNETCORE_URLS")
		if addresses == "" {
			addresses = "http://localhost:5074"
		}
		urls = strings.Split(addresses, ";")
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" || u.Host == "" || (u.Path != "" && u.Path != "/") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return c, errors.New("expected an HTTP listener URL; terminate TLS at the reverse proxy")
		}
		host := u.Hostname()
		if host == "*" || host == "+" {
			host = ""
		}
		port := u.Port()
		if port == "" {
			port = "80"
		}
		c.Listeners = append(c.Listeners, net.JoinHostPort(host, port))
	}
	return c, nil
}
