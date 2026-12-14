# Notes for the repeated Dispatch unit suite

The derivations and the history of `.github/workflows/dispatch-unit-repeat.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation its step, its job or its key rests on. A value's own arithmetic stays beside the value,
in the matrix's `include` rows.

## The budgets measured from CI's own runs

Each lane's budgets are a hang guard and nothing more: a leg's verdict is what its rows print, and
a budget only ends a leg that will not end by itself. So each budget is set from the slowest leg
measured on main's suite, with a margin of twice that, and the matrix row of each lane writes the
measurement beside the budgets:

- `slowest_seconds`: the slowest test step of the lane's measured legs;
- `other_steps_seconds`: the slowest the job's other steps took together in one leg (the job's
  time minus its test step's), the checkout, Bun, the install, and for the harness lane zsh's
  install and PostgreSQL's start;
- `deadline_seconds`: twice `slowest_seconds`, up to the next whole minute, the time at which the
  step's `timeout` stops the leg (the next section);
- `step_minutes`: the deadline, the 60 s `timeout --kill-after` leaves Bun and its wrapper to report, and
  60 s of slack for the step's own start around `timeout`, up to the next whole minute. The slack
  rests on no reading: it sits behind the deadline and the kill-after, so it decides nothing;
- `job_minutes`: `step_minutes`, separately timed steps at their full budgets, and twice
  `other_steps_seconds` up to the next whole minute.

The job's rule is this file's own. `.github/ci-notes/dispatch-browser.md`'s rule for
`dispatch-browser.yaml` adds the measured maximum of the steps without a budget once; this one
adds it twice, the same margin of 2 as the deadline, because the other steps vary from runner to
runner as the test step does. Over the first 31 runs below, a leg's other steps took 15 to 37 s in
the web lane, 13 to 44 s in the web-cold lane and 28 to 229 s in the harness lane: 2.5, 3.4 and 8.2
times the fastest. Over the 37 runs of 2026-12-03 and 2026-12-04, they took at most 66 s, 106 s
and 85 s. Taken once, the maxima of all 68 runs would give 157, 17 and 173 minutes in place of
158, 19 and 177. The web budget includes the full exploration step's 20 minutes, although only web
round 1 runs it: even if that step takes all 20 minutes, the job leaves the repeat step its full
135 minutes, so it can write its deadline report. The job budget stays a backstop behind the
step's, and decides no verdict.

No test checks these budgets against their rules.
When a budget or a measurement changes, work out the budget again by hand from the readings below.

### What was measured, on 2026-11-20 to 2026-11-22

The step times of every leg of 31 runs of the workflow, read from
`gh api repos/cybermonklabs/legion/actions/runs/<id>/jobs` and from the legs' artifacts, 93 legs a
lane:

- the ten runs before 11:00Z on 2026-11-20 (runs 44681726917 to 44712651976, pull requests and
  hand-started runs on five branches, each a merge of its head with main or that head);
- run 44726566359, started by hand at main `1c7c825367`;
- eleven runs at the heads of the pull request that set these budgets: 44751162563 (started by
  hand) and 44751677485 (the pull request's own) at its first head, 44759854373 and 44759866208
  at its second, 44770373346 at its third, 44796999569 (started by hand) and 44796938761 (the
  pull request's own) at its fourth, 44808555733 at its fifth, 44814644776 at its sixth and
  44821135577 at its seventh, all on main `5570d0acd2`; and 44836898568 at its eighth, a merge of
  main `f1d27d3a82`;
- five pull-request runs of 2026-11-21 under main's old budgets: #4615's run 44839359908, and
  44913926295 (#4437), 44918296869, 44921906214 and 44926138389 (#4790), each a merge of its
  branch with main after #4615 had merged;
- run 44940719055, the pull request's own at its head `3989f41d6a`, a merge of main `e2ce417d59`;
  runs 44948990810 and 44956324879, its own at `3ff830bb16` and `b23e61c369`; and run
  44963607247, its own at `0682934fca`, whose merge ref (`73a40e355f`) put the head on main
  `dc7e668784`, which holds #4659.

A leg stopped before Bun ended has no time of its own, and no report. Its time is estimated from
its `bun.log`, which holds a result line for each row that ended: the step's time, times the
results a whole leg of the same lane of that run wrote, over the results the stopped leg's log
holds. The two web-cold legs stopped at 132 s, rounds 2 and 3 of run 44696645178, hold 6,166 and
6,208 results against round 1's 6,225, so they are estimated at 133.3 s and 132.4 s. In the runs
of 2026-11-21, a whole leg of run 44913926295 (#4437's branch) wrote 6,892 rows a run, so a whole
web leg there writes 137,840 results; run 44918296869's own whole leg wrote 6,909 a run, and
#4615's 6,464. Runs 44921906214 and 44926138389 have no whole leg of their own, and take 6,892,
more than the 6,861 a run of this pull request's merge of main: where their branches run main's
rows, that errs toward a longer estimate and a larger budget. The estimate takes the results to
come at an even rate. A leg whose last minutes are one slow file running alone ends later than
its estimate says, so an estimate is a floor.

Round 3 of run 44963607247 is such a leg. This pull request's own deadline stopped it at 3,300 s
while one file ran alone, `e2e/__tests__/outside-agent-acceptance.test.ts`, in row 7 of its run
17 of 20, after 294 of its 360 rows. The results it wrote, 17,874 of a whole leg's 17,940, give
3,312 s, the floor above. That file's own remaining 66 rows, at its 7.06 s a row, give 3,766 s.
The leg's time over the file's runs, 3,300 × 20 ÷ 17, gives 3,882 s. The larger, 3,882 s, is
taken: a budget is a hang guard, and errs long.

| Lane | Legs whose Bun ended by itself | Legs stopped before Bun ended | Slowest | Old step budget |
| --- | --- | --- | --- | --- |
| web | 62, 726 to 1,954 s | 31, by the budget at 972 or 973 s, estimated at most 1,614 s | 1,954 s, run 44759854373, round 1 | 16 minutes |
| web-cold | 82, 94 to 175 s; 14 of them past the old budget, so their steps failed with no row failed | 11, by the budget at 132 or 133 s, estimated at 132.4 to 173.9 s | 175 s, run 44956324879, round 3 | 2 minutes |
| harness | 91, 1,070 to 3,241 s | 2: a cancel of its run at 2,274 s, estimated 2,283 s; and this pull request's 3,300 s deadline, estimated 3,882 s | 3,882 s, estimated, run 44963607247, round 3 | 30 minutes |

The web lane grew within the day: main's `a8067fcd51` (11:41Z) added
`web/src/features/issue/useIssueDrafts.test.ts`, whose rows took 1,168 s together over a leg's 20
runs, and its rows a run went from 6,296 (run 44726566359) to 6,462 (run 44751162563). So the
ten runs on main `5570d0acd2` hold the slowest web leg. The same suite's web legs took 1,062 to
1,954 s across those ten runs: one runner can take 1.8 times another's time, which is the spread
the margin of 2 is there for. By 2026-11-21 main's suite had grown again, to 6,861 rows a run in
this pull request's merge of main, and no web leg of that day's five runs ended by itself: all 15
stopped at main's 16 minutes, estimated at 1,016 to 1,614 s. The pull request's own run at its
head `3989f41d6a`, 44940719055, read the first whole ones: 1,815, 1,313 and 1,881 s, under the
1,954 s the web budgets rest on.

The harness lane's slowest leg is read over the 81 legs of the branches that add no harness row of
their own beside main's: #4236's 9 legs in the window, and the 3 of #4790's run 44926138389, whose
head adds a harness row, are left out. Pull request #4615 merged on 2026-11-21 with harness rows of
its own, so its run 44839359908 counts, and its round 1 took 1,642 s; round 2 of the pull
request's own run 44940719055 took 1,649 s. Pull request #4659 then merged with
`outside-agent-acceptance.test.ts` and `outside-agent-public.test.ts`, 18 and 2 rows a run, which
take about 7 s and 31 s a row. In run 44963607247, the first whose merge holds them, the three harness
legs took 2,571 s and 3,241 s and the third was stopped at 3,300 s, against 1,107 to 1,649 s at
the heads before. The legs' row times summed to 31,553 to 31,989 s, against 28,975 s in a leg of
run 44956324879, and no row failed. The acceptance file's 20 runs, about 2,500 s of rows, run one
after another in one worker, and it was the last file to end in each of the three legs. So a
harness leg now ends about 2,500 s after that file starts, and when it starts depends on the
seed's order of files: that is the spread from 2,571 s to an estimated 3,882 s. Pull request
#4236 adds harness rows whose real-time waits take minutes: its 9 legs in the window took 1,651 to
2,301 s, and round 3 of its later run 44740717331 took 2,375 s. It sets its own harness budget,
and 2,375 s is inside the deadline set here. If it merges, its harness legs come into the window
and set the harness budgets again by the rule.

Pull request #4523 sets its own web and web-cold budgets and changes the lanes' tests, so its runs
are not in the window either. Its run 44922135913's web-cold legs took 169, 169 and 185 s, and
185 s is above the 175 s the web-cold deadline rests on: 360 s still leaves 1.95 times it. If
#4523 merges, its web-cold legs come into the window, and by the rule 2 × 185 s sets a 420 s
deadline.

The other steps took at most 37 s in a web leg (run 44751162563, round 3), 44 s in a web-cold leg
(run 44814644776, round 1) and 229 s in a harness leg (run 44709413418, round 1, most of it zsh's
install), and at least 15, 13 and 28 s.

The window grew nine times after a commit had set budgets from it:

- the runs at the pull request's first head read a web leg of 1,661 s, which its second head took
  in;
- the runs at its second head read a web leg of 1,954 s and a harness leg of 1,496 s, which its
  third head took in;
- the runs at its third and fourth heads read a web-cold leg whose other steps took 32 s and a
  harness leg of 1,565 s, which its sixth head took in;
- the run at its sixth head read a web-cold leg whose other steps took 44 s, which its seventh head
  took in;
- the pull request's own run at its fourth head, 44796938761, read a web-cold leg of 169 s, which
  `b6160faaae` took in, with the runs at its seventh and eighth heads;
- #4615's merge and the five runs of 2026-11-21 read a harness leg of 1,642 s and a web-cold leg
  estimated at 173.9 s, which `62898d3adc` took in;
- the run at `3989f41d6a` read a harness leg of 1,649 s, which the next commit took in;
- the run at `b23e61c369` read a web-cold leg of 175 s, above the 173.9 s estimate, which the next
  commit took in, with the run at `3ff830bb16`;
- the run at `0682934fca`, the first whose merge holds #4659, read harness legs of 2,571 and
  3,241 s and one stopped at 3,300 s and estimated at 3,882 s, which the commit after the merge of
  main took in.

The first three times, a lane's budgets no longer kept the rule over every leg read, and the head
that took the legs in set every lane's budgets again by the rule. The next two times the rule
still gave the same budgets: 8 minutes and 2 × 44 s come to 568 s, under the web-cold job's 10
minutes, and 2 × 169 s is 338 s, which rounds up to the same 360 s deadline. The sixth time it
set the harness budgets again, to 3,300 s, 57 minutes and 65 minutes from 2 × 1,642 s, and kept
the web-cold ones, since 2 × 174 s is 348 s, which rounds up to the same 360 s. The seventh time
it kept them all: 2 × 1,649 s is 3,298 s, which rounds up to the same 3,300 s. So did the eighth:
2 × 175 s is 350 s, which rounds up to the same 360 s. The ninth set the harness budgets again, to
7,800 s, 132 minutes and 140 minutes, from 2 × 3,882 s.

The largest job budget, 177 minutes for a harness leg, is inside GitHub's own limit for a job
on a GitHub-hosted runner. GitHub's "Actions limits" page
(https://docs.github.com/en/actions/reference/limits, read on 2026-11-20) says: "Each job in a
workflow can run for up to 6 hours of execution time." Each step's budget is inside its job's,
and each deadline inside its step's, so `timeout` fires first, then the step budget, then the job
budget, and GitHub's limit never decides.

### What was measured again, on 2026-12-03 and 2026-12-04

Main's suite had grown again, and the deadlines stopped legs whose rows passed: a web leg of
INFRA-7720's head `904935ae` (run 47388205746, round 2) at 3,961 s, after 285,815 of a whole
leg's 286,100 results, and a web-cold leg of its head `1faef936` (run 47384859122, round 3) at
360 s, after 14,266 of 14,305. Their reports name no failed row. So the legs were read again, as
"When to measure again" says, from `gh api repos/cybermonklabs/legion/actions/runs/<id>/jobs`:
every leg of the 37 runs with an ended leg among the workflow's 40 newest on 2026-12-04 at 19:10Z,
from run 47192319971 (2026-12-03T20:06Z) to run 47403887582 (2026-12-04T19:01Z), pull requests
and hand-started runs on eight branches. Their legs run main's runner or INFRA-7720's; both
steps' names start "Run the lane under one seed". A stopped leg of INFRA-7720's runner, whose
step log holds a line for each result, is estimated as above, from its results against a whole
leg of its own run; main's runner prints no such line, so its stopped legs give only the time
they were stopped at.

| Lane | Legs whose Bun ended by itself | Legs stopped before Bun ended | Slowest |
| --- | --- | --- | --- |
| web | 77, 2,179 to 3,924 s | 2: run 47388205746, round 2, at 3,961 s, estimated 3,961 × 286,100 ÷ 285,815 = 3,965 s; and run 47243624869, round 2, at 3,964 s, main's runner | 3,965 s, estimated, run 47388205746, round 2 |
| web-cold | 91, 205 to 355 s | 2: run 47384859122, round 3, at 360 s, estimated 360 × 14,305 ÷ 14,266 = 361 s; and run 47400152324, round 1, at 361 s, main's runner | 361 s, estimated, run 47384859122, round 3 |
| harness | 81, 961 to 5,005 s | none | 5,005 s, run 47388205746, round 1 |

The 37 legs whose step GitHub reports cancelled are left out: a cancelled leg has no time of its
own and no report. The harness lane's slowest, 5,005 s, is a leg of INFRA-7720's own head, which
carries the census tests of #7097 that it is stacked on; the window's legs of other branches took
less. The budgets rest on
all 68 runs: each lane's `slowest_seconds` and `other_steps_seconds` are the larger of the two
windows' readings, so the harness lane keeps the 229 s of its zsh install.

### Why the old budgets stopped legs that were passing

The old budgets were the slowest leg plus 15 per cent, measured over the workflow's runs of
2026-11-17 to 2026-11-19, when a web run read 4,885 to 5,189 rows; main's suite then grew to
6,462 rows a run. So in the first 11 runs above, the budget stopped 16 web and 2 web-cold legs
before Bun ended, and failed 9 more web-cold legs after Bun had ended. Three of those nine are the
web-cold failures of the hour of 09:00Z on 2026-11-20 (jobs 136196998929, 136166391921 and
136207986486): in each, Bun had ended by itself with 6,214 rows passed and none failed, after
125.0, 131.3 and 125.4 s, and the old runner had written a clean report, when the step's two-minute
budget failed the step. No row was running long; the lane was.

### What a run costs now

A run that passes takes what its rows take: the first 31 runs read cost 115 to 242 billed minutes
each (each leg's job rounded up to a whole minute; run 44963607247 cost 242), and $0, since
standard runners are free for a public repository. The budgets bound only a leg that hangs: at
most 158 minutes for a web leg, 19 for a web-cold leg and 177 for a harness leg.

### When to measure again

When a leg's report says it was stopped, and the file it names passes in the legs that ended by
themselves, the suite has outgrown the deadline: read the legs again as above, add them to the
window, and set the matrix's measurements and budgets from the new reading by the same rule. A
leg that ends by itself above a lane's `slowest_seconds` is read the same way: it moves the
slowest, and the budgets follow it, so a budget never rests on a margin its own window breaks.

Of the 31 runs above, 26 were pull-request runs and 5 were started by hand, and a push to a pull
request now starts no run: the workflow has no `pull_request` trigger
([below](#why-a-pull-request-starts-no-run)). A new reading comes from the weekly scheduled run on
main, and from a run started by hand on a branch with
`gh workflow run dispatch-unit-repeat.yaml --ref <branch>`, which is also how a change to the
workflow, the leg script, its summary or a preload gets a run before its merge.

## Why a pull request starts no run

The workflow's `pull_request` trigger was removed for its cost: in the 7 days to 2026-12-04 it
started 200 runs on pull-request pushes across 6 pull requests, about 49,000 runner-minutes, 1.5%
of the repository's runner time that week (the runner-capacity report,
dispatch://INFRA-6469/artifact/ci-review-runners-md). A change that needs a run before its merge
gets one by hand, with the command the workflow's head gives.

## A leg's deadline, and what a stopped leg names

Each leg builds the contracts, draws and logs its seed, and runs `bun test` through `.github/scripts/bun_test_run.py` with Bun's own randomization, repeat and JUnit flags.
The web-cold leg adds its preload after `test:web`'s own preloads.
The step uses `exec` so that GitHub's SIGINT and SIGTERM reach `dispatch-unit-repeat-leg.sh`, not a shell waiting for it.
The script notes the first signal from the runner and passes it to GNU `timeout`, which also sends SIGTERM at the leg's deadline.
GNU `timeout` starts the wrapped command in its own process group and signals the whole group.

`repeat-leg/bun.stderr` holds both Bun's output on stderr and the signals `timeout --verbose` says it sent.
`repeat-leg/deadline.txt` holds `status=` from `timeout` and `killed=yes` if `timeout` sent SIGKILL.
It marks `deadline=yes` only if `timeout` sent its TERM before the runner or the projection stopped the leg.
A TERM sent because the runner cancelled the step, or because a file's runs could not end in time ([below](#a-file-whose-runs-cannot-end-by-the-deadline)), looks like a deadline in `timeout`'s log, so the script records `cancelled=` with the runner's signal, or `projected=yes`, before forwarding it.
An exit code of 137 alone proves neither a deadline nor `timeout`'s KILL: a command killed before its deadline can also exit 137.

The summary reads the shared JUnit record and reports each failure with its file, the seed and a command to rerun the file with the leg's rerun count.
For a `(worker crashed)` entry, Bun's `Interrupted while still running:` block identifies files it was running when the deadline, the projection or a cancellation stopped it.
The summary names those files, not a row that Bun did not report.
It says the record is incomplete, or that which files ran is unknown if no report was written.
The artifact keeps the shared report directory, `bun.stderr`, `deadline.txt`, `progress.tsv` and, after a stop by the projection, `overruns.tsv`.

### When Bun ends early, with no stop

Bun can write a `(worker crashed)` entry if a worker dies, or no JUnit report at all if the test process dies.
The summary names the worker's signal when Bun printed `worker crashed: <signal>` for its file.
For a crash entry not explained by a signal or the interruption list, it says the worker ended without a result and the cause is unknown.
A worker crash and an interruption can occur in the same leg; the summary gives each file its own cause.
Other faults in the shared report carry the clause of the record rule they break.

### The two bounds of a stop

GNU `timeout` sends SIGKILL to the process group if the wrapper does not exit within 60 s of the stop.
If the wrapper exits sooner, `timeout` returns without waiting for its remaining descendants.
Before ending the step, the leg script reads the process group's members from `/proc`, ignoring zombies.
If a live descendant remains, the script records `survivors=yes`, sends the group SIGKILL and waits up to 10 s for its members to stop.
If any are still live at that bound, it records `survivors_alive=<pids>` and fails the step.

GitHub sends SIGINT to the step process, then SIGTERM 7.5 s later and SIGKILL 2.5 s after that.
If that final signal ends the script before it writes the final status, the artifact may have only its first `cancelled=` record and a partial or missing wrapper report.

## A file whose runs cannot end by the deadline

The historical readings below come from #5333, not a measurement of the current head.

Bun runs every run of a test file one after another, in the one worker that loaded it, so a file
whose one run takes long holds its worker for that run times the reruns, whatever the other
workers do. A deadline then stops the leg with every row passing, and names only the files that
were running at that moment, which reads as a hang.

That is what held every harness leg of runs 45178675944, 45187075981, 45219952088, 45274062391
and 45276453023 (2026-11-23) to its 7,800 s deadline. In each of their 15 legs
`e2e/__tests__/outside-agent-codex.test.ts` was in its run 13 to 18 of 20 at the stop, with no
row failed and the row in hand 2.1 to 24.4 s in. Read from each leg's `progress.jsonl`, each run
of that file that ended took 439 to 493 s, from its first run to its last, and no row of it more
than 57 s: its 20 runs alone take at least 8,780 s. In the 59 to 65 file legs, every other file
had ended by 3,853 to 5,951 s. Its rows waited on fixed sleeps in the leg and its stand-ins, which
#5247 ended on their facts. At a merge of main with #5247 the same file took about 66 to 78 s a
run, and three harness legs in build-cluster pods on 4 CPUs ended by themselves in 1,961, 2,119
and 2,514 s.

So the test step loads `.github/scripts/dispatch-unit-repeat-progress.ts` after the lane's own preloads.
Where the leg script sets `REPEAT_LEG_PROGRESS`, that preload appends a `run` and a `done` line to `repeat-leg/progress.tsv` as each run of a file begins and ends: under `--parallel`, Bun's own output names no file that passes, so its log cannot say where a leg is.
While Bun runs, the leg script reads that file, nominally every 5 s, and for each file with a run ended projects the soonest its last run can end: the end of its latest ended run, then each run still to come, up to the command's `--rerun-each`, as fast as its fastest ended one.
Where that comes past the deadline, the leg cannot pass unless a later run of the file is faster than every one before it, so the script stops the leg then: it writes each such file to `repeat-leg/overruns.tsv`, records `projected=yes` and sends `timeout` the TERM the deadline would.
The summary then names each such file with its runs ended of the reruns, its fastest run and its projected end, and the command that runs its runs again, before the files Bun reports as interrupted, and the leg fails.

What the projection does not do:

- A file whose projection stays inside the deadline does not trigger a stop.
  Another file's projection can still stop the whole leg.
  The script takes each run to come as fast as the fastest that ended, so a file triggers a stop only where it could end in time only by a later run faster than every earlier one: a first run much slower than all the runs after it can stop a leg that would have fit.
  It counts from the start of `timeout`, as the deadline does.
- It reads one file's runs, not the lane's: a leg whose files each fit but whose sum on the
  runner's workers does not still runs to the deadline, which names the files then running.
- It decides no row's verdict. Like the budgets, it only ends a leg its projection says will not
  end in time.
- It needs one run of the file to end. A first run that never ends is the deadline's to stop.
- A command that does not load the preload, as a run of the lane by hand, writes no progress, and the script projects nothing.

`REPEAT_LEG_PROJECTION_SECONDS` sets how often the script reads, nominally (5 s by default).
Each read decides from the runs that had ended by then.
A value that is not a number of seconds above 0 is refused with exit 2 before the leg starts.
`.github/scripts/bun_test_reports.test.sh` holds the stop to its rows: a file of 60 runs of 0.3 s under a 10 s deadline is stopped after its first runs and named with its projection, and the same file's 4 runs under a 30 s deadline run to their end.

## The full issue-draft sweep

`web/src/features/issue/useIssueDrafts.exploration.test.ts` plays a seeded sample of its sequences in `test:web`, and all 186,538 of them where `DISPATCH_EXPLORATION_FULL=1` is set.
The step "Run the full issue-draft exploration" runs it so in the first web leg of each run, the weekly scheduled one included, with `--timeout 1100000` in place of `test:web`'s 60 s guard.
The full sweep took 383 to 482 s under load when it moved out of `test:web`.
The step's 20 minutes leave room for that guard's 1,100 s, and the web lane's `job_minutes` counts all 20 minutes before the repeat step's 135, so the job's budget cannot stop the repeat step before it writes its deadline report.
