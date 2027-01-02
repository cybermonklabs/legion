# Tools of `edits-rules` (INFRA-8402)

Copy this directory to `/legion/scratch/tmp/er-tools` and a checkout of `infra-8402/edits-rules-wip` to `/legion/scratch/tmp/er-wt`.

- `commit-push.sh <message>` commits and pushes the checkout on `infra-8402/edits-rules-wip`.
- `push.sh`, `pushtry.sh` push a few commits from a small repository, in about a minute.
- `try.sh rules "show: 20" "ways: whole,named,parts"` pushes the working tree as a try, `row.sh <regex>` only some recorded rows, whose names are `<operation>: <row>`; 36 other tests always pass, so count past them.
- `seen.sh <commit>` prints the serving Job's answer from `out-serve4/log`.
- `serve4.sh` is the serving Job's script: `"$LEGION_REMOTE_TEST" --ref <commit> --class build-nosandbox-spot --cpus 14 --mem 24Gi --deadline 14400 --out out-serve4/log --sh "$(cat serve4.sh)"`.
- `job.sh record record.sh` records Go's answers at the head; `fetch.sh <gs url> <file>` fetches the artifacts; `rows_diff.py <new> <old>` compares them.
- `show.py <operation> <number>` prints a generated edit of seed 41, from `gen/`, which the serving Job also makes.
- `split.py <checkout> <base> <final>` makes one commit for each block of the plan, with `messages.txt`.
- `follow.sh <pod> <log>` follows a serving pod whose client has ended.
- `only-go.sh` and `only-go.mjs` make two edits from each example of `only-go-takes.txt`, record the answers of Go and compare.
- `docs12.sh <commit> <name>` runs the 12 targets of `docs_test` that failed once.
- `probe.sh <test file>` runs a test file of your own in the serving Job, in place of `tests/edit-rules.test.ts`; `bazel.sh <commit> <name> <label>...` runs Bazel labels in a Job; `take.py <new> <old>` takes recorded answers in and keeps rows that differ only in random ids.
