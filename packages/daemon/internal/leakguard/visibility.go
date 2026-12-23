package leakguard

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/xdgstate"
	"golang.org/x/sys/unix"
)

const rateLimitWaitBound = 2 * time.Minute

// PrivateVisibilityBound is how long a private or internal answer stays valid in the role's own
// state volume and in the daemon's shared keep. Measured over 2,694 sessions, a 2-minute keep
// answered 29.1% of guarded calls naming a private organization without a read (30 s 18.2%,
// 1 min 23.9%, 3 min 31.9%, 5 min 35.8%), 81% of the 5-minute saving with 40% of its exposure.
// It also covers the capability report's retries at about 30 s and 60 s. It is the guard's whole
// exposure if a repository turns public in that time.
const PrivateVisibilityBound = 2 * time.Minute

var roleStateBase = RoleStateBase

// Clock supplies the time and waits visibility reads use. Tests replace it so retrying a near
// rate-limit reset does not sleep for wall-clock time.
type Clock interface {
	Now() time.Time
	Sleep(context.Context, time.Duration) error
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) Sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// VisibilitySource says where a guard's answer came from: GitHub's REST API through gh, the role's
// kept answer, the daemon's shared answer, GitHub's GraphQL API, git's ls-remote, or GitHub's REST
// API through curl. GraphQL and ls-remote are the reads the guard makes when the REST read is
// refused for a spent rate limit it does not wait for (Guard.Visibility). curl and ls-remote are
// the reads it makes when gh's REST
// read failed on its connection to GitHub, or a bound the caller's deadline shortened stopped it
// (Guard.readWithoutGh); where curl meets a spent core limit there, the GraphQL read through gh
// follows, as it follows gh's (readWithoutREST).
// ls-remote is also the one read it makes when `legion gh` refuses the REST read because the
// project's gh bundle holds no directory for the repository's owner (Guard.readUnservedOwner).
type VisibilitySource string

const (
	VisibilityFromGitHub   VisibilitySource = "github"
	VisibilityFromCache    VisibilitySource = "kept"
	VisibilityFromDaemon   VisibilitySource = "daemon"
	VisibilityFromGraphQL  VisibilitySource = "graphql"
	VisibilityFromLsRemote VisibilitySource = "ls-remote"
	VisibilityFromCurl     VisibilitySource = "rest-curl"
)

// Visibility first checks the role's local keeps, then the daemon's project-wide answer, then
// GitHub. A shared answer is never copied into a local keep, because doing so would extend its
// age beyond the daemon's bound.
//
// On fallback the REST read comes first (readVisibility). A read GitHub refuses for a rate limit, read with
// internal/githubrest's model (rateLimitFrom), is read once more after the wait GitHub asks for,
// where waitFits allows that wait. A limit still spent after it, and one not waited for, is read
// another way (readWithoutREST). A gh read that failed on its connection to GitHub, with no answer
// from GitHub (ghTransportFailure), and one that a bound of the guard's own stopped as
// ghStoppedByItsBound says, are read without gh (readWithoutGh). A read `legion gh` refuses
// because the project's gh bundle holds no directory for the repository's owner
// (Guard.unservedOwner), as the line it prints or as the caller's GhRead refusal
// (Guard.ghReadRefused), is read with no credential (readUnservedOwner). A read GitHub answered
// 404 (notFoundError) is read no other way. The answer is kept as gh's is.
//
// The header-bearing read is:
//
//	gh api --hostname github.com repos/<slug> --include --jq .visibility
//
// run with PUBLIC_LEAK_CHECK_VISIBILITY_READ=<slug> in the environment `gh` starts from
// (ghReadEnv). In `legion gh` and `legion leak-check`, which name the gh of the guard's reads
// (Options.GhRead), the guard runs the real gh itself, with the gh directory of the repository's
// owner, as `legion gh` routes the read, and no second `legion gh` starts for it. Elsewhere it
// runs `gh` from PATH, and a pod's gh is `legion gh`, which calls this guard, so this read must
// not be mistaken for the shared check's callback or it would recurse. The
// callback's exact argv is separate (VisibilityReadArgs): it has no `--include`, while this reader
// needs the headers to detect a near rate limit. `legion gh` answers the callback by the same rule
// (FreshVisibility), with a guard that runs its reads with the real gh itself, as the guard over
// a guarded call does (cmd/legion's answerVisibilityRead and ghGuardRead), and runs `gh` from
// PATH only where PATH's first gh is not the wrapper that runs `legion gh`. The caller reaches
// this through Guard.scanThrough, which lets no slug the exemption would refuse get this far.
func (g *Guard) Visibility(ctx context.Context, slug string) (Visibility, error) {
	return g.visibility(ctx, slug, true)
}

// FreshVisibility is Visibility without the kept answers: it neither trusts nor writes either
// keep. `legion gh` answers the shared public leak check's own read with it. The check keeps
// answers of its own, for a time it sets, and asks some of them fresh: it reads every other remote
// of a push fresh, and counts the commits of one it reads public as held, which it does not scan.
// A kept public, which never expires, would answer that read for a repository made private since,
// and its commits would reach a public target unscanned. For that read a false public is a leak.
func (g *Guard) FreshVisibility(ctx context.Context, slug string) (Visibility, error) {
	return g.visibility(ctx, slug, false)
}

func (g *Guard) visibility(ctx context.Context, slug string, kept bool) (Visibility, error) {
	if kept {
		if visibility, ok := g.keptVisibility(slug); ok {
			g.reportVisibility(VisibilityFromCache)
			return visibility, nil
		}
		if visibility, ok := g.daemonVisibility(ctx, slug); ok {
			g.reportVisibility(VisibilityFromDaemon)
			return visibility, nil
		}
	}
	visibility, err := g.readVisibility(ctx, slug)
	var limited *rateLimitError
	if errors.As(err, &limited) {
		if wait, ok := g.waitFits(ctx, limited); ok {
			if err := g.clock().Sleep(ctx, wait); err != nil {
				return "", err
			}
			visibility, err = g.readVisibility(ctx, slug)
		}
	}
	source := VisibilityFromGitHub
	var unreached *transportError
	var stoppedAfterAnswer *stoppedAfterAnswerError
	var unserved *unservedOwnerError
	switch {
	case errors.As(err, &limited):
		visibility, source, err = g.readWithoutREST(ctx, slug, limited)
	case errors.As(err, &unreached):
		visibility, source, err = g.readWithoutGh(ctx, slug, unreached)
	case errors.As(err, &stoppedAfterAnswer):
		visibility, source, err = g.readWithoutGh(ctx, slug, stoppedAfterAnswer)
	case errors.As(err, &unserved):
		visibility, source, err = g.readUnservedOwner(ctx, slug, unserved)
	}
	if err != nil {
		return "", err
	}
	if kept {
		g.keepVisibility(slug, visibility)
	}
	g.reportVisibility(source)
	return visibility, nil
}

func (g *Guard) waitFits(ctx context.Context, limited *rateLimitError) (time.Duration, bool) {
	var wait time.Duration
	switch {
	case limited.secondary && limited.retry > 0:
		wait = limited.retry
	case !limited.secondary && !limited.reset.IsZero():
		wait = limited.reset.Sub(g.clock().Now())
	default:
		return 0, false
	}
	if wait < 0 || wait > rateLimitWaitBound {
		return 0, false
	}
	if deadline, ok := ctx.Deadline(); ok && wait+cmp.Or(g.lsRemoteBound, lsRemoteBound) >= time.Until(deadline) {
		return 0, false
	}
	return wait, true
}

func (g *Guard) readWithoutREST(ctx context.Context, slug string, limited *rateLimitError) (Visibility, VisibilitySource, error) {
	also := ""
	if !limited.secondary {
		visibility, err := g.graphQLVisibility(ctx, slug)
		var graphQLLimited *rateLimitError
		switch {
		case err == nil:
			return visibility, VisibilityFromGraphQL, nil
		case !errors.As(err, &graphQLLimited):
			return "", "", fmt.Errorf("%w, and GraphQL could not answer: %w", limited, err)
		}
		also = "; GraphQL's rate limit is spent too"
	}
	visibility, err := g.lsRemote(ctx, g.lsRemoteOrigin(), slug)
	if err != nil {
		return "", "", fmt.Errorf("%w%s, and git ls-remote could not answer: %w", limited, also, err)
	}
	return visibility, VisibilityFromLsRemote, nil
}

func (g *Guard) readUnservedOwner(ctx context.Context, slug string, unserved *unservedOwnerError) (Visibility, VisibilitySource, error) {
	visibility, err := g.lsRemote(ctx, g.lsRemoteOrigin(), slug)
	if err != nil {
		return "", "", fmt.Errorf("%w, and git ls-remote with no credential could not answer: %w", unserved, err)
	}
	return visibility, VisibilityFromLsRemote, nil
}

func (g *Guard) clock() Clock {
	if g.opts.Clock != nil {
		return g.opts.Clock
	}
	return wallClock{}
}

func (g *Guard) readVisibility(ctx context.Context, slug string) (Visibility, error) {
	if read := g.opts.Visibility; read != nil {
		return read(ctx, slug)
	}
	return g.ghVisibility(ctx, slug)
}

func (g *Guard) reportVisibility(source VisibilitySource) {
	if g.opts.OnVisibility != nil {
		g.opts.OnVisibility(source)
	}
}

type visibilityCacheEntry struct {
	Visibility Visibility `json:"visibility"`
}

type privateVisibilityCacheEntry struct {
	Visibility Visibility `json:"visibility"`
	ReadAt     string     `json:"read_at"`
}

func (g *Guard) keptVisibility(slug string) (Visibility, bool) {
	if path := g.visibilityCachePath(slug); path != "" {
		if content, ok := readKeptVisibilityFile(path); ok {
			var entry visibilityCacheEntry
			if json.Unmarshal(content, &entry) == nil && entry.Visibility == Public {
				return Public, true
			}
		}
	}
	path := g.privateVisibilityCachePath(slug)
	if path == "" {
		return "", false
	}
	content, ok := readKeptVisibilityFile(path)
	if !ok {
		return "", false
	}
	var entry privateVisibilityCacheEntry
	if json.Unmarshal(content, &entry) != nil {
		return "", false
	}
	if entry.Visibility != Private && entry.Visibility != Internal {
		return "", false
	}
	readAt, err := time.Parse(time.RFC3339Nano, entry.ReadAt)
	if err != nil {
		return "", false
	}
	age := g.clock().Now().Sub(readAt)
	if age < 0 || age >= PrivateVisibilityBound {
		return "", false
	}
	return entry.Visibility, true
}

func readKeptVisibilityFile(path string) ([]byte, bool) {
	dirPath := filepath.Dir(path)
	parentPath := filepath.Dir(dirPath)
	if pInfo, err := os.Lstat(parentPath); err != nil || !pInfo.IsDir() || !privateToUser(pInfo) {
		return nil, false
	}
	dirfd, err := rolefile.OpenDirectory(unix.AT_FDCWD, dirPath, dirPath)
	if err != nil {
		return nil, false
	}
	dir := os.NewFile(uintptr(dirfd), dirPath)
	defer dir.Close()
	if !openedPrivateAs(dir, dirPath, fs.ModeDir) {
		return nil, false
	}
	fd, err := unix.Openat(int(dir.Fd()), filepath.Base(path), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	cache := os.NewFile(uintptr(fd), path)
	defer cache.Close()
	if !openedPrivateAs(cache, path, 0) {
		return nil, false
	}
	content, err := io.ReadAll(cache)
	if err != nil {
		return nil, false
	}
	return content, true
}

func openedPrivateAs(file *os.File, path string, kind fs.FileMode) bool {
	opened, err := file.Stat()
	if err != nil || opened.Mode().Type() != kind || !privateToUser(opened) {
		return false
	}
	found, err := os.Lstat(path)
	return err == nil && found.Mode().Type() == kind && os.SameFile(opened, found)
}

func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func privateToUser(info os.FileInfo) bool {
	return ownedByCurrentUser(info) && info.Mode().Perm()&0o077 == 0
}

func (g *Guard) keepVisibility(slug string, visibility Visibility) {
	switch visibility {
	case Public:
		state := g.stateHome()
		if state == "" {
			return
		}
		if err := os.MkdirAll(state, 0o700); err != nil {
			return
		}
		encoded, err := json.Marshal(visibilityCacheEntry{Visibility: Public})
		if err != nil {
			return
		}
		writeKeptVisibility(state, slug, encoded)
	case Private, Internal:
		base := g.writableRoleState()
		if base == "" {
			return
		}
		encoded, err := json.Marshal(privateVisibilityCacheEntry{
			Visibility: visibility,
			ReadAt:     g.clock().Now().UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			return
		}
		writeKeptVisibility(base, slug, encoded)
	}
}

var keptVisibilityDirs = []string{"legion-gh", "visibility"}

func keptVisibilityPath(base, slug string) string {
	return filepath.Join(base, filepath.Join(keptVisibilityDirs...), visibilityCacheFile(slug))
}

func writeKeptVisibility(base, slug string, encoded []byte) {
	dir, ok := ensurePrivateDir(base, keptVisibilityDirs...)
	if !ok {
		return
	}
	path := keptVisibilityPath(base, slug)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || !privateToUser(info) {
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	tmp, err := os.CreateTemp(dir, ".visibility-")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return
	}
	if _, err := tmp.Write(append(encoded, '\n')); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(tmp.Name(), path)
}

func ensurePrivateDir(base string, elems ...string) (string, bool) {
	cur := base
	for _, elem := range elems {
		cur = filepath.Join(cur, elem)
		err := os.Mkdir(cur, 0o700)
		created := err == nil
		if err != nil && !errors.Is(err, os.ErrExist) {
			return "", false
		}
		info, err := os.Lstat(cur)
		if err != nil || !info.IsDir() || !ownedByCurrentUser(info) {
			return "", false
		}
		if created && info.Mode().Perm() != 0o700 {
			if err := os.Chmod(cur, 0o700); err != nil {
				return "", false
			}
			info, err = os.Lstat(cur)
			if err != nil || !info.IsDir() {
				return "", false
			}
		}
		if !privateToUser(info) {
			return "", false
		}
	}
	return cur, true
}

func visibilityCacheFile(slug string) string {
	sum := sha256.Sum256([]byte(slug))
	return fmt.Sprintf("%x.json", sum)
}

func (g *Guard) stateHome() string {
	base := g.base()
	return xdgstate.StateHome(func(name string) string { return value(base, name) })
}

func (g *Guard) visibilityCachePath(slug string) string {
	state := g.stateHome()
	if state == "" {
		return ""
	}
	return keptVisibilityPath(state, slug)
}

func (g *Guard) roleState() string { return cmp.Or(g.opts.RoleState, roleStateBase) }

func (g *Guard) writableRoleState() string { return WritableRoleState(g.roleState()) }

// WritableRoleState is base where it is a directory this process can write, and "" otherwise, an
// empty base among them: the role's own state volume (RoleStateBase) where a role has one, which
// holds the guard's kept private and internal answers (keepVisibility) and cmd/legion's copies of
// gh's help (its newGhHelpKeep).
func WritableRoleState(base string) string {
	if base == "" {
		return ""
	}
	info, err := os.Stat(base)
	if err != nil || !info.IsDir() || unix.Access(base, unix.W_OK) != nil {
		return ""
	}
	return base
}

func (g *Guard) privateVisibilityCachePath(slug string) string {
	base := g.writableRoleState()
	if base == "" {
		return ""
	}
	return keptVisibilityPath(base, slug)
}

// VisibilityReadVar is the environment variable the shared public leak check's own visibility
// callback carries, naming the repository it reads; the guard's own two reads carry it too
// (VisibilityReadWithHeadersArgs, VisibilityGraphQLArgs). It is exported with those argv because
// `legion gh` has to let exactly these reads through unchecked. A read written from a second copy
// of these strings can silently part from this exemption, making a first write to another owner's
// repository recurse without end.
const VisibilityReadVar = "PUBLIC_LEAK_CHECK_VISIBILITY_READ"

// VisibilityReadArgs is the shared public leak check callback's exact argv for slug, gh's own
// name aside. The callback does not request response headers.
func VisibilityReadArgs(slug string) []string {
	return []string{"api", "--hostname", "github.com", "repos/" + slug, "--jq", ".visibility"}
}

const parentLookupJq = "[.full_name, .fork, .parent.full_name, .parent.visibility] | @tsv"

// ParentLookupArgs is the shared public leak check's exact argv for its lookup of slug's fork
// parent, gh's own name aside. It is exported beside VisibilityReadArgs because `legion gh`
// answers exactly this call itself, with one run of the real gh and no guard (cmd/legion's
// sharedCheckParentLookup): a lookup matched against a second copy of these words could part from
// the one the check makes, and the check's lookup would then be guarded whole again.
func ParentLookupArgs(slug string) []string {
	return []string{"api", "--hostname", "github.com", "repos/" + slug, "--jq", parentLookupJq}
}

// VisibilityReadWithHeadersArgs is the guard's own visibility read. It is separate from the
// shared check callback because it needs headers for rate-limit handling.
func VisibilityReadWithHeadersArgs(slug string) []string {
	return []string{"api", "--hostname", "github.com", "repos/" + slug, "--include", "--jq", ".visibility"}
}

const visibilityQuery = "query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { nameWithOwner visibility } }"

// VisibilityGraphQLArgs is the guard's GraphQL read of slug's visibility, gh's own name aside: the
// second read Guard.Visibility makes when GitHub refuses the REST read for a spent rate limit
// (Guard.graphQLVisibility). It is exported beside VisibilityReadArgs because `legion gh` lets
// exactly this argv through unchecked, with VisibilityReadVar naming the same slug: checking it
// would call the guard again. The owner and the name go as raw string variables (-f), so a name
// of digits stays a string, and --include prints the status line and the headers, which say
// whether GitHub refused the read for a rate limit.
func VisibilityGraphQLArgs(slug string) []string {
	owner, name, _ := strings.Cut(slug, "/")
	return []string{"api", "--hostname", "github.com", "graphql", "--include",
		"-f", "query=" + visibilityQuery, "-f", "owner=" + owner, "-f", "name=" + name}
}

func ghReadEnv(slug string) []string {
	return []string{VisibilityReadVar + "=" + slug, "GH_HOST=github.com", "NO_COLOR=1", "CLICOLOR_FORCE=0", "GH_DEBUG="}
}

// GhReadChild is the gh one of the guard's gh reads runs where the caller answers it
// (Options.GhRead): Program, an absolute path, run with the read's arguments, gh's own name
// aside, and Env, the whole environment it runs with, to which the guard adds nothing.
//
// Output, where it is not nil, reads what gh prints on its way to the guard: the guard hands it
// the writer it reads gh's standard error into, and gh writes, in that writer's place, to the
// writer Output answers, which passes on to the first every byte the guard is to read. Both reads
// read gh's standard error apart from its standard output, and gh writes its standard error alone
// through it (Guard.run).
// The guard calls the end Output answers once gh has run, before it reads what gh printed, with
// the status gh ran to: its exit code, 128+<signal> where a signal ended it, -1 where it never
// started. A caller can use it for the read's reporting and cleanup. Requests are counted at
// the request boundary, not from either output stream.
type GhReadChild struct {
	Program string
	Env     []string
	Output  func(stderr io.Writer) (io.Writer, func(status int))
}

func (g *Guard) ghReadChild(slug string, args []string) (child, error) {
	if g.opts.GhRead == nil {
		return child{argv: append([]string{"gh"}, args...), env: ghReadEnv(slug)}, nil
	}
	read, err := g.opts.GhRead(slug, g.env(g.base(), nil, ghReadEnv(slug)...))
	if err != nil {
		return child{}, err
	}
	return child{argv: append([]string{read.Program}, args...), environ: read.Env, output: read.Output}, nil
}

func (g *Guard) ghReadRefused(slug string, err error) error {
	if notServed, ok := err.(*OwnerNotServedError); ok {
		if unserved := g.unservedOwner(2, "", ownerNotServedLine(notServed.Owner, notServed.OwnersDir)+"\n", slug); unserved != nil {
			return unserved
		}
	}
	return fmt.Errorf("gh api repos/%s was refused before gh ran: %w", shownText(slug), err)
}

func (g *Guard) ghVisibility(ctx context.Context, slug string) (Visibility, error) {
	read, err := g.ghReadChild(slug, VisibilityReadWithHeadersArgs(slug))
	if err != nil {
		return "", g.ghReadRefused(slug, err)
	}
	bounded, cancel, wholeBound := g.ghReadContext(ctx)
	defer cancel()
	var stderr bytes.Buffer
	read.stderr = &stderr
	status, printed, err := g.run(bounded, read)
	said := stderr.String()
	if err != nil {
		if stop := ghStoppedByItsBound(ctx, err, printed, said, wholeBound); stop != nil {
			if wholeBound {
				g.tellTLSTimeout(gitHubAPIHost, tlstimeout.GuardBound)
			}
			return "", stop
		}
		return "", procgroup.Said(err, said)
	}
	if limited := rateLimitFrom(printed); limited != nil {
		return "", limited
	}
	if unreached := ghTransportFailure(status, printed, said, slug); unreached != nil {
		if host, ok := tlstimeout.HostInLine(said); ok {
			g.tellTLSTimeout(host, tlstimeout.HandshakeTimeout)
		}
		return "", unreached
	}
	if status != 0 {
		if unserved := g.unservedOwner(status, printed, said, slug); unserved != nil {
			return "", unserved
		}
		if httpStatus, _ := responseHeaders(printed); httpStatus == http.StatusNotFound {
			return "", &notFoundError{slug: slug}
		}
		return "", fmt.Errorf("gh api repos/%s exited %d: %s", shownText(slug), status, strings.TrimSpace(said))
	}
	switch visibility := Visibility(strings.ToLower(strings.TrimSpace(visibilityBody(printed)))); visibility {
	case Public, Private, Internal:
		return visibility, nil
	default:
		return "", fmt.Errorf("gh api repos/%s answered no visibility GitHub reports", shownText(slug))
	}
}

func (g *Guard) tellTLSTimeout(host string, event tlstimeout.Event) {
	if g.opts.OnTLSTimeout != nil {
		g.opts.OnTLSTimeout(host, event)
	}
}

// OwnerNotServedError is the refusal `legion gh` makes of a call naming a repository of Owner, an
// owner the project's gh bundle under OwnersDir holds no directory for (ghroute's ownerDir): the
// role's GitHub App is not installed on Owner, so no directory of the bundle is Owner's own.
// `legion gh` prints it after `legion gh: `, alone, and exits 2, and the GhRead of `legion gh` and
// `legion leak-check` answers it alone (Options.GhRead). It is exported because the guard reads
// exactly that answer to its REST read as such an owner (Guard.unservedOwner,
// Guard.ghReadRefused), and reads the repository's visibility with no credential instead: words
// written from a second copy could part from the ones `legion gh` prints, and a write to another
// owner's public repository would again be refused before it was scanned.
type OwnerNotServedError struct {
	Owner     string
	OwnersDir string
}

func (e *OwnerNotServedError) Error() string {
	return fmt.Sprintf("the role's GitHub App is not installed on %q: %s holds no gh directory for it", e.Owner, e.OwnersDir)
}

func ownerNotServedLine(owner, ownersDir string) string {
	return "legion gh: " + (&OwnerNotServedError{Owner: owner, OwnersDir: ownersDir}).Error()
}

func (g *Guard) unservedOwner(status int, stdout, stderr, slug string) *unservedOwnerError {
	if status != 2 || stdout != "" {
		return nil
	}
	ownersDir := value(g.base(), "LEGION_GH_OWNERS_DIR")
	if ownersDir == "" {
		return nil
	}
	owner, _, _ := strings.Cut(slug, "/")
	owner = strings.ToLower(owner)
	if stderr != ownerNotServedLine(owner, ownersDir)+"\n" {
		return nil
	}
	return &unservedOwnerError{slug: slug, owner: owner, ownersDir: ownersDir}
}

type unservedOwnerError struct {
	slug, owner, ownersDir string
}

func (e *unservedOwnerError) Error() string {
	return fmt.Sprintf("gh api repos/%s exited 2: %s", shownText(e.slug), ownerNotServedLine(e.owner, e.ownersDir))
}

type notFoundError struct {
	slug string
}

func (e *notFoundError) Error() string {
	return notFoundText(shownText(e.slug))
}

func (g *Guard) graphQLVisibility(ctx context.Context, slug string) (Visibility, error) {
	read, err := g.ghReadChild(slug, VisibilityGraphQLArgs(slug))
	if err != nil {
		return "", fmt.Errorf("gh api graphql for %s was refused before gh ran: %w", shownText(slug), err)
	}
	var stderr bytes.Buffer
	read.stderr = &stderr
	status, printed, err := g.run(ctx, read)
	if err != nil {
		return "", procgroup.Said(err, visibilityBody(printed)+"\n"+stderr.String())
	}
	return graphQLAnswer(status, printed, stderr.String(), slug)
}

func graphQLAnswer(status int, printed, stderr, slug string) (Visibility, error) {
	body := visibilityBody(printed)
	var answer struct {
		Data *struct {
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
				Visibility    string `json:"visibility"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
		Message string `json:"message"`
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	whole := decoder.Decode(&answer) == nil
	if whole {
		_, err := decoder.Token()
		whole = errors.Is(err, io.EOF)
	}
	if !whole {
		return "", fmt.Errorf("gh api graphql for %s exited %d without one whole GraphQL answer: %s", shownText(slug), status, said(body, stderr))
	}
	httpStatus, headers := responseHeaders(printed)
	if len(answer.Errors) > 0 {
		limitedOnly := true
		errs := make([]string, len(answer.Errors))
		for i, e := range answer.Errors {
			limitedOnly = limitedOnly && (e.Type == "RATE_LIMITED" || githubrest.NamesSecondaryLimit(e.Message))
			errs[i] = e.Message
			if e.Type != "" {
				errs[i] = e.Type + ": " + errs[i]
			}
		}
		if limitedOnly {
			return "", &rateLimitError{}
		}
		return "", fmt.Errorf("GraphQL answered %s with %s", shownText(slug), strings.Join(errs, "; "))
	}
	if limited, _ := githubrest.Limit(gitHubResponse(httpStatus, headers), []byte(answer.Message)); limited {
		return "", &rateLimitError{}
	}
	switch {
	case httpStatus == 0:
		return "", fmt.Errorf("gh api graphql for %s printed no status line this reads: %s", shownText(slug), said(body, stderr))
	case httpStatus != 200:
		return "", fmt.Errorf("gh api graphql for %s answered the status %d: %s", shownText(slug), httpStatus, said(body, stderr))
	}
	if status != 0 {
		return "", fmt.Errorf("gh api graphql for %s exited %d: %s", shownText(slug), status, said(body, stderr))
	}
	if answer.Data == nil || answer.Data.Repository == nil {
		return "", fmt.Errorf("GraphQL answered no repository for %s: %s", shownText(slug), said(body, stderr))
	}
	if answered := answer.Data.Repository.NameWithOwner; !strings.EqualFold(answered, slug) {
		return "", fmt.Errorf("GraphQL answered for the repository %q, not %s", answered, shownText(slug))
	}
	switch answer.Data.Repository.Visibility {
	case "PUBLIC":
		return Public, nil
	case "PRIVATE":
		return Private, nil
	case "INTERNAL":
		return Internal, nil
	default:
		return "", fmt.Errorf("GraphQL answered %q as the visibility of %s, which is none GitHub defines", answer.Data.Repository.Visibility, shownText(slug))
	}
}

func said(body, stderr string) string {
	return strings.TrimSpace(strings.TrimSpace(body) + " " + strings.TrimSpace(stderr))
}

func gitHubResponse(status int, headers map[string]string) *http.Response {
	response := &http.Response{StatusCode: status, Header: make(http.Header, len(headers))}
	for name, value := range headers {
		response.Header.Set(name, value)
	}
	return response
}

const githubOrigin = "https://github.com"

func (g *Guard) lsRemoteOrigin() string {
	if g.opts.LsRemoteOrigin != "" {
		return g.opts.LsRemoteOrigin
	}
	return githubOrigin
}

func (g *Guard) lsRemote(ctx context.Context, origin, slug string) (Visibility, error) {
	url := origin + "/" + slug + ".git"
	c, removeHome, err := anonymousGit(url, "ls-remote", url, "HEAD")
	if err != nil {
		return "", fmt.Errorf("the empty home for git ls-remote could not be made: %w", err)
	}
	defer removeHome()
	ctx, cancel := context.WithTimeout(ctx, ownBound(g.lsRemoteBound, &lsRemoteBound))
	defer cancel()
	status, printed, err := g.run(ctx, c)
	if err != nil {
		return "", procgroup.Said(err, printed)
	}
	if status != 0 {
		return "", fmt.Errorf("git ls-remote of %s exited %d: %s", shownText(slug), status, strings.TrimSpace(printed))
	}
	return Public, nil
}

func anonymousGit(url string, args ...string) (child, func(), error) {
	home, err := os.MkdirTemp("", "legion-anonymous-git-")
	if err != nil {
		return child{}, nil, err
	}
	resets := []string{
		"-c", "credential.helper=",
		"-c", "http.extraHeader=", "-c", "http." + url + ".extraHeader=", "-c", "http." + url + "//.extraHeader=",
		"-c", "http.proactiveAuth=none", "-c", "http." + url + "//.proactiveAuth=none",
	}
	return child{
		argv:    gitArgv(append(resets, args...)...),
		dir:     "/",
		inherit: func([]string) func(name, value string) bool { return lsRemoteInherits },
		env:     slices.Concat([]string{"HOME=" + home}, readsNoConfigFile, []string{"LC_ALL=C"}),
	}, func() { _ = os.RemoveAll(home) }, nil
}

var lsRemoteBound = rateLimitWaitBound

func init() {
	programbound.Register(&lsRemoteBound)
}

func lsRemoteInherits(name, _ string) bool {
	switch name {
	case "GIT_ALLOW_PROTOCOL", "GIT_SSL_CAINFO", "GIT_SSL_CAPATH":
		return true
	case "HOME", "NETRC", "USERPROFILE":
		return false
	}
	return !strings.HasPrefix(name, "GIT_")
}

type rateLimitError struct {
	secondary bool
	reset     time.Time
	retry     time.Duration
}

func (e *rateLimitError) Error() string {
	switch {
	case e.secondary && e.retry > 0:
		return fmt.Sprintf("GitHub's secondary rate limit refused the read and asks for a wait of %d s", wholeSeconds(e.retry))
	case e.secondary:
		return "GitHub's secondary rate limit refused the read"
	case e.reset.IsZero():
		return "the installation's rate limit is spent and GitHub gave no reset time"
	default:
		return fmt.Sprintf("the installation's rate limit is spent until %s UTC", e.reset.UTC().Format(time.RFC3339))
	}
}

func rateLimitFrom(printed string) *rateLimitError {
	status, headers := responseHeaders(printed)
	var body struct {
		Message string `json:"message"`
	}
	_ = json.NewDecoder(strings.NewReader(visibilityBody(printed))).Decode(&body)
	limited, budget := githubrest.Limit(gitHubResponse(status, headers), []byte(body.Message))
	switch {
	case !limited:
		return nil
	case budget == githubrest.BudgetSecondary:
		seconds, _ := strconv.Atoi(headers["retry-after"])
		return &rateLimitError{secondary: true, retry: time.Duration(max(seconds, 0)) * time.Second}
	}
	if reset, _ := strconv.ParseInt(headers["x-ratelimit-reset"], 10, 64); reset != 0 {
		return &rateLimitError{reset: time.Unix(reset, 0).UTC()}
	}
	return &rateLimitError{}
}

func statusLine(printed string) (line string, rest []string, ok bool) {
	lines := strings.Split(strings.ReplaceAll(printed, "\r\n", "\n"), "\n")
	for i := range lines {
		if strings.HasPrefix(lines[i], "HTTP/") {
			return strings.TrimSpace(lines[i]), lines[i+1:], true
		}
	}
	return "", nil, false
}

func responseHeaders(printed string) (int, map[string]string) {
	line, rest, ok := statusLine(printed)
	if !ok {
		return 0, map[string]string{}
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0, nil
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, nil
	}
	headers := map[string]string{}
	for _, line := range rest {
		if line == "" {
			break
		}
		name, value, found := strings.Cut(line, ":")
		if found {
			headers[strings.ToLower(strings.TrimSpace(name))] = strings.TrimSpace(value)
		}
	}
	return status, headers
}

func visibilityBody(printed string) string {
	if _, rest, ok := statusLine(printed); ok {
		for i, line := range rest {
			if line == "" {
				return strings.Join(rest[i+1:], "\n")
			}
		}
	}
	return printed
}

// RepoFromURL is the "owner/name" a git remote URL names on github.com, and "" for a URL that
// names no repository there: another host, a local path, a remote an alias stands for. A caller
// that cannot name the destination gets a scan it may not have needed, never a scan it needed and
// did not get (Guard.scanThrough).
//
// A URL whose two names are no repository GitHub serves names none here either: the guard reads
// no visibility for a slug ghrepo.Parse refuses (Guard.scanThrough), so a URL that answered one
// would refuse the push over its remote's spelling rather than scan it. Answering "" scans the
// push instead, which is this function's own fail-closed direction.
func RepoFromURL(url string) string {
	rest, ok := afterHost(url)
	if !ok {
		return ""
	}
	rest = strings.TrimPrefix(rest, "/")
	rest = strings.TrimSuffix(rest, "/")
	rest = strings.TrimSuffix(rest, ".git")
	repo, err := ghrepo.Parse("", rest)
	if err != nil {
		return ""
	}
	return repo.String()
}

func afterHost(url string) (string, bool) {
	scheme, host, path, ok := SplitRemoteURL(url)
	if !ok || (scheme != "" && !gitSchemes[strings.ToLower(scheme)]) {
		return "", false
	}
	return path, IsGitHub(host)
}

// SplitRemoteURL cuts a git remote URL into its scheme, its host and its path, and reports whether
// url is in either of the two forms git reaches a host with. One is `<scheme>://<authority>/<path>`
// with a scheme that is not empty: its authority ends at the first "/", "?" or "#" after the
// scheme, as git's credential code (`strcspn(cp, "/?#")`) and curl end it, and a URL whose
// authority ends at a "?" or a "#" names no repository path, so it is neither form. The other is
// scp syntax, `<host>:<path>`, whose ":" comes before any "/", which is how git tells it from a
// local path; its scheme is empty. The host is the authority less the user before its last "@",
// and a port stays on it. Each caller holds the scheme to its own rule.
func SplitRemoteURL(url string) (scheme, host, path string, ok bool) {
	if before, rest, found := strings.Cut(url, "://"); found {
		end := strings.IndexAny(rest, "/?#")
		if before == "" || end < 0 || rest[end] != '/' {
			return "", "", "", false
		}
		scheme, host, path = before, rest[:end], rest[end+1:]
	} else {
		host, path, found = strings.Cut(url, ":")
		if !found || strings.Contains(host, "/") {
			return "", "", "", false
		}
	}
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	return scheme, host, path, true
}

var gitSchemes = map[string]bool{"https": true, "http": true, "ssh": true, "git": true, "git+ssh": true, "ssh+git": true}

// IsGitHub is whether host, a URL's host as SplitRemoteURL cuts it, is github.com, port and case
// aside.
func IsGitHub(host string) bool {
	if portless, _, ok := strings.Cut(host, ":"); ok {
		host = portless
	}
	return strings.EqualFold(host, "github.com")
}
