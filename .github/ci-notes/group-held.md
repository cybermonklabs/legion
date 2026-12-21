# Notes for the held check

The derivations of `.github/scripts/group-held.sh` and of the ci.yaml steps that run it. Each
`# why:` line of those steps names the section below that holds the derivation it rests on.

## A group the queue let go

Main's merge queue keeps a group's branch, `gh-readonly-queue/<base>/pr-<n>-<parent sha>`, at the
group's head while it holds the group, and deletes the branch when the group leaves it: merged,
replaced by a newer group of the same pull request, or removed (a failing check, a conflict, a
person's dequeue). A run of a group replaced or removed tests a tree that will not land. What its
tests finish is still worth keeping: every leg writes each result it computes to the remote cache
(R6), and the group the queue builds next, which holds most of the same pull requests, reads them.
So a run of a group replaced or removed starts no new test work and keeps what it is doing:

- `targets` checks first, and a group the queue no longer holds gets no selection, so no leg of it
  starts. `pr-title` checks before its text check and `private-names` before its scan.
- Each test leg checks right after its checkout, and stops there, before any setup, when the
  queue no longer holds its group.
- Each test leg checks again right before its ordinary `bazel test`. A leg that reaches that step
  after the queue let the group go starts no test. A leg already inside its tests runs them to the
  end: they reach the remote cache, and the job's post step drains bazel-remote's queue to the
  bucket ([the drain](ci-caches.md#the-remote-cache)).
- ci-ok withholds the verdict ([below](#the-withheld-verdict)).

A merged group's run is never stopped, the approved rule of the cancel act this replaced: it tested
the tree that landed. With main's `HEADGREEN` grouping a later group's pass merges every group ahead
of it, so a group can merge, and lose its branch, while its own run still runs; the queue merged
it on that later group's verdict, and its own run's verdict lands on a commit already on main.
After two reads find the branch gone, the check reads the base's history from git: a clone of the
base's commits alone (`--filter=tree:0`, no trees and no files) into a private directory, whose
remote it then removes, so that no later read fetches an object the clone lacks. The clone holds
every commit the base reaches, so a head it lacks is not on the base, and a head it holds is
merged when `git merge-base --is-ancestor` finds it an ancestor of the base's tip, or the tip. A
merged group's legs then run to their end and its ci-ok judges. The base is the queue branch's
`<base>`, and `main` for the train. Each read is git's, of the public repository, with no token;
on 2026-12-16 the clone of main's 7,155 commits took 3.2 s and 7.8 MB.

A stopped job ends at the step that found the group gone, with an `::error::` naming the branch's
two reads: its later steps skip, and its `always()` and post steps run. A dispatch on a
`gh-readonly-queue/` branch (a named replacement dispatch), and the train (a dispatch of a
`refs/heads/force-march/` ref), are held to the same rule over their branch. The merge bot's
staging push tests no such branch, so the check lets it go on.

The check reads the branch twice, 10 seconds apart, and finds the group gone only when both reads
were made, both list the remote's `HEAD`, and both show the branch absent or at another commit,
and the read of the base's history was made and shows the base does not hold the head. A branch
the queue deletes and makes again within seconds is not read as gone.

This changes an approved rule of the cancel act it replaced: there, a read GitHub still refused
ended the job red, UNKNOWN. Now only ci-ok does that ([below](#the-withheld-verdict)). A test job
whose read of the branch or of the base's history saw nothing warns, naming it, and goes on:
failing a group the queue still holds would fail its check and take it out of the queue, while a
job that goes on costs runner minutes alone, and ci-ok still posts no verdict it cannot show the
queue holds.

An accepted exception: a group whose branch the queue never deletes runs to its end, though a newer
group of the same pull request replaced it, because the check reads the branch and no other group.
The cancel act this replaced stopped such a run when the pull request's next group started. On
2026-11-29, 1 such branch was found in 14 days, against 3,787 merge-group runs, and its verdict
lands on a head no group of the queue holds.

Why the stop is inside each job, and no canceller acts from outside: GitHub cancels a whole run,
never one job of it. A graceful cancel (`POST .../cancel`) sends SIGINT to every running step, so
it ends the tests a leg is running as surely as a force-cancel; a force-cancel also skips every
later step, the drain among them. Before this change, all 69 merge-group runs cancelled on
2026-12-16 between 11:00 and 17:17Z were force-cancelled by Dispatch's merge-group cancel, each
within about 30 seconds of a removal; 211 of their legs were inside their tests, with 1,258
leg-minutes of tests run, and none drained.

What each choice cost, per manual queue removal, over the 18 manual removals of 2026-12-16 between
11:00 and 17:17Z (each job's rest is the median time of jobs of its name in that day's completed
merge-group runs, less the time it had run):

| What the runs of a let-go group do | Runner-minutes per removal | What reaches the cache |
| --- | --- | --- |
| Run to their end | +1,363 (2.7 whole group runs) | everything, mostly computed again beside the next group's run |
| A graceful cancel | +8 | the drain's queue alone: its median is 1 s, its 90th percentile 2 s |
| Finish the tests already running, start no other (this rule) | +86 for the Bazel legs, +5 for the envoy-go legs (gone since #9325 moved their tests into the Bazel legs) | every test the legs had started |

What +86 counts: the rest of each Bazel leg already inside its tests at the cancel, the `always()`
and post steps of each leg still in setup, and ci-ok. It leaves out the setup those legs still
finish before the check before their tests stops them. Over the 18 removals, 249 legs were in
setup at the cancel, 13.8 a removal. In the removed proof run 49878210746, the 17 legs that check
stopped ran 27.1 runner-minutes after the deletion, 1.6 a leg, so about +22 a removal more, about
+108 in all. The 17 legs that finished their tests in that run ran 221.8 runner-minutes after the
deletion; the run re-keys every test, so all of them executed, and that is an upper reading of
the first part, not a typical one.

The owner's direction, 2026-12-16T17:11Z: "Failing fast can also make things worse if it means you
can't reuse the runs that would have finished. Fix test reuse, stop finding excuses not to do it."

## The withheld verdict

ci-ok needs every other job, so when it starts every leg has ended. Right before it judges, under
`always()`, it runs `group-held.sh --withhold`. For a group the queue no longer holds, the step
force-cancels the run: ci-ok's check run concludes `cancelled`, with no verdict, and the run
concludes `cancelled`, as a let-go group's run did before. It holds `actions: write` for that call.
A verdict needs a read that shows the branch at the run's head, or a read of the base's history
that shows the base holds it (the group merged): a read that saw nothing is made again, up to four
times 10 seconds apart, and if none sees, ci-ok fails UNKNOWN and posts no pass.

A job that starts always gets a check run, and a job's own exit can only end it `success` or
`failure`; a skipped required check counts as passing, so a skipped ci-ok is no withheld verdict. A
force-cancel refused, or a run still going 300 s after GitHub accepted one, fails ci-ok, which
posts no pass either way.
After ci-ok's refusal step fails an attempt of the train that another actor started, ci-ok has
already failed and posts no pass, so the withhold step, which skips there, has nothing to withhold
(the job's checkout skips there too).

The check and the judge are two steps, so a group the queue lets go in the seconds between them
still gets its verdict. That verdict is on its own head, which no group of the queue holds then.

A verdict posted for a group's head is read for that head alone. A group the queue built again at
the same commit is the same tree, and the check finds its branch at the run's head, so ci-ok judges
it.

## How to prove it

The rule is proven on the train's route, which starts every job of a merge group on a branch but
`pr-title` and `private-names` (their checks are the same step, held to it by
`group-held.test.sh`):

1. Push a branch `force-march/<name>` at a commit whose tests no other run has (a commit that adds
   a `--test_env` of its own to `.bazelrc`'s ci config), and dispatch ci.yaml on it as
   sjawhar-agent[bot].
2. While its legs are inside their tests, read `date -u` and delete the branch.
3. The run's legs that were inside their tests end with their tests run, each drain's
   `setup-bazel remote-cache-uploads:` line shows its uploads stored, the legs that had not started
   them end at "Start no tests for a group the queue no longer holds", and ci-ok's check run
   concludes `cancelled`.
4. Push the same commit to another `force-march/` branch and dispatch ci.yaml on it: its legs'
   `setup-bazel remote-cache-hits:` lines count the test results the first run's legs stored.
5. Delete the second branch.
