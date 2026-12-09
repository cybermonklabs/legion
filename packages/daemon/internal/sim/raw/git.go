package raw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// The kinds of the collector's git lines, each line's "kind" (ParseGitLine).
const (
	GitCommitLine  = "commit"
	GitPullLine    = "pull"
	GitHeadLine    = "head"
	GitReadingLine = "reading"
	GitMissingLine = "missing"
	GitDoneLine    = "done"
)

// GitRuleReadHeads is the rule a done line names (GitDoneFields.Rule) where the block it ends
// was written by a collector that merges with the base commits the heads a run reads the merge
// state at and no others. A done line of a collector that merged every head names no rule at
// all, so a resume can tell the two apart; no reading of a window reads the rule, which says
// nothing of the heads the block holds that the block does not say itself.
//
// A done line says beside it whether the collection that wrote the block was given a clone of
// the repository (GitDoneFields.Clone): a block written with none holds no reading at all, and
// a resume given a clone reads that repository again rather than leaving every head of it an
// input the window lacks. A done line of a collector that wrote no such member leaves it false,
// and the resume reads the block itself for what git made of it.
const GitRuleReadHeads = "read-heads"

// Where a head of a pull request comes from (GitHead.From): a commit event of GitHub's timeline of
// the pull request, at its committer's time; a force push's new head, at the push's time; or a
// read of the pull request's merge state the window's log holds (MergeStateRead), at the read's
// time, for a head the timeline does not give.
const (
	GitHeadCommit    = "commit"
	GitHeadForcePush = "force-push"
	GitHeadRead      = "read"
)

// The reasons a git line gives for an input the collector could not get (GitMissing.Reason):
// GitHub has no such pull request; GitHub still refuses to read it after the reader's tries;
// GitHub's timeline of it does not read, or names a head it gives no commit of; the clone holds no
// such head, or no such base commit; git failed; the guard killed git past its memory cap or
// its time; the collector was told to make no merge and left this one; or the collector was told
// to make at most so many of each head's merges and this one was past them.
//
// A collection told to make no merge writes GitMergeDeferred for each merge its git phase would
// have made and no record holds the verdict of, of a head with a base commit of its chain here
// and of a pair of heads in the pair verdicts: the window is then built and run while those
// merges are made beside it, each read that wants one decided by the model, and a resume of the
// directory with the merges on makes them. It is the reason of a merge left and of no fact of
// the clone, so a resume reads each line of it again as it does one git failed to give.
//
// A collection told to make at most N of each head's merges with the base commits of its chain
// writes GitMergeCapped for each of those merges past them that no record holds the verdict of,
// and the line names N (GitMissing.Cap); the merges of a pair of heads are no head's and take no
// cap. A resume of the directory that makes more of each head's merges than N reads the line
// again and makes the merge where its own cap reaches it.
const (
	GitPullNotFound    = "pull-not-found"
	GitPullUnread      = "pull-unread"
	GitTimelineUnread  = "timeline-unread"
	GitHeadUnreachable = "head-unreachable"
	GitBaseUnreachable = "base-unreachable"
	GitError           = "git-error"
	GitMemoryCap       = "memory-cap"
	GitTimeout         = "timeout"
	GitMergeDeferred   = "merge-deferred"
	GitMergeCapped     = "merge-capped"
)

// gitReasons is every reason a missing line may give.
var gitReasons = []string{GitPullNotFound, GitPullUnread, GitTimelineUnread, GitHeadUnreachable, GitBaseUnreachable, GitError, GitMemoryCap, GitTimeout, GitMergeDeferred, GitMergeCapped}

// GitCommit is a first-parent commit of the base branch and the paths it changes against its first
// parent (git diff-tree -r --no-commit-id --name-only <sha>^1 <sha>), sorted.
type GitCommit struct {
	SHA   string
	Paths []string
}

// GitPull is a pull request: its number, the commit GitHub records as its merge into the base
// branch where the window's merges hold it ("" where they hold no merge of it), its current base
// branch, the times of its base changes, and its heads.
type GitPull struct {
	Number      int
	Merge       string
	Base        string
	BaseChanges []time.Time
	Heads       []GitHead
}

// GitHead is a head of a pull request: its commit, the moment it stood from and where that moment
// comes from (GitHeadCommit, GitHeadForcePush, GitHeadRead).
//
// Where git read the head (Read), Tip is the base commit its verdicts run to, MergeBase is git
// merge-base <head> <tip>, and Paths the paths the head changes since it (git diff --no-renames
// --name-only <mergeBase> <head>, sorted): the head's profile. Verdicts is git's verdict at each
// first-parent commit of the base after the merge base up to the tip whose paths share one with
// Paths, oldest first: git's merge of the head with the base as it stands at that commit, so the
// first one that conflicts is the cause and each later one holds the earlier commits. A verdict
// git could not give is a missing line of the head and that base, and the verdicts stop before
// it; a merge the collector was told not to make is such a line too (GitMergeDeferred), and so
// is a merge past the cap on each head's merges (GitMergeCapped), and the verdicts of the head
// run on past either, so a reading of them answers at the base commit it holds the verdict of
// and nowhere else.
//
// A head no run reads the merge state at holds no verdict however many base commits touch it:
// a run decides each read of a merge state on the head of the read itself, so the collector
// merges such a head with nothing and writes its profile alone.
type GitHead struct {
	SHA       string
	At        time.Time
	From      string
	Tip       string
	MergeBase string
	Paths     []string
	Verdicts  []GitVerdict
}

// Read says whether git read the head: whether h holds its tip, merge base, paths and verdicts.
func (h GitHead) Read() bool { return h.Tip != "" }

// GitVerdict is git's verdict of merging a head with the base as it stands at the commit Base (git
// merge-tree --write-tree --no-messages --name-only <base> <head>): clean, or a conflict in
// PathCount distinct paths, 0 for a clean merge and at least 1 for a conflict.
type GitVerdict struct {
	Base      string `json:"base"`
	Conflict  bool   `json:"conflict"`
	PathCount int    `json:"pathCount"`
}

// GitMissing is an input the collector could not get: of the pull request PR (0 for a commit of
// the base branch), the head and the base commit it is of ("" for none), why (one of gitReasons)
// and what failed. Cap is the most merges of each head the collection made, of a merge past them
// (GitMergeCapped), and 0 for an input of any other reason.
type GitMissing struct {
	PR     int
	Head   string
	Base   string
	Reason string
	Detail string
	Cap    int
}

// GitLine is one of the collector's git lines, read (ParseGitLine): its kind and, by its kind, the
// commit; the pull request, with no heads yet, and the count of heads its line gives; the head, or
// git's reading of it; the missing input; and, for a head, reading or done line, the pull request
// it is of in PR (0 for the done line of the commits' block).
type GitLine struct {
	Kind    string
	PR      int
	Rule    string
	Clone   bool
	Commit  GitCommit
	Pull    GitPull
	Heads   int
	Head    GitHead
	Missing GitMissing
}

// The lines of the collector's git file, one type of each kind: the shape the collector writes
// and ParseGitLine reads. Every member a line of its kind holds is written, empty or not,
// because the reader refuses a line that lacks one; the members the format gained later are the
// reader's to leave empty (gitLineLater), and a missing line's cap is written on a merge past
// the cap alone, so every other line reads as the collector wrote it before the cap was a member.
type (
	GitCommitFields struct {
		Kind  string   `json:"kind"`
		SHA   string   `json:"sha"`
		Paths []string `json:"paths"`
	}
	GitPullFields struct {
		Kind        string      `json:"kind"`
		PR          int         `json:"pr"`
		Merge       string      `json:"merge"`
		Base        string      `json:"base"`
		BaseChanges []time.Time `json:"baseChanges"`
		Heads       int         `json:"heads"`
	}
	GitHeadFields struct {
		Kind string    `json:"kind"`
		PR   int       `json:"pr"`
		SHA  string    `json:"sha"`
		At   time.Time `json:"at"`
		From string    `json:"from"`
	}
	GitReadingFields struct {
		Kind      string       `json:"kind"`
		PR        int          `json:"pr"`
		SHA       string       `json:"sha"`
		Tip       string       `json:"tip"`
		MergeBase string       `json:"mergeBase"`
		Paths     []string     `json:"paths"`
		Verdicts  []GitVerdict `json:"verdicts"`
	}
	GitMissingFields struct {
		Kind   string `json:"kind"`
		PR     int    `json:"pr"`
		Head   string `json:"head"`
		Base   string `json:"base"`
		Reason string `json:"reason"`
		Detail string `json:"detail"`
		Cap    int    `json:"cap,omitempty"`
	}
	GitDoneFields struct {
		Kind  string `json:"kind"`
		PR    int    `json:"pr"`
		Rule  string `json:"rule,omitempty"`
		Clone bool   `json:"clone"`
	}
)

// gitLineMembers is the members a line of each kind holds, gitLineLater those of them the
// format gained after its first release, which a line an older collector wrote holds none of,
// and gitVerdictMembers the members each verdict of a reading line holds.
var (
	gitLineMembers = map[string][]string{
		GitCommitLine:  {"kind", "sha", "paths"},
		GitPullLine:    {"kind", "pr", "merge", "base", "baseChanges", "heads"},
		GitHeadLine:    {"kind", "pr", "sha", "at", "from"},
		GitReadingLine: {"kind", "pr", "sha", "tip", "mergeBase", "paths", "verdicts"},
		GitMissingLine: {"kind", "pr", "head", "base", "reason", "detail", "cap"},
		GitDoneLine:    {"kind", "pr", "rule", "clone"},
	}
	gitLineLater      = map[string][]string{GitDoneLine: {"rule", "clone"}, GitMissingLine: {"cap"}}
	gitVerdictMembers = []string{"base", "conflict", "pathCount"}
)

// ParseGitLine reads one of the collector's git lines as its kind gives it. It refuses a line of no
// kind the format holds, a member missing, null, of another JSON type or that its kind does not
// hold, a verdict that lacks a member or holds one no verdict holds (its conflicting paths among
// them), a commit that is no whole commit id, a list of paths that is not sorted or holds a path
// twice, a pull request numbered below one, a time that is zero or base changes out of order, a
// head of no source the format names, a clean verdict that counts a conflicting path, a conflict
// that counts none, a missing input of no reason the format names, a merge past the cap on each
// head's merges that names no cap of at least one, and a cap on an input of any other reason. A
// member the format gained after its first release (gitLineLater) is read where the line holds
// it and left empty where it does not, so a file an older collector wrote reads as it stands. The
// order of the lines in a file, their blocks, is the reader's to hold.
func ParseGitLine(line []byte) (GitLine, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(line, &members); err != nil {
		return GitLine{}, err
	}
	var kind string
	if err := json.Unmarshal(members["kind"], &kind); err != nil {
		return GitLine{}, errors.New("a git line names no kind")
	}
	want, known := gitLineMembers[kind]
	if !known {
		return GitLine{}, fmt.Errorf("a git line of the kind %q, which the format holds none of", kind)
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		switch {
		case !slices.Contains(want, name):
			return GitLine{}, fmt.Errorf("a %s line holds %q, which no such line holds", kind, name)
		case isNull(members[name]):
			return GitLine{}, fmt.Errorf("a %s line holds a null %s", kind, name)
		}
	}
	for _, name := range want {
		if _, held := members[name]; !held && !slices.Contains(gitLineLater[kind], name) {
			return GitLine{}, fmt.Errorf("a %s line has no %s", kind, name)
		}
	}
	parsed := GitLine{Kind: kind}
	var err error
	switch kind {
	case GitCommitLine:
		err = parsed.readCommit(line)
	case GitPullLine:
		err = parsed.readPull(line)
	case GitHeadLine:
		err = parsed.readHead(line)
	case GitReadingLine:
		var head string
		_ = json.Unmarshal(members["sha"], &head)
		if err = checkVerdictMembers(head, members["verdicts"]); err == nil {
			err = parsed.readReading(line)
		}
	case GitMissingLine:
		err = parsed.readMissing(line)
	case GitDoneLine:
		var l GitDoneFields
		if err = decodeStrict(line, &l); err == nil && l.PR < 0 {
			err = fmt.Errorf("a done line numbers its pull request %d", l.PR)
		}
		parsed.PR, parsed.Rule, parsed.Clone = l.PR, l.Rule, l.Clone
	}
	if err != nil {
		return GitLine{}, err
	}
	return parsed, nil
}

func (g *GitLine) readCommit(line []byte) error {
	var l GitCommitFields
	if err := decodeStrict(line, &l); err != nil {
		return err
	}
	if err := checkCommit("the commit", l.SHA, false); err != nil {
		return err
	}
	if err := checkPaths("the paths of "+l.SHA, l.Paths); err != nil {
		return err
	}
	g.Commit = GitCommit{SHA: l.SHA, Paths: l.Paths}
	return nil
}

func (g *GitLine) readPull(line []byte) error {
	var l GitPullFields
	if err := decodeStrict(line, &l); err != nil {
		return err
	}
	switch {
	case l.PR < 1:
		return fmt.Errorf("a pull line numbers its pull request %d", l.PR)
	case l.Heads < 0:
		return fmt.Errorf("the pull line of #%d counts %d heads", l.PR, l.Heads)
	case l.Base == "":
		return fmt.Errorf("the pull line of #%d names no base branch", l.PR)
	}
	if err := checkCommit(fmt.Sprintf("the merge of #%d", l.PR), l.Merge, true); err != nil {
		return err
	}
	for i, at := range l.BaseChanges {
		if at.IsZero() || i > 0 && at.Before(l.BaseChanges[i-1]) {
			return fmt.Errorf("the pull line of #%d has a base change time out of order or zero", l.PR)
		}
	}
	g.PR, g.Heads = l.PR, l.Heads
	g.Pull = GitPull{Number: l.PR, Merge: l.Merge, Base: l.Base, BaseChanges: l.BaseChanges}
	return nil
}

func (g *GitLine) readHead(line []byte) error {
	var l GitHeadFields
	if err := decodeStrict(line, &l); err != nil {
		return err
	}
	switch {
	case l.PR < 1:
		return fmt.Errorf("a head line numbers its pull request %d", l.PR)
	case l.At.IsZero():
		return fmt.Errorf("the head %s of #%d stands from no time", l.SHA, l.PR)
	case l.From != GitHeadCommit && l.From != GitHeadForcePush && l.From != GitHeadRead:
		return fmt.Errorf("the head %s of #%d comes from %q, which is none of %s, %s and %s", l.SHA, l.PR, l.From,
			GitHeadCommit, GitHeadForcePush, GitHeadRead)
	}
	if err := checkCommit(fmt.Sprintf("a head of #%d", l.PR), l.SHA, false); err != nil {
		return err
	}
	g.PR, g.Head = l.PR, GitHead{SHA: l.SHA, At: l.At, From: l.From}
	return nil
}

func (g *GitLine) readReading(line []byte) error {
	var l GitReadingFields
	if err := decodeStrict(line, &l); err != nil {
		return err
	}
	if l.PR < 1 {
		return fmt.Errorf("a reading line numbers its pull request %d", l.PR)
	}
	for _, commit := range []struct{ what, sha string }{{fmt.Sprintf("the head of a reading line of #%d", l.PR), l.SHA},
		{"the tip of the head " + l.SHA, l.Tip}, {"the merge base of the head " + l.SHA, l.MergeBase}} {
		if err := checkCommit(commit.what, commit.sha, false); err != nil {
			return err
		}
	}
	if err := checkPaths("the paths of the head "+l.SHA, l.Paths); err != nil {
		return err
	}
	if err := checkVerdicts(l.SHA, l.Verdicts); err != nil {
		return err
	}
	g.PR, g.Head = l.PR, GitHead{SHA: l.SHA, Tip: l.Tip, MergeBase: l.MergeBase, Paths: l.Paths, Verdicts: l.Verdicts}
	return nil
}

func (g *GitLine) readMissing(line []byte) error {
	var l GitMissingFields
	if err := decodeStrict(line, &l); err != nil {
		return err
	}
	if l.PR < 0 {
		return fmt.Errorf("a missing line numbers its pull request %d", l.PR)
	}
	if !slices.Contains(gitReasons, l.Reason) {
		return fmt.Errorf("a missing line gives the reason %q, which is none of %s", l.Reason, strings.Join(gitReasons, ", "))
	}
	switch {
	case l.Reason == GitMergeCapped && l.Cap < 1:
		return fmt.Errorf("a missing line of the reason %s names no cap of at least 1", l.Reason)
	case l.Reason != GitMergeCapped && l.Cap != 0:
		return fmt.Errorf("a missing line of the reason %s names the cap %d, which only one of the reason %s names",
			l.Reason, l.Cap, GitMergeCapped)
	}
	if err := checkCommit("the missing input's head", l.Head, true); err != nil {
		return err
	}
	if err := checkCommit("the missing input's base", l.Base, true); err != nil {
		return err
	}
	g.PR, g.Missing = l.PR, GitMissing{PR: l.PR, Head: l.Head, Base: l.Base, Reason: l.Reason, Detail: l.Detail, Cap: l.Cap}
	return nil
}

// decodeStrict decodes line into into, refusing a member into has no field for.
func decodeStrict(line []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

// checkCommit refuses sha, which what names, where it is no whole commit id, and where it is empty
// unless empty says it may be.
func checkCommit(what, sha string, empty bool) error {
	if (sha == "" && empty) || commitSHA.MatchString(sha) {
		return nil
	}
	return fmt.Errorf("%s is %q, no whole commit id", what, sha)
}

// checkPaths refuses paths, which what names, where a path is empty or they are not sorted, each
// once.
func checkPaths(what string, paths []string) error {
	for i, p := range paths {
		if p == "" || (i > 0 && paths[i-1] >= p) {
			return fmt.Errorf("%s are not each a path, sorted, each once: %q", what, paths)
		}
	}
	return nil
}

// checkVerdictMembers refuses verdicts, the verdicts member of a reading line of the head sha,
// where a verdict holds a member no verdict holds, the list of its conflicting paths among them,
// or lacks one; a member that is no list of objects is left to the line's decoding to refuse.
func checkVerdictMembers(sha string, verdicts json.RawMessage) error {
	var raw []map[string]json.RawMessage
	if json.Unmarshal(verdicts, &raw) != nil {
		return nil
	}
	for i, members := range raw {
		for _, name := range slices.Sorted(maps.Keys(members)) {
			if !slices.Contains(gitVerdictMembers, name) {
				return fmt.Errorf("verdict %d of the head %s holds %q, which no verdict holds: a verdict holds %s, and counts its conflicting paths in pathCount",
					i+1, sha, name, strings.Join(gitVerdictMembers, ", "))
			}
		}
		for _, name := range gitVerdictMembers {
			if value, held := members[name]; !held || isNull(value) {
				return fmt.Errorf("verdict %d of the head %s has no %s", i+1, sha, name)
			}
		}
	}
	return nil
}

// checkVerdicts refuses the verdicts of the head sha where a verdict names no whole commit id, is
// clean and counts a conflicting path, or is a conflict and counts none.
func checkVerdicts(sha string, verdicts []GitVerdict) error {
	for _, verdict := range verdicts {
		if err := checkCommit("a verdict's base of the head "+sha, verdict.Base, false); err != nil {
			return err
		}
		switch {
		case !verdict.Conflict && verdict.PathCount != 0:
			return fmt.Errorf("the clean verdict of the head %s at %s counts %d conflicting paths, and a clean merge has none", sha, verdict.Base,
				verdict.PathCount)
		case verdict.Conflict && verdict.PathCount < 1:
			return fmt.Errorf("the conflict of the head %s at %s counts %d conflicting paths, and a conflict has at least one", sha, verdict.Base,
				verdict.PathCount)
		}
	}
	return nil
}
