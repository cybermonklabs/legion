# packages/envoy/infra/scripts/quoted-path-control.jq
#
# The two readings scripts/quoted-path-control.sh makes, chosen by $mode. Both take the table
# quoted-path-control.tsv whole ($table, --rawfile), the named tests ($tests, a JSON array in
# the order of the script's -run pattern) and the forcings ($forcings, a JSON array in the
# script's order).
#
#   check   the table itself: one line per fault, and nothing when it holds. Each forcing names
#           every named test once and no other; an outcome is pass or fail; a failure names its
#           caller and a pattern jq can compile, and a pass names neither; TestTailnetServiceProbes
#           passes under every forcing; every question-mark row passes; the space and the quote
#           each expect a failure; one base commit and the two files' blobs are named.
#   sample  one sample's go test -json output, read raw (jq -R -n), for its forcing ($forcing),
#           its tree ($tree: base, or head, where every named test must pass) and go test's exit
#           status ($exit). It prints a line per named test, `test <name> <expected> <actual>
#           <match|mismatch> <why>`; for a test that does not match, its own output's last 40
#           lines, each `output <name> <line>`; a line per fault of the run as a whole, `run
#           mismatch <why>`; and last `sample match` or `sample mismatch`.
#
# A named test matches when it gave exactly one result, neither it nor a subtest skipped, and it
# did what its row says: a pass, or a failure one of whose own output lines (its subtests' among
# them) matches the row's pattern. The run as a whole must hold only JSON events of the one
# package, no build failure, exactly one result of the package, no test outside the named ones,
# no panic and an exit status that agrees with the results.

def forcings: $forcings[];

def rows:
  $table | split("\n") | map(select(length > 0 and (startswith("#") | not)) | split("\t"));

def expectations:
  rows | map(select(.[0] == "expect")
    | {forcing: .[1], test: .[2], outcome: .[3], caller: .[4], pattern: .[5], fields: length});

def clean: gsub("[\t\r\n]+"; " ");

def compiles: . as $pattern | try ("" | test($pattern) | true) catch false;

# Failure-report locations in the pinned base files, including testify's first Error Trace
# location. Caller frames after that first trace are not assertions. These are source-derived
# expectations. The unpinned shell helper's deadline error is matched by message below.
def failure_sites($name):
  {"TestTheDataDiskIsFormattedOnlyWhenItReadsAsZerosToItsEnd":
     ["data_disk_test.go:69", "data_disk_test.go:259", "data_disk_test.go:260"],
   "TestARefusedDataDiskIsNeverFormattedOnALaterBoot":
     ["data_disk_test.go:69", "data_disk_test.go:286", "data_disk_test.go:287"],
   "TestTailnetServiceAdvertiserExitsOnSIGTERM": ["tailnet_service_test.go:316"],
   "TestTailnetServiceIsReadyOnlyOnceApproved":
     ["tailnet_service_test.go:340", "tailnet_service_test.go:346", "tailnet_service_test.go:349"],
   "TestTailnetServiceRecoversAStuckAdvertisement": ["tailnet_service_test.go:362", "tailnet_service_test.go:373"],
   "TestTailnetServiceStaysQuietWhileDraining": ["tailnet_service_test.go:409", "tailnet_service_test.go:412"],
   "TestTailnetServiceFollowsANewNode": ["tailnet_service_test.go:431"],
   "TestTailnetServiceWithACertificateAdvertisesOnlyTheFlaggedNode":
     ["tailnet_service_test.go:475", "tailnet_service_test.go:487", "tailnet_service_test.go:495"],
   "TestTailnetServiceWithACertificateIsReadyOnlyApprovedAndHoldingIt": ["tailnet_service_test.go:514"],
   "TestTailnetServiceWithACertificateBoundsItsOrders": ["tailnet_service_test.go:554"],
   "TestTailnetServicePreStopDrainsThenLogsOut": ["tailnet_service_test.go:571"]}[$name] // [];

def assertion_site:
  capture("^[[:blank:]]*(?:Error Trace:[[:blank:]]+)?(?:[^[:blank:]]*/)?(?<site>[A-Za-z0-9_]+\\.go:[0-9]+)(?::|[[:blank:]]|$)")? | .site;

def check:
  expectations as $rows
  | (rows | map(select(.[0] == "base"))) as $base
  | (rows | map(select(.[0] == "file"))) as $files
  | ((rows | map(.[0]) | unique - ["base", "file", "expect"])[]
      | "a row of kind \(.) is no kind the table holds"),
    (if ($base | length) != 1 or ($base[0] | length) != 2 or ($base[0][1] | test("^[0-9a-f]{40}$") | not)
     then "the table names no single base commit of 40 hexadecimal digits" else empty end),
    (if ($files | map(select(length == 3 and (.[2] | test("^[0-9a-f]{40}$")))) | map(.[1]) | sort)
        != ["gcp/data_disk_test.go", "gcp/tailnet_service_test.go"]
     then "the table does not name exactly the blobs of gcp/data_disk_test.go and gcp/tailnet_service_test.go"
     else empty end),
    ($rows[] | select(.fields != 6) | "the row of \(.forcing) \(.test) has \(.fields) fields, not 6"),
    ($rows[] | select(.forcing | IN(forcings) | not) | "the row of \(.test) names the forcing \(.forcing)"),
    ($rows[] | select(.outcome | IN("pass", "fail") | not)
      | "the row of \(.forcing) \(.test) expects \(.outcome), not pass or fail"),
    ($rows[] | select(.outcome == "fail" and (.caller == "-" or .caller == "" or .pattern == "-" or .pattern == ""))
      | "the row of \(.forcing) \(.test) expects a failure and names no caller or no pattern"),
    ($rows[] | select(.outcome == "fail" and .pattern != null and (.pattern | compiles | not))
      | "the row of \(.forcing) \(.test) holds a pattern jq cannot compile: \(.pattern)"),
    ($rows[] | select(.outcome == "pass" and (.caller != "-" or .pattern != "-"))
      | "the row of \(.forcing) \(.test) expects a pass and still names a caller or a pattern"),
    (forcings as $forcing
      | ($rows | map(select(.forcing == $forcing) | .test)) as $named
      | (if ($named | sort) != ($tests | sort)
         then "the rows of \($forcing) name \($named | join(" ")), not each named test once" else empty end),
        (if $forcing != "question" and ($rows | map(select(.forcing == $forcing and .outcome == "fail")) | length) == 0
         then "no row of \($forcing) expects a failure: the base would show no reached failure under it"
         else empty end)),
    ($rows[] | select(.test == "TestTailnetServiceProbes" and .outcome != "pass")
      | "TestTailnetServiceProbes runs no stand-in and must pass under \(.forcing)"),
    ($rows[] | select(.forcing == "question" and .outcome != "pass")
      | "the question-mark row of \(.test) expects a failure: a bare ? here matches only the path itself");

# An event of the test $n or of one of its subtests.
def under($n): (.Test // "") as $test | $test == $n or ($test | startswith($n + "/"));

# The output lines of the test $n and its subtests, read from an array of go test events.
def output_of($n): [.[] | select(.Action == "output" and under($n)) | .Output // ""] | join("") | split("\n");

# The reading of the named test $name that failed where its row $want expects a failure: it
# matches when every test or subtest of it that failed shows the row's pattern in its own output
# and no assertion outside its failure sites failed.
# The SIGTERM test also allows the unpinned shell helper's deadline error, matched by message
# on the same output line as the helper's assertion site.
def failure_reading($events; $name; $want; $lines):
  [$events[] | select(.Action == "fail" and under($name)) | .Test as $failed
   | select(any(($events | output_of($failed))[]; test($want.pattern)) | not) | $failed] as $unrelated
  | ([$lines[] | . as $line | assertion_site
      | select(($name == "TestTailnetServiceAdvertiserExitsOnSIGTERM"
                and test("^shell_test\\.go:[0-9]+$")
                and ($line | contains("ran past its deadline"))) | not)]
      - failure_sites($name)) as $other_sites
  | ([$lines[] | select(test($want.pattern))] | first) as $hit
  | if $unrelated != [] then
      {actual: "fail", ok: false,
       why: "\($unrelated | join(", ")) failed without its frozen caller/operand pattern /\($want.pattern)/"}
    elif $other_sites != [] then
      {actual: "fail", ok: false, why: "an assertion outside the frozen caller failure also failed: \($other_sites | unique | join(", "))"}
    else {actual: "fail", ok: true, why: "reached \($want.caller): \($hit)"} end;

def sample:
  [inputs | ((fromjson? | objects) // {Action: "not-json", Output: .})] as $events
  | (expectations | map(select(.forcing == $forcing)) | map({key: .test, value: .}) | from_entries) as $rows
  | [ $tests[] as $name
      | (if $tree == "head" then {outcome: "pass", caller: "-", pattern: "-"} else ($rows[$name] // {outcome: "none"}) end) as $want
      | [$events[] | select(.Test == $name and (.Action | IN("pass", "fail", "skip"))) | .Action] as $actions
      | [$events[] | select(.Action == "skip" and ((.Test // "") | startswith($name + "/"))) | .Test] as $skipped
      | ($events | output_of($name)) as $lines
      | (if ($actions | length) != 1 then
           {actual: (if $actions == [] then "none" else ($actions | join(",")) end), ok: false,
            why: "gave \($actions | length) results, not one: a test that never ended, or ended twice, proves nothing"}
         elif $actions[0] == "skip" then {actual: "skip", ok: false, why: "skipped, and a skip proves nothing"}
         elif $skipped != [] then {actual: $actions[0], ok: false, why: "its subtest \($skipped[0]) skipped, and a skip proves nothing"}
         elif $want.outcome == "pass" and $actions[0] == "pass" then {actual: "pass", ok: true, why: "passed"}
         elif $want.outcome == "pass" and $tree == "head" then
           {actual: "fail", ok: false, why: "failed at the head, where every named test must pass"}
         elif $want.outcome == "pass" then {actual: "fail", ok: false, why: "failed where the frozen table expects a pass"}
         elif $want.outcome == "fail" and $actions[0] == "pass" then
           {actual: "pass", ok: false, why: "passed where the frozen table expects its reached failure: a changed expected outcome"}
         elif $want.outcome == "fail" then failure_reading($events; $name; $want; $lines)
         else {actual: $actions[0], ok: false, why: "the frozen table holds no row of it under \($forcing)"} end)
      | . + {name: $name, expected: $want.outcome, lines: $lines}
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
      (($results | map(select(.Package == $package)) | .[0].Action // "none") as $package_result
       | ($exit | tonumber? // -1) as $status
       | if $package_result == "pass" and $status != 0 then "the package passed and go test exited \($exit)"
         elif $package_result == "fail" and $status != 1 then "the package failed and go test exited \($exit), not 1"
         elif $package_result == "fail" and all($readings[]; .actual == "pass") then
           "the package failed with every named test passing: a failure outside them"
         elif $package_result == "pass" and any($readings[]; .actual == "fail") then
           "the package passed with a named test failing"
         else empty end)
    ] as $faults
  | ($readings[]
      | "test\t\(.name)\t\(.expected)\t\(.actual)\t\(if .ok then "match" else "mismatch" end)\t\(.why | clean)",
        (select(.ok | not) | .name as $name | .lines | map(select(length > 0)) | .[-40:][] | "output\t\($name)\t\(clean)")),
    ($faults[] | "run\tmismatch\t\(clean)"),
    "sample\t\(if all($readings[]; .ok) and $faults == [] then "match" else "mismatch" end)";

if $mode == "check" then check elif $mode == "sample" then sample else error("mode \($mode) is neither check nor sample") end
