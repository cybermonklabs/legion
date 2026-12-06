# Notes for the private-names-port job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `private-names-port` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## private_names_port: The private-name port harness, in a job of its own: it

The private-name port harness, in a job of its own: it builds the `legion` binary
of this head (.github/scripts/check-private-names-port.test.sh, its `go build` of
./cmd/legion) and holds the rules of .github/private-names.toml, as that binary
runs them, to the frozen shell script's verdicts, case for case. That build is why
this list is as long as it is - legion_command is what the binary is made of - and
why the step has a job: while it was the test job's, the whole closure sat on the
`test` filter, so a change to one package of the daemon ran thirty-odd shell
harnesses and the Bun suites of scripts/ with it (dispatch://INFRA-1413).

## private_names_port: The rule file the harness names to the binary

The rule file the harness names to the binary in LEGION_PRIVATE_NAME_RULES_FILE
(.github/scripts/check-private-names-port.test.sh, its `rule_file` and the line
that exports it), since the binary embeds none, and reads each rule's description
out of (its `description=` line).

## private_names_port: test-lib.sh, which the harness sources for check/is/summary

test-lib.sh, which the harness sources for check/is/summary (its `source` line), and
the frozen script it runs every case through beside the binary, symlinked into each
fixture (its four `ln -s "$frozen_script"` lines). That script is the subject of
the check_private_names_test filter, which gates another job's step: this job reads
it as the engine it compares against.

## Why the private-name port harness has a selection of its own

The private-name port harness, in a job of its own: it builds the `legion` binary of
this head, so as a step of the test job it put that build's whole closure on the test
filter (dispatch://INFRA-1413).

## The private-names-port job, and the closure it took off the test filter

The harness that holds this repository's four private-name rules, as the `legion` binary of
this head runs them, to the frozen shell script's verdicts case for case
(.github/scripts/check-private-names-port.test.sh). It left the test job in
dispatch://INFRA-1413: the harness builds ./cmd/legion, so that job's filter had to name the
whole closure of that build, and a change to any package of the daemon ran thirty-odd shell
harnesses and the Bun suites of scripts/ that could not see it. Fail-open with the other
callers whose conditions contain `needs.changes.result != 'success' ||`, for the reason ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken gives, and as this step
ran while it was one of the test job's.

