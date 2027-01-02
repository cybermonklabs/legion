# A test that starts jj or git inherits no pod's environment

A Legion issue pod hands every process its live workspace (`LEGION_WORKSPACE`), its git configuration (`GIT_CONFIG_*`), its GitHub credential, the deployment's own session store (`OMP_SESSION_SQL_DSN_FILE`, `OMP_SESSION_STORAGE`) and more.
A test that let git or jj inherit them read and pushed the pod's own work: the shim's rescue test, run with no `LEGION_WORKSPACE` of its own, pushed the pod's workspace to the real origin as `legion/WIDGETS-42-rescue-…` branches.

- A `packages/daemon` package whose tests run git or jj, as children or in-process through the code under test, calls `fixtureenv.MustGuard` in its `TestMain`, after any branch where the test binary runs as a helper child.
  MustGuard is Guard with a `TestMain`'s only answer to a failure: it prints it and ends the process with status 1.
  Guard unsets every `LEGION_*`, `GIT_*`, `JJ_*`, `GH_*`, `GITHUB_*` and `PUBLIC_LEAK_CHECK*` variable, `SSH_AUTH_SOCK` and `SSH_ASKPASS`, and the three names that place an Oh My Pi session (`OMP_SESSION_SQL_DSN_FILE`, `OMP_SESSION_STORAGE` and `OMP_SESSION_SQL_DSN`, which carries the same URL by value), keeping the tests' own inputs (`LEGION_TEST_*`, `LEGION_E2E*`, `LEGION_GO_JOB_ARTIFACTS`, `GITHUB_ACTIONS`, and the names the package passes) and the run's deadline (`LEGION_DEADLINE_END` and `LEGION_DEADLINE_BUDGET`), and sets `GIT_ALLOW_PROTOCOL=file`, which a repository's own `protocol.<name>.allow` cannot override.
  The `LEGION_GO_JOB_ARTIFACTS` and deadline exceptions are exact-name matches: `LEGION_GO_JOB_ARTIFACTS_EXTRA` and `LEGION_DEADLINE_END_EXTRA` are removed.
  `bazel/sh/deadline.sh` exports both deadline variables, and `fixtureenv_test` checks that Guard preserves the `LEGION_*` variables that `deadline.sh` exports.
  A child that inherits the process environment receives both variables when they are set.
  `testwait.Run` uses `LEGION_DEADLINE_END` to cap the Go test alarm in a test binary that calls it ([What a test's deadline does when it passes](bazel-test-deadlines.md)).
  Guard still unsets `LEGION_ACTION_DEADLINE_MS`: rules_go's test main reads that stamp before `TestMain` starts and keeps the end it read.
  The session store a pod names holds the conversation of every agent of the deployment, so a test that opened it would read and write what those agents are reading and writing.
  Code under test that names its own transport, as provisioning's `GIT_ALLOW_PROTOCOL=https` does, still uses it.
  Guard also takes off the process's `PATH` every directory whose `git` is the image's git wrapper (`/opt/legion/bin/git`, or a link to it), which leads a pod's `PATH` and is on no `PATH` of CI.
  That directory's jj refuses a push whose git is any other, and its gh runs `legion gh`, so in a pod a fixture would meet that jj and that gh, and on CI it meets neither.
  It is the process's `PATH` that matters, because `exec.Command` and `exec.LookPath` look a bare name up on it whatever `PATH` the command's `Env` holds.
  Guard does the same under the `e2e` build tag, whose untagged tests are the same fixtures.
  A live proof of that build, which reaches a real cluster and GitHub on purpose, calls `fixtureenv.Live(t)` first in its entry point: that gives the test the process's own values back of everything Guard took out or set, until the test ends.

- A machine's `PATH` can lead with wrappers of git or jj that are not Legion's: a mise shim, which finds its version under the caller's `HOME` and none under a test's, and a person's own shim, which checks every commit against a list it decrypts with that `HOME`'s keys.
  A fixture runs git and jj under a home of the test's, and so does the code under test, which looks each up by name on the process's `PATH`, so on such a machine every bundle test of `packages/daemon/internal/launcher` failed at its setup.
  So Guard also puts first on `PATH` a directory of links to the git and jj that the `PATH`'s own git and jj run, each read from the running program (`/proc/<pid>/exe` of the parent of a shell it starts) under the process's own `HOME`, so neither a fixture nor the code under test meets the wrapper.
  The directory sits in the user's cache (`legion-fixtureenv/<hash of the two programs>`), shared by every test binary that reads the same two programs; a git or jj on `PATH` that cannot be read that way fails the `TestMain`, naming it, and off Linux, which alone has that `/proc`, Guard leaves `PATH`'s git and jj as they are.

- A fixture command runs under `fixtureenv.Isolated(home)`: the variables Guard unsets and the deadline variables dropped, a home of the test's with its config and state homes (`XDG_CONFIG_HOME`, `XDG_STATE_HOME`) under it, and an identity.
  The state home is the test's because `legion gh` keeps files there, and a test on the runner's would read files other tests kept.
  `legion gh` keeps its copies of gh's help in the role's own volume (`leakguard.RoleStateBase`), so `cmd/legion`'s `TestMain` points that place at a temporary directory, and a test that runs `legion gh` as a child gives it a directory of its own (`LEGION_TEST_ROLE_STATE`): no test reaches a pod's live `/var/run/legion/state`.
  A guard told a manifest digest runs the shared check from a copy under the role's private directory (`leakguard.PrivateCopyBase`), or under `/tmp` where that directory is absent, and the worker image makes that directory as root.
  A call that only verifies the check against the digest, as `legion gh --version` does, makes no copy.
  A `gh` call that sends files keeps them under the same private directory, or under `/tmp` where it is absent, even when the guard was told no digest, once it has a check to run.
  So a `leakguard` test whose guard runs the check or keeps files sets `Options.PrivateCopyBase`, and a test that runs `legion gh` as a child gives it a copy base of its own (`LEGION_TEST_PRIVATE_COPY`).
  A package whose code under test reads the process's home sets `fixtureenv.Home` on the process and gives its fixtures that same home (`packages/daemon/internal/workspace`'s `setupEnvironment`).
  Isolated drops test inputs and deadline variables, so a fixture that needs either appends them to the returned environment.
