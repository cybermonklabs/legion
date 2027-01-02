package workspace

import (
	"context"
	"encoding/base64"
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

var CloneBound = CloneTimeout

func init() {
	programbound.Register(&CloneBound)
}

const provisioningTokenFileEnv = "LEGION_PROVISIONING_TOKEN_FILE"

const provisioningHelper = `#!/bin/sh
[ "$1" = get ] || exit 0
printf 'username=x-access-token\npassword=%s\n' "$(cat "$LEGION_PROVISIONING_TOKEN_FILE")"
`

type remote struct {
	env       []string
	dir       string
	token     string
	branches  []string
	issue     *issuePod
	stepClock Steps
	origin    GitOrigin
}

func (r remote) steps() Steps { return StepsOf(r.stepClock) }

func (r remote) scrub(text string) string { return scrubToken(text, r.token) }

func scrubToken(text, token string) string {
	if token == "" {
		return text
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return strings.ReplaceAll(strings.ReplaceAll(text, basic, "***"), token, "***")
}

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
			{"credential.https://github.com.helper", ""},
			{"credential.https://github.com.helper", "!sh " + shellprefix.Literal(helper)},
		}),
	}, nil
}

const provisioningTokenName = "token"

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

type Source interface {
	check(repository ghrepo.Repository) error
	open(repository ghrepo.Repository, bookmark, defaultBranch string) (remote, error)
}

type issuePod struct {
	issuePodSource
	repository ghrepo.Repository
	bookmark   string
	defaultRef string
	fetched    bool
	refetch    bool
}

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

func CacheRepository(root string, repository ghrepo.Repository) (string, error) {
	if repository.IsZero() {
		return "", errors.New("workspace repository is required")
	}
	if root == "" {
		return "", errors.New("workspace cache root is required")
	}
	return filepath.Join(root, repository.Owner(), repository.Name()+".git"), nil
}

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

var packFile = regexp.MustCompile(`^pack-([0-9a-f]{40}|[0-9a-f]{64})\.(pack|idx)$`)

func GitHubURL(repository ghrepo.Repository) string {
	return "https://github.com/" + repository.String()
}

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

	bound := programbound.Of(&CloneBound)
	steps := cloneSteps{clock: clock, deadline: clock.Now().Add(bound), bound: bound, dir: filepath.Dir(cloneDir), credential: source}
	if source.issue != nil {
		if err := issuePodClone(ctx, run, steps, temporary, source); err != nil {
			return err
		}
		if err := migrateIssueAgentMaintenance(ctx, run, Workspace{Clone: temporary}); err != nil {
			return err
		}
	} else {
		format, err := cloneOriginFormat(ctx, run, steps, temporary, remote)
		if err != nil {
			return err
		}
		clone := []string{"jj", "git", "clone"}
		if format != "" && format != commitid.SHA1 {
			clone = append(clone, "--object-hash", format)
		}
		if err := steps.run(ctx, run, append(clone, remote, temporary), source.env); err != nil {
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

func cloneOriginFormat(ctx context.Context, run Runner, steps cloneSteps, temporary, remote string) (string, error) {
	if limit := steps.clock.Now().Add(time.Minute); limit.Before(steps.deadline) {
		steps.deadline = limit
	}
	for _, patterns := range [][]string{{"HEAD"}, nil} {
		argv := slices.Concat([]string{"git", "--git-dir=" + temporary, "ls-remote", "--symref", remote}, patterns)
		result, err := steps.outputIn(ctx, run, steps.dir, argv, steps.credential.env)
		if err != nil {
			return "", fmt.Errorf("read the clone origin's object format: %w", err)
		}
		listing, err := parseRemoteListing(result.Stdout)
		if err != nil {
			return "", fmt.Errorf("read the clone origin's object format: %s", steps.credential.scrub(err.Error()))
		}
		if format, known := listing.Format(); known {
			return format, nil
		}
	}
	return "", nil
}

func issuePodClone(ctx context.Context, run Runner, steps cloneSteps, temporary string, source remote) error {
	issue := source.issue
	gitDir := filepath.Join(temporary, ".git")
	request, held := issuePodFetch(source)
	began := issue.clock.Now()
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
			Repo: issue.repository, URL: issue.cacheURL, Token: issue.cacheToken, Tip: listing.HeadID,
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

func initIssueJJ(ctx context.Context, run Runner, steps cloneSteps, clock Steps, temporary string, defaults []string) error {
	gitDir := filepath.Join(temporary, ".git")
	clock.Begin("jj-init")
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
	refsBefore, err := repositoryRefs(ctx, run, gitDir)
	if err != nil {
		return 0, 0, nil, err
	}
	configured := issuePodRefspecsFor(refsBefore, defaults, issue.bookmark)
	fetchRefs := append([]string{}, configured...)
	for _, branch := range defaults[1:] {
		fetchRefs = append(fetchRefs, "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	}
	url := source.origin.URL(issue.repository)
	if err := configureIssueOrigin(ctx, run, cloneDir, url, configured); err != nil {
		return 0, 0, nil, err
	}
	before, err := objectsSize(gitDir)
	if err != nil {
		return 0, 0, nil, err
	}
	settings, options, err := partialCloneFetch(ctx, run, gitDir, cloneDir, url)
	if err != nil {
		return 0, 0, nil, err
	}
	if issue.refetch {
		options = append(options, "--refetch")
	}
	argv := slices.Concat(isolatedGit, settings, []string{"--git-dir=" + gitDir, "fetch", "--no-tags", "--prune", "--quiet"}, options, []string{url}, fetchRefs)
	// arch: sends id=agent-github-git in="Agents (their plugins and worker shim)" to="GitHub" via="Git over HTTPS" crosses="Branches, refs, and Git objects used to prepare a worker checkout" direction="two-way"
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
	if _, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+defaultBranch); err != nil {
		return 0, 0, nil, err
	}
	return after - before, movedRemoteRefs(refsBefore, refsAfter), defaults, nil
}

func asPromisor(url string) []string {
	return []string{"-c", "remote." + url + ".promisor=true", "-c", "remote." + url + ".partialclonefilter=blob:none"}
}

func partialCloneFetch(ctx context.Context, run Runner, gitDir, cloneDir, url string) (settings, options []string, err error) {
	read := []string{"git", "--git-dir=" + gitDir, "config", "--get", "remote.origin.promisor"}
	result, err := runCommand(ctx, run, read, isolatedGitConfig, cloneDir)
	if err := answered(read, result, err); err != nil {
		return nil, nil, err
	}
	if result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != "true" {
		return nil, nil, nil
	}
	options = []string{"--filter=blob:none"}
	shallow, err := pathExists(filepath.Join(gitDir, "shallow"))
	if err != nil {
		return nil, nil, err
	}
	if shallow {
		options = append(options, "--unshallow")
	}
	return asPromisor(url), options, nil
}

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

func issuePodFetch(source remote) (FetchRequest, *fetchCredential) {
	issue := source.issue
	request := FetchRequest{Repo: issue.repository, Origin: source.origin, Log: issue.log, Clock: issue.clock, Bound: issue.bound}
	return request, newFetchCredential(source, issue.token)
}

func issuePodDefaults(ctx context.Context, run Runner, request FetchRequest, gitDir, recordedDefault string, held *fetchCredential, deadline time.Time) ([]string, error) {
	listing, err := remoteRefs(ctx, run, request, gitDir, held, deadline, "refs/heads/*")
	if err != nil {
		return nil, err
	}
	return issueDefaults(request.Repo, listing.Head, listing.Refs, recordedDefault)
}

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

func issuePodRefspecs(defaultBranch, bookmark string) []string {
	return append(issuePodRefspecsBeforeKept(defaultBranch, bookmark), "^refs/heads/"+bookmark+"-kept-*")
}

func issuePodRefspecsFor(refs map[string]string, defaults []string, bookmark string) []string {
	kept := bookmark + "-kept-"
	keepsKept := slices.ContainsFunc(defaults, func(branch string) bool { return strings.HasPrefix(branch, kept) })
	for ref := range refs {
		keepsKept = keepsKept || strings.HasPrefix(ref, "refs/remotes/origin/"+kept)
	}
	if keepsKept {
		return issuePodRefspecsBeforeKept(defaults[0], bookmark)
	}
	return issuePodRefspecs(defaults[0], bookmark)
}

func issuePodRefspecsBeforeKept(defaultBranch, bookmark string) []string {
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

func setIssueHeads(ctx context.Context, run Runner, gitDir string, defaults []string) error {
	for _, branch := range defaults {
		if _, err := CacheGit(ctx, run, gitDir, "update-ref", "refs/heads/"+branch, "refs/remotes/origin/"+branch); err != nil {
			return err
		}
	}
	_, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "HEAD", "refs/heads/"+defaults[0])
	return err
}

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

func issueBranch(name, bookmark string) bool {
	rest, ok := strings.CutPrefix(name, bookmark)
	return ok && (rest == "" || rest[0] < '0' || rest[0] > '9')
}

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

func refCount(n int) string {
	if n == 1 {
		return "1 ref"
	}
	return strconv.Itoa(n) + " refs"
}

type cloneSteps struct {
	clock      Clock
	deadline   time.Time
	bound      time.Duration
	dir        string
	credential remote
}

func (s cloneSteps) run(ctx context.Context, run Runner, argv, env []string) error {
	return s.runIn(ctx, run, s.dir, argv, env)
}

func (s cloneSteps) runIn(ctx context.Context, run Runner, dir string, argv, env []string) error {
	_, err := s.outputIn(ctx, run, dir, argv, env)
	return err
}

func (s cloneSteps) outputIn(ctx context.Context, run Runner, dir string, argv, env []string) (Result, error) {
	left, err := remaining(s.clock, s.deadline, "shared clone's", s.bound, strings.Join(argv, " "))
	if err != nil {
		return Result{}, err
	}
	result, err := runCommandTimeout(ctx, run, argv, env, dir, left)
	result.Stderr = s.credential.scrub(result.Stderr)
	return checkedResult(argv, result, err)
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
