# Notes for the dispatch-two-builds jobs

The derivations of `.github/workflows/ci-job-dispatch-two-builds.yaml`, which points into this
file. Each `# why:` line of that workflow names the section below that holds the derivation its
step rests on. A value's own arithmetic stays beside the value.

## Why the two-builds jobs check out one commit, and check out again only after a cut

Both jobs of .github/workflows/ci-job-dispatch-two-builds.yaml, dispatch-two-builds and
dispatch-two-builds-same, check out this commit alone, then fetch the history the build script
reads. With fetch-depth 0, actions/checkout fetched every branch head and every tag of the
repository (`+refs/heads/*` and `+refs/tags/*`): on 2026-11-23, 3,242 branches and 3,710 tags,
908,848 objects in a 1.12 GiB pack. These two jobs' checkouts took p50 75 s, p90 90 s and p99
120 s in the 745 ci.yaml runs created that day, against p50 7 s and p99 17 s for the 62,144
checkouts of every other job, and they grew with the repository's refs: a median of 44 s on
2026-11-16 to 18, 69 s on 2026-11-22. On 2026-11-23 ten first attempts ran out their 2-minute
budget and six more took 111 to 118 s; of the eleven second attempts, which fetched the same
from nothing, three ran out too and failed the job, in merge-group runs 45174478128,
45247545394 and 45265727164. No checkout of another job ran out its budget on 2026-11-22 or 23:
the 23 that failed did so in 1 to 15 s, on a runner shutdown or a ref that was gone.

The jobs read none of those branches. build-dispatch-build.sh reads origin/main, the
legion-envoy-v* tags, the history that joins them to HEAD, and the files of each commit it
builds (git archive). So the checkout takes this commit alone (fetch-depth 1, as every other job
of ci.yaml does), and the step after it fetches main and the release tags with their history but
no file contents (`--filter=blob:none`). git archive fetches a release's files when it reads
them, and a cached build reads none. The repository is public, so those fetches need no token,
and the checkout keeps none (persist-credentials: false). Measured on a developer machine on
2026-11-23: the old fetch took 161 s; the checkout of one commit 12.6 s and the history 9 to
12 s. The script's three resolves named the same commits as a full clone's, its archive of each
release wrote the same bytes, and without the history step each of the three refused.

Each attempt still carries 2 minutes, and a second attempt follows a first that its 2 minutes
cut, and no other: two of the 755 checkouts of 2026-11-16 to 18 hung, for 44 and 25 minutes, and
a hang is not a matter of size, while a first attempt that ended on an answer (a ref that is
gone, a refusal) would get the same answer again. So the step after the first attempt reads the
runner's own record of the job, its trace `<runner directory>/_diag/Worker_*.log`, the directory
being that of the running Runner.Worker, and writes cut=true only where the trace holds, as a
whole JSON string, the line the runner writes when it cuts a step at its limit:
`The action '<the first attempt's display name>' has timed out after <its timeout-minutes> minutes.`
It builds that line from its env, since the trace holds every step's own text too, and it fails
the job on any other end of the first attempt and on a trace it cannot find. The first attempt
carries a display name no other step of the job has, which the match needs. This is the rule of
.github/scripts/first-try-cut.sh, written in the step because no checkout has run yet; why the
trace and not GitHub's annotations, which GitHub publishes only when the job ends:
.github/ci-notes/dispatch-browser.md#why-a-second-read-runs-only-after-its-limit-cut-the-first-read

A step cut at its budget can leave its git running: the runner signals the action's own process,
not the git processes it started (actions/runner, ProcessInvoker.cs). A git killed while it
wrote refs or config can also leave a lock (.git/config.lock, packed-refs.lock, a ref's .lock)
that actions/checkout does not delete before it reuses a directory: it deletes index.lock and
shallow.lock alone (src/git-directory-helper.ts). So the step before the second attempt ends
every git process on the runner, which runs this one job, and then empties the workspace, and
the second attempt is a fresh clone; both run on the cut alone. The history step runs
.github/scripts/fetch-main-history.sh, whose fetch goes through gh-read.sh's gh_read and each of
whose attempts does the same first, asks for --unshallow only while .git/shallow is there (an
attempt cut after git deepened the tree leaves none), and is bounded at a read's default bound,
35 s (`.github/scripts/gh-read.sh#GH_READ_BOUND`); it stops at once on a permanent answer. With
the checkout this small, the job's last step finds ./.github/actions/ci-ok-report in it even when
the history fetch fails, so a failing merge group is reported at once.
