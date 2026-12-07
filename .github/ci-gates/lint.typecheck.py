# The typecheck filter's gate on job lint: the daemon rules step RULES_STEP, golangci-lint with
# packages/daemon/.golangci-rules.yml over every package of the daemon module
# (.github/ci-notes/ci.md#the-go-daemon-keeps-its-code-rules). The step reads what the typecheck
# job's vet reads, the module's packages with their tests, the e2e-tagged ones among them, since
# the configuration sets run.tests and run.build-tags to e2e; so it runs under that job's filter,
# whose gate is .github/ci-gates/typecheck.py, as the boundary step runs under the notices step's.
# Its version read, install and run are outside the simple form (GOLANGCI_INSTALL), so an exact
# entry pins the step whole, with one Run that stands for what golangci-lint loads: a vet of ./...
# in packages/daemon with -tags e2e, which compiles the packages and their tests and runs nothing,
# the typecheck job's own Run. The gate reads the configuration and the pin file the step reads,
# so a change to either selects the step, and with it the typecheck job.
RULES_STEP = "The Go daemon keeps its code rules"
RULES_CONFIG = f"{DAEMON}/.golangci-rules.yml"
RULES_SCRIPT = GOLANGCI_INSTALL + f"{GOLANGCI_RUN} -c .golangci-rules.yml ./..."
GATE = gate("typecheck", "lint", step=RULES_STEP, exact=[
    pinned_step("lint", RULES_STEP, DAEMON, RULES_SCRIPT, [
        (DAEMON, ["./..."],
         "golangci-lint run over ./..., which loads and type-checks every package of the module, its tests and "
         f"e2e-tagged files included ({RULES_CONFIG} sets run.tests and run.build-tags), and everything they import",
         {"mode": "vet", "tags": "e2e"}),
    ]),
], reads=reads(
    (RULES_CONFIG, f"{at('lint', RULES_STEP)} runs golangci-lint with it"),
    (GOLANGCI_PIN, f"{at('lint', RULES_STEP)} reads golangci-lint's version from its GolangciVersion line"),
))
