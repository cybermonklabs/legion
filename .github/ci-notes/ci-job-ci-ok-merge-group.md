# Notes for the ci-ok-merge-group job's steps

The derivations of `.github/workflows/ci.yaml#ci-ok-merge-group`, the verdict of a merge-group run:
what the job does, and why it needs no job and waits in place for the jobs it judges (the first section),
then its limits, its runner and its steps, and its requests to GitHub.
The job's own `# why:` line names the section on its limits, its runner and its steps.
Its refusal of a re-run attempt, its hold and its reconcile step are the ones the `ci-ok` job ran on a merge group,
and the `# why:` lines of the first two name the sections of .github/ci-notes/ci.md that say why each is a step.
A value's own arithmetic stays beside the value.

## The merge-group verdict starts with the run and waits in place

On a merge group, ci-ok is the job `ci-ok-merge-group` (`.github/workflows/ci.yaml#ci-ok-merge-group`).
It needs no job, so GitHub creates it with the run, beside `changes`, `pr-title` and `cancel-started`,
and it waits on its runner until each job it judges has ended, by one rule.
It carries the refusal of a re-run attempt, the verdict, the hold and the reconcile step that the `ci-ok` job carried for a merge group before.
The `ci-ok` job runs on every other event, and still needs every job it judges
(.github/ci-notes/ci.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router).
The job's limits and the shape of its steps are derived below (#its-limits-its-runner-and-its-steps).

Its `name:` is `${{ github.event_name == 'merge_group' && 'ci-ok' || 'ci-ok (not run)' }}`,
and its `if:` is the name's own condition, `github.event_name == 'merge_group'`.
GitHub reports a job that its condition skipped as a passing check of that name
(GitHub's "Troubleshooting required status checks", "Handling skipped but required checks"),
and evaluates no name for a job it skips, so every other run posts the expression's text, never a passing ci-ok.
The `ci-ok` job's `if:` keeps it off a merge group, and its name is an expression too, so its skipped run there posts no ci-ok either.
`private-names` uses the same pattern (.github/ci-notes/ci.md#the-private-names-job-on-a-merge-group).
`.github/scripts/ci_filter_coverage.py#ci_ok_carriers` reads which jobs can carry ci-ok on each event the router runs on,
and check-ci-filters.sh refuses an event on which two can, and a pull request or a merge group on which none can.

Needing no job takes the verdict's wait for a runner off a merge group's path.
A verdict that needs `changes` is created when `changes` ends, together with the work, and waits for a runner beside it:
when that wait is longer than the shortest work's wait and run together, it starts after the work ends.
A verdict created with the run waits beside `changes` instead.
The CI review of 2026-12-04 measured two jobs created in the same second starting 0.25 to 0.5 minutes apart at the median,
and the last judged job ends at least one `changes` run and one `lint` run after that, 0.8 and 6.7 minutes at the median,
so the verdict starts first: an inference from those figures, not a reading of this job.
The same review measured the `ci-ok` job's own wait for its arm64 runner, once its needs had ended, at 2.0 to 8.1 minutes at the median on a green merge-group run
(2.0 over a sample of the week's runs, 8.1 over those of 2026-12-03 to 2026-12-04, at main's layout then),
and at 2.8 on a green pull-request run, for a run of about 6 seconds:
that wait is what this job takes off a merge group's path.
docs/solutions/github/join-a-job-to-the-ci-router.md records that wait as 14 s, on the run that first moved the router's jobs to arm64;
that guide is a record of its time, and stays as it is.

It judges `changes`, every other job of ci.yaml and every job of a workflow that ci.yaml calls, but the jobs CI_OK_EXEMPT names;
a caller that CI_OK_EXEMPT names takes its whole called file out.
.github/scripts/ci-ok-judged.jq reads that set off ci.yaml and the files it calls, as ci-ok-classes.sh reads ci.yaml,
with the name GitHub lists each called job under and the number of legs of each matrix job.
So a new job joins this verdict with no line to add, where the `ci-ok` job still needs its id in its `needs:`
(.github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs).
CI_OK_EXEMPT names both verdict jobs, and a job it names is outside both verdicts' accounting
(.github/ci-notes/ci.md#the-jobs-outside-ci-oks-accounting).
ci-ok-judged.jq refuses, naming the job, a judged job whose `name:` is exactly one `${{ … }}` expression, `${{ matrix.<key> }}` included,
a judged job whose `name:` holds an expression other than `${{ matrix.<key> }}` (any expression, for a job with no matrix),
a judged caller whose `name:` holds any expression, a judged matrix job whose matrix holds an expression in a value, with a `name:` or none,
and a job of a called file that calls another file.
GitHub lists each such job under a name the set cannot read:
it lists a skipped job whose name is one expression under that expression's text with no `${{ }}`
(run 47226227529 lists its skipped `private-names` so),
where a name with text around the expression keeps the delimiters (run 47369406079 lists `envoy-e2e-local / envoy-refill (${{ matrix.scenario }})`),
it evaluates `github`, `inputs` and `vars` in a `name:` and in a matrix value,
and it lists a job of a file that a called file calls as `<caller> / <inner caller> / <job>`,
so the rule would keep the job unfinished until the run's bound.
Case I1 of .github/scripts/ci-ok-merge-group.test.sh runs `judged` over the repository's workflows in `test / test`,
so a pull request that adds such a job fails there.
At run time the wait writes no `needs` on a refusal, so the verdict fails.
.github/scripts/ci-ok-ended.jq is the one rule that says whether each judged job has ended,
over one full read of the run's jobs and the replacement script's answers on that read,
the records .github/scripts/ci-ok-replace-lines.jq parses out of the script's lines, which the rule and the wait both include:

- A caller that the run lists under its own id as `skipped` has ended, skipped, and the jobs of its called file are not expected.
  GitHub lists such a caller as one job and never lists its called jobs:
  run 47066326538 lists `browser-image`, `worker-image`, `ci-images`, `tool-fallback` and `tool-fallback-arm` so.

- A job of ci.yaml that the run does not list has not ended, and neither has a job that a running caller's file declares and the run does not list.
  GitHub creates a called job with a `needs:` of its own only when that need ends, and lists it then, `skipped` included:
  run 47226227529 listed `worker-image / attest` as `skipped` one second after `worker-image / build` ended,
  so a rule that ended once every listed job had ended would conclude in that second.
  A matrix job is listed once the run lists every leg its declaration counts,
  or lists it once under its bare id or its unevaluated `name:`, as GitHub does for a matrix job that ended before its legs were made
  (run 47317346894's `dispatch-browser-pr / alone`, `skipped`).

- A job cancelled from outside its run has not ended while the replacement script answers `upload` or `replacing` for it,
  and has ended with the replacement run's conclusion once the script answers `replaced`.
  When the script answers `no-replacement`, with its cause, the job has ended on that read, as a failure of the group:
  the verdict fails naming that cause, holds the failure as any other, and does not wait for a run that will never be made.

- Any other completed job has ended, with its conclusion, a cancel at its own limit included.

Then the wait builds `NEEDS` from that read, a called workflow's jobs folded under their caller, in the shape `toJSON(needs)` gives
(.github/ci-notes/ci.md#needs-is-tojsonneeds-changes-result-and-outputs-with-every-other-jobs-result),
and the verdict step runs .github/scripts/ci-ok.sh over it as the `ci-ok` job runs it.

While a judged job is unfinished, the wait reads the run's jobs in full every 60 seconds, whatever its other reads show:
`actions/runs/<id>/jobs?filter=latest`, 30 jobs a page and every page, as ci-ok-report.sh reads them,
on a grid that starts with the first full read, so the time a read takes moves no time of the grid.
It does not wait for a change it sees first:
a job GitHub creates and a cancel ends between two 30-second reads leaves the queued and running sets as they were, and only a full read shows it.
Halfway between two full reads it polls, with one conditional request for the head's check runs that are `queued` and one for those `in_progress`
(`commits/<head sha>/check-runs?status=…&filter=all&per_page=100`),
and counts only the check runs of the judged jobs that the last full read left unfinished, by id, in this run and in each replacement run it follows.
A poll that counts none starts a full read at once, and so does one that names a judged job the last full read did not list yet,
or a page of 100 check runs none of which counts, since no later page is read;
that full read alone decides.
Once a poll counts none, the wait sleeps no more: the last full read starts at once,
and the verdict and the reconcile step follow with no sleep of their own,
so the verdict adds at most 30 seconds of wait after the last judged job ends, except while it holds a failing verdict.
The 30 seconds keep the time from the last job's end to the verdict under 60 seconds at the 90th percentile:
at most 30 seconds to see the end, at most 20 for a full read of four pages (ci-ok-report.sh's header measured 0.9 to 4.9 seconds a page),
1 to 3 seconds of the verdict's own steps, and at most 5 for the reconcile step's one read.
A run that selects every job lists about 122 (run 46179591750, a pull-request run), so its fifth page adds up to 5 seconds.

Those bounds hold when GitHub answers each read at its first attempt.
For a job cancelled from outside, they count from the first full read on which the replacement script answers that its work is replaced, as the replacement's clock below says.
Every read the verdict decides from (the run, its jobs pages, the `changes-outputs` artifact, the group's replacement runs)
goes through `.github/scripts/gh-read.sh#gh_read`: three attempts, and a wait for a spent API budget, within the run's 170-minute bound.
A read that took more than 5 seconds, or more than one attempt, is named in a warning with its time,
and a full read still running when the next falls due delays that one, which starts the moment it ends; the grid holds after it.
A read the verdict decides from that GitHub refuses at every attempt fails the verdict,
and so does a refusal of the replacement script's own reads, which the script reports by its exit status.
A poll makes one request per route with no retry and no wait for a budget, and a poll refused, or cut at the next full read, reads as a judged job still unfinished.
The first read, of the run's creation time, waits for no spent budget and stops each attempt at 30 seconds:
it gives the bound every later read waits within.
The reconcile step's refused read warns and leaves the verdict as it is, as it always has.

`gh api` exits 1 on a 304 answer to a request that carries `If-None-Match`, and gh_read has no path for that answer and tries every failure three times.
So each poll goes through `.github/scripts/gh-read.sh#gh_read_conditional`:
one curl request, never `gh api`, which follows a redirect with a second request;
`If-None-Match` with the ETag from a per-request snapshot of the route's kept ETag and body;
a 304 read as that snapshot's unchanged answer, never the body another request may have installed meanwhile;
and any other answer a failure after that one request, with no retry, no redirect and no wait for a spent budget, the kept ETag and body left as they were.
When a 304 carries a normalized or new ETag, the helper keeps it with that same snapshot's body through one atomic rename.
A 304 that repeats or omits the ETag returns the snapshot's body without rewriting the cache.
A 304 with no snapshot is refused, even if another request has since installed an answer.
No lock serializes the requests, and each call writes through files of its own.
GitHub does not count a 304 answer to a conditional request against the primary rate limit
(https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#use-conditional-requests-if-appropriate).

The script answers from reads of its own, which GitHub can answer behind the wait's,
so the wait may call it again on the same full read, with no sleep, by the rule of `.github/scripts/ci-ok-merge-group.sh#calls_more`, which that script's header states in full.
The rule's caps, with the cases of .github/scripts/ci-ok-merge-group.test.sh that hold each and the seconds of their calls:

| State the last call left on one full read | Calls after the first, on that read | Cases |
| --- | --- | --- |
| The script answers `replacing <run id>` for a run that the wait's own read of its `attempts/1` shows completed, every other kept run of its work has completed, and no work's answer is `replacing pending`: that answer may be a stale read of GitHub, and where a job of its work in this run is still unfinished, `replacing` is the script's true answer | The call due, then again while that holds, at most two in all | R35i, whose dispatch returned its run id (30 and 31, the second call answering `replaced`; with the script's read 31 seconds late, 30, 31 and 32, the third answering `replaced`, or 30 and 31 and then the read at 60); R35h, whose script's list shows the run running (60 and 61); R35l, whose id is learned at 30 (two or three calls on each of the reads at 30, 60, 90 and 120, all `replacing`); R35n, dispatched with its id (two or three calls from 60, all `replacing`, then 90 and 91, the extra call answering `replaced`); R42c's second-40 case and R35j (a) and (c), whose `merge` in this run still runs (two or three calls, all `replacing`) |
| The script answers `replacing pending` for a work, and the wait's own list of the group's runs shows a run of that work that no answer names, whose `attempts/1` the wait reads completed | One while the answer stays `replacing pending`; where that call names the run, the first row's rule allows one more, up to two after the first in all, which the wait may make or leave to the next 30-second read | R35h, whose script's list omits the run (60 and 61); R35o, whose script's list omits the run at 60 and names it at 61, with a stale attempt read (60, 61 and 62, the third answering `replaced`, or 60 and 61 and then the read at 90); R35q, the same with the attempt read still stale at 62 (60, 61 and at most 62, all `replacing`, then the read at 90); R35i, whose dispatch returned no run id (60 and 61); R35k with no daemon-go replacement (60 and 61) |
| One work's answer is `replacing pending` while another's is a stale `replacing <run id>`, as in the first row | One, by either rule above, although the stale run alone would allow two | R35k, whose daemon-go dispatch returned its run id, or whose run the script found at 30, or whose run the extra call at 61 found (60 and 61); R35m (two calls 5 seconds apart on each full read to 600) |
| An answer is still `replacing` once the calls reach their cap, or once the wait leaves the further call | None: the work waits for the next 30-second read, which starts a full read at once where the poll counts no judged job unfinished, and that read's calls have the same caps | R35n, whose dispatch returned its run id and whose script reads its `attempts/1` 46 seconds late (decided on the read at 90); R35i's no-run-id upper-cap case, R35q and each R35k case (decided at 90); R35l's learned-id case (decided at 150); R35m (every 30 seconds until the answers change, decided at 630) |

The calls key on the script's answer, not on the dispatch:
a work whose dispatch returned no run id counts as named once an answer names its run, as in R35l, R35o and R35q, and in R35k with daemon-go's run found at 30 or by the extra call at 61.
A job of the work still unfinished in this run, as R42c's `merge` or R35j's, keeps `replacing` the script's true answer, and the calls stay within the same caps: in R42c's second-40 case the read at 60 makes the extra call and at most one more, all answered `replacing`, and the read at 120 decides.
Each cap is a maximum, not a count the wait must reach: the extra call due once the wait's own read shows the run completed is required, and past it the wait may make the further call or leave the work to the next 30-second read.
So each row that holds a cap of two accepts both, and rows R35i, R35l, R35n, R35o, R35q and R42c's second-40 case also run a copy that makes no further call (R35i, R35n and R42c's second-40 case), that keeps one call after a pending answer's extra call (R35o and R35q), or that keeps a learned id under the pending cap (R35l), as a positive control that must pass the row.
The times in the table are what this production does with each fixture; a row asks only the call due and the cap.
Rows R35h and R35i also run a wait that sleeps a second before an extra call, R42c's second-40 case one that makes no extra call, and R35i's still-pending case, R35l, R35n, R35q and R42c's second-40 case one that makes one call past the cap on each full read, and each fails there.
R35i holds its cap with the script's read 32 seconds late, where the calls at 30, 31 and 32 all answer `replacing` and the read at 60 decides: a fourth call on the read at 30, at 33, fails the row.
In R35k a wait that lets the id the extra call at 61 learns pass the stop for test, which still answers pending, makes a third call on the read at 60 and fails.
In R35o the call at 60 answers pending, the wait's own list and `attempts/1` show the run completed at 61, and the extra call at 61 names the run but still reads its attempt running.
This production then makes a further call at 62, which answers `replaced`, with no sleep on that read; the copy that keeps one call after the pending extra instead sleeps from 62 to 90 and first answers `replaced` there, and both pass the row.
In R35q the script's attempt read stays stale until 70, so a further call at 62 still answers `replacing`; a fourth call on that read, at 63, is past the cap, and the row fails it by the stand-in's log of calls and its request log of the run's `attempts/1`.
In R35n the replacement completes at 45, after its last job ends at 43.
The script's lagged `attempts/1` answers still say running to its call at 90 and completed from 91.
The wait's own completed `attempts/1` read at 61 triggers the extra call on the read at 60.
This production makes calls at 60, 61 and 62 and sleeps from 63 to 90; that poll counts none and starts a new full read, whose call at 90 still answers `replacing` and whose extra call at 91 answers `replaced`.
The fixture gives the first call at 0 no fake duration and every later call one second, so a wait that makes no call after the one at 61 sleeps from 62 to 90 and reaches the same reads.
A wait that instead returns to the 60-second grid after the cap sleeps from 63 to 120, skips the read at 90, and fails the row.

Only the replacement script decides that a work is replaced, and with what conclusion.
So the replacement's clock is the script's answer: a replacement run, whether its dispatch returned its id or a later answer named it, ends for the bounds above at the first full read on which the script answers `replaced` for its work.
GitHub can show the run completed earlier, to the wait's own reads or to the script's, by more than one 30-second read, and no such earlier read starts the bounds:
in R35l the script learns the id on the read at 30, whose list shows the run completed, but answers `replacing` there and on the next three reads at 60, 90 and 120.
It first answers `replaced` on the read at 150, which starts the bound; no sleep follows that read's start.
The wait's own completed `attempts/1` read at 31 triggers the extra call due on that read, and the script's `attempts/1` reads lag by 130 seconds.
The read at 30 prefetches the authoritative replacement's `changes-outputs` once its calls end, at 33 after this production's three; the read at 150 reuses them, with one artifact list and one download in all, and NEEDS selects test from those outputs, never this run's.
A verdict that concludes from its completed run list before the script answers `replaced` instead concludes on the read at 30 and fails the row.
The trail of the script's reads behind the wait's therefore leaves no gap in the bounds: the 30 seconds of wait count from the start of the read whose call answers `replaced`.
At its end the wait logs one line for each replacement run, which names that full read and its call as the run's end for the 30-second bound.
When a call instead answers `no-replacement`, the line names the read on which the work ended without a replacement, not a replacement bound.
Beside it, and starting no bound, the line gives whether the run's dispatch returned its id, the full read and call that first named it, the wait's own full read that first showed it completed, the completion GitHub gives it, and the end of its work's jobs in this run:
raw elapsed time, kept apart from the bound's clock.
A pending answer classifies that dispatch only when its call was at or after that run's creation and no later than the read that first named it; an earlier attempt's pending answer does not classify a later attempt.
The rows of .github/scripts/ci-ok-merge-group.test.sh that replace a work find, in the stand-in's log of its calls, the full read whose call first answered `replaced`.
They convert the fixture's times to the wait's grid from the whole second of the first jobs-page request in the stand-in's request log, independently of the wait's saved `t0`.
Where that read is the last, they check that no sleep follows its start (R11f, R11g, R35, R35b, R35c, R35d, R35h, R35i, R35j, R35k, R35l, R35n, R35o, R35q, R42c),
and they check that the wait's line names exactly that read as the run's end (R11g, R35c, R35h, R35i, R35j, R35k, R35l, R35n, R35o, R35q).
In R35j (b)/(c), executable log-reader negative controls take the raw completion or the wait's first read that showed the run completed as the run's end; each reads an earlier time and fails the row's assertion, without mutating a script copy.
R35p separates the first `replaced` read from the last: test's replacement first answers `replaced` on full read 2 at 60, while daemon-go leg 3 runs until 95, and full read 3 at 120 answers `replaced` again before the wait ends at 121.
Its log must still name full read 2 as the replacement's end; a control that chooses the last deciding call instead logs full read 3 and fails that check.
R35m's two replacement runs completed, by GitHub's clock, before its first full read; the script answers `replaced` first on the read at 630, and the wait ends at 635 seconds.

The wait's requests in each of these states, and what row R35m checks of them, are counted in the last section (#its-requests-to-github).

The replacement script asks, at most once in a group, for one upload of `merge-group-work`, a directory it names.
The wait step then writes `upload_dir` to its outputs and ends with no `needs`,
the job's one `actions/upload-artifact` step uploads that directory (`continue-on-error`, within 1 minute, kept 7 days),
and the verdict step first resumes the wait from what the wait step kept, its grid and its bound,
with a full read at once that hands the script the upload's outcome (`MERGE_GROUP_WORK_UPLOAD`).
An upload that failed makes the script answer `no-replacement`, which fails the group on that read.
The reads pause for that one step, and the bounds above hold again from that full read.

The wait stops at the run's age of 170 minutes, the `created_at` of its first read plus `CI_OK_WAIT_AGE_SECONDS` (10,200 seconds),
in the wait step and in the verdict step's resumed wait alike.
That is the hold's own age bound (`CI_OK_HOLD_AGE_SECONDS`), ten minutes under the queue's 180-minute check timeout:
past it, the queue has already removed the group.
The wait hands gh-read.sh that instant as `GH_READ_DEADLINE` for every later read, the replacement script's among them:
no retry, no wait for a spent budget and no request crosses it, a read in flight is cut there, and no read starts after it.
gh_read fails a read that deadline refuses or cuts with a status of its own, `GH_READ_DEADLINE_STATUS=79` (`.github/scripts/gh-read.sh#GH_READ_DEADLINE_STATUS`),
and the wait stops without another attempt when a read returns that status.
A wait cut there has not seen the run through, so it leaves `refused`, the verdict step fails before ci-ok.sh runs,
and the hold step runs and ends at once on its own age bound, the same instant.
The hold counts its age from the `created_at` the wait kept, which ci-ok-merge-group.sh hands it (`CI_OK_HOLD_CREATED_AT`), so it reads no creation of its own.
It takes that value only in the REST API's shape, a UTC time to the second (`YYYY-MM-DDTHH:MM:SSZ`), and fails before any read on any other nonempty value, even one GNU date reads.
Row R49b of .github/scripts/ci-ok-merge-group.test.sh runs the hold step over a state directory that keeps `tomorrow`: the real hold fails naming it, with no git ls-remote and no request to GitHub.
Where the wait kept none, ci-ok-merge-group.sh hands the hold `CI_OK_HOLD_RUN_SECONDS` of 10,200 instead,
and the hold reads the run's creation itself, or counts from its own start should GitHub refuse that read, as the header of .github/scripts/ci-ok-hold.sh says.
The verdict step's ci-ok.sh and the reconcile step read under the same deadline:
ci-ok.sh reads GitHub only for a job that failed (runner-shutdown.sh), so a group whose jobs all passed passes whenever the step runs,
and a refused read of the reconcile step only warns.

The job holds one arm64 runner through each merge-group run.
In the week the CI review of 2026-12-04 read, 1,913 merge-group runs lasted 27.8 minutes on average from creation to their last update,
so the job holds about 53,000 arm64 runner-minutes a week, about 5.3 runners at any time:
at 735 merged pull requests a week, about 72 runner-minutes for each, and the CI work's budget of 300 runner-minutes for each merged pull request counts them.
The same verdict on every pull-request run would hold about 431,000 a week, about 43 runners at all times,
so the pull-request verdict keeps needing its jobs: the merge queue, not a pull request's own run, sets how fast changes merge.
The price falls as merge-group runs get shorter and as fewer of them fail.

The job has no `needs` edge to `changes`, so it reads `changes`' result off the run's jobs, with every other job,
and its outputs from the `changes-outputs` artifact: one file, `changes-outputs.json`, which `changes` uploads in its last step, only when it succeeded.
The `ci-filters` artifact is no such source:
`changes` uploads it, in its step "Keep the filters this run computed", before the `dorny/paths-filter` step that sets the outputs.
The wait reads the artifact once, at the first full read that finds `changes` ended `success`:
of that run's `changes-outputs` artifacts, the one created while that `changes` ran at the run's attempt 1, downloaded by its id.
Preparation, download and extraction form one attempt of `.github/scripts/ci-ok-merge-group.sh#changes_artifact`, retried together by gh_read.
Either a failed download or a failed unzip retries from an empty directory, including another download, up to three attempts with the same 10- and 20-second pauses and spent-budget handling within the run's bound.
Exhaustion or a refused budget wait leaves `changes` unread and fails the verdict; a deadline cut fails the verdict on the bound.
The attempt runs in a fresh bash that holds only that function, the shared helper `.github/scripts/gh-read.sh#_gh_read_forward`, and two arguments: the directory and the artifact's route.
gh_read keeps `timeout --foreground --kill-after=1`, which signals that bash alone, so the bash runs gh through that helper, which forwards TERM, INT and HUP to gh and returns once gh is reaped.
The helper's gh runs the real download process through the same helper, so the request's socket closes before the deadline refusal returns.
Row R44-real holds that with the real gh, timeout and clock: its gh keeps the download, and its socket, open half a second after the TERM, and on gh_read's 79 the download is gone and the server saw its connection close.
A copy whose helper returns after the first wait that a signal ends instead returns while the download still holds its socket, and fails that row.
After a successful download the bash execs unzip, so the same timeout monitors extraction directly.
ZIP bytes stay in the attempt's file, never gh_read's command-substitution stdout.
It keeps the outputs, so no read of them falls between the last judged job's end and the verdict.
Where `changes` itself was cancelled from outside and replaced, the outputs are the replacement run's, read the same way once its `changes` ends `success`.
A `changes` that succeeded and left no such file, or one that is not a JSON object of strings holding every output ci-ok's classes name,
fails the verdict, rather than reading as a run that selected nothing;
a `changes` that failed or was cancelled left no outputs, and ci-ok.sh judges it as it always has.

The rule that classes a job as cancelled from outside its run,
the script beside ci-ok.sh that applies it and dispatches the run that does that job's work again (`ci-ok-replace.sh`),
the `changes-outputs` artifact, and the changes those need in ci-ok.sh and ci-ok-report.sh
belong to the work on jobs cancelled from outside, which uses this verdict as the observer of its own bounds.
This job owns the wait, its reads and the rule above.
It calls the script at each full read, over the run's jobs, with its own GITHUB_TOKEN:
GitHub starts a run for a `workflow_dispatch` event that GITHUB_TOKEN creates, the one exception to its rule that such events start no run
(https://docs.github.com/en/actions/security-for-github-actions/security-guides/automatic-token-authentication#using-the-github_token-in-a-workflow).
That dispatch, and the reads of the run's jobs and of the artifact, are the job's `actions: write`;
its `checks: write` is for the polls and the reconcile step, as the `ci-ok` job's is for its reads of check runs.
The full read comes every 60 seconds and the script runs as it ends,
so a job cancelled from outside is handed to the script at most 60 seconds plus one full read after GitHub lists it completed:
about 85 seconds at five pages of 4.9 seconds, well inside the 15 minutes within which that work runs the job again.
The script answers each job it does not leave at its own conclusion with one line, `upload`, `replacing`, `replaced` or `no-replacement`,
and prints a class line for each ended job on stderr, which the wait passes to the log unchanged;
.github/scripts/ci-ok-merge-group-stand-in.py answers the same way for the tests.

What does not change: the refusal of a re-run attempt (.github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step),
the hold (.github/ci-notes/ci.md#why-a-failing-verdict-of-a-group-behind-the-front-waits-for-the-front), but for the run's creation, which it takes from the wait,
the reconcile step (.github/ci-notes/ci.md#why-every-other-ci-ok-on-this-head-is-set-to-this-jobs-conclusion)
and each job's early failing post through the ci-ok-report step stay as they were.
The verdict stays a job's own check run, in its run's own check suite.

## Its limits, its runner and its steps

The job's `timeout-minutes` is 359:
the wait's 170 minutes, and the 189 that the `ci-ok` job keeps for the verdict, the hold and the reconcile step
(.github/ci-notes/ci-job-ci-ok.md#its-limits-and-its-runner),
one minute under the 360 at which GitHub ends a job on a GitHub-hosted runner.
The wait stops at the run's age of 170 minutes, counted from the run's creation,
in the wait step and in the part of the verdict step that resumes it alike,
so the two take at most 170 minutes together, and the upload between them takes at most its own 1 minute.
170 minutes is the hold's own age bound (`CI_OK_HOLD_AGE_SECONDS`, 10,200 seconds), ten minutes under the queue's 180-minute check timeout:
past it, the queue has already removed the group.

Its `JOB_TIMEOUT_MINUTES` is that 359, and each step that reaches .github/scripts/gh-read.sh sets `STEP_TIMEOUT_MINUTES` to its own `timeout-minutes`:
those are the limits gh-read.sh waits for a spent API budget within,
and rule 6 of .github/scripts/check-workflow-files.sh holds each equal to the limit it stands for.
Every read of the wait and of the verdict step also stops at the run's 170-minute bound, which the wait hands gh-read.sh as `GH_READ_DEADLINE`,
so a step's own limit stops it only where that bound did not.
Each step's number:

- The wait step's is 170.
  The run's bound comes at most 170 minutes after the step starts, since the run was created before it.
  A wait step the runner stops at its limit leaves no `needs`, and the verdict step then fails on that.

- The verdict step's is 180:
  170 for the resumed wait it may start with, which stops at the same bound,
  and the 10 that the `ci-ok` job's verdict step has for .github/scripts/ci-ok.sh.

- The hold step's is 175, as the `ci-ok` job's hold step had:
  the hold's age of 170 minutes, and its last pause and read
  (.github/ci-notes/ci.md#why-a-failing-verdict-of-a-group-behind-the-front-waits-for-the-front).
  The hold sets no `GH_READ_DEADLINE`: its own age bound is the same instant, and its reads wait within no limit, as .github/scripts/ci-ok-hold.sh says.

- The reconcile step's is 10, as the `ci-ok` job's reconcile step has.

- The checkout, the refusal of a re-run attempt and the upload set none.
  Rule 6 asks for one of a step that has a `timeout-minutes` of its own and reaches gh-read.sh.
  The checkout and the refusal have no `timeout-minutes` of their own;
  the refusal reaches gh-read.sh, which ci-ok-merge-group.sh sources, and makes no read.
  The upload's is 1 minute, and it is an action that reaches no script of .github/scripts.

Its runner is arm64, as the `ci-ok` job's is (.github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64):
it runs shell scripts and two actions over the image's own gh, curl, jq, yq, unzip, git and coreutils,
and builds or fetches no binary, so the architecture reaches nothing it computes.
It holds that runner through each merge-group run, which is its price
(#the-merge-group-verdict-starts-with-the-run-and-waits-in-place).

Each step that the merge group's verdict needs stays a step of its own:
the refusal of a re-run attempt, the wait, the upload of `merge-group-work`, the verdict, the hold and the reconcile step,
so the `if:` of the upload, the hold and the reconcile step can key on what the wait and the verdict step did, and each step shows its own outcome in the run's log.
Each step but the checkout and the upload runs one subcommand of .github/scripts/ci-ok-merge-group.sh, named for the step:
refuse, wait, verdict, hold or reconcile.
The script passes `needs`, `refused`, the run's creation and its bound between the steps as files of its state directory, never as step outputs,
and exports what the `ci-ok` job's steps had in their `env:`, such as the hold's four fields of the merge group and its age.
So `.github/workflows/ci.yaml` holds only what GitHub reads:
each step's `if:`, `timeout-minutes` and `env:` expressions, and the upload's `uses:` and `with:`.

The reason is that file's size.
.github/scripts/check-workflow-files.sh holds every workflow file to 64,000 bytes,
ci.yaml held 60,787 bytes on main when this job was added,
and the pull requests that changed it then shared what was left: this job's share was about 480 bytes net.
For the same bytes, its checkout step is an alias of the `ci-ok` job's (`- *ci_ok_checkout`), and its reconcile step's env is one too (`env: *ci_ok_reconcile_env`),
each the anchor of that part of the `ci-ok` job:
the two verdicts check out the same sparse `.github` cone, and set the head's ci-ok check runs with the same inputs.
`.github/scripts/ci_filter_coverage.py#check_merge_group_verdict` holds each alias equal to what it stands for.
The token is set once, `GH_TOKEN: ${{ github.token }}` in the job's `env:`,
so every step reads GitHub, and the replacement script dispatches, with the job's own GITHUB_TOKEN, under the scopes its `permissions:` grants.

## Its requests to GitHub

The design gives about 2,700 requests an hour for the queue's five groups building at once,
and that holds only while no work waits for a replacement dispatched with no run id and no answer of the replacement script is a stale `replacing <run id>`.
The wait's own requests in those two states and outside them, counted from its code for P jobs pages a full read
(a run lists about 83 to 122 jobs, so 3 to 5 pages of 30), are modeled counts, not measurements:

- While a judged job is unfinished and the script answers `replacing` for none, one full read a minute and one poll of 2 requests,
  and a second full read in that minute where the poll counts no judged job unfinished and so starts one:
  at most 2 + 2 × P requests a minute, 12 at five pages.

- While the script still answers `replacing pending` for a work dispatched with no run id and no other judged job is unfinished,
  every poll starts a full read: two full reads a minute and the poll's 2 requests,
  each full read with up to two calls of the replacement script and a read of the group's run list after each call:
  2 + 2 × (P + 2) requests a minute, 16 at five pages.

- While the script still answers `replacing` for a run the wait's own reads show completed, and no other judged job is unfinished,
  whether that run's dispatch returned its id or a later answer named it (R35l, R35n),
  the same, with up to three calls a full read: 2 + 2 × (P + 3) requests a minute, 18 at five pages.
  Where a job of that work in this run is still unfinished, as R42c's `merge` is, the polls count it and the full reads stay at one a minute, under that figure.
  R35j's work, dispatched with no run id, keeps its polls starting full reads although its `merge` in this run is still unfinished, so it makes two full reads a minute and reaches that figure instead.

The reads of each replacement run not yet seen completed, made at each call, and the reads made once,
of the run and of `changes`' outputs, come on top.
With the queue's 5 groups building at once, the three figures are 3,600, 4,800 and 5,400 requests an hour,
before GitHub's 304 answers, which cost nothing.
Each is under the installation's core limit of 15,000 requests an hour, as the description of .github/actions/install-omp/action.yml records it (`github rate limit: 0/15000 (core)`).
The pending-dispatch figures are accepted: GitHub answers a dispatch with no run id rarely, since the replacement script asks for the run's details.
The 16-a-minute, 4,800-an-hour model applies while an answer is still pending; an id learned later can permit three calls a read, as in R35l, or on the one read where the extra call for a pending answer learns it, as in R35o and R35q, and those reads use the 18-a-minute, 5,400-an-hour model instead.

Row R35m of .github/scripts/ci-ok-merge-group.test.sh runs the third state of the first section's table of calls on a listing cut to one jobs page.
There each full read makes two calls and each poll counts no judged job unfinished, so the second bullet above gives its count: 2 + 2 × (1 + 2), 8 requests a minute.
The row checks that each 30-second read starts a full read with two calls, that the script is called at most twice in each 30-second read,
and that the wait makes at most 90 requests of its own in its first ten minutes, its polls included and the script's requests left out.
It counts no single minute, so it does not show 8 in each.
