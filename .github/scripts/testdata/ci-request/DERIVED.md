# What this directory holds for `ci-request.test.sh`, and which of it is derived

`README` is the capture record of `.github/scripts/testdata/ci-scope/` at `ff15ef1a`
(`refs/remotes/origin/legion/INFRA-7843`, this issue's old-layout head), copied unchanged. So are
the files it describes, every one but `fixture-jobs.yaml` and `gh`: `fixture-jobs.yaml` was the old
router's job list, which INFRA-7843's source classification excludes, and the admission of #7520's
layout reads no job list; `gh` is the file at `ff15ef1a` with the prefix of its variables changed,
as below. Each other copy is byte for byte the file at `ff15ef1a` (`git show ff15ef1a:<path>`,
compared by SHA-256).

Read `README` with these changes of name. `ci-scope.sh` is now `ci-request.sh` and `ci-scope.test.sh`
is `ci-request.test.sh`; each `CI_SCOPE_GH_*` variable of the stand-in is now `CI_REQUEST_GH_*`;
`ci_router_outputs.py` and its harness are gone. Its sections "Live captures", "Derived fixtures"
and "What `gh api --paginate` prints for a list of several pages" hold for the files here as
written. "Fixture jobs" names the file this directory does not hold. "Stand-in `gh`" holds for
`gh` here, whose one change from the file at `ff15ef1a` is that prefix.

## Derived here, not captured

Each file below is made from a captured or derived file of `README` with the one edit its command
makes. After the edit, `node_modules/.bin/biome format --write <file>` (Biome 2.5.15) formatted it,
as the lint job's whole-tree Biome check requires. Formatting changes no value.

- `pull-one-closed.json`, which the command `jq '.state = "closed"' pull-one.json` writes: #7154
  read closed.
- `pull-one-other-branch.json`, which the command `jq '.head.ref = "legion/INFRA-7726"' pull-one.json`
  writes: #7154 read with another head branch, #7153's, from the capture `README` names under
  "Live captures".
- `pull-one-fork.json`, which the command `jq '.head.repo.full_name = "someone/legion"' pull-one.json`
  writes: #7154 read as a fork's.
- `pull-one-moved.json`, which the command
  `jq '.head.sha = "0951aead1a29e342d0fdade721ceaf64cdd9a35c"' pull-one.json` writes: #7154 read
  after its head moved on, to #7153's captured head.
- `pulls-one-symbols.json`, which the command `jq '[.[] | .head.ref = "fix+docs&x#y%z"]' pulls-one.json`
  writes: the branch's open-pulls list of a branch whose name holds `+`, `&`, `#` and `%`. Each of
  these reaches GitHub whole only as `-f head=...`, not in a query string.
- `pull-one-symbols.json`, which the command `jq '.head.ref = "fix+docs&x#y%z"' pull-one.json`
  writes: the same pull request, read directly.
- `commit-pulls-page-two.json`: a commit's pull requests on two pages, as one array, the shape
  `gh api --paginate` prints. Page one is full: 100 open pull requests whose head is another commit
  (`338c6da3…`, the commit of `commit-pulls-inside.json`). #7207, whose head is the commit, comes
  after them:

  ```bash
  jq -c --arg other 338c6da3cadc340c3ab6192ec6734f674d7b9efe \
    '[range(100) as $i | .[0] | .number = 9001 + $i | .head.sha = $other] + .' \
    commit-pulls-head.json > commit-pulls-page-two.json
  ```

## Made by the harness at run time

`ci-request.test.sh` writes these into its own temporary directory, never here:

- copies of `.github/ci/configurations.json`: one with a `formal-models/ci` pattern set, the deep
  run's source job, which #7520's file does not hold yet (plan `#model-binding`); one without
  text-checks' pattern sets; and a file that is no JSON;
- the stand-in of `ci-replacement.sh` that the hand-off cases read;
- the controls' copies of the step, among them `alias-is-head-branch`, which reads #7207's object of
  `commit-pulls-head.json` with `head.ref` set to the run's branch.
