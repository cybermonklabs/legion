package leakguardtest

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
//     The CLI, tmux and pre-push fixtures that Bazel builds share the x_defs
//     in cmd/legion/BUILD.bazel. Keep those literals in sync with these constants.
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
// The same Bazel x_defs set this value for the three standalone test fixtures.
const NoGitHub = "file:///nonexistent/legion-test-names-no-github"

// NoNetworkLinked links NoCurl as the guards' curl and NoGitHub as their anonymous Git origin in a test's built `legion`.
// It sets cmd/legion's leakguardCurl and leakguardLsRemoteOrigin, which are empty in other builds.
// It does not configure the separate TLS-timeout recorder.
//
// Pass it as `go build -ldflags <NoNetworkLinked>`.
// The linker uses only the last -ldflags, so other linked values must share that flag.
// cmd/legion's TestEveryLegionATestBuildsLinksNoNetworkOrReachesNoGuardRead walks this module's tests for builds of `legion` that lack it.
const NoNetworkLinked = "-X main.leakguardCurl=" + NoCurl + " -X main.leakguardLsRemoteOrigin=" + NoGitHub
