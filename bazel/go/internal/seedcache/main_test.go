package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func id(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// seedEntry writes an index entry and its output into dir as go's disk cache does.
func seedEntry(t *testing.T, dir store, action, output, body []byte, executable string) {
	t.Helper()
	index := fmt.Sprintf("v1 %x %x %20d %20d\n", action, output, len(body), 0)
	path := dir.file(output, "-d")
	if executable != "" {
		path = filepath.Join(path, executable)
	}
	for file, data := range map[string][]byte{dir.file(action, "-a"): []byte(index), path: body} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGetPrefersOwnEntriesThenSeed(t *testing.T) {
	seed, own := store(t.TempDir()), store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("seeded"), "")
	seedEntry(t, seed, id(3), id(4), []byte("exe"), "split")
	s := server{own: own, seed: seed, now: time.Now}

	res := s.handle(request{ID: 1, Command: "get", ActionID: id(1)}, nil)
	if res.Miss || res.DiskPath != seed.file(id(2), "-d") || res.Size != 6 || !bytes.Equal(res.OutputID, id(2)) {
		t.Fatalf("seed hit: got %+v", res)
	}
	res = s.handle(request{ID: 2, Command: "get", ActionID: id(3)}, nil)
	if res.Miss || res.DiskPath != filepath.Join(seed.file(id(4), "-d"), "split") {
		t.Fatalf("seeded executable: got %+v", res)
	}
	if res := s.handle(request{ID: 3, Command: "get", ActionID: id(9)}, nil); !res.Miss {
		t.Fatalf("absent action: got %+v, want a miss", res)
	}

	put := s.handle(request{ID: 4, Command: "put", ActionID: id(1), OutputID: id(5)}, []byte("rebuilt"))
	if put.Err != "" || put.DiskPath != own.file(id(5), "-d") {
		t.Fatalf("put: got %+v", put)
	}
	res = s.handle(request{ID: 5, Command: "get", ActionID: id(1)}, nil)
	if res.DiskPath != own.file(id(5), "-d") || res.Size != 7 {
		t.Fatalf("own entry should win over the seed's: got %+v", res)
	}
}

func TestGetMissesDamagedEntries(t *testing.T) {
	seed := store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("seeded"), "")
	s := server{own: store(t.TempDir()), seed: seed, now: time.Now}
	if err := os.Chmod(seed.file(id(2), "-d"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed.file(id(2), "-d"), []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := s.handle(request{ID: 1, Command: "get", ActionID: id(1)}, nil); !res.Miss {
		t.Fatalf("an output whose size differs from its entry's: got %+v, want a miss", res)
	}
	if err := os.MkdirAll(filepath.Dir(seed.file(id(7), "-a")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed.file(id(7), "-a"), []byte("v1 garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := s.handle(request{ID: 2, Command: "get", ActionID: id(7)}, nil); !res.Miss {
		t.Fatalf("a damaged index entry: got %+v, want a miss", res)
	}
}

func TestServeSpeaksTheProtocolAndLeavesTheSeedAlone(t *testing.T) {
	seed, own := store(t.TempDir()), store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("seeded"), "")
	old := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	var before []string
	filepath.Walk(string(seed), func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			os.Chtimes(path, old, old)
			before = append(before, path)
		}
		return nil
	})
	body := []byte("new output")
	var in bytes.Buffer
	for _, req := range []request{
		{ID: 1, Command: "get", ActionID: id(1)},
		{ID: 2, Command: "put", ActionID: id(3), OutputID: id(4), BodySize: int64(len(body))},
		{ID: 3, Command: "get", ActionID: id(3)},
		{ID: 4, Command: "close"},
	} {
		line, _ := json.Marshal(req)
		in.Write(append(line, '\n'))
		if req.BodySize > 0 {
			fmt.Fprintf(&in, "%q\n", base64.StdEncoding.EncodeToString(body))
		}
	}
	var out bytes.Buffer
	if err := (server{own: own, seed: seed, now: time.Now}).serve(&in, &out); err != nil {
		t.Fatal(err)
	}
	var got []response
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var res response
		if err := json.Unmarshal(sc.Bytes(), &res); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		got = append(got, res)
	}
	if len(got) != 5 || strings.Join(got[0].KnownCommands, ",") != "get,put,close" {
		t.Fatalf("responses: %+v", got)
	}
	if got[1].ID != 1 || got[1].DiskPath != seed.file(id(2), "-d") {
		t.Fatalf("get from the seed: %+v", got[1])
	}
	if got[2].ID != 2 || got[2].DiskPath != own.file(id(4), "-d") || got[3].DiskPath != got[2].DiskPath {
		t.Fatalf("put then get: %+v %+v", got[2], got[3])
	}
	if data, err := os.ReadFile(got[2].DiskPath); err != nil || string(data) != string(body) {
		t.Fatalf("put body on disk: %q, %v", data, err)
	}
	for _, path := range before {
		info, err := os.Stat(path)
		if err != nil || !info.ModTime().Equal(old) {
			t.Fatalf("%s changed: %v %v", path, info.ModTime(), err)
		}
	}
}
