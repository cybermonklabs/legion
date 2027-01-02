# State at 13:55 UTC on 2 January, before the pod's replacement

Code: `infra-8402/edits-rules-wip` at `76ffb00535`. Nothing else is unpushed.

## Runs in the cluster

- **Serving Job** `legion-rt-sn4nw`, run `20270102T122432Z-e39d762be2fd-2e43`, ends at about 16:35 UTC. Follow it with `follow.sh legion-rt-sn4nw-q4vff out-serve4/log <time>`; if it is gone, start `serve4.sh` again.
- **Bazel**, eight labels at `fc6cdb192f`: `legion-rt-msnsj`, run `20270102T134506Z-fc6cdb192fe1-a893`. Its log is copied to `gs://theorem-build-io/out/legion/<run>/pod.log`.
- **Recording** of four rows at `76ffb00535`: Job `legion-rt-zmnn9`, run `20270102T135112Z-76ffb005355c-24df`, was running at 13:58. Artifacts: `gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz`, then `take.py`.
- **The 413 examples**, done: `gs://theorem-build-io-us-central1/results/legion/20270102T133644Z-8ec874563197-76dd/artifacts.tar.gz`, `out/only-go.jsonl` (1,624 edits with Go's answers).

## Open

1. The reply to `04f7da8f-df1e-43ec-8129-33a8551241b3` is posted. 15 edits of 10 examples still differ (109, 111, 115, 131, 133, 136, 137, 140, 142 and 171), all in the writer: the first paragraph of a list item is emptied and another paragraph follows. implementer-16 has the repair in the next commit on `infra-8402/reading-editor-next`.
2. Add a recorded row for the plain list item (example 171), beside `emptied-first-paragraph-of-a-task-item`.
3. Take in the recorded answers of four rows. `refused` must not come back in the row `emptied-only-paragraph-of-a-task-item`.
4. Repair what the Bazel run at `fc6cdb192f` showed. Passed: `gazelle_test`, `doctext_test`, `editorcode_v8_test`, `typecheck`. Expected: `deadcode` names only `pmdoc.LayoutOf` (until `legion/INFRA-8402.reading-room` is joined), `bun_test_main_3` fails only on the two `...number...` rows that had no recorded answer. Open:
   - `docs/editcompare:edits` (281 recorded edits and 800 of seed 1): one edit gets **no answer**, `seed 1, edit 154`: front matter with an empty line first, and "a text of 17 bytes with starts at [0 17] does not fit its 2 blocks" (`doctext/splice.go:202`). **facts 27**, for example `seed 1, edit 418`, "the places of 0 blocks, and of 1" (`judge_test.go:165`). refusal 7, text 7 and reader 1: compare them with the known cases of the writer. blocks 1 is a row without a recorded answer.
   - `doctext/doctexttest:doctexttest_test`: `edit-peer.ts` imports `../src/engine-bundle.js`, and the target's checkout does not hold that source file. Look at the `data` of the target.
   - `doctext/editorcode:editorcode_test`, shard 1: `bun_test.go:109` and `:267` differ on corpus files ("the words are", "the text is the same false"), and `codec_test.go:330` says "a block stands at 50 to 52 of 51 bytes". Not known yet whether the base `7952751956` fails the same way: run it there first.
5. Merge the commit from `infra-8402/reading-editor-next`, take rows out of `STILL_DIFFER`, run the full try and the 413 examples again (`probe.sh probe2.ts` is the quick way).
