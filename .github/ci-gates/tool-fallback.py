# The x86_64 install matrix compares actual caller outcomes and installed objects with the
# manifest inventory. Build the models consumer once through the model replay job's Go setup.
GATE = gate("tool_fallback", "tool-fallback", exact=[
    pinned_step("tool-fallback", "Build the models command for the install consumer", ".", MODELS_BUILD,
                [("tools", ["./models/cmd/models"], MODELS_BUILD, {"mode": "build"})]),
], reads=reads(
    (EDITED_MIGRATIONS_BASE, f"{at('tool-fallback', TOOL_BASE_STEP)} runs it on a merge group for the base "
                             "the negative control's second tree is checked out at"),
    (".github/scripts/fetch-depth-if-shallow.sh", f"{at('tool-fallback', TOOL_BASE_STEP)}: "
                                                  "edited-migrations-base.sh fetches the base through it"),
    (".github/ci-tools.yaml", f"{at('tool-fallback', TOOL_BLOB_STEP)} reads the digest of every ghcr-mirror row, "
                              f"and {at('tool-fallback', TOOL_ROWS_STEP)} reads every row"),
    (".github/scripts/ci-tools.sh", f"{at('tool-fallback', TOOL_STAGE_STEP)}: the rig fetches each row's correct "
                                    "bytes through it, and the two steps above source it for a row's fields"),
    (".github/scripts/ci-tools-proof.sh", f"{at('tool-fallback', TOOL_STAGE_STEP)} runs it, as every other step "
                                          "of this job that drives the proof does; tool-fallback-arm drives it "
                                          "too, and the test job runs its ladder-report verb over logs of its "
                                          "own"),
    (".github/scripts/ci-fault-proxy.py", f"{at('tool-fallback', TOOL_FAULT_STEP)}: the rig starts it in front "
                                          "of GitHub's release assets"),
    (".github/scripts/mirror-ci-tools.sh", f"{at('tool-fallback', TOOL_BLOB_STEP)} refuses a row that script has "
                                           "not filled, and states the rule that is the opposite of its own"),
    (".github/scripts/tool-fallback-package-blobs.sh",
     f"{at('tool-fallback', TOOL_BLOB_STEP)} is that script, which asks the registry for the "
     "blob of every ghcr-mirror row"),
    (".github/scripts/tool-fallback-nowhere-controls.sh",
     f"{at('tool-fallback', TOOL_NOWHERE_STEP)} and {at('tool-fallback', TOOL_MISE_NOWHERE_STEP)} run "
     "that script, which reads the outcome and the window of each install with nowhere to go"),
    (".github/scripts/tool-fallback-installed-versions.sh",
     f"{at('tool-fallback', TOOL_VERSIONS_STEP)} is that script, which holds every tool the "
     "faulted installs left to the version its row pins"),
    (".github/scripts/tool-fallback-final-state.sh",
     f"{at('tool-fallback', TOOL_FINAL_STEP)} is that script, which reads what this runner "
     "holds after the thirty-two refusals"),
    (".github/actions/install-crane/**", at("tool-fallback", "./.github/actions/install-crane")),
    (".github/actions/install-changie/**", at("tool-fallback", "./.github/actions/install-changie")),
    (".github/actions/install-gotestsum/**", at("tool-fallback", "./.github/actions/install-gotestsum")),
    (".github/actions/install-jj/**", at("tool-fallback", "./.github/actions/install-jj")),
    (".github/actions/install-mise/**", f"{at('tool-fallback', './.github/actions/install-mise')}, and "
                                        "`.github/actions/install-jj/action.yml#./.github/actions/install-mise` "
                                        "installs mise for each install-jj of this job"),
    (".github/actions/setup-bun/**", at("tool-fallback", "./.github/actions/setup-bun")),
    (".github/actions/install-elan/**", at("tool-fallback", "./.github/actions/install-elan")),
    (".github/actions/install-uv/**", at("tool-fallback", "./.github/actions/install-uv")),
    (".github/actions/install-pulumi/**", at("tool-fallback", "./.github/actions/install-pulumi")),
    (".github/actions/install-docker-plugin/**",
     at("tool-fallback", "./.github/actions/install-docker-plugin")),
    (".github/actions/install-helm/**", at("tool-fallback", "./.github/actions/install-helm")),
    (".github/actions/install-model-tools/**", at("tool-fallback", "./.github/actions/install-model-tools")),
    ("rules/conftest/quint-pairing/**", "`.github/actions/install-model-tools/install.sh#ci_tools.pairing` checks the native manifest for the action, direct installer and models consumers"),
    ("tools/models/**", f"{at('tool-fallback', 'Read the real installer and models consumer with separate output streams')} "
                        "runs the models tools consumer and its installer"),
    (".github/actions/install-omp/**", at("tool-fallback", "./.github/actions/install-omp")),
    (".omp-pin", "`.github/actions/install-omp/action.yml#pin` and the installed-version reader read the pin"),
    (".github/scripts/release-push.sh", at("tool-fallback", "Install and probe the release guard engine without credentials")),
    (".github/private-names.toml", "`.github/scripts/release-push.sh#leak_guard` loads the guard's rule file"),
    (f"{DAEMON}/docker/worker.Dockerfile", f"{at('tool-fallback', TOOL_JJ_SEED_STEP)}: the rig reads ARG JJ_TOOL "
                                           "to name mise's own install directory for that tool, and "
                                           ".github/actions/install-jj reads that same ARG, while the mise row "
                                           ".github/actions/install-mise installs mise from is pinned to this file's "
                                           "ARG MISE_VERSION and ARG MISE_SHA256 by .github/scripts/check-ci-tools.sh"),
    (".bun-version", f"{at('tool-fallback', TOOL_BUN_BYTE_STEP)} reads the pinned version out of it, and "
                     ".github/actions/setup-bun installs the Bun it pins"),
    ("mise.toml", "`.github/actions/install-mise/action.yml#mise install --locked` installs golangci-lint, "
                  "ShellCheck, actionlint, Conftest, ORAS and jv inside the checkout, where mise reads the root file, and "
                  f"{at('tool-fallback', TOOL_VERSIONS_STEP)} runs each through mise there"),
    ("mise.lock", "`.github/actions/install-mise/action.yml#mise install --locked` fetches the url the lock "
                  "holds for each tool and holds it to the lock's checksum"),
    (".github/scripts/disk_watch.py", f"{at('tool-fallback', TOOL_WATCH_STEP)} runs it, and "
                                      f"{at('tool-fallback', TOOL_REPORT_STEP)} runs it again"),
) + setup_go("tool-fallback", "tools/go.mod"))
