# The arm64 matrix runs the real composite actions, the models CLI consumer, and both the
# absent-zsh timeout child and the existing-zsh path.
GATE = gate("tool_fallback", "tool-fallback-arm", exact=[
    pinned_step("tool-fallback-arm", "Build the models command for the install consumer", ".", MODELS_BUILD,
                [("tools", ["./models/cmd/models"], MODELS_BUILD, {"mode": "build"})]),
], reads=reads(
    (".github/actions/setup-bun/**", at("tool-fallback-arm", "./.github/actions/setup-bun")),
    (".github/actions/install-crane/**", at("tool-fallback-arm", "./.github/actions/install-crane")),
    (".github/actions/install-changie/**", at("tool-fallback-arm", "./.github/actions/install-changie")),
    (".github/actions/install-gotestsum/**", at("tool-fallback-arm", "./.github/actions/install-gotestsum")),
    (".github/actions/install-jj/**", at("tool-fallback-arm", "./.github/actions/install-jj")),
    (".github/actions/install-mise/**", f"{at('tool-fallback-arm', './.github/actions/install-mise')}, and "
                                        "`.github/actions/install-jj/action.yml#./.github/actions/install-mise` "
                                        "installs mise for each install-jj of this job"),
    (".github/actions/install-elan/**", at("tool-fallback-arm", "./.github/actions/install-elan")),
    (".github/actions/install-model-tools/**", at("tool-fallback-arm", "./.github/actions/install-model-tools")),
    ("rules/conftest/quint-pairing/**", "`.github/actions/install-model-tools/install.sh#ci_tools.pairing` checks the native manifest for the action, direct installer and models consumers"),
    (".github/actions/install-zsh/**", at("tool-fallback-arm", "./.github/actions/install-zsh")),
    (".github/scripts/tool-fallback-installed-versions.sh", at("tool-fallback-arm", TOOL_ARM_ROWS_STEP)),
    ("tools/models/**", f"{at('tool-fallback-arm', 'Read the real installer and models consumer with separate output streams')} "
                        "runs the actual consumer of the installer's assignments"),
    (f"{DAEMON}/docker/worker.Dockerfile", f"{at('tool-fallback-arm', './.github/actions/install-jj')}: the "
                                           "action reads ARG JJ_TOOL, the tool spec mise installs, and the jj "
                                           "row the jj-aarch64 row carries the version of is pinned to it by "
                                           ".github/scripts/check-ci-tools.sh"),
    (".bun-version", f"{at('tool-fallback-arm', TOOL_ARM_READ_STEP)}: the rig holds what bun answers to the "
                     "version that file pins, and .github/actions/setup-bun installs the Bun it pins"),
    ("mise.toml", "`.github/actions/install-mise/action.yml#mise install --locked` installs golangci-lint, "
                  "ShellCheck, actionlint, Conftest, ORAS and jv inside the checkout, where mise reads the root file, and "
                  f"{at('tool-fallback-arm', TOOL_ARM_ROWS_STEP)} runs each through mise there"),
    ("mise.lock", "`.github/actions/install-mise/action.yml#mise install --locked` fetches the url the lock "
                  "holds for each tool and holds it to the lock's checksum"),
    (".github/ci-tools.yaml", f"{at('tool-fallback-arm', TOOL_ARM_READ_STEP)}: the rig reads the "
                              "bun-linux-aarch64 row's version and digest, as the action reads that row to "
                              "verify what it installed, and "
                              f"{at('tool-fallback-arm', TOOL_ARM_ROWS_STEP)} reads the six mise-tool rows "
                              "for arm64"),
    (".github/scripts/ci-tools.sh", f"{at('tool-fallback-arm', TOOL_ARM_READ_STEP)}: the rig reads that row "
                                    "through it, which is the PyYAML read this job proves the arm64 runner can "
                                    "make"),
    (".github/scripts/ci-tools-proof.sh", f"{at('tool-fallback-arm', TOOL_ARM_READ_STEP)} runs it, as the fault "
                                          "and probe steps of this job do"),
    (".github/scripts/ci-fault-proxy.py", f"{at('tool-fallback-arm', TOOL_FAULT_STEP)}: the rig starts it in "
                                          "front of GitHub's release assets"),
    (".github/scripts/disk_watch.py", f"{at('tool-fallback-arm', TOOL_ARM_WATCH_STEP)} runs it, and "
                                      f"{at('tool-fallback-arm', TOOL_REPORT_STEP)} runs it again"),
) + setup_go("tool-fallback-arm", "tools/go.mod"))
