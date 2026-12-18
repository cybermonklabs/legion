package leakguardtest

import "strings"

// NoCurl is the curl of every leak guard in a test's `legion`, unless the test names a stand-in: a
// path with no file. A guard that has no curl does not make its read through curl. It refuses that
// read as one it cannot make, names this path, runs no curl and reads no token for it. Then it goes
// on as a guard with no curl does. A `legion` that runs the system's /usr/bin/curl sends the read's
// token to api.github.com. That happens where the guard's REST read through a test's stand-in gh
// fails on its connection, or where the guard's own bound stops it, which a loaded machine could
// do before that bound took the test's deadline. GitHub's answer then decides the row.
//
// Two kinds of `legion` take it:
//   - cmd/legion's test binary, in its own process and in each run of it as `legion`, takes it in
//     its TestMain. A test there names a stand-in with LEGION_CMD_TEST_CURL, or with
//     leakguardCurl in that process.
//   - A `legion` that a test builds links it with NoCurlLinked. That binary has no other way to
//     learn of a stand-in, so a test that needs a curl read builds a binary of its own. The
//     `legion`s that Bazel builds for the tmux runtime's real-tmux tests
//     (//packages/daemon/internal/runtime/tmux:legion) and for cmd/legion's command-line rows
//     (//packages/daemon/cmd/legion:legion_linked) write this path in their x_defs, since Bazel
//     cannot read this constant: a change here changes those targets too.
const NoCurl = "/nonexistent/legion-test-names-no-curl"

// NoCurlLinked is the linker flag that sets NoCurl as the guards' curl of a `legion` that a test
// builds (cmd/legion's leakguardCurl, which is empty in every other build): `go build -ldflags
// <NoCurlLinked>`. The linker applies only the last -ldflags of a build, so a build that links
// other values passes them in the same -ldflags.
const NoCurlLinked = "-X main.leakguardCurl=" + NoCurl

// LegionLinkFlags is the -X flags that cmd/legion's tests and the push step's
// harness in internal/leakguard (buildKit) link into each `legion` they build to run: NoCurlLinked,
// NoCurl as the curl of its record of a TLS handshake timeout (tlsTimeoutCurl) and stamps as that
// record's stamps directory (tlsTimeoutStampDir), so no record probes a host or keeps a stamp of
// the machine's; roleState as its role state volume (ghRoleStateBase), so it reaches no state of
// the pod's; list as its trusted list (prepushRepositoriesFile) and check as its push step
// (prepushCheckPath), so it reads no list and runs no push step of the pod's; and deadline, the
// building test binary's deadline in RFC 3339 (programbound's linkedDeadline), so each bound the
// built binary sets on a program it starts takes what is left of it, none where deadline is
// empty: cmd/legion's tests pass none and link the variable that hands it on instead
// (programbound's linkedDeadlineEnv). Callers pass their linked values as arguments.
// Each -X assignment is one argument under Go's quoted.Split grammar. Whitespace-free
// assignments need no quoting; quotes inside them and all backslashes are literal.
func LegionLinkFlags(roleState, stamps, list, check, deadline string) string {
	flags := NoCurlLinked + " -X " + quoteLinkerAssignment("main.ghRoleStateBase="+roleState) +
		" -X main.tlsTimeoutCurl=" + NoCurl + " -X " + quoteLinkerAssignment("main.tlsTimeoutStampDir="+stamps) +
		" -X " + quoteLinkerAssignment("main.prepushRepositoriesFile="+list) + " -X " + quoteLinkerAssignment("main.prepushCheckPath="+check)
	if deadline != "" {
		flags += " -X " + quoteLinkerAssignment("github.com/sjawhar/legion/daemon/internal/programbound.linkedDeadline="+deadline)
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
