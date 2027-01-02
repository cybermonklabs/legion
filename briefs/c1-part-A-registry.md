# Part A: the registry

Read `local://c1-part-common.md` first; it applies here.

**Target:** branch `legion/INFRA-7303-c1-registry`, from current main. Paths: `packages/envoy/internal/dispatch/store/advisorystore/**` and `packages/envoy/internal/dispatch/store/internal/functionlist/**`, with a changelog fragment of its own.

**The rule of this part:** main's callers do not change in it, so everything they use today must still exist with the same key, mode and statement. The new API that C1's callers use can come in only where this part itself or its tests use it, and it still passes both dead-code checks. Anything that only a later caller uses moves to that caller's part: C (turn and owner lock), D (search, meaning vectors and index builds), E (sessions, loans, pool and background keys), F (delivery, GitHub and graph census), G (api callers), H (fence). The 11 raw-call texts, such as `MeaningVectorsOwnerTry`, `MeaningVectorsSetRepeatsCall`, `OwnersTryLock`, `AdvisoryLine` and `SearchCoverageIssueRefreshCall`, go with their callers' parts.

**Steps:**
1. Apply C1's diff for these paths onto main, as the common rules say. List each conflict and how you resolved it. Main changed `advisorystore` after `da4da259` (#19982 and others); keep main's changes.
2. Build the untagged build and the `testhooks` build of `internal/dispatch/...` and `cmd/...`, one at a time under the flock. Every break in a main caller means this part removed or changed a name that caller uses. Restore that name as main has it. Do not change the caller.
3. Run both dead-code checks. Each name they report as unused moves out of this part. Keep a table of name → part, and put it in the pull request body too.
4. Run the registry's own tests: every test target in `store/advisorystore/BUILD.bazel` and `store/internal/functionlist`. Run the small ones in the pod and the rest on the build cluster. Also run the key-capture check against migrations (`keys_at_base`). The order tests run over main's callers here, so `KnownCycles` keeps main's entry in this part; #18892 decides it at the end.
5. Run the registry search, `$TMPDIR/regsearch/run.sh <worktree root>`, at the part's head. It reads main's callers, which this part leaves alone, so its CALL lines are main's. Report them; they are not this part's to fix.
6. gofmt, vet, Gazelle, the semantic line breaks of README.md, then push and open the draft. **Change** in the body lists what the registry now offers. **Not proven** says that no caller uses the new forms yet, and names the parts that will use them.
