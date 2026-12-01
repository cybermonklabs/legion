# The kind filter's gate on the kind job, the legs `kind / <leg>`: what the job reads. Its steps
# are ci.yaml's own (a checkout, .github/actions/kind/build, the worker image's download and the
# join of its parts, .github/actions/kind, .github/actions/kind/leak-guard and the report), so the
# gate names ci.yaml as the file they are in and reads it itself. Each rig leg runs one go test
# step of .github/actions/kind, and rule 4 of check-ci-filters.sh reads no go command of a
# composite action, so each is a Run pinned to its line there (script_run), with the packages and
# mode that line runs: a runtime leg one group of TestStage4aSandboxRuntimeLive in
# internal/runtime/sandbox, a tree leg one Stage 4b test of internal/daemon, each a name of
# .github/scripts/ci_job_reads.py's KIND_TESTS, which the daemon-go steps skip. The go test -c of
# .github/actions/kind/build compiles that line's package, a closure those Runs hold already. What
# the tests read outside their packages is declared where they are,
# in the //ci: lines of internal/kindtest, internal/runtime/sandbox and internal/daemon. The go
# builds the rig starts from packages/envoy that no //ci: line declares are Runs of the lines that
# start them: natsd and the Envoy listener the tree rig runs, and the agent-secrets the secrets
# group builds; Dispatch is internal/daemon's own //ci:builds line. The rest is what the leg's
# steps read: the three actions, the cluster's set-up script, Go and gotestsum, the Bun install the
# roles group packs the plugins over, the rig's library, the fence, the leak guard's test and the
# image rows the rig names. The worker image the legs test is kind-image's build, whose inputs are
# the other gate of this filter (.github/ci-gates/kind-image.py).
KIND_ACTION = ".github/actions/kind/action.yml"
KIND_LEG = at("kind", "./.github/actions/kind", CI)
KIND_BUILD = at("kind", "./.github/actions/kind/build", CI)
KIND_LEAK_GUARD = at("kind", "./.github/actions/kind/leak-guard", CI)
KIND_INSTALL = "`.github/actions/kind/action.yml#bun install --frozen-lockfile`"
KIND_RUNTIME = "./internal/runtime/sandbox/"
KIND_TREE = "./internal/daemon/"


def kind_leg_test(flags, run, package, **options):
    """The go test line of one leg's step of .github/actions/kind, as a Run pinned to that line."""
    text = f"../../.github/scripts/go-test.sh go test {flags} -run '{run}' {package}"
    return script_run(KIND_ACTION, text, KIND_LEG, DAEMON, [package], **options)


GATE = gate("kind", "kind", workflow=CI, runs=[
    *[kind_leg_test("-count=1 -timeout 30m", f"^{test}$/^{group}$", KIND_RUNTIME)
      for test in KIND_TESTS["internal/runtime/sandbox"]
      for group in ("root", "secrets", "(roles|image)", "adopt", "issues", "pod-update-fleet")],
    *[kind_leg_test("-count=1 -timeout 25m", f"^({test})$", KIND_TREE) for test in KIND_TESTS["internal/daemon"]],
    script_run(f"{DAEMON}/internal/daemon/kind_tree_rig_live_test.go",
               'binary := testbuild.EnvoyBinary(t, "./internal/testnats/cmd/natsd")', KIND_LEG, ENVOY,
               ["./internal/testnats/cmd/natsd"], mode="build"),
    script_run(f"{DAEMON}/internal/daemon/kind_tree_rig_live_test.go",
               'binary := testbuild.EnvoyBinary(t, "./cmd/listener")', KIND_LEG, ENVOY,
               ["./cmd/listener"], mode="build"),
    script_run(f"{DAEMON}/internal/runtime/sandbox/live_secrets_test.go",
               'binary, err := testbuild.BuildEnvoy("./cmd/cipher")', KIND_LEG, ENVOY,
               ["./cmd/cipher"], mode="build"),
], reads=reads(
    (KIND_ACTION, KIND_LEG),
    (".github/actions/kind/build/**", KIND_BUILD),
    (".github/actions/kind/leak-guard/**", KIND_LEAK_GUARD),
    (".github/actions/kind/cluster.sh", f"{KIND_BUILD}: its first step runs it in the background to bring the leg's "
                                        f"cluster up, and {KIND_LEG} waits for it before the fence"),
    (f"{DAEMON}/go.mod", f"{KIND_BUILD}: its actions/setup-go step's go-version-file"),
    (".github/actions/install-gotestsum/**", f"{KIND_LEG}: it installs gotestsum through this action"),
    (".github/ci-tools.yaml", "`.github/actions/install-gotestsum/action.yml#ci_tools_fetch` installs the tarball of the "
                              "gotestsum row, and `.github/actions/setup-bun/action.yml#bun-second-source` chooses the bun "
                              "row, as each leg's setup steps run them"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-gotestsum/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` "
                                    "sources it: ci_tools_fetch reads the row's sources and checks the digest"),
    (".github/scripts/go-test.sh", f"{KIND_LEG}: each leg's go test step runs under it"),
    (".github/scripts/go-test.jq", "`.github/scripts/go-test.sh#no_test_failures` reads each jsonfile with it"),
    (".github/actions/go-test-events-upload/**", f"{KIND_LEG}: it uploads the leg's go test events through this action"),
    (".github/actions/setup-bun/**", f"{KIND_LEG}: the runtime-roles leg installs Bun through this action"),
    (".bun-version", "`.github/actions/setup-bun/action.yml#bun-version-file`: oven-sh/setup-bun installs the version "
                     "it pins"),
    ("package.json", f"{KIND_INSTALL} reads the root manifest, `package.json#workspaces` and "
                     "`package.json#patchedDependencies`"),
    ("bun.lock", f"{KIND_INSTALL} reads the lockfile to install the versions it records"),
    ("patches/**", f"{KIND_INSTALL} applies the patches `package.json#patchedDependencies` names"),
    ("packages/proof-editor/proof-sdk-*.tgz",
     f"{KIND_INSTALL} installs proof-sdk-upstream from it, the file: dependency of packages/proof-editor/package.json"),
    *[(f"{w}/package.json", f"{KIND_INSTALL}: `package.json#workspaces` lists {w}; a frozen install reads every "
                            "workspace manifest") for w in WORKSPACES],
    ("scripts/e2e/lib/pack-plugin.sh", "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins` runs it "
                                       "for pi-envoy and pi-legion"),
    ("packages/pi-envoy/**", "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins` packs the plugin "
                             "and reads its manifest's version"),
    ("packages/pi-legion/**", "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins` packs the plugin "
                              "and reads its manifest's version"),
    ("packages/pi-shared/**", "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins`: each plugin's "
                              "bundle inlines @legion/pi-shared through the workspace"),
    ("scripts/pi-plugin-prepack.sh", "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins`: "
                                     "scripts/e2e/lib/pack-plugin.sh packs each plugin with bun pm pack, whose prepack "
                                     "is this script"),
    ("scripts/daemon-contract.sh", "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins`: "
                                   "scripts/e2e/lib/pack-plugin.sh writes pi-legion's daemon API contract from it"),
    ("skills/**", "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins`: each plugin's prepack stages "
                  "its partition of skills/"),
    (CONTRACTS_SRC, "`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins`: each plugin's bundle "
                    "inlines @legion/contracts through the workspace"),
    ("deploy/kubernetes/operator-route/*.yml", "`packages/daemon/internal/runtime/sandbox/live_test.go#newKindLiveEnv` "
                                               "reads the operator route's models.yml, overlay.yml and pod.yml under "
                                               "the repository root"),
    ("scripts/e2e/lib/kind-sandbox.sh", f"{KIND_BUILD}: .github/actions/kind/cluster.sh sources it for each piece of the "
                                        f"cluster's set-up, and the build step sources it for kind_retry, as {KIND_LEG}'s "
                                        "install step does"),
    (".github/scripts/test-fence.sh", f"{KIND_LEG}: its fence step runs it, its test steps run under the shell it "
                                      "installs, legion-test-shell, and its report step runs it again"),
    ("scripts/e2e/leak-guard-image-probe.sh", f"{KIND_LEAK_GUARD}: the leak-guard leg runs it in the image the "
                                              "kind-image job built"),
    (".github/ci-images.yaml", "the rig's node, busybox and PostgreSQL images, which scripts/e2e/lib/kind-sandbox.sh "
                               "names by digest, and the BuildKit kind-image's builder runs are rows of it, which the "
                               "ci-images job copies into the package the legs pull them from"),
) + envoy_client_dep("`packages/daemon/internal/runtime/sandbox/live_test.go#packLivePlugins`: each plugin's bundle "
                     "inlines @legion/envoy-client through the workspace") + CI_SELF)
