package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// neededSet matches replay.Needed's serialized JSON shape. Unknown fields such
// as Pairs are tolerated and ignored.
type neededSet struct {
	Repo  string       `json:"Repo"`
	Bases []neededBase `json:"Bases"`
}

type neededBase struct {
	Base      string               `json:"Base"`
	Questions []conflicts.Question `json:"Questions"`
}

func isFullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// loadQuestions reads a plain or gzipped JSON file in replay.Needed shape and
// validates its repository name and every commit SHA without echoing any SHA in
// returned errors.
func loadQuestions(path, repoFlag string) (neededSet, int64, error) {
	if repoFlag != "" {
		if err := conflicts.CheckRepo(repoFlag); err != nil {
			return neededSet{}, 0, fmt.Errorf("invalid --repo: %w", err)
		}
	}

	f, err := os.Open(path)
	if err != nil {
		return neededSet{}, 0, fmt.Errorf("open questions file: %w", err)
	}
	defer f.Close()

	var fileBytes int64
	if info, err := f.Stat(); err == nil {
		fileBytes = info.Size()
	}

	br := bufio.NewReader(f)
	magic, peekErr := br.Peek(2)
	isGzip := (peekErr == nil && len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b) ||
		strings.HasSuffix(strings.ToLower(path), ".gz")

	var reader io.Reader = br
	if isGzip {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return neededSet{}, 0, fmt.Errorf("open gzip questions stream: %w", err)
		}
		defer gz.Close()
		reader = gz
	}

	var needed neededSet
	dec := json.NewDecoder(reader)
	if err := dec.Decode(&needed); err != nil {
		return neededSet{}, 0, fmt.Errorf("decode questions JSON: %w", err)
	}

	if err := conflicts.CheckRepo(needed.Repo); err != nil {
		return neededSet{}, 0, fmt.Errorf("invalid questions repo: %w", err)
	}
	if repoFlag != "" && repoFlag != needed.Repo {
		return neededSet{}, 0, fmt.Errorf("--repo %q does not match questions repo %q", repoFlag, needed.Repo)
	}
	if len(needed.Bases) == 0 {
		return neededSet{}, 0, errors.New("questions file contains no bases")
	}

	for i, b := range needed.Bases {
		if !isFullSHA(b.Base) {
			return neededSet{}, 0, fmt.Errorf("bases[%d].base is not a 40-char lowercase hex commit SHA", i)
		}
		for j, q := range b.Questions {
			if !isFullSHA(q.Head) {
				return neededSet{}, 0, fmt.Errorf("bases[%d].questions[%d].head is not a 40-char lowercase hex commit SHA", i, j)
			}
			if !isFullSHA(q.Protected) {
				return neededSet{}, 0, fmt.Errorf("bases[%d].questions[%d].protected is not a 40-char lowercase hex commit SHA", i, j)
			}
			if q.Below != "" && !isFullSHA(q.Below) {
				return neededSet{}, 0, fmt.Errorf("bases[%d].questions[%d].below is not a 40-char lowercase hex commit SHA", i, j)
			}
		}
	}

	return needed, fileBytes, nil
}

// writeJSONFile marshals v with indentation and writes it to path, creating
// parent directories as needed.
func writeJSONFile(path string, v any) (int, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("encode output JSON: %w", err)
	}
	data = append(data, '\n')
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, fmt.Errorf("create output directory: %w", err)
		}
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return 0, fmt.Errorf("write output file: %w", err)
	}
	return len(data), nil
}
