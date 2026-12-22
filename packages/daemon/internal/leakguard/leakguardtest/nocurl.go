package leakguardtest

import "strings"

// NoCurl is the curl path of a test's leak guard unless the test names a stand-in.
// The path has no file, so the guard starts no curl: it refuses a read through curl as one it
// cannot make, names this path and continues without curl.
// The visibility read checks the path before it reads a token for curl; another caller, such as
// the fork parent's read (leakguard's Guard.publicParentURL), can read a token before it finds
// no curl.
//
// A failed or bounded REST read through a stand-in gh can otherwise run /usr/bin/curl with a fixture token.
// That curl sends the token to api.github.com, whose answer would then decide the test.
//
// Two kinds of `legion` use this path:
//   - cmd/legion's test binary sets it in TestMain, for its own guards and each run as `legion`.
//     A test names a stand-in with LEGION_CMD_TEST_CURL, or with leakguardCurl in that process.
//   - A `legion` that a test builds links it with NoNetworkLinked.
//     That binary has no other way to receive a stand-in.
//     A test that needs a curl read builds a binary of its own.
//     The `legion` that Bazel builds for the tmux runtime's real-tmux tests
//     (//packages/daemon/cmd/legion:legion_test_nonetwork) writes this path in its x_defs, since
//     Bazel cannot read this constant: a change here changes that target too.
const NoCurl = "/nonexistent/legion-test-names-no-curl"

// NoGitHub is the origin of a test guard's Git reads with no credential (leakguard.Options.LsRemoteOrigin).
// It is a file URL for a nonexistent directory.
// The visibility read runs `git ls-remote <origin>/<owner>/<name>.git HEAD`.
// The fork parent's reads use `<origin>/<owner>/<name>.git` too.
// Each read runs the first git on PATH.
//
// A test puts its stand-in git first on PATH to answer such reads, whatever their URL.
// The real git refuses this URL immediately with "does not appear to be a git repository".
// The guard then refuses the read without asking github.com.
// With the ordinary origin and no stand-in git, GitHub's answer would decide the test.
// cmd/legion's TestMain sets this origin, and NoNetworkLinked links it into a built `legion`.
// The Bazel target that NoCurl's doc names writes it in its x_defs too.
const NoGitHub = "file:///nonexistent/legion-test-names-no-github"

// NoNetworkLinked links NoCurl as the guards' curl and NoGitHub as their anonymous Git origin in a test's built `legion`.
// It sets cmd/legion's leakguardCurl and leakguardLsRemoteOrigin, which are empty in other builds.
// It does not configure the separate TLS-timeout recorder.
//
// Pass it as `go build -ldflags <NoNetworkLinked>`.
// The linker uses only the last -ldflags, so other linked values must share that flag.
// cmd/legion's TestEveryLegionATestBuildsLinksNoNetworkOrReachesNoGuardRead walks this module's tests for builds of `legion` that lack it.
const NoNetworkLinked = "-X main.leakguardCurl=" + NoCurl + " -X main.leakguardLsRemoteOrigin=" + NoGitHub

// LegionLinkFlags is the -X flags that cmd/legion's tests and the push step's
// harness in internal/leakguard (buildKit) link into each `legion` they build to run: NoNetworkLinked,
// NoCurl as the curl of its record of a TLS handshake timeout (tlsTimeoutCurl) and stamps as that
// record's stamps directory (tlsTimeoutStampDir), so no record probes a host or keeps a stamp of
// the machine's; roleState as its role state volume (ghRoleStateBase), so it reaches no state of
// the pod's; list as its trusted list (prepushRepositoriesFile) and check as its push step
// (prepushCheckPath), so it reads no list and runs no push step of the pod's; and deadline, the
// building test binary's deadline in RFC 3339 (programbound's linkedDeadline), with span, the span
// of each wait under it as a time.ParseDuration text (programbound's linkedSpan), so each bound the
// built binary sets on a program it starts ends at the span from its start, or at what is left of
// the deadline where that comes first; it links neither where deadline is empty. Callers pass their
// linked values as arguments.
// Each -X assignment is one argument under Go's quoted.Split grammar. Whitespace-free
// assignments need no quoting; quotes inside them and all backslashes are literal.
func LegionLinkFlags(roleState, stamps, list, check, deadline, span string) string {
	flags := NoNetworkLinked + " -X " + quoteLinkerAssignment("main.ghRoleStateBase="+roleState) +
		" -X main.tlsTimeoutCurl=" + NoCurl + " -X " + quoteLinkerAssignment("main.tlsTimeoutStampDir="+stamps) +
		" -X " + quoteLinkerAssignment("main.prepushRepositoriesFile="+list) + " -X " + quoteLinkerAssignment("main.prepushCheckPath="+check)
	if deadline != "" {
		flags += " -X " + quoteLinkerAssignment("github.com/sjawhar/legion/daemon/internal/programbound.linkedDeadline="+deadline) +
			" -X " + quoteLinkerAssignment("github.com/sjawhar/legion/daemon/internal/programbound.linkedSpan="+span)
	}
	return flags
}

// quoteLinkerAssignment quotes one complete name=value argument for Go's quoted.Split.
// A whitespace-free assignment starts with its name, so quotes in the value are literal.
// Quoted arguments have no escapes, so one quote delimiter must be absent.
func quoteLinkerAssignment(assignment string) string {
	if !strings.ContainsAny(assignment, " \t\n\r") {
		return assignment
	}
	if !strings.ContainsRune(assignment, '\'') {
		return "'" + assignment + "'"
	}
	if !strings.ContainsRune(assignment, '"') {
		return `"` + assignment + `"`
	}
	panic("LegionLinkFlags: cannot quote assignment with whitespace and both quote kinds: " + assignment)
}
