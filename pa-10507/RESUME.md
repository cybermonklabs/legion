Scratch of task private-answer. Put these files back into one directory, and change the paths in the scripts if it is not /legion/scratch/tmp/pa-10507.
- new.commit: the repair (4fca9d93) merged with main 8288a090, pushed as legion/INFRA-10507.scratch-final.
- orders-old2.commit: the changed program on b19a5b59, pushed as legion/INFRA-10507.scratch-orders-old.
- Not run yet: mutations-run.sh on new.commit; orders-run.sh on both commits for "another repository"; labels.sh on new.commit.
- make_body.py reads body-values.json: head, id_rows, not_proven, runs.
