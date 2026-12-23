package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// CloneBound is CloneTimeout as ensureRepoClone reads it, through programbound: a variable so that
// cmd/legion's tests, whose workspace-init runs the shared clone on a stand-in jj, can give it their
// own deadline, since a stand-in slower than CloneTimeout, as a loaded machine can make one, is
// killed there, and can read the bound the clone took (programbound.Of(&CloneBound)). CloneTimeout
// stays the constant ProvisionBound sums.
var CloneBound = CloneTimeout

func init() {
	programbound.Register(&CloneBound)
}

const provisioningTokenFileEnv = "LEGION_PROVISIONING_TOKEN_FILE"

// The helper stays scoped to GitHub even when an operator's route asks Git to send the
// credential elsewhere. The scope does not fence the clone's other settings, such as a proxy.
const provisioningHelper = `#!/bin/sh
[ "$1" = get ] || exit 0
printf 'username=x-access-token\npassword=%s\n' "$(cat "$LEGION_PROVISIONING_TOKEN_FILE")"
`

// remote is how a clone or fetch reaches the repository: its environment, one-shot credential
// directory and token, ordinary tmux branches, optional Kubernetes issue-pod fill state, the
// provision's step clock (Request.Steps), which Provision hands it once it opened the source and
// the issue pod's fill begins each of its steps on, and the origin it reaches (Request.Origin),
// whose CA pair env carries where the origin names a bundle (GitOrigin.trust).
type remote struct {
	env       []string
	dir       string
	token     string
	branches  []string
	issue     *issuePod
	stepClock Steps
	origin    GitOrigin
}

// steps is the provision's step clock, and one that times nothing where this remote carries
// none, as a remote a test of this package builds by hand does.
func (r remote) steps() Steps { return StepsOf(r.stepClock) }

// scrub is text with the credential's token replaced by ***, so that nothing a run under the
// credential returns carries it, wherever git echoed it. A transfer from GitHub that rewrites the
// token before each attempt (setToken, transferWithRetries) scrubs every token it has held itself
// (fetchCredential.scrub).
func (r remote) scrub(text string) string {
	if r.token == "" {
		return text
	}
	return strings.ReplaceAll(text, r.token, "***")
}

// The token stays out of the environment; parent is an operator-owned directory, possibly
// reached through a symlink that must be resolved before cleanup can safely remove its child.
func newProvisioningCredential(parent, token string) (remote, error) {
	if token == "" {
		return remote{}, errors.New("workspace provisioning token is required")
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return remote{}, fmt.Errorf("create provisioning credential parent %s: %w", parent, err)
	}
	root, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return remote{}, fmt.Errorf("resolve provisioning credential parent %s: %w", parent, err)
	}
	directory, err := os.MkdirTemp(root, "provisioning-credential-")
	if err != nil {
		return remote{}, fmt.Errorf("create provisioning credential directory: %w", err)
	}
	cleanup := func(cause error) (remote, error) {
		if removeErr := rolefile.RemoveTree(directory); removeErr != nil {
			return remote{}, fmt.Errorf("%w; remove provisioning credential directory: %v", cause, removeErr)
		}
		return remote{}, cause
	}
	tokenFile := filepath.Join(directory, provisioningTokenName)
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		return cleanup(fmt.Errorf("write provisioning token: %w", err))
	}
	helper := filepath.Join(directory, "helper")
	if err := programfile.Write(helper, os.O_EXCL, 0o700, strings.NewReader(provisioningHelper)); err != nil {
		return cleanup(fmt.Errorf("write provisioning credential helper: %w", err))
	}
	return remote{
		dir:   directory,
		token: token,
		env: appendGitConfig([]string{
			"GIT_ASKPASS=",
			"GIT_TERMINAL_PROMPT=0",
			provisioningTokenFileEnv + "=" + tokenFile,
		}, 0, [][2]string{
			{"credential.helper", ""},
			// A pod role's GitHub helper must not substitute a different lease.
			{"credential.https://github.com.helper", ""},
			{"credential.https://github.com.helper", "!" + shellprefix.Literal(helper)},
		}),
	}, nil
}

// provisioningTokenName is the one-shot credential's token file, in its directory.
const provisioningTokenName = "token"

// setToken writes token over the one-shot credential's, which git's helper reads at each request
// for it: before each transfer from GitHub (transferWithRetries), with the token as it stands then.
func (r remote) setToken(token string) error {
	if token == "" {
		return errors.New("workspace provisioning token is required")
	}
	if err := os.WriteFile(filepath.Join(r.dir, provisioningTokenName), []byte(token), 0o600); err != nil {
		return fmt.Errorf("write provisioning token: %w", err)
	}
	return nil
}

func (r remote) remove() error {
	if r.dir == "" {
		return nil
	}
	if err := rolefile.RemoveTree(r.dir); err != nil {
		return fmt.Errorf("remove provisioning credential directory: %w", err)
	}
	return nil
}

// Source is how provisioning reaches the repository. The tmux runtime uses FromGitHub; a
// Kubernetes issue pod uses ForIssuePod, which fills its one clone from its repository cache and
// GitHub under the provisioning token, or, where its cache is a git cache, ForIssuePodFromGitCache.
type Source interface {
	// check refuses a Source that cannot reach repository, before provisioning runs anything.
	check(repository ghrepo.Repository) error
	// open is the remote the clone and the fetch of repository use, with bookmark the issue's own
	// and defaultBranch the repository's; the caller removes it.
	open(repository ghrepo.Repository, bookmark, defaultBranch string) (remote, error)
}

// issuePod is the state ForIssuePod carries for one Kubernetes issue pod: its source's settings,
// the repository, the issue's bookmark and the default branch it was admitted against. fetched
// records that the clone path already fetched GitHub, so the configuration step does not repeat
// that transfer.
type issuePod struct {
	issuePodSource
	repository ghrepo.Repository
	bookmark   string
	defaultRef string
	fetched    bool
}

// ForIssuePod reaches GitHub with the mounted provisioning token and, when cacheURL is non-empty,
// starts the clone from the repository cache. The cache's bearer token is separate from the GitHub
// token, and it carries the cache's /packs answer and its tar stream alike. clock is what the fill's waits read and sleep on:
// its polls of a cache that is not ready and its backoff between transfers from GitHub. bound is
// the time each clocked stage of the fill gets — the check of what the cache streamed, and the
// transfers from GitHub — zero being FetchTimeout. start starts the curl of the record a download
// from the cache's bucket writes when it meets a TLS handshake timeout (CacheStream.Start):
// workspace-init's is procgroup.NoReaper, since it reaps no child it did not start.
func ForIssuePod(token func() (string, error), credentialDir, cacheURL, cacheToken string, clock Clock, bound time.Duration, start procgroup.Starter, log func(string)) Source {
	return issuePodSource{
		gitHubSource: gitHubSource{token: token, credentialDir: credentialDir},
		cacheURL:     cacheURL,
		cacheToken:   cacheToken,
		clock:        clock,
		bound:        bound,
		start:        start,
		log:          log,
	}
}

// ForIssuePodFromGitCache is ForIssuePod's source for a pod whose cache is a stock git cache,
// cache: GitHub is reached as ForIssuePod reaches it, and the cache is read with git, sending the
// provisioning token as it stands at each read, which the cache checks with GitHub (stockgit). A
// virtual provision asks it which commits the default branch reaches (ProvisionVirtual), and its
// checkout instead fills the clone from it before the delta from GitHub (issuePodClone). Nothing
// of it reads or streams from a repository cache.
func ForIssuePodFromGitCache(token func() (string, error), credentialDir string, cache GitCache, clock Clock, bound time.Duration, log func(string)) Source {
	return issuePodSource{
		gitHubSource: gitHubSource{token: token, credentialDir: credentialDir},
		gitCache:     cache,
		clock:        clock,
		bound:        bound,
		log:          log,
	}
}

type issuePodSource struct {
	gitHubSource
	cacheURL   string
	cacheToken string
	gitCache   GitCache
	clock      Clock
	bound      time.Duration
	start      procgroup.Starter
	log        func(string)
}

func (s issuePodSource) check(repository ghrepo.Repository) error {
	if err := s.gitHubSource.check(repository); err != nil {
		return err
	}
	if s.cacheURL != "" && s.cacheToken == "" {
		return errors.New("workspace provision: a repository cache needs its token")
	}
	if s.cacheURL != "" && s.gitCache.URL != "" {
		return errors.New("workspace provision: a pod reads one cache, a repository cache or a git cache")
	}
	if s.clock == nil {
		return errors.New("workspace provision clock is required")
	}
	if s.log == nil {
		return errors.New("workspace provision log is required")
	}
	return nil
}

func (s issuePodSource) open(repository ghrepo.Repository, bookmark, defaultBranch string) (remote, error) {
	token, err := s.token()
	if err != nil {
		return remote{}, OutsideVolume(err)
	}
	r, err := newProvisioningCredential(s.credentialDir, token)
	if err != nil {
		return remote{}, err
	}
	r.issue = &issuePod{issuePodSource: s, repository: repository, bookmark: bookmark, defaultRef: defaultBranch}
	return r, nil
}

// FromGitHub is GitHub itself, reached with the one-shot credential holding the token that token
// answers, created under credentialDir and removed again: the tmux runtime, which names its state
// directory. token is asked when the provision opens the source, under the shared clone's store
// lock (Request.StoreLock), never before: a provision may wait on that lock behind a repository's
// whole queue of provisions, and a token minted before the wait could expire in it. Its fetch
// brings only the repository's default branch and the issue's own branch, by their exact names:
// it runs under the store lock, and every branch of a busy repository would hold every other
// issue's provision behind it. A pane's own `jj git fetch` brings the rest when it needs them.
func FromGitHub(token func() (string, error), credentialDir string) Source {
	return gitHubSource{token: token, credentialDir: credentialDir}
}

type gitHubSource struct {
	token         func() (string, error)
	credentialDir string
}

func (s gitHubSource) check(ghrepo.Repository) error {
	if s.credentialDir == "" {
		return errors.New("workspace credential directory is required")
	}
	if s.token == nil {
		return errors.New("workspace provisioning token is required")
	}
	return nil
}

func (s gitHubSource) open(_ ghrepo.Repository, bookmark, defaultBranch string) (remote, error) {
	token, err := s.token()
	if err != nil {
		return remote{}, err
	}
	r, err := newProvisioningCredential(s.credentialDir, token)
	if err != nil {
		return remote{}, err
	}
	r.branches = []string{defaultBranch, bookmark}
	return r, nil
}

// CacheRepository is where Fetch clones a repository under the repository cache's root:
// <root>/<owner>/<name>.git, the layout the repository cache's volume shares. The zero repository
// is refused, as Location refuses it: it could name the root's own `.git`.
func CacheRepository(root string, repository ghrepo.Repository) (string, error) {
	if repository.IsZero() {
		return "", errors.New("workspace repository is required")
	}
	if root == "" {
		return "", errors.New("workspace cache root is required")
	}
	return filepath.Join(root, repository.Owner(), repository.Name()+".git"), nil
}

// CacheEntry is whether name — a path inside a bare repository, slash-separated and relative to it,
// a directory when dir is set — is one of the refs and packs the repository cache streams into an
// issue pod's clone: HEAD, packed-refs, what lies under refs/, and each pack of objects/pack/, both
// its pack-<id>.pack and the pack-<id>.idx git reads it through. The index comes with the pack
// because building it again costs every issue pod minutes of CPU on a large repository (`git
// index-pack` inflates and hashes every object); the clone holds both to the checksums git wrote
// into them and takes the index's names on the cache's word, which verifyCache states exactly. Never
// a loose object, a pack's reverse index or bitmap, a multi-pack index or a commit-graph, which git
// builds for itself; never the repository's own configuration, hooks, info or description, which
// the clone makes for itself, nor objects/info/alternates or http-alternates, which would point the
// clone at objects elsewhere; and never a file or directory git is still writing (tmp_*,
// incoming-*, *.lock).
func CacheEntry(name string, dir bool) bool {
	base := path.Base(name)
	if strings.HasPrefix(base, "tmp_") || strings.HasPrefix(base, "incoming-") || strings.HasSuffix(base, ".lock") {
		return false
	}
	switch {
	case dir:
		return name == "refs" || strings.HasPrefix(name, "refs/") || name == "objects" || name == "objects/pack"
	case name == "HEAD" || name == "packed-refs" || strings.HasPrefix(name, "refs/"):
		return true
	case path.Dir(name) == "objects/pack":
		return packFile.MatchString(base)
	}
	return false
}

// packFile is the name git gives a pack and the index it reads it through: the pack's id, in the
// repository's object format.
var packFile = regexp.MustCompile(`^pack-(` + commitid.Hex + `)\.(pack|idx)$`)

// GitHubURL is the repository's GitHub remote.
func GitHubURL(repository ghrepo.Repository) string {
	return "https://github.com/" + repository.String()
}

// ensureRepoClone makes a clone in a temporary sibling, verifies its Jujutsu repository, then
// renames it into place. A Kubernetes issue pod initializes a Git repository, optionally unpacks
// the repository cache into its .git directory, and fetches the default and issue refs from GitHub.
// The tmux runtime runs `jj git clone` from GitHub. Either makes the clone in the object format
// the remote's listing gives (remoteListing.Format), which no setting names. The size-following
// steps share one CloneTimeout, counted on clock from the first's start, each given what remains
// of it (cloneSteps), not the runner's slow-command budget; an issue pod's fill starts it afresh
// once its transfers are done (issuePodClone).
func ensureRepoClone(ctx context.Context, run Runner, clock Clock, cloneDir, remote string, source remote) error {
	jjDir := filepath.Join(cloneDir, ".jj")
	exists, err := pathExists(cloneDir)
	if err != nil {
		return err
	}
	if exists {
		if complete, err := pathExists(jjDir); err != nil {
			return err
		} else if complete {
			return nil
		}
	}
	// From here the clone is made: an issue pod's fill stages it (clone-stage) and then fills it,
	// each of its steps begun where it starts.
	source.steps().Begin("clone-stage")
	if exists {
		if err := rolefile.RemoveTree(cloneDir); err != nil {
			return fmt.Errorf("remove incomplete clone %s: %w", cloneDir, err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(cloneDir), 0o700); err != nil {
		return fmt.Errorf("create clone parent: %w", err)
	}
	var temporary string
	if source.issue != nil {
		temporary, err = stageBeside(cloneDir, source.issue.log)
	} else {
		temporary, err = os.MkdirTemp(filepath.Dir(cloneDir), filepath.Base(cloneDir)+cloneSuffix)
	}
	if err != nil {
		return fmt.Errorf("create temporary clone directory: %w", err)
	}
	defer func() {
		_ = rolefile.RemoveTree(temporary)
	}()

	// Every step but the read of the remote's format runs in the clone's parent, the directory
	// os.MkdirAll made above: it is there before the first step starts, and it outlives them all,
	// where temporary is filled by the steps themselves and then renamed or removed. The read runs
	// in temporary while it is still empty: the tmux runtime's here (cloneSteps.listRemote), an
	// issue pod's in issuePodClone.
	bound := programbound.Of(&CloneBound)
	steps := cloneSteps{clock: clock, deadline: clock.Now().Add(bound), bound: bound, dir: filepath.Dir(cloneDir), credential: source}
	if source.issue != nil {
		if err := issuePodClone(ctx, run, steps, temporary, source); err != nil {
			return err
		}
	} else {
		listing, err := steps.listRemote(ctx, run, temporary, remote)
		if err != nil {
			return err
		}
		if err := steps.run(ctx, run, slices.Concat([]string{"jj", "git", "clone"}, listing.objectHashArgs(), []string{remote, temporary}), source.env); err != nil {
			return err
		}
	}
	complete, err := pathExists(filepath.Join(temporary, ".jj"))
	if err != nil {
		return err
	}
	if !complete {
		return fmt.Errorf("incomplete Jujutsu clone at %s: missing .jj", temporary)
	}
	if err := os.Rename(temporary, cloneDir); err != nil {
		if cloneCollision(err) {
			complete, statErr := pathExists(jjDir)
			if statErr == nil && complete {
				return nil
			}
		}
		return fmt.Errorf("rename cloned repository into place: %w", err)
	}
	return nil
}

// issuePodClone fills the pod's only repository, which it makes in the object format GitHub's
// listing gives before anything fills it. It reads that listing as fetchIssuePod reads its own
// (issuePodFetch, remoteRefs), as a transfer from GitHub: a transient failure is run again after
// fetchBackoff's waits, each attempt on the provisioning token as it stands then, and a failure of
// GitHub's is outside the issue's volume (ErrOutsideVolume). The read and the GitHub delta after
// the cache share the one FetchTimeout FetchBudget gives the delta: the delta runs in what the read
// left of it (fetchIssuePod's spent), so the fill's transfers stay within FetchBudget. The listing
// is read for the format alone, and fetchIssuePod reads GitHub's HEAD again once the cache's fill
// is over: StreamCache's, whose wait can take CacheWaitTimeout, or fillFromGitCache's. The cache's
// refs, which come with its packs from its bucket or its /tar (StreamCache), or, from a git cache,
// with the default branch's fetch (fillFromGitCache), serve solely for Git's pack negotiation; the
// GitHub fetch and the cleanup below establish every ref the clone keeps. The log says which of the
// repository cache's sources filled the clone (logCacheSource), then its summary line. It begins
// each of the fill's steps on the issue pod's step clock where the step starts: the cache's in
// StreamCache or fillFromGitCache, GitHub's in fetchIssuePod, and the clone's jj here (jj-init,
// jj-clone-working-copy, jj-track, which goes on to the clone's rename into place in
// ensureRepoClone).
func issuePodClone(ctx context.Context, run Runner, steps cloneSteps, temporary string, source remote) error {
	issue := source.issue
	gitDir := filepath.Join(temporary, ".git")
	request, held := issuePodFetch(source)
	began := issue.clock.Now()
	// temporary is not yet a repository: git lists a remote from it as from none.
	listing, err := remoteRefs(ctx, run, request, temporary, held, began.Add(request.bound()))
	if err != nil {
		return err
	}
	read := issue.clock.Now().Sub(began)
	if err := steps.run(ctx, run, slices.Concat([]string{"git", "init", "--quiet"}, listing.objectFormatArgs(), []string{temporary}), source.env); err != nil {
		return err
	}

	var stream StreamReport
	var fromGitCache gitCacheFill
	switch {
	case issue.cacheURL != "":
		var err error
		stream, err = StreamCache(ctx, run, CacheStream{
			Repo: issue.repository, URL: issue.cacheURL, Token: issue.cacheToken,
			Log: issue.log, Clock: issue.clock, Bound: issue.bound, Steps: source.steps(), Start: issue.start,
		}, gitDir)
		logCacheSource(issue.log, stream)
		if err != nil {
			return err
		}
	case issue.gitCache.URL != "":
		var err error
		if fromGitCache, err = fillFromGitCache(ctx, run, issue.issuePodSource, source.steps(), gitDir, issue.defaultRef); err != nil {
			return err
		}
	}

	bytes, refs, defaults, err := fetchIssuePod(ctx, run, temporary, source, true, read)
	if err != nil {
		return err
	}
	// Cache readiness, streaming, verification and GitHub each have their own bounds.
	// Only the Jujutsu setup below spends this clone budget.
	steps.deadline = steps.clock.Now().Add(steps.bound)
	if err := initIssueJJ(ctx, run, steps, source.steps(), temporary, defaults); err != nil {
		return err
	}
	issue.fetched = true
	switch {
	case issue.gitCache.URL != "":
		issue.log(fmt.Sprintf("%s bytes from the git cache %s in %s; %s bytes from GitHub for the delta (%s)",
			groupedBytes(fromGitCache.bytes), issue.gitCache.URL, fromGitCache.took.Round(time.Millisecond), groupedBytes(bytes), refCount(refs)))
		return nil
	case issue.cacheURL == "":
		issue.log(fmt.Sprintf("no repository cache named: fetched the default branch of %s from GitHub (%s bytes)", issue.repository, groupedBytes(bytes)))
		return nil
	}
	cache, size, took := issue.cacheURL, stream.Bytes, stream.Duration
	if stream.Source == SourceBucket {
		cache, size, took = issue.cacheURL+" (bucket)", stream.BucketBytes, stream.BucketDuration
	}
	issue.log(fmt.Sprintf("%s bytes from the repository cache %s in %s, its history verified in %s; %s bytes from GitHub for the delta (%s)",
		groupedBytes(size), cache, took.Round(time.Millisecond), stream.VerifyDuration.Round(time.Millisecond), groupedBytes(bytes), refCount(refs)))
	return nil
}

// initIssueJJ makes the git clone at temporary, which holds no files, a colocated Jujutsu
// repository with no working copy, on defaults[0], tracking origin's row of each of defaults: the
// issue pod's fill (issuePodClone) and a virtual provision's shallow clone (ProvisionVirtual). It
// begins jj-init, jj-clone-working-copy and jj-track on clock, each where it starts, and runs each
// command under steps' bound.
func initIssueJJ(ctx context.Context, run Runner, steps cloneSteps, clock Steps, temporary string, defaults []string) error {
	gitDir := filepath.Join(temporary, ".git")
	clock.Begin("jj-init")
	// The clone has no files. Importing its populated HEAD before clearing the sparse patterns
	// makes jj record a deletion of every tracked path, only for the abandon below to undo it.
	// Keep HEAD unborn until the clone excludes every path from its working copy.
	if _, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "HEAD", strings.TrimPrefix(rootHeadRef, "ref: ")); err != nil {
		return err
	}
	if err := steps.run(ctx, run, []string{"jj", "git", "init", "--colocate", temporary}, nil); err != nil {
		return err
	}
	clock.Begin("jj-clone-working-copy")
	if err := steps.runIn(ctx, run, temporary, []string{"jj", "sparse", "set", "--clear", "--color=never", "-R", temporary}, nil); err != nil {
		return err
	}
	if _, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "HEAD", "refs/heads/"+defaults[0]); err != nil {
		return err
	}
	if err := steps.runIn(ctx, run, temporary, []string{"jj", "abandon", "@", "--color=never", "-R", temporary}, nil); err != nil {
		return err
	}
	clock.Begin("jj-track")
	for _, branch := range defaults {
		track, err := onClone(temporary, "bookmark", "track", originRow(branch))
		if err != nil {
			return err
		}
		if err := steps.runIn(ctx, run, temporary, track, nil); err != nil {
			return err
		}
	}
	return nil
}

// logCacheSource says which of the repository cache's sources filled a fresh clone, once
// StreamCache chose one, before the fill's summary line or its failure: `source=bucket`, then one
// line for each pack and index downloaded and verified, `bucket object=<name> size=<bytes>
// sha256=<hex>`, the object's name as the cache's manifest named it, its exact size and the
// SHA-256 the fill computed of it, which matched the manifest's, for a reader to compare with the
// bucket's own listing; or `source=/tar reason=<why the bucket was not used>`, `/packs is not
// served` for a cache with no bucket or of a release before it. A reason is one line, and names no
// signed address, query, token or ref's contents (StreamReport.TarReason). A fill that took the
// history /tar vouched for adds `history=<digest> checked whole by the repository cache`, the
// digest it held its clone to (StreamReport.VouchedHistory), since no `git fsck` ran in the pod;
// one whose clone held another history than the one vouched for adds `history=<vouched> vouched
// for, the clone holds <digest, or why it could not read it>: git fsck checked it`
// (StreamReport.VouchMissed). A report that chose no source says nothing.
func logCacheSource(log func(string), stream StreamReport) {
	switch stream.Source {
	case SourceBucket:
		log("source=bucket")
		for _, object := range stream.Objects {
			log(fmt.Sprintf("bucket object=%s size=%d sha256=%s", object.Name, object.Size, object.SHA256))
		}
	case SourceTar:
		log("source=/tar reason=" + strings.Join(strings.Fields(stream.TarReason), " "))
		switch {
		case stream.VouchedHistory != "":
			log("history=" + stream.VouchedHistory + " checked whole by the repository cache")
		case stream.VouchMissed != "":
			log("history=" + strings.Join(strings.Fields(stream.VouchMissed), " ") + ": git fsck checked it")
		}
	}
}

// fetchIssuePod configures origin's persistent narrow refspecs and fetches them without tags.
// Only a fresh clone drops cache refs outside this issue; kept clones retain their legacy refs. It
// answers how many bytes the fetch added to the clone's objects, how many of origin's refs it
// moved (movedRemoteRefs), and the default branches it brought (issuePodDefaults), the one the
// clone's HEAD names first. Its steps are github-delta, GitHub's HEAD, origin's configuration and
// the fetch, and ref-pruning, the local branches, the refs a fresh clone drops and origin/HEAD. Its
// transfers share the request's bound less spent, what the fresh clone's read of its format took
// of it (issuePodClone).
func fetchIssuePod(ctx context.Context, run Runner, cloneDir string, source remote, fresh bool, spent time.Duration) (int64, int, []string, error) {
	issue := source.issue
	source.steps().Begin("github-delta")
	gitDir := filepath.Join(cloneDir, ".git")
	request, held := issuePodFetch(source)
	deadline := issue.clock.Now().Add(request.bound() - spent)
	defaults, err := issuePodDefaults(ctx, run, request, gitDir, issue.defaultRef, held, deadline)
	if err != nil {
		return 0, 0, nil, err
	}
	if len(defaults) == 0 {
		return 0, 0, nil, fmt.Errorf("GitHub names no default branch for %s", issue.repository)
	}
	defaultBranch := defaults[0]
	configured := issuePodRefspecs(defaultBranch, issue.bookmark)
	fetchRefs := append([]string{}, configured...)
	for _, branch := range defaults[1:] {
		fetchRefs = append(fetchRefs, "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	}
	if err := configureIssueOrigin(ctx, run, cloneDir, source.origin.URL(issue.repository), configured); err != nil {
		return 0, 0, nil, err
	}
	before, err := objectsSize(gitDir)
	if err != nil {
		return 0, 0, nil, err
	}
	refsBefore, err := repositoryRefs(ctx, run, gitDir)
	if err != nil {
		return 0, 0, nil, err
	}
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "fetch", "--no-tags", "--prune", "--quiet"})
	// A virtual provision that stopped before its commit-history step (virtual.go) left its clone
	// with a shallow boundary, and the release's read of a checkout on it would then fail on every
	// commit of work it finds (historyWhole). That clone's fetch here makes its history whole, with
	// no blob, as the virtual provision's own fetches take none. A role's own filtered fetch at a
	// depth leaves a clone that answers the same, and its fetch here completes it the same way; a
	// clone with whole history and no partial-clone remote takes the fetch it always has.
	if half, err := halfBuiltVirtualClone(ctx, run, gitDir, cloneDir); err != nil {
		return 0, 0, nil, err
	} else if half {
		argv = append(argv, "--unshallow", "--filter=blob:none")
	}
	argv = slices.Concat(argv, []string{source.origin.URL(issue.repository)}, fetchRefs)
	if _, err := transferWithRetries(ctx, run, request, gitHubTransfer{verb: "fetch", argv: argv, dir: cloneDir}, held, deadline); err != nil {
		return 0, 0, nil, err
	}
	after, err := objectsSize(gitDir)
	if err != nil {
		return 0, 0, nil, err
	}
	refsAfter, err := repositoryRefs(ctx, run, gitDir)
	if err != nil {
		return 0, 0, nil, err
	}
	source.steps().Begin("ref-pruning")
	if err := setIssueHeads(ctx, run, gitDir, defaults); err != nil {
		return 0, 0, nil, err
	}
	if fresh {
		if err := keepIssueRefs(ctx, run, gitDir, defaults, issue.bookmark); err != nil {
			return 0, 0, nil, err
		}
	}
	// origin/HEAD names GitHub's default branch, as a clone leaves it: `jj git init --colocate`
	// reads it to set the repository's trunk() alias, which without it resolves to the root commit
	// for a default branch not named main, master or trunk.
	if _, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+defaultBranch); err != nil {
		return 0, 0, nil, err
	}
	return after - before, movedRemoteRefs(refsBefore, refsAfter), defaults, nil
}

// issuePodFetch is the fetch an issue pod's fill runs its transfers from GitHub as: its request and
// the one-shot credential, renewed from the provisioning token before each attempt
// (fetchCredential.renew).
func issuePodFetch(source remote) (FetchRequest, *fetchCredential) {
	issue := source.issue
	request := FetchRequest{Repo: issue.repository, Origin: source.origin, Log: issue.log, Clock: issue.clock, Bound: issue.bound}
	return request, newFetchCredential(source, issue.token)
}

// halfBuiltVirtualClone is whether the clone whose git directory is gitDir is a partial clone
// (remote.origin.promisor, which provisionVirtual sets, as a role's own filtered fetch does too)
// with a shallow boundary still in it.
func halfBuiltVirtualClone(ctx context.Context, run Runner, gitDir, cloneDir string) (bool, error) {
	if shallow, err := pathExists(filepath.Join(gitDir, "shallow")); err != nil || !shallow {
		return false, err
	}
	read := []string{"git", "--git-dir=" + gitDir, "config", "--get", "remote.origin.promisor"}
	result, err := runCommand(ctx, run, read, isolatedGitConfig, cloneDir)
	if err := answered(read, result, err); err != nil {
		return false, err
	}
	return result.ExitCode == 0 && strings.TrimSpace(result.Stdout) == "true", nil
}

// movedRemoteRefs is how many of origin's remote-tracking refs a fetch made, moved or deleted:
// the count the fill's log line reports.
func movedRemoteRefs(before, after map[string]string) int {
	moved := 0
	for ref, object := range after {
		if strings.HasPrefix(ref, "refs/remotes/origin/") && before[ref] != object {
			moved++
		}
	}
	for ref := range before {
		if _, kept := after[ref]; strings.HasPrefix(ref, "refs/remotes/origin/") && !kept {
			moved++
		}
	}
	return moved
}

// issuePodDefaults reads GitHub's HEAD and keeps the admission-time default when GitHub still
// advertises it. This lets an unpushed issue start at the branch it was admitted against. It
// answers their branch names, HEAD's first (issueDefaults).
func issuePodDefaults(ctx context.Context, run Runner, request FetchRequest, gitDir, recordedDefault string, held *fetchCredential, deadline time.Time) ([]string, error) {
	listing, err := remoteRefs(ctx, run, request, gitDir, held, deadline, "refs/heads/*")
	if err != nil {
		return nil, err
	}
	return issueDefaults(request.Repo, listing.Head, listing.Refs, recordedDefault)
}

// issueDefaults is the default branches an issue pod's clone takes from GitHub's HEAD, head, and
// its branches: HEAD's branch first, then the recorded default where GitHub still has it and it is
// not HEAD's.
func issueDefaults(repository ghrepo.Repository, head string, branches map[string]string, recordedDefault string) ([]string, error) {
	if head != "" && branches[head] == "" {
		return nil, fmt.Errorf("GitHub's HEAD of %s names %q, not a branch", repository, head)
	}
	defaults := []string{}
	if head != "" {
		defaults = append(defaults, strings.TrimPrefix(head, "refs/heads/"))
	}
	recorded := "refs/heads/" + recordedDefault
	if recordedDefault != "" && branches[recorded] != "" && recorded != head {
		defaults = append(defaults, recordedDefault)
	}
	return defaults, nil
}

// issuePodRefspecs is the persistent fetch configuration of an issue clone: GitHub's current
// default branch, the issue's wildcard, and the ten exclusions that stop LEGION-10 matching
// LEGION-1. The recorded default is deliberately fetched only by provision, because an exact
// configured refspec for a deleted branch makes a later plain git fetch fail.
func issuePodRefspecs(defaultBranch, bookmark string) []string {
	branch := "refs/heads/" + bookmark
	refspecs := []string{
		"+refs/heads/" + defaultBranch + ":refs/remotes/origin/" + defaultBranch,
		"+" + branch + "*:refs/remotes/origin/" + bookmark + "*",
	}
	for digit := '0'; digit <= '9'; digit++ {
		refspecs = append(refspecs, "^"+branch+string(digit)+"*")
	}
	return refspecs
}

// configureIssueOrigin sets the issue pod clone's origin remote: url, the repository at the
// selected origin (GitOrigin.URL), and the persistent narrow refspecs, with no tags.
func configureIssueOrigin(ctx context.Context, run Runner, cloneDir, url string, refspecs []string) error {
	gitDir := filepath.Join(cloneDir, ".git")
	commands := [][]string{
		{"git", "--git-dir=" + gitDir, "config", "--replace-all", "remote.origin.url", url},
		{"git", "--git-dir=" + gitDir, "config", "--replace-all", "remote.origin.fetch", refspecs[0]},
		{"git", "--git-dir=" + gitDir, "config", "--replace-all", "remote.origin.tagOpt", "--no-tags"},
	}
	for _, refspec := range refspecs[1:] {
		commands = append(commands, []string{"git", "--git-dir=" + gitDir, "config", "--add", "remote.origin.fetch", refspec})
	}
	for _, argv := range commands {
		if _, err := RunChecked(ctx, run, argv, nil, cloneDir); err != nil {
			return err
		}
	}
	return nil
}

// setIssueHeads makes a local branch of each of defaults at origin's, and points HEAD at the
// first.
func setIssueHeads(ctx context.Context, run Runner, gitDir string, defaults []string) error {
	for _, branch := range defaults {
		if _, err := CacheGit(ctx, run, gitDir, "update-ref", "refs/heads/"+branch, "refs/remotes/origin/"+branch); err != nil {
			return err
		}
	}
	_, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "HEAD", "refs/heads/"+defaults[0])
	return err
}

// keepIssueRefs deletes every ref of a fresh clone but origin's refs of defaults and of the
// issue's branches (issueBranch), and the local branch HEAD names, the first of defaults.
func keepIssueRefs(ctx context.Context, run Runner, gitDir string, defaults []string, bookmark string) error {
	refs, err := repositoryRefs(ctx, run, gitDir)
	if err != nil {
		return err
	}
	for ref := range refs {
		keep := false
		if name, ok := strings.CutPrefix(ref, "refs/remotes/origin/"); ok {
			keep = slices.Contains(defaults, name) || issueBranch(name, bookmark)
		} else {
			keep = ref == "refs/heads/"+defaults[0]
		}
		if !keep {
			if _, err := CacheGit(ctx, run, gitDir, "update-ref", "--no-deref", "-d", ref); err != nil {
				return err
			}
		}
	}
	return nil
}

// issueBranch is whether name is one the issue's configured refspecs bring (issuePodRefspecs):
// bookmark itself or bookmark followed by anything but a digit.
func issueBranch(name, bookmark string) bool {
	rest, ok := strings.CutPrefix(name, bookmark)
	return ok && (rest == "" || rest[0] < '0' || rest[0] > '9')
}

// groupedBytes is n with its digits grouped in threes by commas: 6,612,345,678.
func groupedBytes(n int64) string {
	digits := strconv.FormatInt(n, 10)
	grouped := make([]byte, 0, len(digits)+len(digits)/3)
	for i := range len(digits) {
		if i > 0 && (len(digits)-i)%3 == 0 && digits[i-1] != '-' {
			grouped = append(grouped, ',')
		}
		grouped = append(grouped, digits[i])
	}
	return string(grouped)
}

// refCount is how many refs a transfer changed, as a count of refs.
func refCount(n int) string {
	if n == 1 {
		return "1 ref"
	}
	return strconv.Itoa(n) + " refs"
}

// cloneSteps is the one CloneTimeout the shared clone's size-following steps share, ending at
// deadline by clock: ProvisionBound budgets one CloneTimeout for workspace-init's clone. bound is
// that bound as the clone read it (CloneBound), which a step with nothing left names. dir is
// where a step runs that opens no repository (`jj git clone`, `jj git init --colocate`): the
// directory the shared clone is made beside, since a jj that opens no workspace would otherwise
// search upwards from whatever directory the daemon or a test happens to run in and write the
// repository it finds there. A step that does open a repository names its own directory instead,
// the directory its own -R names (runIn). credential is the clone's remote, whose token every
// step's stderr is scrubbed of before the step's error is made from it.
type cloneSteps struct {
	clock      Clock
	deadline   time.Time
	bound      time.Duration
	dir        string
	credential remote
}

// run runs one size-following step of the shared clone's clone in s.dir, the directory for a step
// that opens no repository.
func (s cloneSteps) run(ctx context.Context, run Runner, argv, env []string) error {
	return s.runIn(ctx, run, s.dir, argv, env)
}

// runIn runs one size-following step of the shared clone's clone in dir, under what remains of the
// shared CloneTimeout, checked as RunChecked checks its commands; a step with nothing left fails,
// naming the bound, without running.
func (s cloneSteps) runIn(ctx context.Context, run Runner, dir string, argv, env []string) error {
	_, err := s.output(ctx, run, dir, argv, env)
	return err
}

// output is runIn answering what the step printed.
func (s cloneSteps) output(ctx context.Context, run Runner, dir string, argv, env []string) (Result, error) {
	left, err := remaining(s.clock, s.deadline, "shared clone's", s.bound, strings.Join(argv, " "))
	if err != nil {
		return Result{}, err
	}
	result, err := runCommandTimeout(ctx, run, argv, env, dir, left)
	result.Stderr = s.credential.scrub(result.Stderr)
	return checkedResult(argv, result, err)
}

// listRemote is the listing of the repository at url's HEAD (`git ls-remote --symref <url> HEAD`,
// parseRemoteListing), whose format the tmux runtime's clone is made in: run as one of the clone's
// steps under the clone's credential and isolatedGit, reading no configuration but its command
// line's. It names no git directory, since the clone's does not exist yet, so git looks for a
// repository from where it runs and would read that one's configuration. It runs in empty, the
// temporary sibling the clone is about to fill, which holds nothing yet, with
// GIT_CEILING_DIRECTORIES naming that sibling's parent, so the search ends at empty, and no
// repository at or above the clone's parent, a directory a role can write, is read.
func (s cloneSteps) listRemote(ctx context.Context, run Runner, empty, url string) (remoteListing, error) {
	env := merge(merge(s.credential.env, isolatedGitConfig), []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(empty)})
	listed, err := s.output(ctx, run, empty, slices.Concat(isolatedGit, []string{"ls-remote", "--symref", url, "HEAD"}), env)
	if err != nil {
		return remoteListing{}, err
	}
	listing, err := parseRemoteListing(listed.Stdout)
	if err != nil {
		return remoteListing{}, fmt.Errorf("read the object format of %s: %w", url, err)
	}
	return listing, nil
}

func pathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func cloneCollision(err error) bool {
	return errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.ENOTEMPTY) || strings.Contains(err.Error(), "file exists")
}
