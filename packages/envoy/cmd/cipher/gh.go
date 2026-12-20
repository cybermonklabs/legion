// packages/envoy/cmd/cipher/gh.go
//
// agent-secrets gh: the one step between an agent session's gh and GitHub. The machine's own gh
// layer (the dotfiles shim on boxes and hosts, `legion gh` in pods) runs it with the real gh, and
// it runs that gh through cipher's airlock: under the placeholder of the session's one grant of the
// routed GitHub profiles the machine names (CIPHER_GH_PROFILES), held in the key dir and renewed
// before it ends, with the airlock as gh's HTTPS proxy. Cipher reads each request's repository and
// swaps the placeholder for the one secret whose policy serves it, so this step chooses no owner,
// no installation and no token, keeps no cache and no record, and has no direct path to GitHub.
// What it keeps: a token a caller set itself, the auth verbs as they are, git going to github.com
// directly with the machine's own credential, and knives' jj step (gh_jj.go).
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/procgroup"
)

const (
	// ghProfilesVar and ghTargetsVar are where a machine names, comma-separated, the routed GitHub
	// profiles its agent sessions' gh holds one grant of, and the targets that narrow it; --profiles
	// and --target, given, take their place.
	ghProfilesVar = "CIPHER_GH_PROFILES"
	ghTargetsVar  = "CIPHER_GH_TARGETS"
	// ghShimMarker in the first ghShimMarkerSpan bytes of a file marks the gh shim itself, which
	// --real-gh must never name: run as the real gh, it would run this step again.
	ghShimMarker     = "knives-gh-shim"
	ghShimMarkerSpan = 512
	// ghGrantLifetime is how long each held grant is asked to last, and ghRenewWithin how much of a
	// held grant may be left before a call asks for its successor: a watch started under the old
	// grant keeps its placeholder until that grant's own end, so a grant renewed with 4 hours left
	// outlives every watch shorter than that.
	ghGrantLifetime = 12 * time.Hour
	ghRenewWithin   = 4 * time.Hour
	// ghLiveReadEvery is how long a call trusts the last read that the broker holds the grant
	// live; a grant ended sooner is found by the first call after it.
	ghLiveReadEvery = time.Minute
	// ghSuccessorAskEvery is how long a call asks for no successor of a held grant after the
	// broker refused it one that ends later.
	ghSuccessorAskEvery = 5 * time.Minute
	// ghRetryPause is the pause before a read runs again after cipher refused its connection: the
	// front door routes a new connection away from a replica that has stopped taking them.
	ghRetryPause = time.Second
	// ghApprovalWait bounds the wait for a person's decision on a release that needs one, as the
	// exec form's --wait does by default.
	ghApprovalWait = 30 * time.Minute
	// ghReleaseReason is the reason each release of the held grant gives.
	ghReleaseReason = "agent-secrets gh: this session's gh reaches GitHub through cipher's airlock"
	// ghHeldDir is the directory under the key dir that holds each held release.
	ghHeldDir = "held"
	// ghStderrKept is how much of gh's stderr a call keeps to read a refused connection in.
	ghStderrKept = 64 << 10
	// ghDepthVar counts how many steps deep this call is, and ghDepthMost how deep it may go: a
	// --real-gh that runs the shim again re-enters the step, which at a terminal is an exec loop
	// with no end and otherwise a chain of parent processes. The marker check (isGhShim) catches
	// the shim itself; this catches a wrapper of it.
	ghDepthVar  = "CIPHER_GH_DEPTH"
	ghDepthMost = 8
)

// ghDirectHosts are added to gh's NO_PROXY: the hosts gh downloads from by a signed URL that
// carries no token, which need not go through cipher. github.com itself is never among them: Go's
// proxy choice, which gh's own is, reads a NO_PROXY entry github.com as that host and every name
// under it, api.github.com and uploads.github.com among them.
var ghDirectHosts = []string{"codeload.github.com", ".githubusercontent.com", ".blob.core.windows.net"}

// githubTokenPrefixes open the tokens GitHub issues that a caller hands gh: an App installation's
// (ghs_), a classic personal token (ghp_), an OAuth App's (gho_), an App's user token (ghu_) and a
// fine-grained personal token (github_pat_).
var githubTokenPrefixes = []string{"ghs_", "ghp_", "gho_", "ghu_", "github_pat_"}

// ghForwardedSignals are the signals the step hands on to gh while it waits for it.
var ghForwardedSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// ghReadSubcommands are the subcommands that only read, and whose second run after a refused
// connection repeats nothing: `download` is not among them, since a second run after some files
// were written fails on the directory the first left.
var ghReadSubcommands = []string{"view", "list", "status", "diff", "checks", "watch"}

// ghProfileName is the shape of a profile's name, which names the held release's file: no "/", and
// no "+", which joins the names there.
var ghProfileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func cmdGh(args []string, stdout, stderr io.Writer) int {
	sep := slices.Index(args, "--")
	flagArgs := args
	if sep >= 0 {
		flagArgs = args[:sep]
	}
	flags := newFlagSet("gh", stderr)
	profilesFlag := flags.String("profiles", "", "the routed GitHub profiles to hold one grant of, comma-separated (default "+ghProfilesVar+")")
	var targets []string
	flags.Func("target", "narrow the grant to ACCOUNT, or ACCOUNT/REPOSITORY (repeatable; default "+ghTargetsVar+", comma-separated)", func(target string) error {
		targets = append(targets, target)
		return nil
	})
	realGh := flags.String("real-gh", "", "the gh to run")
	ghPath := flags.String("gh-path", "", "what gh's own git runs for its credential (GH_PATH)")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if sep < 0 {
		fmt.Fprintln(stderr, "agent-secrets gh: gh's arguments go after --; nothing ran")
		return exitUsageError
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "agent-secrets gh: %s\n", unexpectedArgument)
		return exitUsageError
	}
	if *realGh == "" || *ghPath == "" {
		fmt.Fprintln(stderr, "agent-secrets gh: --real-gh and --gh-path are both required; nothing ran")
		return exitUsageError
	}
	// The marker is read in the file that will run: a bare name is the first of it on PATH, which on
	// an agent machine is the shim itself.
	resolved, err := ghPathOf(*realGh)
	if err != nil {
		return ghCannotRun(stderr, err)
	}
	if isGhShim(resolved) {
		fmt.Fprintf(stderr, "agent-secrets gh: --real-gh names a file whose first %d bytes hold %s, the gh shim's own marker, not the real gh; nothing ran\n", ghShimMarkerSpan, ghShimMarker)
		return exitUsageError
	}
	// git that gh starts asks --gh-path for its credential, and the step answers quit=1 there
	// under a placeholder. A --gh-path that is the real gh answers the placeholder itself, which
	// git then sends to github.com, so the two must be different files.
	if sameGhFile(resolved, *ghPath) {
		fmt.Fprintln(stderr, "agent-secrets gh: --gh-path and --real-gh name one file, so git that gh starts would get this call's placeholder from the real gh; nothing ran: --gh-path is the machine's gh shim")
		return exitUsageError
	}
	words, environ := args[sep+1:], os.Environ()
	depth, deep := ghDepth(environ)
	if deep {
		fmt.Fprintf(stderr, "agent-secrets gh: this call is %d steps deep (%s), so a gh of this machine runs the step again; nothing ran: --real-gh names the real gh, never a wrapper of the shim\n", depth, ghDepthVar)
		return exitUsageError
	}
	environ = ghEnviron(environ, map[string]string{ghDepthVar: strconv.Itoa(depth + 1)})
	if len(words) > 0 && words[0] == "auth" {
		return ghAuth(*realGh, words, environ, stdout, stderr)
	}
	jj, ok := jjStep(words, stderr)
	if !ok {
		return 1
	}
	invocation, err := ghInvocation()
	if err != nil {
		ghNothingRan(stderr, err)
		return 1
	}
	var env []string
	switch variable, token := callersToken(environ); {
	case token != "" && airlockPlaceholder(environ, token):
		env = withCallerOnProxy(environ, token, invocation)
	case token != "" && githubToken(token):
		// A token of GitHub's the caller set itself names the identity the call runs as: never
		// replaced.
		env = environ
	case token != "":
		// Neither shape says whose call this is, so none is chosen for it.
		fmt.Fprintf(stderr, "agent-secrets gh: %s holds neither the placeholder of the airlock proxy HTTPS_PROXY names nor a GitHub token (%s); nothing ran: unset it to run under this session's grant\n",
			variable, strings.Join(githubTokenPrefixes, ", "))
		return exitUsageError
	default:
		if *profilesFlag == "" {
			*profilesFlag = os.Getenv(ghProfilesVar)
		}
		if len(targets) == 0 {
			targets = splitList(os.Getenv(ghTargetsVar))
		}
		held, end := holdGhGrant(splitList(*profilesFlag), targets, stderr)
		switch end {
		case ghHeld:
		case ghUsage:
			return exitUsageError
		case ghPending:
			return exitPending
		case ghDenied:
			return exitDenied
		default:
			return 1
		}
		if env, err = heldGhEnviron(environ, held, *ghPath, invocation, stderr); err != nil {
			ghNothingRan(stderr, err)
			return 1
		}
	}
	return runGh(*realGh, jj.args, jj.environ(env), stdout, stderr)
}

// splitList is a comma-separated list's entries, each trimmed, the empty ones left out.
func splitList(list string) []string {
	var entries []string
	for entry := range strings.SplitSeq(list, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

// ghNothingRan prints err as the step's refusal: gh did not run.
func ghNothingRan(stderr io.Writer, err error) {
	fmt.Fprintf(stderr, "agent-secrets gh: %v; nothing ran\n", err)
}

// isGhShim reports whether the first ghShimMarkerSpan bytes of the file at path hold ghShimMarker.
// A file it cannot read is not the shim: the shim is a script, which is read to run.
func isGhShim(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, ghShimMarkerSpan)
	n, _ := io.ReadFull(f, head)
	return bytes.Contains(head[:n], []byte(ghShimMarker))
}

// sameGhFile reports whether realGh, the path the real gh runs from, and ghPath name one file:
// the same path, or two names of one file (os.SameFile, which reads a link to its target). A
// --gh-path this process cannot read is not that file, since the one it must not be, the real
// gh, is a file this process just read.
func sameGhFile(realGh, ghPath string) bool {
	real, err := os.Stat(realGh)
	if err != nil {
		return false
	}
	shim, err := os.Stat(ghPath)
	if err != nil {
		return false
	}
	return os.SameFile(real, shim)
}

// ghDepth is how many steps this call is below the first (ghDepthVar in environ, 0 where it names
// none or no whole number), and whether that is already ghDepthMost or more.
func ghDepth(environ []string) (int, bool) {
	depth, err := strconv.Atoi(envValue(environ, ghDepthVar))
	if err != nil || depth < 0 {
		depth = 0
	}
	return depth, depth >= ghDepthMost
}

// helperSessionID names the session this process is in, for a call whose signer is the machine's
// agent-secrets-helper: the enrollment id the helper's sign answer names for it. The helper holds
// each session's key and resolves the session from the caller's pid, so this is the one source
// that tells one helper session from another. A call that learns no enrollment is refused, since
// the held release is one session's: the helper's own refusal is passed on as it gave it (a session
// still enrolling or refused enrollment answers NOT_ENROLLED with its reason), and only an OK
// answer that names no enrollment, a helper from before this release, is told to restart it.
func helperSessionID() (string, error) {
	answer := probeHelper(clock.Real())
	switch {
	case !answer.answered():
		return "", fmt.Errorf("ask the agent-secrets-helper at %s which session this process is in: %w", answer.sock, cmp.Or(answer.err, errors.New("its socket is gone")))
	case answer.resp.EnrollmentID != "":
		return answer.resp.EnrollmentID, nil
	case !answer.resp.OK:
		return "", fmt.Errorf("the agent-secrets-helper at %s does not sign for this session now: %w", answer.sock, helperRefusal(answer.resp))
	}
	return "", fmt.Errorf("the agent-secrets-helper at %s signed for this session but named no enrollment; restart the helper so it runs this release", answer.sock)
}

// ghInvocation is a new invocation's word for the proxy's user: 16 random hex digits.
func ghInvocation() (string, error) {
	word := make([]byte, 8)
	if _, err := rand.Read(word); err != nil {
		return "", fmt.Errorf("draw this call's invocation word: %w", err)
	}
	return hex.EncodeToString(word), nil
}

// callersToken is the token the caller set for gh, as gh reads it, with its variable: GH_TOKEN,
// else GITHUB_TOKEN; "" where neither holds one.
func callersToken(environ []string) (variable, token string) {
	for _, variable := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := envValue(environ, variable); token != "" {
			return variable, token
		}
	}
	return "", ""
}

// githubToken reports whether token has the shape of a token GitHub issues (githubTokenPrefixes).
func githubToken(token string) bool {
	return slices.ContainsFunc(githubTokenPrefixes, func(prefix string) bool { return strings.HasPrefix(token, prefix) })
}

// ghProxyOf is the proxy gh's Go transport takes from environ: HTTPS_PROXY, else https_proxy.
func ghProxyOf(environ []string) string {
	if proxy := envValue(environ, "HTTPS_PROXY"); proxy != "" {
		return proxy
	}
	return envValue(environ, "https_proxy")
}

// airlockPlaceholder reports whether token is the placeholder of an airlock run the caller is in:
// the proxy gh takes from environ is the airlock's (cipheraddr.NamesAirlockProxy) and its password
// is token.
func airlockPlaceholder(environ []string, token string) bool {
	return airlockPassword(ghProxyOf(environ)) == token
}

// airlockPassword is the password of proxy where proxy is an airlock proxy URL with one, else "".
func airlockPassword(proxy string) string {
	if !cipheraddr.NamesAirlockProxy(proxy) {
		return ""
	}
	parsed, err := url.Parse(proxy)
	if err != nil {
		return ""
	}
	password, _ := parsed.User.Password()
	return password
}

// ghAuth runs gh's auth verb words with the caller's environment as it is, but for `auth
// git-credential` under a placeholder: gh hands git the token gh holds, and git sends it to
// github.com directly, never through the airlock, so a placeholder there is a grant's proxy
// password sent to GitHub in Basic auth. A placeholder is the password of the airlock proxy the
// caller runs under (airlockPlaceholder), or a token in the broker's placeholder shape
// (cipheraddr.PlaceholderPrefix) whatever proxy is set. That call answers quit=1, which stops git
// asking any helper further, and exits 1.
func ghAuth(realGh string, words, environ []string, stdout, stderr io.Writer) int {
	if _, subcommand := ghCommandWords(words); subcommand == "git-credential" {
		if variable, token := callersToken(environ); token != "" && (airlockPlaceholder(environ, token) || strings.HasPrefix(token, cipheraddr.PlaceholderPrefix)) {
			drainCredentialRequest(os.Stdin)
			fmt.Fprintln(stdout, "quit=1")
			fmt.Fprintf(stderr, "agent-secrets gh: %s holds a placeholder of cipher's airlock, which git sends to github.com directly, so gh's git credential answers nothing\n", variable)
			return 1
		}
	}
	return execGh(realGh, words, environ, stderr)
}

// drainCredentialRequest reads git's credential request from in up to its blank line, as a helper
// does before it answers.
func drainCredentialRequest(in io.Reader) {
	lines := bufio.NewScanner(in)
	for lines.Scan() && lines.Text() != "" {
	}
}

// ghCommandWords is the command group and subcommand of gh's words: their first two words that
// are neither flags nor a flag's value (`gh -R acme/a pr view` is pr view), "" for one not there.
func ghCommandWords(words []string) (group, subcommand string) {
	var found []string
	skip := false
	for _, word := range ghBeforeTerminator(words) {
		switch {
		case skip:
			skip = false
		case strings.HasPrefix(word, "-"):
			skip = ghTakesValue(word)
		default:
			found = append(found, word)
		}
		if len(found) == 2 {
			break
		}
	}
	found = append(found, "", "")
	return found[0], found[1]
}

// ghReadOnly reports whether gh's words only read: an `api` call whose method is GET and that sends
// no field and no input, `gh status`, or a subcommand of ghReadSubcommands.
func ghReadOnly(words []string) bool {
	group, subcommand := ghCommandWords(words)
	switch {
	case group == "api":
		return ghAPIReadOnly(words)
	case group == "status" && subcommand == "":
		return true
	default:
		return slices.Contains(ghReadSubcommands, subcommand)
	}
}

// ghAPIReadOnly reports whether a `gh api` call's flags ask for GET alone: no --method or -X other
// than GET, and no -f, -F, --field, --raw-field or --input, each of which makes gh send a body
// (and POST, where no method is named).
func ghAPIReadOnly(words []string) bool {
	flags := ghBeforeTerminator(words)
	for i := 0; i < len(flags); i++ {
		flag := flags[i]
		var method string
		switch {
		case flag == "-X" || flag == "--method":
			if i+1 < len(flags) {
				i++
				method = flags[i]
			}
		case strings.HasPrefix(flag, "--method="):
			method = strings.TrimPrefix(flag, "--method=")
		case strings.HasPrefix(flag, "-X"):
			method = strings.TrimPrefix(strings.TrimPrefix(flag, "-X"), "=")
		case flag == "--field" || flag == "--raw-field" || flag == "--input",
			strings.HasPrefix(flag, "--field="), strings.HasPrefix(flag, "--raw-field="), strings.HasPrefix(flag, "--input="),
			strings.HasPrefix(flag, "-f"), strings.HasPrefix(flag, "-F"):
			return false
		default:
			if ghTakesValue(flag) {
				i++
			}
			continue
		}
		if !strings.EqualFold(method, http.MethodGet) {
			return false
		}
	}
	return true
}

// withCallerOnProxy is environ with the user of each proxy variable that names the airlock with
// token as its password replaced by the caller the proxy's line names (AirlockProxyUserFor), and
// nothing else changed.
func withCallerOnProxy(environ []string, token, invocation string) []string {
	set := map[string]string{}
	for _, variable := range []string{"HTTPS_PROXY", "https_proxy"} {
		proxy := envValue(environ, variable)
		if airlockPassword(proxy) != token {
			continue
		}
		parsed, err := url.Parse(proxy)
		if err != nil {
			continue
		}
		parsed.User = url.UserPassword(ghCaller(invocation), token)
		set[variable] = parsed.String()
	}
	return ghEnviron(environ, set)
}

// ghCaller is the proxy user of a call of invocation: this session (requestSessionID), this
// machine's host name and the invocation.
func ghCaller(invocation string) string {
	host, _ := os.Hostname()
	return cipheraddr.AirlockProxyUserFor(requestSessionID(), host, invocation)
}

// ghEnviron is environ with each variable of set holding its value, and without each of unset:
// every entry of a name either names is left out, and set's are appended in sorted order.
func ghEnviron(environ []string, set map[string]string, unset ...string) []string {
	env := make([]string, 0, len(environ)+len(set))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if _, ours := set[key]; ours || slices.Contains(unset, key) {
			continue
		}
		env = append(env, entry)
	}
	for _, key := range slices.Sorted(maps.Keys(set)) {
		env = append(env, key+"="+set[key])
	}
	return env
}

// heldRelease is the session's held grant of its routed GitHub profiles, as the key dir holds it
// (mode 0600: the placeholder is the grant's proxy password while the grant lives): the grant and
// its request, the placeholder, the airlock's proxy and the CA certificate the proxy's
// certificates chain to, its end, nil for one that ends with the session, what it is held for
// (the enrollment, the broker and the targets), the hosts it binds, the last read that the broker
// holds it live, and when a call last asked for its successor and got none, nil where none has. It
// holds nothing of one call's own: each call writes the trust bundle gh reads under its own runtime
// or temporary directory (heldGhEnviron), which the sessions that share the key dir need not share,
// and which a restart can empty while the key dir keeps the release.
type heldRelease struct {
	GrantID           string     `json:"grant_id"`
	RequestID         string     `json:"request_id"`
	Placeholder       string     `json:"placeholder"`
	ProxyURL          string     `json:"proxy_url"`
	CACertificate     string     `json:"ca_certificate"`
	ExpiresAt         *time.Time `json:"expires_at"`
	Enrollment        string     `json:"enrollment"`
	Broker            string     `json:"broker"`
	Targets           []string   `json:"targets"`
	Hosts             []string   `json:"hosts"`
	CheckedAt         time.Time  `json:"checked_at"`
	SuccessorMissedAt *time.Time `json:"successor_missed_at,omitempty"`
}

// heldFor is what a held release is held for: the session's own enrollment, which in helper mode
// the helper's sign answer names (helperSessionID), the SHA-256 of the broker's
// address, never the address, and the grant's targets. A grant is one enrollment's, and the
// airlock refuses a grant whose enrollment has ended, so a release of one enrollment is never
// another's to run under.
type heldFor struct {
	enrollment, broker string
	targets            []string
}

// serves reports whether h is held for what f is.
func (h heldRelease) serves(f heldFor) bool {
	return h.Enrollment == f.enrollment && h.Broker == f.broker && slices.Equal(h.Targets, f.targets)
}

// ended reports whether h's grant has ended at now.
func (h heldRelease) ended(now time.Time) bool {
	return h.ExpiresAt != nil && !now.Before(*h.ExpiresAt)
}

// complete reports whether h holds all that a call runs gh under: the grant and its request, the
// placeholder, the proxy, and the hosts the grant binds, without which NO_PROXY could keep a
// caller's entry that sends a GitHub host past the airlock. take writes no other release, and
// readHeld reads no other.
func (h heldRelease) complete() bool {
	return h.GrantID != "" && h.RequestID != "" && h.Placeholder != "" && h.ProxyURL != "" && len(h.Hosts) > 0
}

// until is when h's grant ends, as a line names it: its end in RFC 3339, or the end of the session
// for a grant that lasts as long.
func (h heldRelease) until() string {
	if h.ExpiresAt == nil {
		return "this session ends"
	}
	return h.ExpiresAt.UTC().Format(time.RFC3339)
}

// renewDue reports whether a call at now asks for a successor of h's grant: less than
// ghRenewWithin is left of it, and no call asked for one and got none in the last
// ghSuccessorAskEvery. Without that wait a broker that gives none (a policy capping the grant's
// lifetime, an outage, a successor waiting for a person) would be asked at every call.
func (h heldRelease) renewDue(now time.Time) bool {
	if h.ExpiresAt == nil || h.ExpiresAt.Sub(now) >= ghRenewWithin {
		return false
	}
	return h.SuccessorMissedAt == nil || now.Before(*h.SuccessorMissedAt) || now.Sub(*h.SuccessorMissedAt) >= ghSuccessorAskEvery
}

// fresh reports whether a call at now may run under h with no question to the broker: h serves f,
// its grant has not ended, a call does not ask for its successor, and the broker held it live less
// than ghLiveReadEvery ago.
func (h heldRelease) fresh(f heldFor, now time.Time) bool {
	return h.serves(f) && !h.ended(now) && !h.renewDue(now) && h.checked(now)
}

// checked reports whether the broker held h's grant live less than ghLiveReadEvery before now.
func (h heldRelease) checked(now time.Time) bool {
	return !now.Before(h.CheckedAt) && now.Sub(h.CheckedAt) < ghLiveReadEvery
}

// readHeld is the held release at path, false where there is none, or one that cannot be read or
// is not complete.
func readHeld(path string) (heldRelease, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return heldRelease{}, false
	}
	var held heldRelease
	if json.Unmarshal(data, &held) != nil || !held.complete() {
		return heldRelease{}, false
	}
	return held, true
}

// writeHeld writes held at path, renamed into place whole, mode 0600.
func writeHeld(path string, held heldRelease) error {
	data, err := json.Marshal(held)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("write the held release in %s: %w", ghDirName(ghHeldDir), err)
	}
	return nil
}

// ghDir is the directory leaf under the key dir (keyDir), made where it is not there, the key dir
// too, mode 0700, and refused unless this user alone holds it: it holds a grant's placeholder and
// the git gh runs.
func ghDir(leaf string) (string, error) {
	keys := keyDir()
	if err := os.Mkdir(keys, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("make %s: %w", keyDirName(), err)
	}
	dir := filepath.Join(keys, leaf)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("make %s: %w", ghDirName(leaf), err)
	}
	info, err := os.Lstat(dir)
	switch {
	case err != nil:
		return "", fmt.Errorf("read %s: %w", ghDirName(leaf), err)
	case !info.IsDir():
		return "", fmt.Errorf("%s is not a directory (a symbolic link is not one); remove it", ghDirName(leaf))
	case info.Mode().Perm()&0o077 != 0:
		return "", fmt.Errorf("%s is mode %04o, which lets other users read or replace what this session's gh runs with; run chmod 700 on it", ghDirName(leaf), info.Mode().Perm())
	}
	if uid, ok := fileOwner(info); ok && uid != os.Getuid() {
		return "", fmt.Errorf("%s is owned by uid %d, not this user (uid %d); remove it", ghDirName(leaf), uid, os.Getuid())
	}
	return dir, nil
}

// ghDirName is how a message names the directory leaf under the key dir: by the key dir's name
// (keyDirName), never its path.
func ghDirName(leaf string) string { return leaf + " in " + keyDirName() }

// ghHolder holds one session's grant of its routed GitHub profiles: the broker, the session's
// signer, the profiles and targets, what the release is held for and where, and where its lines
// go.
type ghHolder struct {
	ctx       context.Context
	c         *client
	signer    Signer
	names     []string
	locations []string
	serving   heldFor
	path      string
	src       func() source
	stderr    io.Writer
}

// ghEnd is how holding the session's grant ended: held, so gh runs, or refused for a reason
// cmdGh answers with its exit code. Its zero value is ghFailed, so an end no return set runs no
// gh.
type ghEnd int

const (
	ghFailed  ghEnd = iota // anything else stopped it: exit 1
	ghHeld                 // a grant is held: gh runs under it
	ghUsage                // the call or the release cannot be carried out as asked: exitUsageError
	ghPending              // a person has not decided within the wait: exitPending
	ghDenied               // the request was denied: exitDenied
)

// holdGhGrant is the held release a call of profiles and targets runs under. A call reads it from
// the key dir and asks the broker nothing while it is fresh. Otherwise it takes the release's
// flock, reads it again, which a call that held the flock before it may have just written, and,
// where it is this session's own, of this broker and these targets, and has not ended, reads at
// most once a ghLiveReadEvery that the grant is still among the caller's own live grants, and
// asks for a successor (--replaces) once less than ghRenewWithin is left; where there is none, it
// is another session's, another broker's or other targets', it has ended, or the caller no longer
// holds its grant, it releases a new grant. Any end but ghHeld means gh does not run: there is no
// direct path to GitHub.
func holdGhGrant(profiles, targets []string, stderr io.Writer) (heldRelease, ghEnd) {
	names := slices.Compact(slices.Sorted(slices.Values(profiles)))
	if len(names) == 0 {
		fmt.Fprintf(stderr, "agent-secrets gh: no GitHub profile to hold: give --profiles or set %s; nothing ran\n", ghProfilesVar)
		return heldRelease{}, ghUsage
	}
	for _, name := range names {
		if !ghProfileName.MatchString(name) {
			fmt.Fprintln(stderr, "agent-secrets gh: a profile name holds a character a profile's name does not (not printed); nothing ran")
			return heldRelease{}, ghUsage
		}
	}
	locations, err := record.TargetLocations(names, targets)
	if err != nil {
		ghNothingRan(stderr, err)
		return heldRelease{}, ghUsage
	}
	base, enrollment, signer, err := sessionContext(stderr)
	if err != nil {
		if sessionFailed(stderr, "agent-secrets gh", err) == exitUsageError {
			return heldRelease{}, ghUsage
		}
		return heldRelease{}, ghFailed
	}
	if enrollment == "" {
		// Helper mode: sessionContext names no enrollment (renew reads "" as that mode), and the
		// helper, which holds each session's key, names the session this process is in.
		if enrollment, err = helperSessionID(); err != nil {
			ghNothingRan(stderr, err)
			return heldRelease{}, ghFailed
		}
	}
	dir, err := ghDir(ghHeldDir)
	if err != nil {
		ghNothingRan(stderr, err)
		return heldRelease{}, ghFailed
	}
	c := newClient(base)
	ctx := context.Background()
	broker := sha256.Sum256([]byte(c.baseURL.Raw()))
	// One file per session and set of profiles: a machine's helper sessions share the key dir and
	// each holds a grant of its own enrollment, so one name for all of them would have each call
	// release again over the last one's file. The session is named by a hash of its enrollment,
	// which is no secret but is no part of a file name either.
	session := sha256.Sum256([]byte(enrollment))
	file := filepath.Join(dir, strings.Join(names, "+")+"."+hex.EncodeToString(session[:6]))
	h := &ghHolder{
		ctx: ctx, c: c, signer: signer, names: names, locations: locations, stderr: stderr,
		serving: heldFor{enrollment: enrollment, broker: hex.EncodeToString(broker[:]), targets: locations},
		path:    file + ".json",
		src:     sync.OnceValue(func() source { return c.source(ctx) }),
	}
	if held, found := readHeld(h.path); found && held.fresh(h.serving, time.Now()) {
		return held, ghHeld
	}
	unlock, err := lockGhHeld(file + ".lock")
	if err != nil {
		ghNothingRan(stderr, err)
		return heldRelease{}, ghFailed
	}
	defer unlock()
	return h.hold()
}

// hold is holdGhGrant's work under the flock.
func (h *ghHolder) hold() (heldRelease, ghEnd) {
	now := time.Now()
	held, found := readHeld(h.path)
	if !found || !held.serves(h.serving) || held.ended(now) {
		return h.release()
	}
	if !held.checked(now) {
		live, err := h.live(held)
		if err != nil {
			refuse(h.stderr, "agent-secrets gh", h.src(), err)
			return heldRelease{}, ghFailed
		}
		if !live {
			return h.release()
		}
		held.CheckedAt = now
		if err := writeHeld(h.path, held); err != nil {
			ghNothingRan(h.stderr, err)
			return heldRelease{}, ghFailed
		}
	}
	if held.renewDue(now) {
		return h.renew(held)
	}
	return held, ghHeld
}

// live reports whether the grant held is this session's own and still live: the broker lists it
// among the caller's own grants (GET /v1/enrollments/self). The request's own state is not the
// answer: a request reads granted while its grant's enrollment is dormant, and the airlock
// refuses every call under such a grant. An enrollment the broker no longer holds (403, 404,
// ENROLLMENT_NOT_LIVE) holds no grant.
func (h *ghHolder) live(held heldRelease) (bool, error) {
	self, _, err := h.c.Self(h.ctx, h.signer)
	var refused *apiError
	switch {
	case enrollmentNotLive(err):
		return false, nil
	case errors.As(err, &refused) && (refused.Status == http.StatusNotFound || refused.Status == http.StatusForbidden):
		return false, nil
	case err != nil:
		return false, err
	}
	return slices.ContainsFunc(self.Grants, func(g Grant) bool { return g.GrantID == held.GrantID }), nil
}

// renew asks for a successor of held's grant, of the same names, targets and lifetime, and holds
// it. A held grant the broker no longer holds (NOT_FOUND) is released anew. Where the broker gives
// no successor, held stays the call's, and the held release records when (successorMissed), so no
// call asks again for ghSuccessorAskEvery: the grant lasts until its session ends
// (GRANT_NEVER_ENDS) or ends after any successor would (SUCCESSOR_NOT_LATER), quietly; the ask
// failed, or its successor is not granted (one waiting for a person), with a line that says so.
func (h *ghHolder) renew(held heldRelease) (heldRelease, ghEnd) {
	lifetime := int(ghGrantLifetime / time.Second)
	result, _, err := h.c.CreateRequest(h.ctx, h.signer, h.names, ghReleaseReason, &lifetime, requestSessionID(), h.locations, &held.GrantID)
	var refused *apiError
	switch {
	case errors.As(err, &refused) && refused.Code == "NOT_FOUND":
		return h.release()
	case errors.As(err, &refused) && (refused.Code == "GRANT_NEVER_ENDS" || refused.Code == "SUCCESSOR_NOT_LATER"):
		return h.successorMissed(held)
	case err != nil:
		fmt.Fprintf(h.stderr, "agent-secrets gh: no successor of grant %s: %s; gh runs under it until %s\n",
			idWords(h.c.baseURL, held.GrantID), refusalText(h.src(), err), held.until())
		return h.successorMissed(held)
	}
	if err := grantedLifetime(h.ctx, h.c, h.signer, result, &lifetime); err != nil {
		fmt.Fprintf(h.stderr, "agent-secrets gh: no successor of grant %s: %s; gh runs under it until %s\n",
			idWords(h.c.baseURL, held.GrantID), refusalText(h.src(), err), held.until())
		return h.successorMissed(held)
	}
	if result.State != "granted" || result.GrantID == nil {
		fmt.Fprintf(h.stderr, "agent-secrets gh: the successor of grant %s is %s, not granted; gh runs under grant %s until %s\n",
			idWords(h.c.baseURL, held.GrantID), h.c.baseURL.Words(strconv.Quote(result.State)), idWords(h.c.baseURL, held.GrantID), held.until())
		return h.successorMissed(held)
	}
	return h.take(*result.GrantID, result.RequestID)
}

// successorMissed records in the held release that a call asked for held's successor now and got
// none, and runs gh under held.
func (h *ghHolder) successorMissed(held heldRelease) (heldRelease, ghEnd) {
	now := time.Now()
	held.SuccessorMissedAt = &now
	if err := writeHeld(h.path, held); err != nil {
		ghNothingRan(h.stderr, err)
		return heldRelease{}, ghFailed
	}
	return held, ghHeld
}

// release asks for a new grant of the profiles, or joins one pending for them, waits for its
// decision as the exec form does (askAndWait), and holds it.
func (h *ghHolder) release() (heldRelease, ghEnd) {
	lifetime := int(ghGrantLifetime / time.Second)
	got, end := askAndWait(h.ctx, h.c, h.signer, h.names, h.locations, ghReleaseReason, &lifetime, nil, ghApprovalWait, h.src, h.stderr)
	switch end {
	case askRefused:
		return heldRelease{}, ghFailed
	case askStillWaiting:
		return heldRelease{}, ghPending
	}
	switch got.state {
	case "granted":
	case "pending":
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s to %s is still waiting for approval; nothing ran. %s\n", got.shownID, h.src(), statusHint(h.c.baseURL, got.requestID))
		return heldRelease{}, ghPending
	case "denied":
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s to %s was denied%s\n", got.shownID, h.src(), deniedBecause(h.c.baseURL, got.detail))
		projectHint(h.stderr, got.detail)
		return heldRelease{}, ghDenied
	default:
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s to %s was %s; nothing ran\n", got.shownID, h.src(), h.c.baseURL.Words(strconv.Quote(got.state)))
		return heldRelease{}, ghFailed
	}
	if got.grantID == nil {
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s was granted but its grant from %s is no longer live; nothing ran\n", got.shownID, h.src())
		return heldRelease{}, ghFailed
	}
	return h.take(*got.grantID, got.requestID)
}

// take releases grantID's values and holds them: every profile must come behind the airlock, since
// gh is handed a placeholder and never a token, and the release must be complete, or no later call
// could read it and each would release the grant again.
func (h *ghHolder) take(grantID, requestID string) (heldRelease, ghEnd) {
	values, err := h.c.GrantValues(h.ctx, h.signer, grantID, releaseCall{Command: []string{"agent-secrets", "gh"}, Reason: ghReleaseReason})
	if err != nil {
		refuse(h.stderr, "agent-secrets gh", h.src(), err)
		return heldRelease{}, ghFailed
	}
	if len(h.locations) > 0 && !slices.Equal(values.Locations, h.locations) {
		fmt.Fprintf(h.stderr, "agent-secrets gh: %s released %s without its targets, as a broker from before --target does; nothing ran\n", h.src(), strings.Join(h.names, ", "))
		return heldRelease{}, ghUsage
	}
	var hosts []string
	for _, name := range h.names {
		held, behind := AirlockName{}, false
		if values.Airlock != nil {
			held, behind = values.Airlock.Names[name]
		}
		if !behind {
			fmt.Fprintf(h.stderr, "agent-secrets gh: the grant from %s released %s outside cipher's airlock, and gh is handed a placeholder, never a token; nothing ran\n", h.src(), name)
			return heldRelease{}, ghFailed
		}
		hosts = append(hosts, held.Hosts...)
	}
	if _, err := airlockProxyURL(values.Airlock); err != nil {
		ghNothingRan(h.stderr, err)
		return heldRelease{}, ghFailed
	}
	held := heldRelease{
		GrantID: grantID, RequestID: requestID, Placeholder: values.Airlock.ProxyPassword, ProxyURL: values.Airlock.ProxyURL,
		CACertificate: values.Airlock.CACertificate, ExpiresAt: values.ExpiresAt, Enrollment: h.serving.enrollment,
		Broker: h.serving.broker, Targets: h.serving.targets, Hosts: foldedHosts(hosts), CheckedAt: time.Now(),
	}
	if !held.complete() {
		fmt.Fprintf(h.stderr, "agent-secrets gh: the release of %s from %s names no grant, request, proxy password or bound host, which gh runs under; nothing ran\n", strings.Join(h.names, ", "), h.src())
		return heldRelease{}, ghFailed
	}
	if err := writeHeld(h.path, held); err != nil {
		ghNothingRan(h.stderr, err)
		return heldRelease{}, ghFailed
	}
	fmt.Fprintf(h.stderr, "agent-secrets gh: %s from %s held for this session's gh until %s\n", strings.Join(h.names, ", "), h.src(), held.until())
	return held, ghHeld
}

// heldGhEnviron is the environment gh runs with under held: the placeholder as GH_TOKEN; the airlock
// as HTTPS_PROXY and https_proxy, its user the call's caller (ghCaller); a trust bundle of held's CA
// certificate as SSL_CERT_FILE where the machine's own trust does not reach the proxy, written for
// this call as the exec form writes one (prepareProxyTrustForCommand), its lines on stderr; a
// NO_PROXY that keeps every bound host on the airlock (airlockNoProxy) and sends ghDirectHosts
// direct, in both spellings; ghPath as GH_PATH, which gh's own git runs for its credential; and
// git's own proxy for github.com set empty after the pairs the caller gave, so git goes to
// github.com directly with that credential. GITHUB_TOKEN, GH_ENTERPRISE_TOKEN, GH_HOST and
// ALL_PROXY, which would each send gh elsewhere, are taken away.
func heldGhEnviron(environ []string, held heldRelease, ghPath, invocation string, stderr io.Writer) ([]string, error) {
	proxy, err := url.Parse(held.ProxyURL)
	if err != nil || proxy.Host == "" {
		return nil, errors.New("the held release's proxy URL is no URL with a host; remove the held release in " + ghDirName(ghHeldDir))
	}
	proxy.User = url.UserPassword(ghCaller(invocation), held.Placeholder)
	files, err := prepareProxyTrustForCommand(environ, releasedEnv{}, &AirlockRelease{CACertificate: held.CACertificate}, held.GrantID, held.ExpiresAt, stderr)
	if err != nil {
		return nil, err
	}
	noProxy := airlockNoProxy(environ, &AirlockRelease{Names: map[string]AirlockName{"": {Hosts: held.Hosts}}})
	for _, host := range ghDirectHosts {
		if !slices.ContainsFunc(strings.Split(noProxy, ","), func(entry string) bool { return strings.EqualFold(entry, host) }) {
			noProxy = strings.TrimPrefix(noProxy+","+host, ",")
		}
	}
	set := map[string]string{
		"GH_TOKEN": held.Placeholder, "HTTPS_PROXY": proxy.String(), "https_proxy": proxy.String(),
		"NO_PROXY": noProxy, "no_proxy": noProxy, "GH_PATH": ghPath,
	}
	if files.bundle != "" {
		set["SSL_CERT_FILE"] = files.bundle
	}
	if git := readInheritedGitConfig(environ); git.takes && git.fits(1) {
		index := strconv.Itoa(git.count)
		set[gitConfigKeyPrefix+index], set[gitConfigValuePrefix+index] = "http.https://"+githubHost+"/.proxy", ""
		set[gitConfigCountVar] = strconv.Itoa(git.count + 1)
	}
	return ghEnviron(environ, set, "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GH_HOST", "ALL_PROXY", "all_proxy"), nil
}

// ghPathOf is realGh as exec runs it: a name with no "/" is looked up on PATH, as exec.Command does.
func ghPathOf(realGh string) (string, error) {
	if strings.Contains(realGh, "/") {
		return realGh, nil
	}
	return exec.LookPath(realGh)
}

// execGh runs the real gh in this process with words and env, as syscall.Exec does, and answers an
// exit code only where it could not (ghCannotRun).
func execGh(realGh string, words, env []string, stderr io.Writer) int {
	path, err := ghPathOf(realGh)
	if err == nil {
		err = syscall.Exec(path, append([]string{realGh}, words...), env)
	}
	return ghCannotRun(stderr, err)
}

// ghCannotRun says the real gh could not be started, and is the exit code for it: 127 where it is
// not there, else 126, as a shell answers.
func ghCannotRun(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "agent-secrets gh: run the real gh: %v\n", err)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
		return exitNotFound
	}
	return exitCannotRun
}

// atTerminal reports whether w is a file that is a terminal.
func atTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// runGh runs the real gh with words and env. Where stdout or stderr is a terminal it execs gh, which
// leaves no parent process. Otherwise it stays gh's parent (runGhChild), so that a read cipher
// refused before gh wrote anything can run once more.
func runGh(realGh string, words, env []string, stdout, stderr io.Writer) int {
	if atTerminal(stdout) || atTerminal(stderr) {
		return execGh(realGh, words, env, stderr)
	}
	path, err := ghPathOf(realGh)
	if err != nil {
		return ghCannotRun(stderr, err)
	}
	return runGhChild(path, realGh, words, env, ghReadOnly(words), stdout, stderr)
}

// runGhChild runs gh as a child for its whole life, handing it each signal of ghForwardedSignals
// this process gets, and answers gh's status (ghStatus). Where retry is set and gh failed, wrote
// nothing to stdout, and its stderr shows cipher refused or reset its connection (proxyconnect),
// it runs gh once more, after ghRetryPause, under the same invocation. A signal in that pause ends
// the call with the status a shell gives for it (signalExitCode).
func runGhChild(path, realGh string, words, env []string, retry bool, stdout, stderr io.Writer) int {
	signals := make(chan os.Signal, len(ghForwardedSignals))
	signal.Notify(signals, ghForwardedSignals...)
	defer signal.Stop(signals)
	// A write to a stdout or stderr its reader has closed answers an error rather than ending
	// this process; gh's own next write there ends gh, whose status this process answers.
	pipes := make(chan os.Signal, 1)
	signal.Notify(pipes, syscall.SIGPIPE)
	defer signal.Stop(pipes)
	for {
		out, errs := &ghStdout{w: stdout}, &ghStderr{w: stderr}
		state, err := runGhOnce(path, realGh, words, env, signals, out, errs)
		if err != nil {
			return ghCannotRun(stderr, err)
		}
		if !retry || state.Success() || out.wrote || !errs.refused() {
			return ghStatus(state)
		}
		retry = false
		fmt.Fprintln(stderr, "agent-secrets gh: cipher's airlock refused gh's connection before gh wrote anything, so this read runs once more")
		select {
		case sig := <-signals:
			return signalExitCode(sig)
		case <-time.After(ghRetryPause):
		}
	}
}

// runGhOnce runs gh once with this process's stdin, out and errs, handing it each signal of
// signals until it ends, and answers how it ended. It waits for gh's output no more than
// childWaitDelay once gh has ended, for a process gh left that holds it open. On Linux gh gets
// the parent-death signal (procgroup.EndWithParent), so a step killed outright, which forwards
// nothing, leaves no gh holding the grant's placeholder. The kernel sends that signal when the
// thread that started gh ends, not this process, so this runs on one OS thread from before gh
// starts until gh has been reaped, as runChild does: the Go runtime ends a thread only when a
// goroutine locked to it returns locked.
func runGhOnce(path, realGh string, words, env []string, signals <-chan os.Signal, out, errs io.Writer) (*os.ProcessState, error) {
	cmd := exec.Command(path, words...)
	cmd.Args[0] = realGh
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, out, errs
	cmd.WaitDelay = childWaitDelay
	procgroup.EndWithParent(cmd)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		for {
			select {
			case sig := <-signals:
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	_ = cmd.Wait()
	close(done)
	<-forwarded
	return cmd.ProcessState, nil
}

// ghStatus is the status the real gh ended with, as a shell reports it: its exit code, or 128+n
// where signal n ended it. agent-secrets gh exits with it, whatever it is: the error page says so,
// and cipher-refgen's checkExitCodes reads ghStatus's returns as gh's, not as codes of this CLI.
func ghStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// ghStdout is gh's stdout, written through to w, noting whether gh wrote anything.
type ghStdout struct {
	w     io.Writer
	wrote bool
}

func (o *ghStdout) Write(p []byte) (int, error) {
	o.wrote = o.wrote || len(p) > 0
	return o.w.Write(p)
}

// ghStderr is gh's stderr, written through to w, keeping its last ghStderrKept bytes to read a
// refused connection in.
type ghStderr struct {
	w    io.Writer
	tail []byte
}

func (e *ghStderr) Write(p []byte) (int, error) {
	e.tail = append(e.tail, p...)
	if over := len(e.tail) - ghStderrKept; over > 0 {
		e.tail = e.tail[over:]
	}
	return e.w.Write(p)
}

// refused reports whether gh's stderr says the proxy refused or reset its connection: Go's
// `proxyconnect` error, with the connection refused or reset.
func (e *ghStderr) refused() bool {
	return bytes.Contains(e.tail, []byte("proxyconnect")) &&
		(bytes.Contains(e.tail, []byte("connection refused")) || bytes.Contains(e.tail, []byte("connection reset")))
}
