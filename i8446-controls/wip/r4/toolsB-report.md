# ToolsB: W3 at `3bd920b6` — checker run, round-3 findings reported, scratch control passed

## Outcome

At `3bd920b6`, with the tables filled from that head's ledger, the checker reports every round-3 finding the brief lists. The scratch-copy control passed: fixing only row 132's merge base removed exactly that one failure, and every other failure stayed.

The candidate-head run at `bc04f996` did not finish. Main stopped the pod while it was running, so there is no comparison with `3bd920b6`.

One code edit came after the last verified run, and nothing has checked it: in `internal/w3/check.go`, a stale-citation line now names where the cited text moved only when that text is at least 12 characters long. A lone `}` had been matched at an unrelated line, `nats.go:118`. Nothing was formatted, vetted or run after this edit.

## What ran (each command alone, under `flock /legion/scratch/tmp/i8446/compile.lock`, `GOGC=20 GOMAXPROCS=2`, `-p=1`)

Run from `/legion/scratch/tmp/i8446/r4ctl/i8446-controls/tools`. These results are from the code as it stood before the one edit above.

- `gofmt -l -w internal/w3 w3items w3ledger w3check`: rc=0.
- `GOWORK=off go vet -p=1 ./internal/w3 ./w3items ./w3ledger ./w3check`: rc=0, no output.
- `go test -p=1 -c -o $TMPDIR/i8446-w3.test ./internal/w3`: rc=0. Each test then ran alone by exact name with `-test.count=1 -test.v -test.parallel=2 -test.timeout=3m`. All six printed `--- PASS` with rc=0:
  - `TestItemUnitsPreserveSubrows`
  - `TestNamedRowTypesAndNestedLoopsExpandSubrows`
  - `TestExactKeepsStatementOrder`
  - `TestLedgerRefusesOversizedBody`
  - `TestCitationPinsFollowTheirClause`
  - `TestArtifactMembersAndHeadClaims`
- The cited Dispatch artifacts were downloaded with `dispatch api` (read only) into `/legion/scratch/tmp/tmp.eeix2suWJG/` and passed to the checker as `-artifacts`:
  - `step2-live-and-manifest-b2f34681-tar-gz` v1, 101,993 bytes, holds `manifest.md` and `patches/`.
  - `step5-pod-evidence-6f399ccf-tar-gz` v1, 15,199 bytes, holds `step5-report.md`.
  - The checker reported no `artifact-file` failure.

### Tables generated at `3bd920b6`

```
go run -p=1 ./w3items -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -main origin/main -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -seed-body /legion/scratch/tmp/i8446/r4/pr-body-3bd920b6.md -history /legion/scratch/tmp/i8446/pr-body-r2.md@eb2934face43 -out ../data/carried-items.tsv -rows-out ../data/rows.tsv -findings-out ../data/findings.tsv
wrote 12 rows to ../data/rows.tsv and 61 findings to ../data/findings.tsv
PR #5701 head=940ad3a2b1fb… merge_base=dc18a1fed31c… items=846
PR #5734 head=26bc6a24f5f9… merge_base=8d28f3cc5b37… items=252
PR #5052 head=9f9fed491c1e… merge_base=89bafa9fc33f… items=135
PR #5200 head=d6289a6f2de7… merge_base=8d28f3cc5b37… items=162
wrote 1395 items to ../data/carried-items.tsv
```

`data/carried-items.tsv`, `data/rows.tsv` and `data/findings.tsv` hold this output.

### Checker at `3bd920b6`

The checker exited 1. The full output is in `/legion/scratch/tmp/tmp.04R8DpS12o/check-3bd920b6.txt`.

```
COUNT adapt-reason 7 | argument-run 478 | citation-pin 98 | merge-base 3 | no-end 3 | removed-assertion 15 | row-evidence 5 | stale-citation 12
SUMMARY items=1395 body_characters=65149 failures=621
```

**The brief's round-3 findings: all reported, none missed.**

- **Hunk 57 has no end** (`no-end`): `5701|…/publish_too_large_test.go|TestEverySend…|subrow|0001` is the header sub-row, `subrow "a publish window's request"` in table `path`. `…|row|0010` is the spent-window request row, in table `past`, and `…|assert|0019` is that row's inner statement.
- **The four renamed helpers** (`adapt-reason`): items in `trailingListeners`, `newBrokerRig`, `claimRoleBeyondTheSessionCache` and `stalledSessionsRig` fail, each with "at 3bd920b6ae84 its text is in" `trailingListenersOn`, `newBrokerRigWith`, `claimRoleBeyondTheSessionCacheOn` or `stalledSessionsRigOn`.
  - The head still declares the old names as thin wrappers. So these surface as adaptations with no reason, located in the new helper, not as missing symbols.
- **`refilling_test.go`'s rewritten comment** (`adapt-reason`): `5052|…/refilling_test.go|newListRig|comment|0001 adaptation in 6f399ccfdcae has no reason for this item`.
- **The old merge base** (`merge-base`): rows 132, 274 and 584 each print "named merge base b53a7a8dc628, computed git merge-base origin/main 3bd920b6… = 055ea8883d68…".
- **Line numbers carried from `eb2934fa` that moved** (`stale-citation`, each "cited as of eb2934face43 … the lines first changed in bbaa457fab1d"):
  - `async.go:225-252`: the text is now at `:227-254`.
  - `async.go:246`: now at `:248`.
  - `async.go:259`: now at `:262`.
  - `nats.go:4429-4440`: now at `:4440-4451`.

**Every other failure, with the input that causes it:**

- `stale-citation`, eight more, all first changed in `bbaa457fab1d`:
  - `async.go:139-153`, twice (findings 6082594693 item 5 and 6084279367 request 6).
  - `async.go:217-224`: now at `:219-226`.
  - `docs/architecture.md:269`, twice: the sentence was reworded in place.
  - `nats.go:3651-3760`: now at `:3663-3772`.
  - `nats.go:1416-1422`: now at `:1428-1434`.
  - `nats.go:1348`, whose cited text is a lone `}`. The "is at :118" location in that line is meaningless, which is what the last edit addresses.
- `citation-pin` (98): no ledger citation names a commit.
  - 44 name no commit at all.
  - 30 say "at main".
  - 13 say "at this head".
  - 11 rest only on the merge-base role.
- `argument-run` (478): the round-3 ledger names no run for any third end, nor for any second end whose text is not exact at the named `main` commit. By pull request: #5701 242, #5734 192, #5200 31, #5052 13.
- `row-evidence` (5): rows 132, 274, 584 and 1755 have no evidence and no owed mark. Row 761 has no `c-found-rows-md-761` result.
- `removed-assertion` (15): assertions gone between merge base `055ea888` and the head that the rows' "Replaced on purpose" lists do not cite by line.
  - Row 217: `:147` (`consumers.Info(testwait.Context(t), …)`) and `:346` (`awaitAcked`).
  - Row 274: `:850-851`, the `KnownSessionBucket` output check.
  - Row 584: 12 sites at `:514-555` of `relay_socket_test.go` (the `SetReadDeadline` fatal, three `testwait.Until` waits, `held.waitHeld`, `row.close`, and others).
  - Some of the row 584 sites count only because of the plan's rule that an ambiguous name counts as an assertion: `socket.ended.Load()`, `socket.pinging.Load()`, `conn.UnderlyingConn().Read`.
- No `head-symbol`, `not-exact`, `check-control`, `commit-role`, `head-claim`, `artifact-file` or `finding-end` failures at `3bd920b6`.

### Scratch-copy control

I copied the three tables to `/legion/scratch/tmp/tmp.GYwIvWsayL/` and changed only row 132's `base_commit` to `055ea8883d68512432aa89faf5919e96b39781fa`. Then I reran the same checker command with `-data` set to that directory. It exited 1. Diff against the baseline:

```
584d583
< FAIL	merge-base	132	control 132: named merge base b53a7a8dc628, computed git merge-base origin/main 3bd920b6… = 055ea8883d68…
625c624
< COUNT	merge-base	3
---
> COUNT	merge-base	2
630c629
< SUMMARY items=1395 body_characters=65149 failures=621
---
> SUMMARY items=1395 body_characters=65149 failures=620
```

### Ledger generator and wrong input

```
go run -p=1 ./w3ledger -data ../data -manifest ../manifest.tsv -out ../data/ledger.md -evidence-out …/evidence-3bd920b6.md -body /legion/scratch/tmp/i8446/r4/pr-body-3bd920b6.md -body-out …/body-3bd920b6.md
ledger ../data/ledger.md: 34506 characters
body …/body-3bd920b6.md: 53077 characters        (limit 65536)
go run -p=1 ./w3check -repo … -body /nonexistent/w3-body.md
w3check: open /nonexistent/w3-body.md: no such file or directory
exit status 2
```

An earlier version of the generator wrote a 59,651-character ledger. Splicing it gave a 78,222-character body, which `w3ledger` refused with exit 2, as designed. The current generator gives each hunk group one line, with its hunks merged into ranges. A group with more than four head symbols names its symbols in the evidence output instead of the body. `-evidence-out` writes that evidence (244,608 bytes); it is not uploaded to Dispatch. Without `-evidence`, the ledger points readers at `i8446-controls/data/carried-items.tsv`.

## What changed in this round of work

These changes are on top of the earlier handoff. All are under `tools/internal/w3/` and the three commands.

- **Assertion resolution:**
  - A call of an imported package's function is resolved inside that package, so `fmt.Errorf` is no longer an assertion.
  - Methods of values declared with a `testing` type, such as `t.Cleanup`, are testing's.
  - Unshadowed builtins are excluded.
  - Helpers are read only from test files and files that import `testing`.
  - Ambiguous bare names still count.
- **Statement units:** a statement no longer includes the bodies of function literals inside it. Exactness compares statements in order and ignores a neighbour the head no longer has.
- **Symbols and renames:**
  - A first-end item keeps its own head declaration where one exists; otherwise it takes the declaration the ledger names.
  - The #5052 rename reason now goes only to items in, or calling, the three declarations that ledger line names.
  - Method symbols now carry their receiver (`Client.startStoredForward`).
- **Citations:**
  - A citation's context is limited to its top-level clause.
  - A finding's own review location, before the " — ", records no head text.
  - Failure lines say where moved text now sits.
- **Removed assertions:** an assertion is identified by its messages, by its guard when it has no message, or else by how often its function is called.
- **Ledger:** compact hunk-group and control lines, and the `-evidence-out` option.

## Unverified or not done

- **Candidate head `bc04f996`** (merge base `c2d56297`): `w3items -head bc04f996… -out /legion/scratch/tmp/tmp.zzmi5ZeWUK/…` was still running when the pod was stopped. I have no item counts and no checker output for that head.
  - Item counts should match `3bd920b6`, since they come only from the four pull-request diffs. That is inferred, not observed.
  - The parent should rerun both commands with `-head bc04f996d97c785ac1e430e0bfafa1e18fb64d72` into a scratch directory before rebuilding the ledger from them.
- **The final `check.go` edit** has not been formatted, vetted, compiled or run.
- **The hunk-group mapping** (`SeedCarried`) is transcribed from the round-3 ledger's prose, and the #5052 rename pass reads that line specifically. Neither has been reviewed item by item.
- **The evidence file** for `-evidence` has not been uploaded, so `data/ledger.md` points at `data/carried-items.tsv`.
- **Files:** everything under `tools/` and `data/` stays where it is. No repository, `gitobj`, other tools' paths, Dispatch writes, commits or pushes were touched.
