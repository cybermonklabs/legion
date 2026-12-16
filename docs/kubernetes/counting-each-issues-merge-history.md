# Counting each issue's merge history

`legion merge-history-report` counts the recorded issues of a project by what the daemon's record shows of each issue's merge.
It reads the database that the file's `postgres_dsn` names, in one read-only transaction, and it migrates and writes nothing.
So it also reads the database of a release before this one, whose issues hold no merge snapshot.

```sh
legion merge-history-report --config <legion.yaml> --project <PROJECT> --repo <owner/name> --repo <owner/name>
```

Each issue is in one class, which the command derives from the rows at each run, and which no row stores:

- `ANSWERED`: a row proves the merge.
  It is the issue's merge snapshot, its merged pull request row whose base is not another issue's branch, its task's own merge into an ancestor issue's branch, or a production check of a pull request other than 0 that the record does not hold as another issue's or as a merge into another issue's branch.
  A merge into another issue's branch that is not an own merge into an ancestor is not the issue's merge.

- `PARTIAL`: rows name the issue, and none proves a merge.
  They are a pull request row that did not merge or that merged into another issue's branch without counting as its own merge, a clock that a clear kept, a production check of pull request 0, or a production check of another issue's pull request, such as the merge that carried a stacked change to the default branch.
  Where the record keeps neither the pull request's row nor its clock, it cannot tell whose pull request a check names, and the check counts as `ANSWERED`.

- `NONE`: no row bears on the merge.
  This does not prove that the work never merged.

`--repo` counts only the issues on that repository, compared without case: give it once for each repository.
Without `--repo` the command counts every recorded issue of the project, and without `--project` it counts the file's own project.
Each line of the report is a name and its values:

- `project` and `repos`: the selection, where `all` is every repository.

- `snapshot_at`: the time of the database snapshot that the counts are of.

- `selected`: the count of issues, then the key of each.

- `ANSWERED`, `PARTIAL`, `NONE` and `total`: `issues`, `done` (in the phase `done`), `requested` (done, and Dispatch shows `todo`) and `missing_metadata` (an `ANSWERED` merge whose base or final head is unknown).

A count that the command could not read is `UNKNOWN`, never 0.
Then the report ends with a line `unknown` and one of four codes, and the command exits 1.
For `config`, `connect` and `read` the error goes to stderr, and `empty` writes none:

- `config`: the file was refused.

- `connect`: the database was not reached.

- `read`: the read failed, or the database's catalog shows no record.

- `empty`: the selection holds no issue.

With `--read-candidates` the command does more than count the record: after it prints the counts, it reads the merge candidates of each `PARTIAL` and `NONE` issue over Dispatch and GitHub, and applies nothing.
It writes neither the record nor an outbox row, and its reads take the database's one merge read slot, so they stand one at a time with every other reader of it.
It reads each issue's links and results from Dispatch and each candidate pull request from GitHub, through the file's `dispatch_url`, `dispatch_token_file` and `github_apps`.
A candidate that GitHub answers merged into the branch of another issue's pull request that the record holds answers no issue, as in the daemon's own merge read.
That judgment reads the record through this release's store, so on a database older than `20261203030000_merged_into_issue_base`, whose pull request rows lack the column that store reads, a merged candidate whose base is not the issue's default branch ends the run with its candidate counts `UNKNOWN`.
`--progress` names the private file (`0600`) the reads save their progress in and resume from, and is required with `--read-candidates`.
The file holds a header of the project, the database the `postgres_dsn` names (its host, port and database name, and no credential) and the repository selection, and a resume refuses a file whose header differs, naming each field that differs and both values, as a file read against another database, project or selection would.
`--max-gets` bounds how many of the candidate reads' GET attempts one run makes, at most one pass's eight, which is also the default; a run that stops short resumes from the progress file at its next run.
A count, in `--max-gets` and in `gets`, is one attempt, saved before it is sent: a links read against a Dispatch that does not serve the issue row read sends up to three GETs for that one attempt, the row read and then the issue's `/api/v2` and `/api/v1` detail reads.
`token_requests` counts the token leases the candidate reads asked for, which the mint mostly serves from its cache; neither it nor `gets` counts the mint's own requests to GitHub, which are counted nowhere.
`--github-api` is GitHub's REST root the reads ask, `https://api.github.com` by default; a root whose scheme is not `https` is refused, except on a loopback host, so the App's tokens never cross a plain-HTTP hop.
The candidate reads print, for `PARTIAL`, `NONE` and their total, the `candidates`, those `answering`, those completed and `unread`, and those `unfinished` (`unfinished_active` where their automatic retries go on, `unfinished_wait` where they stopped), and a `read_cost` line of the `gets`, `retries`, `uncertain` attempts, `passes` and their `passes_lower_bound`, `token_requests`, and `dispatch_downstream`, Dispatch's downstream work the daemon cannot see, which is always `UNKNOWN`.
The `read_cost` line's `gets`, `retries`, `uncertain`, `passes` and `token_requests` are the running totals of every run that wrote the progress file, not this run's alone, while the `candidates` counts cover only this run's selection.
The command prints these candidate lines only after it has read the counts, so a `config`, `connect`, `read` or `empty` failure prints the counts' `unknown` line and no `read_*` line.
A run that could not read prints each candidate count `UNKNOWN` and exits 1.
