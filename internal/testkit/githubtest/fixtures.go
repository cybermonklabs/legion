package githubtest

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"testing"
)

//go:embed testdata/*
var fixtures embed.FS

func ReadFixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := fixtures.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read GitHub fixture %q: %v", name, err)
	}
	return data
}

func ReadHTTPFixture(t testing.TB, name string) (int, http.Header, []byte) {
	t.Helper()
	wire := ReadFixture(t, name)
	if bytes.HasPrefix(wire, []byte("#")) {
		_, wire, _ = bytes.Cut(wire, []byte("\n"))
	}
	answer, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(wire)), nil)
	if err != nil {
		t.Fatalf("parse GitHub fixture %q: %v", name, err)
	}
	body, err := io.ReadAll(answer.Body)
	_ = answer.Body.Close()
	if err != nil {
		t.Fatalf("read GitHub fixture %q body: %v", name, err)
	}
	return answer.StatusCode, answer.Header, body
}

// ServeHTTPFixture answers each request with the captured answer name, in whose body planted stands
// in place of words.
func ServeHTTPFixture(t testing.TB, name, words, planted string) http.HandlerFunc {
	t.Helper()
	status, header, body := ReadHTTPFixture(t, name)
	if !bytes.Contains(body, []byte(words)) {
		t.Fatalf("GitHub fixture %q does not hold %q: %s", name, words, body)
	}
	body = bytes.Replace(body, []byte(words), []byte(planted), 1)
	header.Del("Content-Length")
	return func(w http.ResponseWriter, _ *http.Request) {
		maps.Copy(w.Header(), header)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

type NameCase struct {
	Raw     string `json:"raw"`
	Refused bool   `json:"refused"`
}

func NameCases(t testing.TB) []NameCase {
	t.Helper()
	const name = "github-names.json"
	var cases []NameCase
	if err := json.Unmarshal(ReadFixture(t, name), &cases); err != nil {
		t.Fatalf("parse GitHub fixture %q: %v", name, err)
	}
	return cases
}

type RepositoryName struct {
	Value      string `json:"value"`
	Repository *struct {
		Owner string `json:"owner"`
		Name  string `json:"name"`
	} `json:"repository"`
}

func RepositoryNames(t testing.TB, path string) []RepositoryName {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the repository name table: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var rows []RepositoryName
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("parse the repository name table %s: %v", path, err)
	}
	accepted, refused := 0, 0
	for _, row := range rows {
		if row.Repository == nil {
			refused++
		} else {
			accepted++
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: the repository name table %s holds %d accepted and %d refused rows, and needs at least one of each", path, accepted, refused)
	}
	return rows
}
