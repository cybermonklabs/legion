package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const shardRecordName = "identifier-refusals-shard-record.json"

// routesHitRE names a routes-hit record in a shard's evidence: routes-hit/<role>/<label>-<n>.txt,
// which the harness writes for each Dispatch process it stops (identifierRecordRoutesHit), one
// "<method> <route>" pair a line, "? ?" for an access line whose method or route it could not name.
var routesHitRE = regexp.MustCompile(`(^|/)routes-hit/([A-Za-z0-9._-]+)/[A-Za-z0-9._-]+\.txt$`)

// evidence is one shard run's evidence as the tool read it: where from (Run, Path, SHA256, the
// digest of the file, or of the record and routes-hit files a directory holds), the run's record,
// and by role the routes its processes served.
type evidence struct {
	Run        string `json:"run"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	Shard      string `json:"shard"`
	Mode       string `json:"mode"`
	HeadCommit string `json:"head_commit"`
	TestedMain string `json:"tested_main"`
	passed     bool
	verdict    string
	routes     map[string]map[string]bool
	unnamed    map[string]bool
}

type shardRecord struct {
	Shard          string `json:"shard"`
	Mode           string `json:"mode"`
	HeadCommit     string `json:"head_commit"`
	TestedMain     string `json:"tested_main"`
	TestPassed     bool   `json:"test_passed"`
	WrapperVerdict string `json:"wrapper_verdict"`
}

// readEvidence reads a shard's evidence from src, its evidence directory or the artifacts.tar.gz its
// Job stored, which holds that directory.
func readEvidence(run, src string) (*evidence, error) {
	info, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	keep := func(name string) bool {
		return path.Base(name) == shardRecordName || routesHitRE.MatchString(name)
	}
	ev := &evidence{Run: run, Path: src}
	if info.IsDir() {
		err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			r, err := filepath.Rel(src, p)
			if err != nil {
				return err
			}
			if r = filepath.ToSlash(r); keep(r) {
				files[r], err = os.ReadFile(p)
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		sum := sha256.New()
		for _, name := range slices.Sorted(maps.Keys(files)) {
			fmt.Fprintf(sum, "%s\x00%d\x00", name, len(files[name]))
			sum.Write(files[name])
		}
		ev.SHA256 = hex.EncodeToString(sum.Sum(nil))
	} else {
		raw, err := os.ReadFile(src)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(raw)
		ev.SHA256 = hex.EncodeToString(digest[:])
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", src, err)
		}
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", src, err)
			}
			if name := strings.TrimPrefix(h.Name, "./"); h.Typeflag == tar.TypeReg && keep(name) {
				if files[name], err = io.ReadAll(tr); err != nil {
					return nil, fmt.Errorf("%s: %w", src, err)
				}
			}
		}
	}
	root, records := "", 0
	for name := range files {
		if path.Base(name) != shardRecordName {
			continue
		}
		if records++; records > 1 {
			return nil, fmt.Errorf("%s holds more than one %s", src, shardRecordName)
		}
		root = strings.TrimSuffix(name, shardRecordName)
		var rec shardRecord
		if err := json.Unmarshal(files[name], &rec); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", src, name, err)
		}
		ev.Shard, ev.Mode, ev.HeadCommit, ev.TestedMain = rec.Shard, rec.Mode, rec.HeadCommit, rec.TestedMain
		ev.passed, ev.verdict = rec.TestPassed && rec.WrapperVerdict == "pass", rec.WrapperVerdict
		if !ev.passed {
			ev.verdict = fmt.Sprintf("test_passed=%t wrapper_verdict=%q", rec.TestPassed, rec.WrapperVerdict)
		}
	}
	if ev.Shard == "" {
		return nil, fmt.Errorf("%s holds no %s naming a shard", src, shardRecordName)
	}
	ev.routes, ev.unnamed = map[string]map[string]bool{}, map[string]bool{}
	for name, body := range files {
		m := routesHitRE.FindStringSubmatch(name)
		if m == nil || !strings.HasPrefix(name, root+"routes-hit/") {
			continue
		}
		role := m[2]
		if ev.routes[role] == nil {
			ev.routes[role] = map[string]bool{}
		}
		for _, line := range strings.Split(string(body), "\n") {
			switch line = strings.TrimSpace(line); {
			case line == "":
			case line == "? ?":
				ev.unnamed[role] = true
			default:
				ev.routes[role][line] = true
			}
		}
	}
	return ev, nil
}

// rootsOf is the routes the shard's previous run served on role, for its old head and tested main:
// every route under "METHOD /pattern" a routes-hit record of role names, and the reason the shard
// takes every route instead where the evidence cannot give them.
func (ev *evidence) rootsOf(role, oldHead, oldMain string) ([]string, string) {
	switch {
	case ev.HeadCommit != oldHead || ev.TestedMain != oldMain:
		return nil, fmt.Sprintf("the evidence is of head %s and tested main %s, not of the old head and main", ev.HeadCommit, ev.TestedMain)
	case !ev.passed:
		return nil, "the run did not pass: " + ev.verdict
	case ev.routes[role] == nil:
		return nil, "the evidence holds no routes-hit record of " + role
	case ev.unnamed[role]:
		return nil, "a routes-hit record of " + role + " holds a request whose method or route it could not name"
	}
	var out []string
	for route := range ev.routes[role] {
		if method, pattern, ok := strings.Cut(route, " "); ok && strings.HasPrefix(pattern, "/") && method != "" {
			out = append(out, route)
		}
	}
	slices.Sort(out)
	return out, ""
}
