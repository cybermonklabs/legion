# The private-name port harness, a job of its own since dispatch://INFRA-1413: it is the one
# harness of this repository that builds a binary of this head, so the filter that selects it
# has to name that build's whole closure (LEGION_BUILD). While the step was the test job's, that
# closure was on the `test` filter and a change to any package of the daemon ran thirty-odd shell
# harnesses and the Bun suites of scripts/ beside it; a gate on the step inside that job was no
# cure either, since the job's own filter takes every step gate's reads, so the closure would
# select the `test` job all the same.
PRIVATE_NAMES_PORT_JOB = "private-names-port"
PRIVATE_NAMES_PORT_STEP = "Test the private-name rules' port against the frozen script"
PRIVATE_NAMES_PORT_BUILD = script_run(
    f"{SCRIPTS}/check-private-names-port.test.sh",
    '(cd "$repo_root/packages/daemon" && go build -o "$engine" ./cmd/legion) || {',
    at(PRIVATE_NAMES_PORT_JOB, PRIVATE_NAMES_PORT_STEP), DAEMON, [LEGION_BUILD], mode="build")
# The private-name port harness, in a job of its own: one step, which builds the `legion`
# binary of this head and holds the rules of .github/private-names.toml, as that binary runs
# them, to the frozen shell script's verdicts, case for case. The Run is that build, so this
# filter is its whole closure; the reads are the harness, the helpers it sources, the rule file
# it names to the binary and the frozen script it compares against.
# The comment on PRIVATE_NAMES_PORT_BUILD above says why the step is a job.
GATE = gate("private_names_port", PRIVATE_NAMES_PORT_JOB, runs=[PRIVATE_NAMES_PORT_BUILD], reads=reads(
    (f"{SCRIPTS}/check-private-names-port.test.sh", at(PRIVATE_NAMES_PORT_JOB, PRIVATE_NAMES_PORT_STEP)),
    (TEST_LIB, "check-private-names-port.test.sh sources it for check/is/summary"),
    (".github/private-names.toml",
     "the rule file check-private-names-port.test.sh names to the binary in "
     "LEGION_PRIVATE_NAME_RULES_FILE (its `rule_file` and the line that exports it) and reads each "
     "rule's description out of (its `description=` line)"),
    (f"{SCRIPTS}/check-private-names.sh",
     "the frozen script every case of check-private-names-port.test.sh runs beside the "
     "engine, symlinked into each fixture (its four `ln -s \"$frozen_script\"` lines)"),
) + setup_go(PRIVATE_NAMES_PORT_JOB, f"{DAEMON}/go.mod"))
GATE = with_reads(GATE, [
    Read('packages/daemon/internal/daemon/**', "filter private_names_port held packages/daemon/internal/daemon/** by hand before the filters were computed: it selected 7 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter private_names_port held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 278 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
