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
// directly with the machine's own credential, and knives' jj step (gh_jj.go). This file takes the
// call apart and builds gh's environment; the held grant is gh_held.go's, and running gh is
// gh_process.go's.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/clock"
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
