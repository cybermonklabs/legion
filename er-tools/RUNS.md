# State at 13:55 UTC on 2 January, before the pod's replacement

Code: `infra-8402/edits-rules-wip` at `76ffb00535`. Nothing else is unpushed.

## Runs in the cluster

- **Serving Job** `legion-rt-sn4nw`, run `20270102T122432Z-e39d762be2fd-2e43`, ends at about 16:35 UTC. Follow it with `follow.sh legion-rt-sn4nw-q4vff out-serve4/log <time>`; if it is gone, start `serve4.sh` again.
- **Bazel**, eight labels at `fc6cdb192f`: `legion-rt-msnsj`, run `20270102T134506Z-fc6cdb192fe1-a893`. Its log is copied to `gs://theorem-build-io/out/legion/<run>/pod.log`.
- **Recording** of four rows at `76ffb00535` (`job.sh record4 record.sh`): no Job existed yet when this was written. Look for a Job of this session with that commit; otherwise start it again. Artifacts: `gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz`, then `take.py`.
- **The 413 examples**, done: `gs://theorem-build-io-us-central1/results/legion/20270102T133644Z-8ec874563197-76dd/artifacts.tar.gz`, `out/only-go.jsonl` (1,624 edits with Go's answers).

## Open

1. The reply to `04f7da8f-df1e-43ec-8129-33a8551241b3` is posted. 15 edits of 10 examples still differ (109, 111, 115, 131, 133, 136, 137, 140, 142 and 171), all in the writer: the first paragraph of a list item is emptied and another paragraph follows. implementer-16 has the repair in the next commit on `infra-8402/reading-editor-next`.
2. Add a recorded row for the plain list item (example 171), beside `emptied-first-paragraph-of-a-task-item`.
3. Take in the recorded answers of four rows. `refused` must not come back in the row `emptied-only-paragraph-of-a-task-item`.
4. Read the Bazel results. `deadcode` names `pmdoc.LayoutOf` until `legion/INFRA-8402.reading-room` is joined.
5. Merge the commit from `infra-8402/reading-editor-next`, take rows out of `STILL_DIFFER`, run the full try and the 413 examples again (`probe.sh probe2.ts` is the quick way).
