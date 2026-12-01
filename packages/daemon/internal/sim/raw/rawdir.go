package raw

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type rawRepoData struct {
	pulls           map[int]PullRequest
	timelines       map[int][]TimelineEvent
	mergeGroupRuns  []Run
	pullRequestRuns []Run
	rulesets        map[string]RawRuleset
	merges          []RawMerge
	gitCommits      []GitCommit
	gitPulls        map[int]*GitPull
	gitMissing      []GitMissing
	pairVerdicts    []PairVerdictLine
	pairMissing     []PairVerdictLine
}

func (r *rawRepoData) ensureMaps() {
	if r.pulls == nil {
		r.pulls = make(map[int]PullRequest)
	}
	if r.timelines == nil {
		r.timelines = make(map[int][]TimelineEvent)
	}
	if r.rulesets == nil {
		r.rulesets = make(map[string]RawRuleset)
	}
	if r.gitPulls == nil {
		r.gitPulls = make(map[int]*GitPull)
	}
}

type rawDirData struct {
	manifest RawManifest
	logLines []LogLine
	launcher []LauncherLine
	events   map[string][]readEvent
	settings []SettingsEvent
	provider []ProviderMinute
	repos    map[string]*rawRepoData
}

func (d *rawDirData) repo(name string) *rawRepoData {
	r, ok := d.repos[name]
	if !ok {
		r = &rawRepoData{}
		r.ensureMaps()
		d.repos[name] = r
	}
	return r
}

// ParsePairLine parses one JSON line from git-pairs/<owner>__<repo>.jsonl.
func ParsePairLine(line []byte) (PairVerdictLine, error) {
	var p PairVerdictLine
	if err := decodeStrict(line, &p); err != nil {
		return PairVerdictLine{}, fmt.Errorf("pair line: %w", err)
	}
	switch p.Kind {
	case GitPairKind:
		if p.PR1 < 1 || p.PR2 < 1 {
			return PairVerdictLine{}, fmt.Errorf("pair line numbers PRs %d and %d", p.PR1, p.PR2)
		}
		if err := checkCommit("head1", p.Head1, false); err != nil {
			return PairVerdictLine{}, err
		}
		if err := checkCommit("head2", p.Head2, false); err != nil {
			return PairVerdictLine{}, err
		}
		if !p.Conflict && p.PathCount != 0 {
			return PairVerdictLine{}, fmt.Errorf("clean pair verdict counts %d conflicting paths", p.PathCount)
		}
		if p.Conflict && p.PathCount < 1 {
			return PairVerdictLine{}, errors.New("conflicting pair verdict counts no conflicting path")
		}
	case GitPairMissingKind:
		if p.Reason == "" {
			return PairVerdictLine{}, errors.New("pair missing line names no reason")
		}
	default:
		return PairVerdictLine{}, fmt.Errorf("pair line of unknown kind %q", p.Kind)
	}
	return p, nil
}

// readRawDir loads and verifies every input file in dir against raw.json's sha256 manifest.
func readRawDir(dir string) (*rawDirData, error) {
	manifestBytes, err := os.ReadFile(filepath.Join(dir, RawManifestFile))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(dir, RawManifestFile), err)
	}
	var manifest RawManifest
	dec := json.NewDecoder(bytes.NewReader(manifestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("decode %s: %w", filepath.Join(dir, RawManifestFile), err)
	}
	if manifest.Format != RawFormat {
		return nil, fmt.Errorf("%s: format %d, want %d", filepath.Join(dir, RawManifestFile), manifest.Format, RawFormat)
	}
	if manifest.Project == "" {
		return nil, fmt.Errorf("%s: project is empty", filepath.Join(dir, RawManifestFile))
	}
	if !manifest.From.Before(manifest.To) {
		return nil, fmt.Errorf("%s: from %s is not before to %s", filepath.Join(dir, RawManifestFile), manifest.From, manifest.To)
	}

	// Verify no unmanifested input files exist in the known raw directory tree.
	present, err := listRawInputFiles(dir)
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	for _, name := range present {
		if _, ok := manifest.Files[name]; !ok {
			return nil, fmt.Errorf("%s: %s is present on disk but not listed in raw.json files", dir, name)
		}
	}

	data := &rawDirData{
		manifest: manifest,
		events:   make(map[string][]readEvent),
		repos:    make(map[string]*rawRepoData),
	}

	for _, name := range slices.Sorted(maps.Keys(manifest.Files)) {
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || strings.Contains(name, "\\") {
			return nil, fmt.Errorf("raw.json names invalid path %q", name)
		}
		filePath := filepath.Join(dir, filepath.FromSlash(name))
		rawBytes, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		sum := sha256.Sum256(rawBytes)
		if got := hex.EncodeToString(sum[:]); got != manifest.Files[name] {
			return nil, fmt.Errorf("%s: sha256 %s, manifest records %s", name, got, manifest.Files[name])
		}
		if err := data.loadFile(name, rawBytes); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
	}
	return data, nil
}

func (d *rawDirData) loadFile(name string, content []byte) error {
	switch name {
	case RawLogFile:
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			parsed, err := ParseLogLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if parsed != nil {
				d.logLines = append(d.logLines, parsed)
			}
			return nil
		})
	case RawLauncherFile:
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			parsed, err := ParseLauncherEntry(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			d.launcher = append(d.launcher, parsed)
			return nil
		})
	case RawSettingsFile:
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			parsed, err := ParseSettingsEvent(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			d.settings = append(d.settings, parsed)
			return nil
		})
	case RawProviderFile:
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			parsed, err := ParseProviderMinute(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			d.provider = append(d.provider, parsed)
			return nil
		})
	}

	parts := strings.Split(name, "/")
	switch {
	case len(parts) == 2 && parts[0] == RawEventsDir && strings.HasSuffix(parts[1], ".jsonl"):
		key := strings.TrimSuffix(parts[1], ".jsonl")
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			ev, err := ParseDispatchEvent(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			d.events[key] = append(d.events[key], readEvent{event: ev, raw: bytes.Clone(line)})
			return nil
		})
	case len(parts) == 3 && parts[0] == RawPullsDir && strings.HasSuffix(parts[2], ".json"):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		pr, err := ParsePullRequest(content)
		if err != nil {
			return err
		}
		d.repo(repo).pulls[pr.Number] = pr
		return nil
	case len(parts) == 3 && parts[0] == RawTimelinesDir && (strings.HasSuffix(parts[2], ".jsonl") || strings.HasSuffix(parts[2], ".json")):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		base := strings.TrimSuffix(strings.TrimSuffix(parts[2], ".jsonl"), ".json")
		num, err := strconv.Atoi(base)
		if err != nil || num < 1 {
			return fmt.Errorf("invalid PR number in %q", parts[2])
		}
		var pages [][]byte
		if strings.HasSuffix(parts[2], ".json") {
			pages = [][]byte{content}
		} else {
			if err := scanJSONLines(content, func(_ int, line []byte) error {
				pages = append(pages, bytes.Clone(line))
				return nil
			}); err != nil {
				return err
			}
		}
		events, err := ParseTimeline(pages...)
		if err != nil {
			return err
		}
		d.repo(repo).timelines[num] = events
		return nil
	case len(parts) == 3 && parts[0] == RawRunsDir && strings.HasSuffix(parts[2], ".jsonl"):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		r := d.repo(repo)
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			_, runs, err := ParseRuns(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			switch parts[2] {
			case "merge_group.jsonl":
				r.mergeGroupRuns = append(r.mergeGroupRuns, runs...)
			case "pull_request.jsonl":
				r.pullRequestRuns = append(r.pullRequestRuns, runs...)
			default:
				return fmt.Errorf("unknown runs file %q", parts[2])
			}
			return nil
		})
	case len(parts) >= 3 && parts[0] == RawRulesetsDir && strings.HasSuffix(name, ".json"):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		branch := strings.TrimSuffix(strings.Join(parts[2:], "/"), ".json")
		var rs RawRuleset
		if err := decodeStrict(content, &rs); err != nil {
			return err
		}
		d.repo(repo).rulesets[branch] = rs
		return nil
	case len(parts) == 2 && parts[0] == RawMergesDir && strings.HasSuffix(parts[1], ".jsonl"):
		repo, ok := unsplitRepo(strings.TrimSuffix(parts[1], ".jsonl"))
		if !ok {
			return fmt.Errorf("invalid repo name %q", parts[1])
		}
		r := d.repo(repo)
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			var m RawMerge
			if err := decodeStrict(line, &m); err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if err := checkCommit("merge commit", m.SHA, false); err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			r.merges = append(r.merges, m)
			return nil
		})
	case len(parts) == 2 && parts[0] == RawGitDir && strings.HasSuffix(parts[1], ".jsonl"):
		repo, ok := unsplitRepo(strings.TrimSuffix(parts[1], ".jsonl"))
		if !ok {
			return fmt.Errorf("invalid repo name %q", parts[1])
		}
		r := d.repo(repo)
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			gl, err := ParseGitLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			switch gl.Kind {
			case GitCommitLine:
				r.gitCommits = append(r.gitCommits, gl.Commit)
			case GitPullLine:
				p := gl.Pull
				r.gitPulls[p.Number] = &p
			case GitHeadLine:
				p := r.gitPulls[gl.PR]
				if p == nil {
					p = &GitPull{Number: gl.PR}
					r.gitPulls[gl.PR] = p
				}
				p.Heads = append(p.Heads, gl.Head)
			case GitReadingLine:
				p := r.gitPulls[gl.PR]
				if p == nil {
					return fmt.Errorf("line %d: reading for unknown PR #%d", lineNo, gl.PR)
				}
				idx := slices.IndexFunc(p.Heads, func(h GitHead) bool { return h.SHA == gl.Head.SHA })
				if idx >= 0 {
					p.Heads[idx].Tip = gl.Head.Tip
					p.Heads[idx].MergeBase = gl.Head.MergeBase
					p.Heads[idx].Paths = gl.Head.Paths
					p.Heads[idx].Verdicts = gl.Head.Verdicts
				} else {
					p.Heads = append(p.Heads, gl.Head)
				}
			case GitMissingLine:
				r.gitMissing = append(r.gitMissing, gl.Missing)
			case GitDoneLine:
			}
			return nil
		})
	case len(parts) == 2 && parts[0] == RawGitPairsDir && strings.HasSuffix(parts[1], ".jsonl"):
		repo, ok := unsplitRepo(strings.TrimSuffix(parts[1], ".jsonl"))
		if !ok {
			return fmt.Errorf("invalid repo name %q", parts[1])
		}
		r := d.repo(repo)
		return scanJSONLines(content, func(lineNo int, line []byte) error {
			pl, err := ParsePairLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if pl.Kind == GitPairKind {
				r.pairVerdicts = append(r.pairVerdicts, pl)
			} else {
				r.pairMissing = append(r.pairMissing, pl)
			}
			return nil
		})
	default:
		return fmt.Errorf("unrecognized raw input file %q", name)
	}
}

func scanJSONLines(content []byte, fn func(lineNo int, line []byte) error) error {
	scanner := bufio.NewScanner(bytes.NewReader(content))
	// Allow lines up to 32 MiB (e.g., large GitHub Actions runs pages).
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := fn(lineNo, line); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func unsplitRepo(s string) (string, bool) {
	owner, name, ok := strings.Cut(s, "__")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return owner + "/" + name, true
}

func listRawInputFiles(dir string) ([]string, error) {
	var files []string
	knownDirs := map[string]bool{
		RawEventsDir:    true,
		RawPullsDir:     true,
		RawTimelinesDir: true,
		RawRunsDir:      true,
		RawRulesetsDir:  true,
		RawMergesDir:    true,
		RawGitDir:       true,
		RawGitPairsDir:  true,
		"launcher":      true,
		"settings":      true,
		"signals":       true,
	}
	if _, err := os.Stat(filepath.Join(dir, RawLogFile)); err == nil {
		files = append(files, RawLogFile)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for sub := range knownDirs {
		root := filepath.Join(dir, sub)
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(files)
	return files, nil
}
