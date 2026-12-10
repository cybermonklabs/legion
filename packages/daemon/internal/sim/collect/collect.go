package collect

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// projectKey is a Dispatch project key: the letters an issue key begins with.
var projectKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*$`)

// DefaultConcurrency is how many issues a collection reads from Dispatch at once where its caller
// names no other bound: enough to read a project's few thousand event logs in minutes, few enough
// that Dispatch serves its other callers meanwhile.
const DefaultConcurrency = 8

// The merges a collection's git phase makes (Config.Merges): each one it has to make, which is
// what a collection given no value makes, and none at all, which leaves each of them an input
// the window lacks (raw.GitMergeDeferred). The third form, a whole number, caps the merges of
// each head (mergeCapOf).
const (
	MergesAll  = "all"
	MergesNone = "none"
)

// Config is one collection of a recorded window into a raw directory (Collect).
type Config struct {
	// Project is the Dispatch project key of the daemon the lines are from.
	Project string
	// From and To bound the window, Before is how far before From its inputs reach and After how
	// far past To (the run-out): the inputs kept are those of [From − Before, To + After), the
	// inputs' reach.
	From, To      time.Time
	Before, After time.Duration

	// DispatchURL is the base URL of the Dispatch the issues' events and the project's settings
	// are read from, and DispatchToken the token each read sends as its Authorization header, and
	// which is written nowhere. DispatchProxySocket, where set, is the unix socket of a
	// `dispatch proxy` the reads go through in their place: the proxy sends each read on to its
	// session's Dispatch with that session's own credential, so the collection holds none and
	// reads neither DispatchURL nor DispatchToken.
	DispatchURL, DispatchToken string
	DispatchProxySocket        string
	// Concurrency bounds how many issues are read from Dispatch at once; 0 is DefaultConcurrency.
	Concurrency int

	// GitHubAPI is GitHub's REST API (DefaultGitHubAPI), every page read from its scheme and host.
	GitHubAPI string
	// GitHubTokens is the token the reads of each owner's repositories send as their
	// Authorization header, by owner, and which is written nowhere: a window's pull requests lie
	// in the repositories of several owners, and a deployment's broker releases the token of one
	// owner at a time. The entry of the empty owner is the token of every owner no entry names.
	// A repository whose owner no entry holds is read of nothing, and the window lists it among
	// the inputs it lacks.
	GitHubTokens map[string]string
	// Reserve and Rate are the collection's share of the GitHub quota the daemon and the other
	// roles share: the requests it leaves them, and the most requests a second it sends; 0 turns
	// either off.
	Reserve int
	Rate    float64

	// Logs is each file or directory of the daemon's lines an operator gathered (every file under
	// a directory is read): a log export's hourly objects, `kubectl logs` output with or without
	// its timestamps, or the daemon's own standard error, as JSON lines or one JSON array, gzipped
	// or not. LauncherLogs is the same of the launcher's lines of the project's issue pods, and
	// Provider the file of the deployment's record of the model provider, one line a minute.
	Logs, LauncherLogs []string
	Provider           string
	// Manifests is each file of sha256 digests of the gathered files, as sha256sum writes them
	// (`<hex>  <name>`, the name a path from the manifest's own directory, and any field an
	// export writes after it, such as `rows=<n>`, ignored): a file a manifest names must hash to
	// the digest it gives, and a file read under a directory the manifests cover that none of
	// them names did not arrive either, so a log object that is missing or came in part fails the
	// collection rather than leaving a hole in the window.
	Manifests []string

	// HistoryScope is an optional JSON scope of retained pre-reach history: retained_root,
	// issues and union.file_list. HistoryScopeSHA256 must match its complete bytes. Only those
	// issues' admission, adoption, phase, gate and leave observations from listed gathered files
	// enter carried/history.jsonl. It makes no request and changes neither the log reach nor the
	// trace. Without it, a resume or refresh keeps any history carry and scope the directory holds.
	// A resume or refresh of a finished directory given it keeps every answer of GitHub and
	// Dispatch and every git verdict the directory holds, and sends either no request and runs no
	// git command (keepsAnswers), so it adds the carry to a copy of a finished collection and
	// changes no saved answer; it refuses a copy whose work ends would change (keepWorkEnds).
	HistoryScope, HistoryScopeSHA256 string

	// GitDirs is the local clone of each repository, by its owner/name: the collection runs git in
	// it and reaches no remote. A clone of a repository GitHub renamed serves it under either of
	// its names. A repository with no clone here has every head and base commit of it as an input
	// the window lacks.
	GitDirs map[string]string
	// MemoryCap is the memory guard's cap on git's processes, in bytes; 0 is DefaultMemoryCap.
	MemoryCap int64
	// VerdictsFrom is the raw directory of each other collection whose git verdicts this one
	// takes in place of merging them itself: before each repository's git phase and before each
	// batch of merges, the verdicts those directories have gained since the last read go into
	// this collection's memo, and a pair one of them holds git's verdict of is merged no more
	// (verdicts.go). Git's verdict of a pair of commits rests on those two commits alone, so a
	// verdict another collection merged is the one this one would merge, and the files this
	// collection writes are the files it writes with no such directory given. The directories
	// are read and never written.
	VerdictsFrom []string

	// SkipRepositories is each repository the collection reads nothing of, of GitHub or of git:
	// the raw directory's manifest names it with the issues whose inputs name it.
	SkipRepositories []string

	// TickInterval, GateSteps, DefaultAssignee and Parts are what the window records beside its
	// inputs: the deployment's settings at collection, and which release, commit and rule ran each
	// part of the span (each part's Start is where the reader looks for its boot line).
	TickInterval    time.Duration
	GateSteps       []string
	DefaultAssignee string
	Parts           []raw.RawPart
	// Collector is the commit of the repository the collection runs from.
	Collector string

	// Out is the raw directory the collection is written to, which must be missing or empty
	// unless Resume is set.
	Out string
	// Resume carries on the collection the output directory holds: whole remote answers and git
	// verdicts are reused (resume.go), while physical phase carry is recomputed from gathered
	// files. The queue settings of each base branch, which no read of git rests on, are read again,
	// except by a native-evidence migration (NativeEvidenceManifest) and by a resume of a finished
	// directory given HistoryScope, which keep the settings the directory holds and read none. A
	// collection that finished is carried on too, and reads again what git failed to give, each
	// merge a collection that made none left or a smaller cap than this one's left (Merges), each
	// repository a clone is given for now and each commit a clone holds now that none held then,
	// except under HistoryScope, which keeps every git file as it stands (keepGit); a directory
	// whose marker is another collection's is refused.
	Resume bool
	// RefreshLogs has a resume read the daemon's and the launcher's lines again, from the files
	// Logs and LauncherLogs name now, each held to the Manifests named now, where any other resume
	// is held to the paths the directory was collected with and reuses the lines it wrote. It adds
	// and corrects pod starts, teardowns and UID-specific replacement or absence observations.
	// Every other in-reach log line stays where it stands, byte for byte. Files whose other
	// lines differ, or whose pod lines change the issues named, are refused before any write.
	// Pre-reach gates, slots and generation-fenced physical phases are carried separately.
	// Phase carry can change stretch ends, so the git phase reads its wants again.
	// The provider's record, every answer of Dispatch and GitHub and every git verdict the
	// directory holds are kept as any resume keeps them. It needs Resume, and a directory this
	// collector marked whose log is whole.
	RefreshLogs bool
	// NativeEvidenceManifest is the file of a native-evidence migration's manifest, which a
	// refresh (RefreshLogs) of a finished directory alone takes: within the log reach, the refresh
	// then restores the original lines of the four native messages an earlier parser read nothing
	// of (the two queued decisions, `admission hand-over` and `admission orphan`) beside its pod
	// lines, under the same byte, reach, order and copy rules, and refuses every other line as
	// any refresh does. Before the collection's first write it holds the manifest to the saved
	// raw.json's sha256, the window, the ordered inventory of every gathered file and manifest with
	// its sha256, each restored line and admission before the reach, and the discovery closure of
	// the issues the restored lines name, which the saved directory alone must prove: a refusal
	// writes nothing and sends no request (prepareNativeMigration). Admissions before the reach
	// stay in the carried files, whose change of carried/phases.jsonl it tells.
	NativeEvidenceManifest string
	// Raw is the raw directory of a collection of this window that GitWants reads and never
	// writes: it takes from it every file that collection wrote whole, so it sends no request
	// for one of them, and the reading of the work it recorded, which names the heads the git
	// phase merges (raw.ReadWork). A collection that writes a raw directory takes none.
	Raw string
	// MergesLeft has GitWants name every merge the git phase of Raw still has to make, in each
	// clone given, one holding its file contents and one made without them alike, and count them
	// on Stderr by repository: what a resume of that directory has left to merge. It needs Raw,
	// which the merges rest on the reading of.
	MergesLeft bool
	// Merges says which merges the git phase makes: MergesAll, what a collection given no value
	// makes, is every merge it has to make, MergesNone none at all, and a whole number N of at
	// least one at most N of each head's merges with the base commits of its chain. Under
	// MergesNone each head a run reads the merge state at gets its reading — the paths it
	// changes, its merge base and the tip its verdicts run to — with the verdicts the records
	// this collection takes hold and no others, and every merge left is an input the window lacks
	// of the reason raw.GitMergeDeferred, of a head with a base commit of its chain and of a pair
	// of heads alike. The window is then built and run while those merges are made beside it,
	// each read that wants one decided by the model, and a resume with the merges on makes them.
	//
	// Under a cap N each such head is read the same way and merged with at most N of the base
	// commits of its chain that touch it, the nearest the bases its reads stand at first
	// (cappedBases), beside the verdicts the records this collection takes hold; every merge of it
	// past them is an input the window lacks of the reason raw.GitMergeCapped, naming N. The
	// merges of a pair of heads are no head's and take no cap: pairBound alone bounds them. A
	// resume under a larger cap, or with every merge on, makes the merges the smaller cap left,
	// and one under the same cap or a smaller one makes none of them.
	Merges string

	// Wait is how a read a server refused for now waits before it is tried again; nil waits on a
	// timer. OnGit, where set, is told the command line of each git command before it runs.
	// Stderr is where the collection tells its waits, os.Stderr where nil. Now is the
	// collection's clock, which the settings it reads are recorded as read at; time.Now where
	// nil.
	Wait   func(ctx context.Context, d time.Duration) error
	OnGit  func(argv []string)
	Stderr io.Writer
	Now    func() time.Time
}

// Collected is what a collection read and wrote.
type Collected struct {
	// LogLines is how many of the daemon's lines the window holds, LauncherLines the launcher's
	// and ProviderMinutes the provider's.
	LogLines, LauncherLines, ProviderMinutes int
	// Issues is how many issues' events the window holds, Missing each issue Dispatch answers it
	// does not have, and MissingAncestors those of them on the parent chain of an issue it holds.
	Issues                    int
	Missing, MissingAncestors []string
	// IssueTotalsUnavailable means first-read records are absent from a finished legacy
	// directory. Issues and Missing then prove only partial totals. MissingAncestors stays known.
	IssueTotalsUnavailable bool
	// NativeMigration is what a native-evidence migration (Config.NativeEvidenceManifest)
	// restored, proved and changed; nil for any other collection.
	NativeMigration *NativeMigration
	// Repositories is each repository read, sorted, PullRequests how many pull requests of them
	// the window holds, and Heads, Verdicts, Conflicts and Pairs what git read of them. Skipped
	// is each repository the collection read nothing of, Unread each other input it could not
	// read, Files the sha256 of each file it wrote, Reused how many of those files it took from
	// the collection before it rather than reading them again, and PeakMemory the most memory
	// git held.
	Repositories               []string
	PullRequests               int
	Heads, Verdicts, Conflicts int
	Pairs, PairConflicts       int
	Skipped                    []raw.RawSkipped
	Unread                     []window.UnreadableInput
	Files                      map[string]string
	Reused                     int
	PeakMemory                 int64
	DispatchReads, GitHubReads int
}

// Want is what a window needs of git that the clones given do not answer, one line of
// `legion-sim collect git-wants`: a repository whose pull requests the window names that no
// clone holds, which holds the repository alone; a commit no clone given holds, with the pull
// request whose head it is (0 for a base commit); or a merge the git phase will make in a clone
// made without file contents, which holds both its commits (With), whose blobs a fetch brings
// into that clone before the collection reads it, and which Config.MergesLeft names of every
// clone given.
type Want struct {
	Repo string
	SHA  string
	PR   int
	With string
}

// Collect reads the recorded window cfg names and writes it as the raw directory cfg.Out, the
// layout internal/sim/raw documents and its Build reads: the daemon's and the launcher's lines
// and the provider's minutes of the inputs' reach, from the files an operator gathered; from
// Dispatch, with GET alone, the project's settings events, the events of every issue the lines,
// the listing or the event log names, of every blocker and child those name, and of every issue
// on the Dispatch parent chain of each of those, in any project, up to 32 levels above it; from
// GitHub's REST API, with GET alone, the canonical name of each repository those name, under
// which it reads each repository once, each pull request of those issues and of the queue's
// other entries with its timeline, each base branch's commits with the pull request GitHub
// records as merged as each, the Actions runs of the window, and each queue's settings; and from
// the clones cfg.GitDirs names, with no transport at all, git's verdict of each head against the
// base commits it meets and of each pair of pull requests whose stretches and paths meet.
//
// It writes that directory and nothing else: no file of a clone, and no write of any kind to
// Dispatch or GitHub. An input it could not read is a line of the manifest rather than a
// failure: a head no clone holds, a pull request GitHub answers 404 for, a ruleset history GitHub
// refuses, an issue Dispatch does not have, and each repository cfg.SkipRepositories names, with
// the issues whose inputs name it.
//
// A repository GitHub renamed is read once, under the name it has now: a read of a name an input
// gives it answers, its redirect followed, with the repository under its canonical name, and the
// collection reads that name with the issues and the lines of every name of it, writes every
// file under it, takes a clone given under either name for it, and records the rename in the
// manifest, which the window names among its inputs.
func Collect(ctx context.Context, cfg Config) (Collected, error) {
	c, err := newCollection(cfg)
	if err != nil {
		return Collected{}, err
	}
	if err := c.read(ctx); err != nil {
		return Collected{}, err
	}
	// Every input but the git phase's is read by now: a file the collection before this one
	// left that this one has not taken is refused before the hours of that phase rather than
	// after them.
	if err := c.refuseLeftBehind(func(name string) bool { return !gitFile(name) }); err != nil {
		return Collected{}, err
	}
	if err := c.readGit(ctx); err != nil {
		return Collected{}, err
	}
	if err := c.writeManifest(); err != nil {
		return Collected{}, err
	}
	if err := c.dropRecords(); err != nil {
		return Collected{}, err
	}
	return c.collected(), nil
}

// GitWants is what the window cfg names that the clones of cfg.GitDirs do not answer: each
// repository whose pull requests it names that no clone holds, each commit a clone given does
// not hold, and, for a clone made without file contents, each merge the collection's git phase
// will make in it, whose blobs the fetch before that collection brings in. It reads Dispatch,
// GitHub and the clones as Collect does, makes no merge, writes nothing at all and takes no
// cfg.Out: an operator clones and fetches what it prints, and the collection that follows
// reaches no remote.
//
// With cfg.MergesLeft it names the merges of every clone given, one holding its file contents
// and one made without them alike, and counts them on cfg.Stderr by repository: the merges the
// git phase of cfg.Raw still has to make, which are the merges a resume of that directory runs.
//
// The merges rest on the window's own reading of the work the record holds (raw.ReadWork),
// which the raw directory cfg.Raw is read for; a collection of this window has written that
// record by the time its git phase begins. That directory is read and never written, and every
// file of it that is whole is a read this command sends no request for.
func GitWants(ctx context.Context, cfg Config) ([]Want, error) {
	cfg.Out = ""
	c, err := newCollection(cfg)
	if err != nil {
		return nil, err
	}
	if err := c.read(ctx); err != nil {
		return nil, err
	}
	if c.in() != "" {
		if c.work, err = raw.ReadWork(c.in(), c.manifest()); err != nil {
			return nil, err
		}
	}
	return c.wanted(ctx)
}

// collection is one run of Collect: its configuration, the reach of its inputs, what each system
// gave it, and the sha256 of every file it has written.
type collection struct {
	cfg           Config
	reach, end    time.Time
	out           string
	guard         *gitGuard
	dispatch      *dispatchReader
	github        *githubReader
	lines         lineFacts
	gates         []carriedGate
	gatheredGates bool
	slots         map[string]carriedSlotMove
	gatheredSlots bool
	phases        map[string]carriedPhaseMove
	phaseExits    map[string]carriedPhaseMove
	phaseOrder    uint64
	history       *historyCarry
	issues        map[string]*issueFacts
	// work is what the record this collection has written makes of the work the window holds:
	// the issue each pull request is of, and the end of each stretch of each issue's recorded
	// work. The git phase reads it from the directory before it merges anything, through the
	// reading the window's own reader takes (readHeads).
	work      raw.RecordedWork
	missing   []string
	ancestors []string
	repos     []*repoReads
	skipped   []raw.RawSkipped
	unread    []window.UnreadableInput
	// unreadBefore is each input the collection that finished in the output directory could not
	// read, as its manifest names them, which a resume of such a directory carries into the
	// manifest it writes: the reads this collection does not make again are the ones whose
	// answers it holds whole, and some of those inputs are a walk's, whose own answers went with
	// the collection that finished (readFinished). retried is each of those inputs, by its kind
	// and subject, whose read this collection sent itself, which stands no more (tried).
	unreadBefore []window.UnreadableInput
	retried      map[inputKey]bool
	// renames is the canonical name of each repository GitHub renamed, by the name an input of
	// the window gives it, and renamed is each of those renames as the manifest records it.
	renames map[string]string
	renamed []raw.RawRenamed
	// earlier is what the collection before this one left in the output directory, which a
	// resume reuses (resume.go), and verdicts is git's verdict of each pair of commits this one
	// has merged or took from the collections beside it, so a merge two readings share is made
	// once (gitread.go). shared is how the repository whose git phase runs now takes those
	// verdicts and records its own (verdicts.go). The git phase runs one command at a time, so
	// neither map is read under the lock. walked is each answer of the walk of a base branch
	// that collection kept (collectWalkFile), by repository, which a resume replays before it
	// walks that repository's branches and then holds no more. collectors is each collector
	// commit that wrote part of the output directory, in order, which a resume of a directory
	// another collector wrote carries on with this one's own.
	earlier    *earlier
	walked     map[string][]walkAnswer
	verdicts   map[commitPair]mergeVerdict
	shared     verdictShare
	collectors []string

	// keptIssues holds first-read detail links, including those changed after the events'
	// cutoff. finished names the complete input set a finished directory already holds, and
	// finishedSHA256 is the sha256 of its raw.json as read, which a native-evidence migration
	// binds (readFinished).
	keptIssues     map[string]issueRead
	discovered     *issueDiscovery
	closedDispatch *dispatchClosure
	finished       *raw.RawManifest
	finishedSHA256 string
	// native is the native-evidence migration whose preflight held before the first write
	// (prepareNativeMigration), and what the refresh writes from it; nil for any other
	// collection.
	native *nativeMigration

	// listing, where set, is the merges the git phase would make, which GitWants names: with it
	// the phase makes no merge at all and reads each as clean, so it runs on as it will once
	// the blobs those merges read are fetched (mergePairs).
	listing *mergeListing
	counts  Collected
	mu      sync.Mutex
	files   map[string]string

	// mergeCap is the most merges of each head with the base commits of its chain the git phase
	// makes (Config.Merges), 0 where it caps none.
	mergeCap int
}

// in is the directory this collection reads what a collection of this window left in: its own
// output directory, which a resume carries on, and the raw directory GitWants is given
// (Config.Raw), which it reads and never writes.
func (c *collection) in() string { return cmp.Or(c.out, c.cfg.Raw) }

// resumes says whether this collection takes what the directory it reads holds: a resume of
// its own output directory, and GitWants of the raw directory it is given. Every file of that
// directory that is whole is then a read this collection sends no request for, and the records
// of a git phase in it are the blocks it carries on from.
func (c *collection) resumes() bool { return c.cfg.Raw != "" || c.cfg.Resume && c.out != "" }

// keepsAnswers says whether this collection keeps every answer of GitHub and Dispatch and every
// git verdict the directory it carries on holds, and sends either no request and runs no git
// command: a resume of a finished directory given the history scope (Config.HistoryScope), which
// adds the history carry and changes nothing else the directory saved. It reads each repository
// under the name the finished collection resolved (savedName), takes each file raw.json names as
// the answer it is, and takes each read that collection wrote no file of as the read raw.json
// lists among the inputs it lacks, or as one that answered nothing: a pull request or a timeline
// GitHub did not give it, the walk of a base branch that placed no commit, and the queue settings
// of a branch it wrote none of. It restores the Dispatch inputs as a refresh restores them
// (restoreDispatch), and its git phase keeps each git, pairs and merges file as it stands, read
// once for its sha256 and held nowhere (keepGit). Its preflight refuses a directory that lacks a
// file raw.json names (readEarlier), and, before its first write, one whose log or phase carry,
// which the work ends those git files were read for rest on, would change (keepWorkEnds).
func (c *collection) keepsAnswers() bool { return c.finished != nil && c.history != nil && c.out != "" }

// defersMerges says whether this collection's git phase makes no merge (Config.Merges): each
// head a run reads the merge state at keeps the verdicts the records this collection takes
// hold and no others, every merge left is an input the window lacks of the reason
// raw.GitMergeDeferred, and a resume that makes merges reads each of those lines again
// (gitread.go's makesAgain).
func (c *collection) defersMerges() bool { return c.cfg.Merges == MergesNone }

// mergeCapOf is the cap a value of Config.Merges names, the most merges of each head with the
// base commits of its chain the git phase makes, and whether it names one: a whole number of at
// least one, written in decimal digits alone.
func mergeCapOf(merges string) (int, bool) {
	n, err := strconv.ParseUint(merges, 10, 0)
	if err != nil || n < 1 || n > math.MaxInt {
		return 0, false
	}
	return int(n), true
}

// newCollection is the run of cfg, with its configuration checked and its output directory ready
// to be written into.
func newCollection(cfg Config) (*collection, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	c := &collection{
		cfg:      cfg,
		reach:    cfg.From.Add(-cfg.Before).UTC(),
		end:      cfg.To.Add(cfg.After).UTC(),
		out:      cfg.Out,
		guard:    &gitGuard{limit: cmp.Or(cfg.MemoryCap, DefaultMemoryCap)},
		issues:   map[string]*issueFacts{},
		renames:  map[string]string{},
		verdicts: map[commitPair]mergeVerdict{},
		files:    map[string]string{},
		// A directory this collection writes from nothing was written by this collector alone; a
		// resume reads the commits that wrote the one it carries on (readEarlier).
		collectors: []string{cfg.Collector},
	}
	c.mergeCap, _ = mergeCapOf(cfg.Merges)
	var err error
	if c.history, err = readHistoryScope(cfg.HistoryScope, cfg.HistoryScopeSHA256); err != nil {
		return nil, err
	}
	if err := c.openOut(); err != nil {
		return nil, err
	}
	c.dispatch = newDispatchReader(cfg, &c.counts.DispatchReads, &c.mu)
	reader, err := newGitHubReader(cfg, &c.counts.GitHubReads, &c.mu)
	if err != nil {
		return nil, err
	}
	c.github = reader
	return c, nil
}

// read reads the window's local files, Dispatch and GitHub, writing each input of the raw
// directory as it is read. A collection that keeps every saved answer (keepsAnswers) restores
// Dispatch from the directory first, with no request and no write: the fences of the phase carry
// rest on it, and once the gathered files are read that carry is held to the one the directory
// holds before the first write (keepWorkEnds).
func (c *collection) read(ctx context.Context) error {
	if c.keepsAnswers() {
		if err := c.readDispatch(ctx); err != nil {
			return err
		}
	}
	if err := c.readLogs(); err != nil {
		return err
	}
	if !c.keepsAnswers() {
		if err := c.readDispatch(ctx); err != nil {
			return err
		}
	}
	if err := c.writeCarriedGates(); err != nil {
		return err
	}
	if err := c.writeCarriedSlots(); err != nil {
		return err
	}
	if err := c.writeCarriedPhases(); err != nil {
		return err
	}
	if err := c.writeCarriedHistory(); err != nil {
		return err
	}
	return c.readGitHub(ctx)
}

// check refuses a Config no collection can run: a project that is no Dispatch project key, an
// empty span, a negative reach or run-out, a memory cap below zero, no log, no Dispatch or
// GitHub to read, a GitHub token that is empty, no collector, no tick interval, a part that
// names no rule, a clone named for no repository, a raw directory to read beside the one the
// collection writes, the merges a git phase has left asked for with no raw directory to count
// them of, the merges a git phase makes given as none of all, none and a whole number of at
// least one, a refresh of the gathered logs that resumes no output directory, a native-evidence
// manifest given to a collection that is no such refresh, and an output directory that holds
// files already, which only a resume carries on (readEarlier).
func (cfg Config) check() error {
	_, capped := mergeCapOf(cfg.Merges)
	switch {
	case !projectKey.MatchString(cfg.Project):
		return fmt.Errorf("collect: %q is no Dispatch project key", cfg.Project)
	case !cfg.From.Before(cfg.To):
		return fmt.Errorf("collect: the span [%s, %s) is empty", stamp(cfg.From), stamp(cfg.To))
	case cfg.Before < 0 || cfg.After < 0:
		return fmt.Errorf("collect: the reach before the span is %s and the run-out after it %s; neither may be below zero",
			cfg.Before, cfg.After)
	case cfg.MemoryCap < 0:
		return fmt.Errorf("collect: the memory cap of git's processes is %d bytes; it may not be below zero, under which "+
			"the guard kills every command it runs", cfg.MemoryCap)
	case (cfg.HistoryScope == "") != (cfg.HistoryScopeSHA256 == ""):
		return errors.New("collect: give --history-scope and --history-scope-sha256 together")
	case len(cfg.Logs) == 0:
		return errors.New("collect: no file of the daemon's lines is named")
	case cfg.DispatchProxySocket == "" && (cfg.DispatchURL == "" || cfg.DispatchToken == ""):
		return errors.New("collect: no Dispatch proxy socket is given, and no Dispatch URL or no Dispatch token")
	case len(cfg.GitHubTokens) == 0:
		return errors.New("collect: no GitHub token is given")
	case cfg.Collector == "":
		return errors.New("collect: the collector's commit is not known")
	case cfg.TickInterval <= 0:
		return errors.New("collect: the tick interval must be above zero")
	case cfg.Raw != "" && cfg.Out != "":
		return errors.New("collect: a raw directory to read is no part of a collection that writes one; " +
			"`collect git-wants` reads one, and a collection carries its own on with --resume")
	case cfg.MergesLeft && cfg.Raw == "":
		return errors.New("collect: which merges a git phase still has to make rests on the window's own reading " +
			"of the work the record holds: give --raw the raw directory whose merges left are counted")
	case cfg.RefreshLogs && (!cfg.Resume || cfg.Out == ""):
		return errors.New("collect: --refresh-logs reads the gathered logs of the collection --out holds again, and " +
			"so carries that collection on: give it --resume and that --out")
	case cfg.NativeEvidenceManifest != "" && (!cfg.Resume || !cfg.RefreshLogs || cfg.Out == ""):
		return errors.New("collect: --native-evidence-manifest restores native lines into the log of the finished " +
			"collection --out holds, beside the pod lines a refresh of its gathered logs corrects: give it --resume, " +
			"--refresh-logs and that --out")
	case cfg.Merges != "" && cfg.Merges != MergesAll && cfg.Merges != MergesNone && !capped:
		return fmt.Errorf("collect: the merges the git phase makes are given as %q; name %q, which makes each "+
			"merge it has to make, %q, which makes none and names each one it leaves, or a whole number of at "+
			"least 1, which makes at most that many of each head's merges, the nearest the bases its reads stand "+
			"at first, and names each one past them", cfg.Merges, MergesAll, MergesNone)
	}
	for _, part := range cfg.Parts {
		if part.Rule == "" || part.Start.IsZero() {
			return fmt.Errorf("collect: the part %+v has no rule or no start", part)
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(cfg.GitHubTokens)) {
		if cfg.GitHubTokens[owner] == "" {
			return fmt.Errorf("collect: the GitHub token of %s is empty", cmp.Or(owner, "every owner no entry names"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.GitDirs)) {
		if !raw.IsRepositoryName(name) {
			return fmt.Errorf("collect: %q is no owner/name of a repository", name)
		}
	}
	for _, name := range cfg.SkipRepositories {
		if !raw.IsRepositoryName(name) {
			return fmt.Errorf("collect: %q is no owner/name of a repository", name)
		}
	}
	if cfg.Out == "" {
		return nil
	}
	entries, err := os.ReadDir(cfg.Out)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("collect: read the output directory: %w", err)
	case len(entries) > 0 && !cfg.Resume:
		return fmt.Errorf("collect: the output directory %s holds %s already; name a missing or empty one, "+
			"or pass --resume to carry on the collection it holds", cfg.Out, entries[0].Name())
	}
	return nil
}

// skips says whether the collection reads nothing of the repository.
func (c *collection) skips(repo string) bool {
	return slices.Contains(c.cfg.SkipRepositories, repo)
}

// put writes one input file of the raw directory and records its sha256 in the manifest; a
// collection with no output directory (GitWants) writes nothing and records nothing.
func (c *collection) put(name string, content []byte) error {
	return c.putLines(name, []json.RawMessage{content}, false)
}

// putLines writes one input file of the raw directory from its lines, each on a line of its own
// where lines says so, hashing as it writes, and records its sha256 in the manifest.
func (c *collection) putLines(name string, elements []json.RawMessage, lines bool) error {
	total := 0
	for _, element := range elements {
		total += len(element)
	}
	if lines {
		total += len(elements)
	}
	out, err := c.open(name, min(total, rawFileBuffer))
	if err != nil {
		return err
	}
	for _, element := range elements {
		if err = out.write(element); err != nil {
			break
		}
		if lines {
			if err = out.write(newline); err != nil {
				break
			}
		}
	}
	return out.close(err)
}

// rawFileBuffer is the most of a file of the raw directory written through its buffer at once.
const rawFileBuffer = 1 << 20

// newline ends each line of a file the collection writes line by line.
var newline = []byte("\n")

// rawFile is one input file of the raw directory being written: its bytes go through a buffer
// into a file of its own name in the same directory, which is renamed once the file is whole,
// so a file under its own name in a raw directory is a whole file, which a resumed collection
// reuses (resume.go). A collection with no output directory (GitWants) writes nothing and
// records nothing, and holds no file open.
type rawFile struct {
	c      *collection
	name   string
	part   string
	handle *os.File
	out    *bufio.Writer
	digest hash.Hash
}

// open claims the name and opens the file its lines are written to, through a buffer of buffer
// bytes: the size of the whole file where the caller holds it, and rawFileBuffer for a file
// written as it is made.
func (c *collection) open(name string, buffer int) (*rawFile, error) {
	if c.out == "" {
		return &rawFile{c: c, name: name}, nil
	}
	if err := c.claim(name); err != nil {
		return nil, err
	}
	file := filepath.Join(c.out, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, fmt.Errorf("collect: make %s: %w", filepath.Dir(file), err)
	}
	handle, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*"+partSuffix)
	if err != nil {
		return nil, fmt.Errorf("collect: write %s: %w", name, err)
	}
	return &rawFile{
		c: c, name: name, part: handle.Name(), handle: handle,
		out: bufio.NewWriterSize(handle, buffer), digest: sha256.New(),
	}, nil
}

// write puts the bytes in the file and in its digest.
func (f *rawFile) write(p []byte) error {
	if f.handle == nil {
		return nil
	}
	if _, err := f.out.Write(p); err != nil {
		return err
	}
	_, err := f.digest.Write(p)
	return err
}

// close finishes the file and records its sha256 in the manifest, or, where err is not nil or
// the finishing fails, leaves nothing of it behind and answers the first error of the two.
func (f *rawFile) close(err error) error {
	if f.handle == nil {
		return err
	}
	if err == nil {
		err = f.out.Flush()
	}
	if err == nil {
		// The file a collection writes is read by its owner and by anyone the directory is read
		// by, as every other input of the raw directory is; os.CreateTemp makes it readable by
		// its owner alone.
		err = f.handle.Chmod(0o644)
	}
	if closed := f.handle.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(f.part, filepath.Join(f.c.out, filepath.FromSlash(f.name)))
	}
	if err != nil {
		_ = os.Remove(f.part)
		return fmt.Errorf("collect: write %s: %w", f.name, err)
	}
	f.c.recordFile(f.name, hex.EncodeToString(f.digest.Sum(nil)))
	return nil
}

// claim reserves the name of one file of the raw directory for the write that follows, so a
// collection that would write one name twice fails rather than leaving the second write's bytes
// under a digest of the first.
func (c *collection) claim(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, taken := c.files[name]; taken {
		return fmt.Errorf("collect: %s is written twice in one collection", name)
	}
	c.files[name] = ""
	return nil
}

// recordFile keeps the sha256 of one file of the raw directory, which the manifest names it by.
func (c *collection) recordFile(name, digest string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files[name] = digest
}

// cannotRead keeps an input the collection could not read, which the window lists among the
// inputs it lacks.
func (c *collection) cannotRead(kind, subject, reason, detail string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unread = append(c.unread, window.UnreadableInput{Kind: kind, Subject: subject, Reason: reason, Detail: detail})
}

// tried records that this collection sent the read of the input of kind and subject itself:
// the entry of it the collection that finished before this one left (unreadBefore) is that
// collection's reading, which stands no more, and where this read fails too it names its own.
func (c *collection) tried(kind, subject string) {
	if len(c.unreadBefore) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.retried == nil {
		c.retried = map[inputKey]bool{}
	}
	c.retried[inputKey{kind: kind, subject: subject}] = true
}

// inputKey is an input of the window as an entry of the inputs it lacks names it.
type inputKey struct{ kind, subject string }

// unreadInputs is each input the window lacks: those this collection could not read, and those
// the collection that finished before it named that this one did not read again, since it read
// no file it holds whole (readFinished).
func (c *collection) unreadInputs() []window.UnreadableInput {
	inputs := slices.Clone(c.unread)
	for _, input := range c.unreadBefore {
		if !c.retried[inputKey{kind: input.Kind, subject: input.Subject}] && !slices.Contains(inputs, input) {
			inputs = append(inputs, input)
		}
	}
	return inputs
}

// manifest is the configuration the collection reads the window under, as the raw directory's
// manifest holds it: the window's span and reach, the project, the parts, the settings the
// caller gave and each repository whose rename it followed. The readings of the record a
// collection makes of its own inputs take it, the reader's own trace among them (raw.ReadWork).
func (c *collection) manifest() raw.RawManifest {
	return raw.RawManifest{
		Format:          raw.RawFormat,
		Project:         c.cfg.Project,
		From:            c.cfg.From.UTC(),
		To:              c.cfg.To.UTC(),
		Before:          window.Duration(c.cfg.Before),
		After:           window.Duration(c.cfg.After),
		Parts:           slices.Clone(c.cfg.Parts),
		TickInterval:    window.Duration(c.cfg.TickInterval),
		GateSteps:       slices.Clone(c.cfg.GateSteps),
		DefaultAssignee: c.cfg.DefaultAssignee,
		Collector:       c.cfg.Collector,
		Renamed:         c.renamed,
	}
}

// writeManifest writes raw.json, the raw directory's manifest: the window's span and reach, the
// settings and parts the caller gave, each collector commit that wrote part of the directory
// where more than one did, the issues whose ancestors Dispatch does not have, the repositories
// the collection read nothing of, each repository whose rename it followed, the other inputs it
// could not read, and the sha256 of every file it wrote. The manifest itself is written whole
// (writeWhole): a write of it that fails or is stopped leaves the manifest the directory held,
// where it held one. A resume that left a file of the collection before it unread writes no
// manifest: the directory would hold an input the manifest does not name, which no window reads.
func (c *collection) writeManifest() error {
	if c.out == "" {
		return nil
	}
	if err := c.refuseLeftBehind(func(string) bool { return true }); err != nil {
		return err
	}
	manifest := c.manifest()
	manifest.MissingAncestors = c.ancestors
	manifest.Skipped = c.skipped
	manifest.Unread = c.unreadInputs()
	manifest.Files = maps.Clone(c.files)
	if len(c.collectors) > 1 {
		manifest.Collectors = slices.Clone(c.collectors)
	}
	content, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("collect: encode %s: %w", raw.RawManifestFile, err)
	}
	if err := os.MkdirAll(c.out, 0o755); err != nil {
		return fmt.Errorf("collect: make %s: %w", c.out, err)
	}
	return writeWhole(c.out, raw.RawManifestFile, bytes.NewReader(append(content, '\n')))
}

// collected is what the run read and wrote.
func (c *collection) collected() Collected {
	counted := c.counts
	counted.Issues = len(c.issues)
	counted.Missing = c.missing
	counted.MissingAncestors = c.ancestors
	counted.Skipped = c.skipped
	counted.Unread = c.unreadInputs()
	counted.Files = maps.Clone(c.files)
	counted.PeakMemory = c.guard.mostMemory()
	if c.native != nil {
		report := c.native.report
		counted.NativeMigration = &report
	}
	for _, repo := range c.repos {
		counted.Repositories = append(counted.Repositories, repo.name)
		counted.PullRequests += len(repo.numbers)
	}
	slices.Sort(counted.Repositories)
	return counted
}

// stamp is a time as a window's own text.
func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// rawPath is the slash-separated path of one input file of the raw directory.
func rawPath(parts ...string) string { return path.Join(parts...) }

// bytesOf is the pages of a listing as plain byte slices, which the raw parsers take.
func bytesOf(pages []json.RawMessage) [][]byte {
	plain := make([][]byte, len(pages))
	for i, page := range pages {
		plain[i] = page
	}
	return plain
}

// orEmpty is s where it holds something, else an empty slice: a line of the raw directory holds
// every member its kind names, and a nil slice would be written as null, which no reader takes.
func orEmpty[S ~[]E, E any](s S) S {
	if s == nil {
		return S{}
	}
	return s
}
