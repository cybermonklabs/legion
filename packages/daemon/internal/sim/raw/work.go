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
// Two readings take it: a collection, at the start of its git phase, from the directory it has
// written so far (ReadWork), and Build, from the directory it has read whole, which takes the issue
// of each pull request from the same reading (pullIssues) and the ends from the issues it builds of
// the same trace, whose moves and segments are this reading's own (issueWork). The collector merges
// with the base commits the head standing at each end ReadWork gives, of the pull request this
// reading gives the issue, and Build's reader builds that window's reads of a merge state at the
// ends Build gives, of the very same pull requests. ReadWork reads no release record, so before the
// window's first part it reads no build: it keeps each work start some build would read as work,
// its start unread (anyStart), and the slot some rule would infer as unknown, keeping the work such
// a slot would start (workerStart). So it gives every end Build gives, and where the record's build
// reads no work at a move another build would, an end more: a merge no read needs, never a read
// with no merge.
type RecordedWork struct {
	Issues map[PullKey]string
	Ends   map[string][]StretchEnd
}

// ReadWork is the recorded work of the raw directory dir, read under the manifest the caller
// holds it by: the daemon's log, carried physical phases, each issue's Dispatch events and each
// pull request, through Build's trace reader. Two callers read it before the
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
	data, err := readWorkDir(dir, manifest)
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
	trace := buildTrace(data, parts, nil)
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
//
// Only the window's project's issues claim a pull request: one that another project's issue
// links is that project's, and the window records it as such (window's PullRequest). An issue
// claims the pull request its Dispatch events link in a repository, the one each read of its
// merge state names, and the one each move of a pull request brings to it, which takes the
// pull request away where it moves to an issue outside the project; and a pull request none of
// those names is the issue's whose branch its head stands on.
func pullIssues(project string, trace *traceResult, renames repoRenames, heads map[PullKey]string) map[PullKey]string {
	issues := make(map[PullKey]string)
	for _, key := range slices.Sorted(maps.Keys(trace.issues)) {
		iss := trace.issues[key]
		if !iss.inWindow() || iss.project != project {
			continue
		}
		for repo, number := range iss.linkedPullRequests {
			issues[PullKey{Repo: renames.key(repo), Number: number}] = key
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
			if to, held := trace.issues[attr.To]; held && to.project == project {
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
		if iss, held := trace.issues[candidate]; held && iss.project == project {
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
	}
	return refs
}

// readWorkDir reads from dir the files the recorded work rests on, as readRawDir reads them:
// the daemon's log, carried physical phases, each issue's Dispatch events and each pull request.
// It checks no digest: a
// collection writes the manifest that gives them last, so the directory either caller reads
// (ReadWork) holds none of its files as they stand — none at all while a collection writes it,
// or a finished collection's, which a resume carrying the directory on writes again — and each
// file under its own name is one a collection renamed into place whole.
func readWorkDir(dir string, manifest RawManifest) (*rawDirData, error) {
	present, err := listRawInputFiles(dir)
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	data := &rawDirData{manifest: manifest, events: make(map[string][]readEvent), repos: make(map[string]*rawRepoData)}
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
	if name == RawLogFile || name == RawCarriedPhasesFile {
		return true
	}
	parts := strings.Split(name, "/")
	switch {
	case len(parts) == 2 && parts[0] == RawEventsDir && strings.HasSuffix(parts[1], ".jsonl"):
		return true
	case len(parts) == 3 && parts[0] == RawPullsDir && strings.HasSuffix(parts[2], ".json"):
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
