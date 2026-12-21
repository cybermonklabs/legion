package w3

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func ArtifactFile(dir, ref, name string) error {
	slug := strings.TrimPrefix(ref, "dispatch://")
	parts := strings.SplitN(slug, "/artifact/", 2)
	if len(parts) != 2 {
		return fmt.Errorf("invalid artifact reference %q", ref)
	}
	issue, slug := parts[0], parts[1]
	version := 0
	if i := strings.LastIndex(slug, "@v"); i >= 0 {
		version, _ = strconv.Atoi(slug[i+2:])
		slug = slug[:i]
	}
	if strings.ContainsAny(issue+slug, "\\") || strings.Contains(slug, "..") {
		return fmt.Errorf("unsafe artifact reference %q", ref)
	}
	if dir != "" {
		root := filepath.Join(dir, slug)
		for _, file := range []string{root + ".tar.gz", root + ".tgz", root + ".zip", root} {
			info, e := os.Stat(file)
			if e != nil {
				continue
			}
			if info.IsDir() {
				_, e = os.Stat(filepath.Join(file, filepath.FromSlash(name)))
				return e
			}
			b, e := os.ReadFile(file)
			if e != nil {
				return e
			}
			return archiveMember(b, name)
		}
		return fmt.Errorf("artifact %s absent from %s", ref, dir)
	}
	var metadata struct {
		Versions []struct {
			Number int `json:"number"`
		} `json:"versions"`
	}
	route := "/api/v1/issues/" + issue + "/artifacts/" + slug
	raw, e := exec.Command("dispatch", "api", "--path", route).Output()
	if e != nil {
		return fmt.Errorf("read artifact metadata %s: %w", ref, e)
	}
	if e = json.Unmarshal(raw, &metadata); e != nil {
		return e
	}
	if version == 0 {
		for _, v := range metadata.Versions {
			if v.Number > version {
				version = v.Number
			}
		}
	}
	if version == 0 {
		return fmt.Errorf("artifact %s has no file version", ref)
	}
	b, e := exec.Command("dispatch", "api", "--path", route+"/versions/"+strconv.Itoa(version)).Output()
	if e != nil {
		return fmt.Errorf("read artifact %s version %d: %w", ref, version, e)
	}
	return archiveMember(b, name)
}
func archiveMember(b []byte, name string) error {
	if bytes.HasPrefix(b, []byte("PK\x03\x04")) {
		z, e := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if e != nil {
			return e
		}
		for _, f := range z.File {
			if memberMatches(f.Name, name) {
				return nil
			}
		}
	} else {
		var input io.Reader = bytes.NewReader(b)
		if len(b) > 1 && b[0] == 0x1f && b[1] == 0x8b {
			gz, e := gzip.NewReader(input)
			if e != nil {
				return e
			}
			defer gz.Close()
			input = gz
		}
		tr := tar.NewReader(input)
		for {
			h, e := tr.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				return e
			}
			if memberMatches(h.Name, name) {
				return nil
			}
		}
	}
	return fmt.Errorf("artifact lacks member %q", name)
}
func memberMatches(actual, want string) bool {
	actual = strings.TrimPrefix(actual, "./")
	want = strings.TrimPrefix(want, "./")
	return actual == want || strings.HasSuffix(want, "/") && strings.HasPrefix(actual, want)
}
