# The one push at merge time (architect, 22:28Z: only when Legion asks for the merge)
- Base: scratch merge C40 = ea207bd56611e7c80a9bc9c374a8fcae74777525 on scratch/infra-7364-bc-h13 (child of 50d0e731, main a8509446).
- main #21780 (INFRA-7178) split docs/service.go into ten files. Use `legion-carry --no-commit` (jj; tools/moves/README.md, "Carry a branch across the moves"). Move missingRoomCloseTimeout and deletedRoomClosePlaces from issue_closed_rooms.go to room_close.go. Source: https://github.com/cybermonklabs/legion/pull/16330#issuecomment-8293979978
- access/project_proven_sessions.go calls sightkit.ProvenSessionsLock, with the dep in access/BUILD.bazel (already in C40).
- C41 = 2d62648cb1c8f64a2053338626d3d9446d8789da (child of C40, same scratch branch): the repaired boot-repair test. Start the one push from C41.
- Body at that push: name this test's repair (main #21315 only tries tree locks in a turn) and its run 20270102T000032Z-2d62648cb1c8-6eaa.
- TestEachTextOfAReadHasATreeOrAReason is red at C40/C41 from main; main repaired it in #21697 (e28b06060d2).
- C42 = 74229a885a5ff8396a6edccf8584c5cdf4b56c81 (child of C41, same scratch branch): row 5b's repair, approved by the architect at 00:17Z (message 456d1230…). The one push starts from C42.
- Its Jobs: jobs/links42.log (two sizes of links, C42 beside M21; sum with proof/sum-links42.py) and jobs/full42-index.log (test, two controls, refs, docs, api documents/artifacts/asks).
- Architect's order: if a single commit in an early batch is over 2.5 s at 22,800 links, say what it was writing (WAL/BUSY/WROTE lines), and build nothing more before they have that.
- The architect asks INFRA-7176 how they read the check's 2.5 s (largest document = about 22,000 links).

# State 01:30Z, 2027-01-02 (one round for findings 1, 2, 4, 5, 6)
- The one push starts from C46 (child of C44 = 03dcc92e, child of C43 = b40a4abf, child of C42), same scratch branch. C46 repairs the planner's tests only.
- queue43.log: finding 2's repair proven for one process; `nameless` and its two controls proven. Two processes: steps go between waiting writes, with and without the repair. Prototype P45 in jobs/giveway45.log; question to the architect in note/finding2.tmpl.md.
- last44.log: finding 1's new tests pass, three controls fail as they must; refs did not compile (repaired in C46): run all of refs again.
- main fd87247e (file M45): conflicts in docs/service.go (moves: suppress_slot.go, room_close.go; keep underDocumentLock in service.go) and store/background.go (main's noteHold plus `Completes`).
- implementer-6 pushes isNamedLink and QueueByKeys in refs/block_nodes.go to main: merge main once more after that.
- Finding 4: theorem-labs/agent-infra#29109, linked on the issue; the reviewer of #16330 reads it.
- Final run: run TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson alone, and skip it in cmd-dispatch.
- The jj copy infra-7364.background-callers holds OLDER files than C42 in places: read sources with git show.

# State 02:00Z, 2027-01-02
- Architect's decision a1e13252 (finding 2, three causes) is built: C50 = child of C46; G50 = C50 + main c5afb3e0 (edits in e50m). Scratch branch scratch/infra-7364-bc-h13.
- Runs at G50: jobs/store50.log (new tests, 4 controls, count of writes after batch 2, store, refs, docs), jobs/full40-rest50.log (vets, closes, graphcensus, cmd/dispatch), jobs/full40-api50.log.
- Do not wait for implementer-6's change on main. Timed rows of 5b run on the pushed head, main beside them, and need not hold the push.
- Told the architect: push expected at about 08:00Z today. tester-11 waits for a head from me; the handover names the drives of the order (two processes, one large document, three large documents in one issue) and the last batch.
- Body: pr/body39.tmpl.md has a new placeholder {ORDER} (the count with two processes).
- agent-infra#29109 is green at e56de709; it needs the reviewer.
- #16330 is a draft since 01:37Z: mark it ready at the push.

## 2 January, 03:33Z: what came after C51 (246512bf)
- **Row counts were wrong:** 1,000 copies = 6.3 M graph_tuples = a twelfth of production (78.7 M). Three comments and pr/body50.tmpl.md corrected. Timed rows of c-lock-background run on implementer-6's database at the pushed head, a copy for main and one for the change, shared_buffers 6.8 GiB. TestMeasureLockHolds needs a way to measure on a filled database.
- **Architect's decision 9c009266-caad-488f-9de0-997f268d8b24:** growing batch, with 4 proofs (test keeps its minute; a test of the rule; one timed row: largest document, a letter every 100 ms, an agent's edit every 2 s; log line). Deadline is 18:00Z on main, 08:00Z is a wish.
- **Edits not committed yet, in e55** (base C51): docs/block_index_pass.go (growth, `stopped`, log line), docs/block_index_batches_test.go (TestABatchUnderTheLockGrowsWhileItIsShort), ARCHITECTURE.md (one line), api/usecases/parent_status_repair.go (a stopped step tries again), cmd/dispatch/migrate_test.go (two tests). In e52: the model sorts by number.
- **Proven:** grows 6.8, 9.4, 11.7 s against not ended in 60 s (run of jobs/grow55b.log); one look 2.5 to 3.9 s.
- **Model faults (jobs/kinds54b.log):** lost wake at seed 14433 also in C46 and without placeStepsAnew; 11 of 20,000 plays wait > 30 ticks in both orders; write clock seed 4798 in the old order. state56 prints the state, and runs main.
- **Merge with main 0c6e1552 (M53):** tree T53, conflicts solved in e53m (background.go, project_proven_sessions.go, turn.go BeginInTurnAt).
- **Not this change:** TestEachCodeKeepsItsRenderedBytes (3 files missing on main), TestGitHubCounts*/TestServedAddressesLive (npm in the Job), event store tests.
- implementer-6 waits for the scratch merge with #17019 (46153a44).
- 04:10Z: api tree at G50 (jobs/full40-api50.log): all groups pass but TestALimitedMembersBoardShowsNoNumberOfAHiddenProject (ClickHouse) and TestEachCodeKeepsItsRenderedBytes (3 files missing on main).
- grow57 (jobs/grow57.log): e55 passes, 771 batch tests, 6 controls fail, migrate 3 of 3, its control fails.
- Queue: wake in claim (e58), model with derived limit (e58). model58b runs it. Seed 4798: write 9 behind step 7 behind write 3 that waits for a busy row; found[] of write 9 is stale; not repaired, older rule of passes().
- #22017 (INFRA-7423, head 33de1ce1, expected on main ~05:00Z) changes claim (t.found = nil), adds turn.stands and noteStandsAt. Put my repair on a main that has it, and play the seeds there without my lines first.
- Row 5b runs at ten-one commit 6f222876 (log /legion/scratch/tmp/rl/jobs/tenfold4.log, run sh in ten/rows.sh, switch ten/switch.py). Later: every row once at the final head, main once.
- New timed row 2d in e55 block_index_timed_typing_test.go (needs a build check).

## 2 January, 04:45Z
- G60 = e4e0df64 (C60 fed77bcd + main 5153c4f0) is on the scratch branch. Its run: jobs/round60.log.
- main's row 5b (jobs/tenfold4.log, command 6f222876): longest hold 2.811 s (1,900 paragraphs full of links, run 1, hold 47 of 103; 2.029 s of it read block_refs, a cold read), 2.07 and 2.35 s in runs 2 and 3; 103 holds, 84 to 95 s.
- 160,000 plays (jobs/model58b.log, jobs/state60.log): 11 over a limit, none a lost wake. 8598, 35396, 84683: a step that tried goes behind later writes, which wait for long work (the model excuses this only by number). 38429, 78958, 13x: seed 4798's kind (write in line for a busy lock, a step between). 46321: a write that found its row busy goes behind a step that waits for work. All rules of main.
- #22017: conflicts solved in e61m (turn_order.go, turn_passing_test.go) against its head 33de1ce1.
- 05:12Z: Git was slow because 8,780 pack files stood outside the multi-pack index. `git --git-dir=<common dir> multi-pack-index write` (40 s) repairs it: an object lookup fell from 30 s to 0.9 s.
