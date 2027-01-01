Scratch of task private-answer. Put these files back into one directory, and change the paths in the scripts if it is not /legion/scratch/tmp/pa-10507.
- new.commit: the repair (4fca9d93) merged with main 8288a090, pushed as legion/INFRA-10507.scratch-final.
- orders-old2.commit: the changed program on b19a5b59, pushed as legion/INFRA-10507.scratch-orders-old.
- Not run yet: mutations-run.sh on new.commit; orders-run.sh on both commits for "another repository"; labels.sh on new.commit.
- make_body.py reads body-values.json: head, id_rows, not_proven, runs.
- Runs on the cluster whose clients were ended with kill -9 at 21:04Z, so that the Jobs go on (namespace builds, manager theorem-multikueue, stored under gs://theorem-build-io/out/legion/<run>/):
  - program at b19a5b59, "another repository": Job legion-rt-p5vzs, run 20270101T205546Z-be676c4fae2d-3e55.
  - tests and each part taken out, at new.commit: Job legion-rt-hzt6d, run 20270101T205654Z-17c2fa742bb1-8e5c.
- To restore: git fetch origin legion/INFRA-10507.scratch-notes, then git archive FETCH_HEAD pa-10507 | tar x
