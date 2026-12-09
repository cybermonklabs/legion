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

// neededSet matches replay.Needed's serialized JSON shape, and the questions file's Listing, the
// merge lister's second family of conflict questions in the same shape. Unknown fields such as
// Pairs and Carries are tolerated and ignored. sample and bound read Bases alone and ignore
// Listing; commits names the commits of both families.
type neededSet struct {
	Repo    string       `json:"Repo"`
	Bases   []neededBase `json:"Bases"`
	Listing []neededBase `json:"Listing,omitempty"`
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
// validates its repository name and every commit SHA of Bases and Listing without
// echoing any SHA in returned errors. It refuses a file that holds neither Bases nor
// Listing, and takes one that holds only Listing, which commits names; sample and
// bound read the last of its Bases and refuse a file with none themselves.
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
	if len(needed.Bases) == 0 && len(needed.Listing) == 0 {
		return neededSet{}, 0, errors.New("questions file contains no bases")
	}

	for _, family := range []struct {
		name  string
		bases []neededBase
	}{{"bases", needed.Bases}, {"listing", needed.Listing}} {
		for i, b := range family.bases {
			if !isFullSHA(b.Base) {
				return neededSet{}, 0, fmt.Errorf("%s[%d].base is not a 40-char lowercase hex commit SHA", family.name, i)
			}
			for j, q := range b.Questions {
				if !isFullSHA(q.Head) {
					return neededSet{}, 0, fmt.Errorf("%s[%d].questions[%d].head is not a 40-char lowercase hex commit SHA", family.name, i, j)
				}
				if !isFullSHA(q.Protected) {
					return neededSet{}, 0, fmt.Errorf("%s[%d].questions[%d].protected is not a 40-char lowercase hex commit SHA", family.name, i, j)
				}
				if q.Below != "" && !isFullSHA(q.Below) {
					return neededSet{}, 0, fmt.Errorf("%s[%d].questions[%d].below is not a 40-char lowercase hex commit SHA", family.name, i, j)
				}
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
