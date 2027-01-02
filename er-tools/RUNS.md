# Runs under way, 2 January, 13:20 UTC

- serve4: job builds/legion-rt-sn4nw: sh at e39d762be2fd on build-nosandbox-spot (native), test container 14 CPU 24Gi; run 20270102T122432Z-e39d762be2fd-2e43
- `record3` (run 20270102T132247Z-6583b877b457-cf16): taken in.
- `out-og`: answers for `answers.jsonl` and 413 of the 414 examples of `only-go-takes.txt`, started from `8ec8745631` (`only-go.sh`); artifacts under `gs://theorem-build-io-us-central1/results/legion/<run>/`. Take `answers.jsonl` in with `take.py`, then drop `refused` from the row `emptied-only-paragraph-of-a-task-item` if it comes back.
- `docs_test`: the 12 targets that failed once all pass at `19363f24dd`. At the base `7952751956`, `docs_norace_joined_text_test` failed.
