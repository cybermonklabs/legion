# Review target: cybermonklabs/legion PR #13379 exact local candidate

- Canonical checkout: /work/src/legion (read with `git -C /work/src/legion show <commit>:<path>`). A read-only sparse checkout at the candidate: /work/src/legion-wt/cap-stack-13379-sparse-X6LKC1GY. Do not edit either.
- Candidate head C = 0a4601dd2ebbf89c69ef628c6d7b8b1f5104494f (local only, not pushed). It is a merge commit: parent 1 = old published #13379 head O = 31010bc96d683c8d563c4fd607051fa0ffd1dc0b; parent 2 = #13417's resolved head B = 459594208370b26f5612a66b392cef2b341a69d7 (B merges main 39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc into old #13417 head 3d98dc47884e082c3a0cc88e78f343c02282830d).
- Current main: e34b3db9e38bd453e1345e68adfaa5867c33747d.
- The PR's own net change at this head = `git diff B C` (11 files): bazel/casecap/check.go and check_test.go (checker reads an optional `wait` field and charges `seconds - wait`), bazel/go/testdata/wrapped/{BUILD.bazel,case-cap-clock.test.sh,case_cap_clock_test.go} (live fixture), docs/testing/running-tests-with-bazel.md, packages/envoy/cmd/dispatch/{BUILD.bazel,process_slots_test.go} (slot pool calls slotwait.ForSlot), packages/envoy/testwait/slotwait/{BUILD.bazel,slot.go} (new: emits `\x16=== WAIT  <test>` / `\x16=== WAKE  <test>` frames in test2json mode), and patches/rules_go-case-cap.patch (generated patch over rules_go v0.65.0: go/tools/bzltestutil/casecap.go, casecap_test.go, test2json.go).
- This round's change (since the last review at O): `git show --remerge-diff C` touches only patches/rules_go-case-cap.patch. At source level (patch applied to pinned rules_go v0.65.0 after patches/rules_go-action-memory.patch), the only change from O to C is: in `caseClock.total()` in go/tools/bzltestutil/casecap.go, each recorded wait span is added to the observed spans before `elapsed()`:
  ```go
  	clock.addSpan(caseSpan{start, end})
  	for _, span := range clock.waits {
  		clock.addSpan(span)
  	}
  	return clock.elapsed()
  ```
  plus one converter row in TestCaseClockLessSlotWaits ("parallel subtest waits, then runs a parallel child": WAIT TestOne/a at 0, WAKE at 100 s, parallel child TestOne/a/b runs 100–101 s; want `{"case":"TestOne","status":"pass","seconds":101,"wait":100}`). The remaining patch-text change is index-line format only.
- Patched rules_go sources at C are already applied (read-only for you) at /work/.tmp/rev13379-0a4601dd.hEbWuL/rg/go/tools/bzltestutil/ (casecap.go, casecap_test.go, test2json.go). Remerge diff: /work/.tmp/rev13379-0a4601dd.hEbWuL/remerge.diff.
- Previous review verdict at O (REQUEST_CHANGES, one finding: a slot wait in a parallel subtest that has parallel subtests was charged as own work because a wait was subtracted only where an observed span covered it; the record was seconds 101, wait 0.06): https://github.com/cybermonklabs/legion/pull/13379#issuecomment-8059078852 (read with `/work/infra9347/bin/ghx api repos/cybermonklabs/legion/issues/comments/8059078852 --jq .body`).
- Proposed PR body: /work/.tmp/cap-stack.X6LKC1GY/body-13379.md

# Goal and requirements (INFRA-9347)
Cut the time cybermonklabs/legion's tests take, keep what each test proves, and stop slow tests coming back. Sami, 2026-12-23: "ADD A RATCHET ASAP TO PREVENT ANYONE FROM ADDING ANY SLOW TESTS BACK". Sami, 2026-12-24: nobody may add or raise an exception row. No cap row, no raised cap, timeout or deadline, no exception row, ever. No new hand-written comments. A slow or red test is fixed at its cause. The per-case cap (60 s default) is a safety bound; #13379's purpose is that time a Dispatch test spends queued for a shared Dispatch process slot (slotwait.ForSlot) is not charged as the case's own work, while any real work (a sibling working, work before/after the wait) still counts so the ratchet still refuses a slow case.

# Guides (read from main, already extracted)
/work/.tmp/rev13379-0a4601dd.hEbWuL/guides/: AGENTS.md, CONTRIBUTING.md, ARCHITECTURE.md, STRATEGY.md, docs_testing_running-tests-with-bazel.md, packages_envoy_AGENTS.md, packages_envoy_ARCHITECTURE.md, packages_envoy_cmd_dispatch_AGENTS.md.

# Rules for you
- Read-only review. Do not commit, push, post to GitHub, or message anyone but your caller. Do not edit /work/src/legion, the sparse checkout, /work/.tmp/cap-stack.X6LKC1GY, /work/infra9347 or /work/.tmp/rev13379-0a4601dd.hEbWuL. Make your own scratch with `mktemp -d /work/.tmp/<name>.XXXXXX` for any probe and leave it (name it in your report).
- No local Bazel and no CodeGraph. You may run `go test` / `go build` directly (set GOTOOLCHAIN=local GOWORK=off GOTMPDIR=<your scratch> per command; never export into a shared shell). Copy rules_go sources into your scratch before changing anything.
- Every bash call passes an explicit cwd. Use `set -o pipefail` when reading an exit through a pipe.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running. Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep` around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.
