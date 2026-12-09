package raw

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RecordedWork is what one reading of a raw directory's record makes of the work its window
// holds: the issue each pull request is of, and the end of each stretch of each issue's
// recorded work (StretchEnds), by the issue's key.
//
// Two readings take it, so that neither holds a reading the other lacks: a collection, at the
// start of its git phase, from the directory it has written so far (ReadWork), and Build, from
// the directory it has read whole, which takes the issue of each pull request from the same
// reading (pullIssues) and the ends from the issues it builds of the same trace, whose moves and
// segments are this reading's own (issueWork). The collector merges with the base commits the
// head standing at each of those ends, of the pull request this reading gives the issue, and
// Build's reader builds that window's reads of a merge state at the very same ends, of the very
// same pull requests.
type RecordedWork struct {
	Issues map[PullKey]string
	Ends   map[string][]StretchEnd
}

// ReadWork is the recorded work of the raw directory dir, read under the manifest the caller
// holds it by: the daemon's log, each issue's Dispatch events, each pull request
// and its optional GraphQL head-ref facts, through Build's own trace. Two callers read it before the
// directory's manifest names its files as they stand, where it holds one at all: a collection,
// when its git phase starts, of the directory it writes, where those files stand whole on disk
// and nothing of the git phase is written yet; and GitWants (collect.GitWants), of the raw
// directory of a collection of the window it is given, which it reads and does not own, and
// which that collection may still be writing. It holds nothing of what it read beyond the
// answer.
//
// It refuses a part of the window that no `legion daemon started` line of the log stands at,
// as Build refuses such a directory: a reading that cannot place the window's parts stands
// under the wrong rule, and the stretches it would give are not the window's.
func ReadWork(dir string, manifest RawManifest) (RecordedWork, error) {
	data, err := readWorkDir(dir)
	if err != nil {
		return RecordedWork{}, fmt.Errorf("raw.ReadWork: %w", err)
	}
	folds, err := data.foldRenamed()
	if err != nil {
		return RecordedWork{}, fmt.Errorf("raw.ReadWork: %w", err)
	}
	parts, err := resolveParts(manifest, data.logLines)
	if err != nil {
		return RecordedWork{}, fmt.Errorf("raw.ReadWork: %w", err)
	}
	trace := buildTrace(manifest, parts, data.logLines, data.carriedGates, data.carriedSlots, data.events)
	renames := renamedRepositories(manifest.Renamed, folds)
	trace.canonicalRepos(renames)
	return recordedWork(manifest.Project, &trace, renames, headRefs(data)), nil
}

// recordedWork is what the trace of a record makes of the work: the issue each pull request is
// of (pullIssues), and the stretch ends of each issue's recorded work.
func recordedWork(project string, trace *traceResult, renames repoRenames, heads map[PullKey]string) RecordedWork {
	work := RecordedWork{Issues: pullIssues(project, trace, renames, heads), Ends: make(map[string][]StretchEnd)}
	for key, iss := range trace.issues {
		if !iss.inWindow() {
			continue
		}
		of := &window.Issue{Key: key}
		of.Timeline.Moves, of.Timeline.Segments = issueWork(iss)
		of.Timeline.MergeForwards = iss.mergeForwards
		if ends := StretchEnds(of); len(ends) > 0 {
			work.Ends[key] = ends
		}
	}
	return work
}

// pullIssues is the issue each pull request is of, as the trace of a record gives it.
// Issues whose events were read may claim a pull request in any project.
// The window project's claims take precedence, preserving its existing binding.
// A claim comes from external links, merge-state reads, explicit attribution or
// a legion/<KEY> head ref. No unread issue is inferred from a branch name.
func pullIssues(project string, trace *traceResult, renames repoRenames, heads map[PullKey]string) map[PullKey]string {
	issues := make(map[PullKey]string)
	keys := slices.Sorted(maps.Keys(trace.issues))
	slices.SortStableFunc(keys, func(a, b string) int {
		if (trace.issues[a].project == project) == (trace.issues[b].project == project) {
			return 0
		}
		if trace.issues[a].project == project {
			return 1
		}
		return -1
	})
	for _, key := range keys {
		iss := trace.issues[key]
		if !iss.inWindow() || (iss.project != project && len(iss.dispatch) == 0) {
			continue
		}
		for pull := range iss.linkedPullRequests {
			issues[PullKey{Repo: renames.key(pull.Repo), Number: pull.Number}] = key
		}
		for _, read := range iss.mergeStateReads {
			if read.Repo != "" && read.PullRequest > 0 {
				issues[PullKey{Repo: strings.ToLower(read.Repo), Number: read.PullRequest}] = key
			}
		}
		for _, attr := range iss.attributions {
			if attr.Repo == "" || attr.Number <= 0 {
				continue
			}
			moved := PullKey{Repo: renames.key(attr.Repo), Number: attr.Number}
			if to, held := trace.issues[attr.To]; held && to.inWindow() {
				issues[moved] = attr.To
			} else {
				delete(issues, moved)
			}
		}
	}
	for pull, ref := range heads {
		candidate, named := strings.CutPrefix(ref, "legion/")
		if _, held := issues[pull]; held || !named {
			continue
		}
		if iss, held := trace.issues[candidate]; held && iss.inWindow() && (iss.project == project || len(iss.dispatch) > 0) {
			issues[pull] = candidate
		}
	}
	return issues
}

// headRefs is the branch the head of each pull request the directory holds stands on, by the
// pull request.
func headRefs(data *rawDirData) map[PullKey]string {
	refs := make(map[PullKey]string)
	for name, repo := range data.repos {
		lower := strings.ToLower(name)
		for number, pull := range repo.pulls {
			refs[PullKey{Repo: lower, Number: number}] = pull.HeadRef
		}
		for number, facts := range repo.pullFacts {
			if facts.HeadRefName != nil {
				refs[PullKey{Repo: lower, Number: number}] = *facts.HeadRefName
			}
		}
	}
	return refs
}

// readWorkDir reads from dir the files the recorded work rests on, as readRawDir reads them:
// the daemon's log, each issue's Dispatch events, each pull request and its optional
// GraphQL head-ref facts. It checks no digest: a collection writes the manifest last, so the directory either caller reads
// (ReadWork) holds none of its files as they stand — none at all while a collection writes it,
// or a finished collection's, which a resume carrying the directory on writes again — and each
// file under its own name is one a collection renamed into place whole.
func readWorkDir(dir string) (*rawDirData, error) {
	present, err := listRawInputFiles(dir)
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	data := &rawDirData{events: make(map[string][]readEvent), repos: make(map[string]*rawRepoData)}
	for _, name := range present {
		if !workFile(name) {
			continue
		}
		if err := data.readWorkFile(name, filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// workFile says whether the file of the raw directory named name is one the recorded work
// rests on.
func workFile(name string) bool {
	if name == RawLogFile {
		return true
	}
	parts := strings.Split(name, "/")
	switch {
	case len(parts) == 2 && parts[0] == RawEventsDir && strings.HasSuffix(parts[1], ".jsonl"):
		return true
	case len(parts) == 3 && (parts[0] == RawPullsDir || parts[0] == RawPullFactsDir) && strings.HasSuffix(parts[2], ".json"):
		return true
	}
	return false
}

// readWorkFile reads one of those files into the data, as readFile reads one against the
// manifest's digest and without that check.
func (d *rawDirData) readWorkFile(name, file string) error {
	handle, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	defer handle.Close()
	source, err := newRawSource(handle, false)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	parsed := d.loadFile(name, source)
	switch {
	case source.err != nil:
		return fmt.Errorf("read %s: %w", name, source.err)
	case parsed != nil:
		return fmt.Errorf("parse %s: %w", name, parsed)
	}
	return nil
}
