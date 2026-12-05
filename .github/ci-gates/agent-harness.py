# The agent-harness job: the tests and scripts that run the pinned agent hosts against model
# stand-ins of their own, a leg each. The job's steps are ci.yaml's own - its checkout, the
# composite action .github/actions/agent-harness, which holds every other step of each leg, and
# its ci-ok report. That action's first steps are the composite action .github/actions/ci-postgres,
# which starts its Postgres and reads its settings back (ci_job_reads.py's ci_postgres), and the
# composite action .github/actions/agent-harness/install, which writes the hosts into the job's
# environment - so the gate names ci.yaml and cites each step of an action through the action's
# file (ci_job_reads.py's action_step).
#
# pane-drivers' go test runs the three AGENT_HARNESS_PANE_TESTS by name and compiles the package
# they are in to do it, so this filter is that package's whole test closure, with what the //ci:
# lines of its test files declare. What the three read beyond it is declared here, keyed on their
# names: the `legion` live_agent_proof_test.go's buildProofLegion builds, and the two plugins its
# installProofPlugins packs (PACK_READS, as the plugin-pack gate declares them). The reads-check
# of .github/actions/go-test-events-upload holds each read the trace of the package's tests finds
# to the //ci: lines of its test files and to no gate's, so the test files name each such read
# too: live_agent_proof_test.go the contract script the pack runs, and step_models_live_test.go
# the plugins' sources. The other legs each run a script of scripts/e2e, read here whole: the
# script, the files of scripts/e2e/lib it sources, runs or starts under bun and what those load,
# the go builds it starts (packages/envoy/scripts/dev-stack.sh's among them), the claude-envoy
# build two of them run, and the pins each holds its hosts to.
#
# live-rig-smoke's script builds its driver, the same package's test binary under -tags e2e, so
# that Run is the package's test closure under the tag, with the //ci: lines of the files the tag
# compiles. The driver builds `legion` and packs the two plugins as the pane drivers do, and runs
# scripts/e2e/lib/process-tree.sh. The script's other go commands compile no file of this
# checkout: nats-server comes from the module proxy at lib/live-daemon-proof.sh's pin, and the
# listener and the grants program build in the two commits testenvoy/pinned.go names, fetched
# into the run's own repository. So what it reads of them is declared below, and no Run stands
# for them: pinned.go, whose pins it reads as text, and lib/live-rig-grants.go, which it copies
# into the grants commit's tree and runs there.
AGENT_HARNESS_CALL = at(AGENT_HARNESS_JOB, "./.github/actions/agent-harness", CI)
AGENT_HARNESS_SETUP = at(AGENT_HARNESS_JOB, "./.github/actions/agent-harness/install", AGENT_HARNESS_ACTION)
AGENT_HARNESS_PANES = at(AGENT_HARNESS_JOB, AGENT_HARNESS_PANE_STEP, AGENT_HARNESS_ACTION)
AGENT_HARNESS_PULL = at(AGENT_HARNESS_JOB, "Pull the NATS test container image", AGENT_HARNESS_ACTION)
CLEAN_STOP = at(AGENT_HARNESS_JOB, "The daemon's clean stop of a dead role's session", AGENT_HARNESS_ACTION)
DELIVERY = at(AGENT_HARNESS_JOB, "Every Envoy event reaches both sessions once", AGENT_HARNESS_ACTION)
DELIVERY_BASE = at(AGENT_HARNESS_JOB, "Fetch the base the rollout forms compare with", AGENT_HARNESS_ACTION)
CALLOUT = at(AGENT_HARNESS_JOB, "Each real host's plugin joins its own channel with its broker token",
             AGENT_HARNESS_ACTION)
LIVE_RIG = at(AGENT_HARNESS_JOB, "The live-proof rig boots and its parts work together", AGENT_HARNESS_ACTION)
CLEAN_STOP_SCRIPT = "scripts/e2e/clean-session-stop-tmux.sh"
DELIVERY_SCRIPT = "scripts/e2e/envoy-session-delivery.sh"
CALLOUT_SCRIPT = "scripts/e2e/nats-callout-sessions.sh"
LIVE_RIG_SCRIPT = "scripts/e2e/live-rig-smoke.sh"
LIVE_RIG_LIB = "scripts/e2e/lib/live-rig.sh"
LIVE_PROOF_LIB = "scripts/e2e/lib/live-daemon-proof.sh"
DEV_STACK = f"{ENVOY}/scripts/dev-stack.sh"
LIVE_HARNESS = f"{DAEMON}/{AGENT_HARNESS_PANE_PACKAGE}/live_agent_proof_test.go"
PACKS = ("`packages/daemon/internal/daemon/live_agent_proof_test.go#installProofPlugins`, which each pane driver "
         f"runs in {AGENT_HARNESS_PANES}, and the driver of {LIVE_RIG_SCRIPT} in {LIVE_RIG} too, packs "
         "packages/pi-envoy and packages/pi-legion with scripts/e2e/lib/pack-plugin.sh, whose `bun pm pack` runs "
         f"their prepack; {CLEAN_STOP_SCRIPT}, {DELIVERY_SCRIPT} and {CALLOUT_SCRIPT} pack them through it too")
CLAUDE_BUILD = (f"{DELIVERY_SCRIPT}, run by {DELIVERY}, and {CALLOUT_SCRIPT}, run by {CALLOUT}, build the "
                "claude-envoy plugin with `bun packages/claude-envoy/scripts/build.ts`, and the second its Codex "
                "plugin with --codex-out too (scripts/e2e/lib/codex-host.sh's codex_pack)")


def script_runs(script, step, builds):
    """A Run of each go build `script` starts, run by `step` of the action, which ci.yaml's step
    AGENT_HARNESS_CALL runs: (its line, the module, the package)."""
    return [script_run(script, text, f"run by {step}, which {AGENT_HARNESS_CALL} runs", module, [package],
                       mode="build")
            for text, module, package in builds]


def lib(name, why):
    return (f"scripts/e2e/lib/{name}", why)


GATE = gate("agent_harness", AGENT_HARNESS_JOB, workflow=CI, runs=[
    script_run(AGENT_HARNESS_ACTION, AGENT_HARNESS_PANE_SCRIPT,
               f"its step \"{AGENT_HARNESS_PANE_STEP}\", run by {AGENT_HARNESS_CALL}", DAEMON,
               [f"./{AGENT_HARNESS_PANE_PACKAGE}/"]),
    script_run(LIVE_HARNESS, 'build := exec.Command("go", "build", "-o", binary, "./cmd/legion")',
               "`packages/daemon/internal/daemon/live_agent_proof_test.go#buildProofLegion`, which each pane driver "
               f"runs in {AGENT_HARNESS_PANES}, and the driver of {LIVE_RIG_SCRIPT} in {LIVE_RIG}", DAEMON,
               [LEGION_BUILD], mode="build"),
    # live-rig-smoke's driver: the package's test binary under the tag its live proofs carry.
    script_run(LIVE_PROOF_LIB, 'go -C "$root/packages/daemon" test -c -tags e2e -o "$1" ./internal/daemon',
               f"build_daemon_driver, which {LIVE_RIG_LIB}'s driver check runs for {LIVE_RIG_SCRIPT}, run by "
               f"{LIVE_RIG}, which {AGENT_HARNESS_CALL} runs", DAEMON, ["./internal/daemon"], tags="e2e"),
    *script_runs(CLEAN_STOP_SCRIPT, CLEAN_STOP, [
        ('go -C "$root/packages/daemon" build -o "$work/bin/legion" ./cmd/legion', DAEMON, LEGION_BUILD),
        ('go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener', ENVOY, "./cmd/listener"),
        ('go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd', ENVOY,
         "./internal/testnats/cmd/natsd"),
    ]),
    *script_runs(DELIVERY_SCRIPT, DELIVERY, [
        ('go -C "$repo_root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd', ENVOY,
         "./internal/testnats/cmd/natsd"),
        ('go -C "$repo_root/packages/envoy" build -o "$work/bin/envoy-dispatch" ./cmd/dispatch', ENVOY, "./cmd/dispatch"),
        # $tree is this checkout in each form CI runs: --plugins-from and --resume-plugins-from build
        # only the two plugins from the base.
        ('go -C "$tree/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener', ENVOY, "./cmd/listener"),
        ('go -C "$tree/packages/daemon" build -o "$work/bin/legion" ./cmd/legion', DAEMON, LEGION_BUILD),
    ]),
    *script_runs(CALLOUT_SCRIPT, CALLOUT, [
        ('(cd "$root/packages/daemon" && go build -o "$work/bin/legion" ./cmd/legion)', DAEMON, LEGION_BUILD),
    ]),
    # dev-stack.sh --callout builds every binary of its stack in one go build; --project-access,
    # which adds the airlock's stands, is no argument nats-callout-sessions.sh passes.
    script_run(DEV_STACK, 'GOTOOLCHAIN=go1.27.3 go build -o "$BIN_DIR/" "${STACK_PACKAGES[@]}"',
               f"its STACK_ENTRIES without --project-access, run by {CALLOUT_SCRIPT} in {CALLOUT}, which "
               f"{AGENT_HARNESS_CALL} runs", ENVOY,
               ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dispatch", "./cmd/listener", "./cmd/cipher",
                "./cmd/cipher-helper", "./internal/testnats/cmd/natsd", "./cmd/natsprobe"], mode="build"),
], reads=CI_SELF + [Read(g, PACKS) for g in PACK_READS] + reads(
    (".github/actions/agent-harness/**", f"{AGENT_HARNESS_CALL} runs the action, and its step {AGENT_HARNESS_SETUP} "
                                         "the install action, which hold the job's other steps"),
    (".github/actions/pull-test-images/**", AGENT_HARNESS_PULL),
    (f"{DAEMON}/internal/testnats/nats.go", f"{AGENT_HARNESS_PULL} const Image"),
    ("packages/envoy-client/scripts/build-dispatch-cli.sh",
     f"scripts/pi-plugin-prepack.sh runs it in pi-legion's pack, which {PACKS}"),
    ("scripts/daemon-contract.sh", f"scripts/e2e/lib/pack-plugin.sh runs it to write the packed manifest's contract: {PACKS}"),
    ("packages/claude-envoy/**", CLAUDE_BUILD),
    (TEST_FIXTURES_SRC, "scripts/e2e/lib/messages-standin.ts, the model stand-in of three of the scripts, imports "
                        "packages/pi-shared/test/omp-harness.ts, which imports @legion/test-fixtures/*"),
    # The scripts, and the files they read beyond the go builds above.
    (CLEAN_STOP_SCRIPT, f"{CLEAN_STOP} runs it with bash"),
    (DELIVERY_SCRIPT, f"{DELIVERY} runs it, and the two steps after {DELIVERY_BASE} run its --plugins-from and "
                      "--resume-plugins-from forms"),
    (CALLOUT_SCRIPT, f"{CALLOUT} runs it with bash"),
    (LIVE_RIG_SCRIPT, f"{LIVE_RIG} runs it by its path"),
    (LIVE_RIG_LIB, f"{LIVE_RIG_SCRIPT} sources it"),
    (LIVE_PROOF_LIB, f"{LIVE_RIG_LIB} sources it"),
    lib("live-rig-grants.go", f"{LIVE_RIG_LIB}'s pinned-listener check copies it into the tree of "
                              "testenvoy.PinnedGrantsRevision and runs it there with go run"),
    (f"{DAEMON}/internal/testenvoy/pinned.go", f"{LIVE_RIG_LIB}'s live_rig_pin reads the five pins from it "
                                               "with awk"),
    (".github/scripts/fetch-compared-base.sh", f"{DELIVERY_BASE} runs it"),
    (".github/scripts/gh-read.sh", ".github/scripts/fetch-compared-base.sh sources it to read a dispatched run's base"),
    lib("pack-plugin.sh", PACKS),
    lib("messages-standin.ts", f"{CLEAN_STOP_SCRIPT} and {CALLOUT_SCRIPT} start it under bun, and "
                               "scripts/e2e/lib/session-delivery-model.ts imports it"),
    lib("responses-stream.ts", "scripts/e2e/lib/messages-standin.ts imports it"),
    lib("session-delivery-model.ts", f"{DELIVERY_SCRIPT} starts it under bun"),
    lib("held-port.py", f"{DELIVERY_SCRIPT} and {DEV_STACK} hold each server's port with it"),
    lib("loopback-dsn.sh", f"{DELIVERY_SCRIPT} and {LIVE_PROOF_LIB} source it"),
    lib("loopback-dsn.py", f"scripts/e2e/lib/loopback-dsn.sh's require_loopback_env runs it with python3, which "
                           f"{LIVE_PROOF_LIB}'s require_test_pg_dsn calls"),
    lib("go-tests-passed.sh", f"{LIVE_PROOF_LIB} sources it"),
    lib("port-file.sh", f"{DELIVERY_SCRIPT} and {CALLOUT_SCRIPT} source it"),
    lib("omp-home.sh", f"{DELIVERY_SCRIPT} and {CLEAN_STOP_SCRIPT} source it"),
    lib("rig.sh", f"{CLEAN_STOP_SCRIPT} sources it"),
    lib("process-tree.sh", f"scripts/e2e/lib/rig.sh and {LIVE_RIG_LIB} source it, and the driver of "
                           f"{LIVE_RIG_SCRIPT} runs it in bash for each read of the run's processes"),
    lib("transcript.sh", f"{CLEAN_STOP_SCRIPT} and {LIVE_PROOF_LIB} source it"),
    lib("run-verdict.sh", f"{CLEAN_STOP_SCRIPT} and {LIVE_PROOF_LIB} source it"),
    lib("built-from.sh", f"{CLEAN_STOP_SCRIPT} runs it to say what the run built"),
    lib("model-endpoint.sh", f"{CLEAN_STOP_SCRIPT} and {CALLOUT_SCRIPT} source it"),
    lib("codex-host.sh", f"{CALLOUT_SCRIPT} sources it"),
    (f"{DAEMON}/internal/claudelaunch/claudelaunch.go",
     f"{DELIVERY_SCRIPT} reads the Claude Code bridge's argv from it as text"),
    (f"{DAEMON}/internal/runtime/tmux/claude.go",
     f"{DELIVERY_SCRIPT} reads the Claude Code bridge's argv from it as text where claudelaunch.go has none"),
    (DEV_STACK, f"{CALLOUT_SCRIPT} starts the stack with it, --callout"),
    *[(f"{ENVOY}/scripts/lib/{name}", f"{DEV_STACK} sources it on every run")
      for name in ("pg-url.sh", "exec-env.sh", "project-access-stack.sh", "approve-stack.sh", "callout-stack.sh")],
    (".agents/plugins/marketplace.json",
     "scripts/e2e/lib/codex-host.sh's codex_pack installs the Codex plugin from a copy of it"),
    # The hosts, each held to its pin.
    (".github/actions/install-claude-code/**", at(AGENT_HARNESS_JOB, "./.github/actions/install-claude-code",
                                                   AGENT_HARNESS_INSTALL)),
    (".claude-code-pin", f"`.github/actions/install-claude-code/action.yml#pin=$(<.claude-code-pin)`, the release "
                         f"{DELIVERY_SCRIPT} and {CALLOUT_SCRIPT} run, which the second holds its host's --version to"),
    (".github/actions/install-codex/**", at(AGENT_HARNESS_JOB, "./.github/actions/install-codex", AGENT_HARNESS_INSTALL)),
    (".codex-pin", f"`.github/actions/install-codex/action.yml#pin=$(<.codex-pin)`, the release {CALLOUT_SCRIPT} "
                   "runs, which it holds its two Codex hosts' --version to"),
) + envoy_client_dep("packages/pi-envoy, packages/pi-legion and packages/claude-envoy import @legion/envoy-client/*, "
                     "and so does packages/pi-shared/test/omp-harness.ts, which scripts/e2e/lib/messages-standin.ts imports")
  + bun_job(AGENT_HARNESS_JOB, AGENT_HARNESS_INSTALL) + install_jj(AGENT_HARNESS_JOB, AGENT_HARNESS_INSTALL)
  + install_omp(AGENT_HARNESS_JOB, AGENT_HARNESS_INSTALL)
  + setup_go(AGENT_HARNESS_JOB, f"{DAEMON}/go.mod", AGENT_HARNESS_ACTION)
  + go_test_runner(AGENT_HARNESS_JOB, AGENT_HARNESS_ACTION)
  + ci_postgres(AGENT_HARNESS_JOB, AGENT_HARNESS_ACTION))
