# Acceptance: Go parallel-subtest case clock

[Pull request #13417](https://github.com/cybermonklabs/legion/pull/13417), tested commit `459594208370b26f5612a66b392cef2b341a69d7`. This report covers the first integration only, not the stacked Dispatch clock pull request. No commits.

Verdict: **DONE** for the scoped native acceptance. No integration defect found.

Acceptance references: [approved specification, version 1](dispatch://INFRA-9347/spec@v1) and [plan, version 48](dispatch://INFRA-9347/artifact/plan-md@v48), specifically the size ratchet, case clock, and budget-tightening sections.

## Exact source and merge

- `prepare.sh` read the committed tree `f9b672a65d37b80c0160545874251569c0053ae9`. Its diff against integration parent `39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc` has three paths: `bazel/go/testdata/wrapped/case_cap_test.go`, `docs/testing/running-tests-with-bazel.md`, and `patches/rules_go-case-cap.patch`. The two exception ledgers are byte-identical to that parent: 1,117 size rows and 30,833 case rows parsed, not empty lists. No cap, timeout, deadline, or exception changes in this integration diff.
- `cmp` confirmed that `parallel.patch`, `parallel.repeat.patch`, and the exact committed patch are byte-identical (SHA-256 `6f5996ed1c253d9d4fd89972bd2484c43e1b19e1c37462c2a3c5a8e298f77e47`). I matched the rules_go v0.65.0 archive and registry prerequisite patch against `source.json`, whose hash matches the exact commit's lockfile. With the registry and action-memory patches applied, strict `git apply --check` and application accepted the generated case-cap patch. Applying it to the already patched parent was refused with exit 1. The parent without the new clock differs in three converter files; the independently applied approved `3d98dc47` and exact-head sources are identical. Eight patch file pairs were enumerated. The patch text itself changes only eight `index` lines, shortening object names; the other 1,070 lines match.
- I also compared all 12 later Rules Go patch inputs and the complete sources after applying them. Both trees match; none of those overrides modifies the tested converter package or `gentestmain` source. Strict Git refused the unchanged `rules_go-tool-gc-goopts.patch` hunk with no trailing context on both trees, and GNU patch also refused it on the approved tree. `git apply --unidiff-zero` on that one later patch sufficed for the local source comparison. This is not a Bazel patch-engine run. The changed case-cap patch used strict Git throughout.
- With Git outputs isolated in scratch, `git merge-tree --write-tree --name-only e34b3db9e38bd453e1345e68adfaa5867c33747d 459594208370b26f5612a66b392cef2b341a69d7` exited 0 and returned tree `21b3786b24672a703e1f21e1e28b764683aed668` without conflicts.

## Fresh, real-wrapper runs

I built the converter from the exact commit's patched archive and the checker from the exact commit. `native.sh` ran the repository's `bazel/go/wrapper.sh`. The union pair used one Go test executable, four 50 ms leaves, four 1 s neighbours, two slots, and a 1 s cap on `TestCase` only. The frame tests used the real Rules Go `gentestmain`, not stock Go's test main.

| Scenario, in order within each pair | Expected | Actual |
|---|---|---|
| Union fault: charge the entire interval rather than the union of observed work | Exit 1; name the selected case and 1 s bound | Exit 1; `["TestCase"] took 2.102516 s; cap 1 s`, five case rows and completion |
| Identical workload, intact clock | Exit 0; four neighbours and `TestCase` recorded, `TestCase` below 1 s | Exit 0; `TestCase` **0.129313077 s**, all four neighbours recorded at 1.001–1.029 s, five case rows and completion |
| Exact clock, `TestCase`'s own two 31 s leaves, one slot, no neighbours or exception | Exit 1 at default 60 s | Exit 1; `["TestCase"] took 62.036981744 s; cap 60 s (default)`, one case row and completion |
| Same intact converter, two 650 ms leaves serialized in one slot | Exit 1 at the 1 s fixture cap | Exit 1; `["TestCase"] took 1.306604431 s; cap 1 s`, one case row and completion |
| Same two leaves overlap in two slots | Exit 0 at the same 1 s cap; summing both durations would exceed the cap | Exit 0; `TestCase` **0.655666477 s**, one case row and completion |
| Re-exec control: unset framing | Exit 2, `no framed package PASS` | Exit 2, expected diagnostic; case enumeration **UNKNOWN** (zero rows). The observed refusal is not a passing case report. |
| Re-exec control: omit end-of-frame cleanup | Exit 2, `unfinished Go cases: TestHelperSharesTheRunsOutput` | Exit 2, expected diagnostic; two rows but no completion footer |
| Clean `//bazel/go:case_cap_reexec_test` | Exit 0, three named rows and completion | Exit 0; `TestRunsInTheReexecutedCopy` and `TestHelperSharesTheRunsOutput` passed, `TestHelperBody` skipped, completion present |
| Clean `//bazel/go/testdata/wrapped:case_cap_stream_test`, with the committed report-and-XML check | Exit 0, expected five top-level rows and completion | Exit 0, five rows and completion; concurrent `a` and `a/b`, fuzz seed, skip, and textual lookalikes reached the real stream |

The busy-neighbour case alone would also pass if the converter ignored subtest time. The one-slot case rules that out for the same converter: its parent body finishes before the two leaves do their work, and the checker still refuses the case at the default cap.

Native logs, records, and executable fixtures are under `/work/.tmp/tester-13417.6eBC1NYI/{union.9yCCa0qM,own.5IM6IVxp,overlap.kpuQtfHp,framing.onLpq4D8}`. The quoted measurements above are mine, not those of the parent or the earlier reviewer.

## Size ratchet and targeted tests

- `size.py` passed exactly one public target's query-shaped JSON per arm to the production size checker, using the exact declaration of `//bazel/go:case_cap_reexec_test` and both actual size ledgers. Before the clean `small` arm (zero findings), a `medium` promotion produced one `unlisted test budget (medium, moderate, -)` finding, and adding a matching row produced one `exception added after the change base` finding. This tests the size checker, not live Bazel graph enumeration. Output: `/work/.tmp/tester-13417.6eBC1NYI/targeted/size.log`.
- I ran 83 Python tests in `size_ratchet_test`, `deadline_timeouts_test`, `casecap.graph_test`, `casecap.seed_test`, and `casecap.bun_timeouts_test`: `OK` (`artifact://70428`). The first attempt timed out with no verdict; the complete invocation supersedes it. Direct `go test -v -count=1` passed for `./go/tools/bzltestutil` (10 top-level tests and 47 subtests, `artifact://70404`) and `bazel/casecap` (2 top-level tests and 12 subtests, `artifact://70403`). The parent's separate 105-Python-test result is not counted as mine.

The [fresh reader](agent://CapStackUpdate.Verify13417.EvidenceCheck) found no missing required native path. It noted two boundaries: a projected graph cannot confirm that Bazel wires the real target, and four 50 ms leaves could all be summed and still come in under the 1 s fixture cap. The converter unit test distinguishes a union of 70 s from a sum of 120 s; I also ran the serial/overlapping pair above through the real wrapper to distinguish those calculations without relying on the unit test. The stream check verifies names, completion, and XML; it is not timing evidence.

## Prior evidence and scope

The [approved `3d98dc47` review](https://github.com/cybermonklabs/legion/pull/13417#issuecomment-8058827780) previously measured 0.161 s charged to `TestCase` while neighbours held slots for about 62 s, against 62.161 s on its old base. That is historical evidence for the unchanged converter, not a new measurement or a measurement of the new merge base. No new cluster timing was needed for this integration. Goroutine and process work that runs while all the tests of a case wait for slots is still not observable by the case clock; any such work is bounded by the whole target, not necessarily 60 s for listed targets.

I did not run Bazel, the separate tagged two-run clock harness, the full suite, continuous integration, or a cluster job; I did not edit either repository, commit, push, or post to GitHub or Dispatch. The only write outside my private scratch `/work/.tmp/tester-13417.6eBC1NYI` is this report.
