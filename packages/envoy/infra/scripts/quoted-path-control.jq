# packages/envoy/infra/scripts/quoted-path-control.jq
#
# Read one head sample's go test -json output, raw (jq -R -n), with the named tests
# ($tests, a JSON array in the order of the script's -run pattern), package ($package) and
# go test's exit status ($exit).
#
# Print a line per named test, `test <name> <expected> <actual> <match|mismatch> <why>`;
# for a test that does not match, its output's last 40 lines, each `output <name> <line>`;
# a line per fault of the run as a whole, `run mismatch <why>`; and last `sample match`
# or `sample mismatch`.
#
# Every named test must pass exactly once, with no failure or skip, including skipped subtests.
# The run must hold only JSON events of the one package, no build failure, exactly one passing
# package result, no test outside the named ones, no panic and a zero exit status.

def clean: gsub("[\t\r\n]+"; " ");

# An event of the test $n or of one of its subtests.
def under($n): (.Test // "") as $test | $test == $n or ($test | startswith($n + "/"));

# The output lines of the test $n and its subtests, read from an array of go test events.
def output_of($n): [.[] | select(.Action == "output" and under($n)) | .Output // ""] | join("") | split("\n");

def sample:
  [inputs | ((fromjson? | objects) // {Action: "not-json", Output: .})] as $events
  | [ $tests[] as $name
      | [$events[] | select(.Test == $name and (.Action | IN("pass", "fail", "skip"))) | .Action] as $actions
      | [$events[] | select(.Action == "skip" and ((.Test // "") | startswith($name + "/"))) | .Test] as $skipped
      | ($events | output_of($name)) as $lines
      | (if ($actions | length) != 1 then
           {actual: (if $actions == [] then "none" else ($actions | join(",")) end), ok: false,
            why: "gave \($actions | length) results, not one: a test that never ended, or ended twice, proves nothing"}
         elif $actions[0] == "skip" then {actual: "skip", ok: false, why: "skipped, and a skip proves nothing"}
         elif $skipped != [] then {actual: $actions[0], ok: false, why: "its subtest \($skipped[0]) skipped, and a skip proves nothing"}
         elif $actions[0] == "pass" then {actual: "pass", ok: true, why: "passed"}
         else {actual: "fail", ok: false, why: "failed at the head, where every named test must pass"} end)
      | . + {name: $name, expected: "pass", lines: $lines}
    ] as $readings
  | [$events[] | select(.Test == null and (.Package // "") != "" and (.Action | IN("pass", "fail", "skip")))] as $results
  | [ ($events | map(select(.Action == "not-json")) | if . != [] then
        "go test -json printed \(length) lines that are no event, the first: \(.[0].Output)" else empty end),
      (if any($events[]; .Action == "build-fail" or (.FailedBuild // "") != "")
       then "the package did not build: a compile or setup failure, which proves nothing" else empty end),
      ([$events[] | select((.Test // "") != "" and .Package != $package) | .Package]
       | unique | if . != [] then "test events came from another package: \(join(", "))" else empty end),
      ([$events[] | select(.Action == "run" and (.Test // "") != "") | .Test] | unique | .[] as $ran
       | [$events[] | select(.Test == $ran and (.Action | IN("pass", "fail", "skip")))] | length
       | select(. != 1) | "\($ran) started and did not finish exactly once"),
      ($results | if length != 1 or .[0].Package != $package
       then "the run gave \(length) package results, \(map(.Package + " " + .Action) | join(", ")), not one of \($package)"
       else empty end),
      ([$events[] | select((.Test // "") != "" and (.Test | contains("/") | not) and (.Test | IN($tests[]) | not)) | .Test]
       | unique | if . != [] then "it ran tests the -run pattern does not name: \(join(" "))" else empty end),
      ([$events[] | select(.Action == "output") | .Output // "" | select(test("^(panic|fatal error): "))]
       | if . != [] then "the test binary panicked or reached go test's deadline: \(.[0])" else empty end),
      (($results | .[0].Action // "none") as $package_result
       | if $package_result != "pass" then "the package did not pass: \($package_result)" else empty end),
      (($exit | tonumber? // -1) as $status
       | if $status != 0 then "go test exited \($exit), not 0" else empty end)
    ] as $faults
  | ($readings[]
      | "test\t\(.name)\t\(.expected)\t\(.actual)\t\(if .ok then "match" else "mismatch" end)\t\(.why | clean)",
        (select(.ok | not) | .name as $name | .lines | map(select(length > 0)) | .[-40:][] | "output\t\($name)\t\(clean)")),
    ($faults[] | "run\tmismatch\t\(clean)"),
    "sample\t\(if all($readings[]; .ok) and $faults == [] then "match" else "mismatch" end)";

sample
