---
title: The merge
description: The merge.
sidebar:
  order: 11
---
<span id="the-merge"></span>

When the issue's steps have passed — in the default steps, the reviewer has approved and the
architect has accepted — and retro is done, the merger reads the
pull request and merges it itself, as the implement App and at the head it read, which it names as
the head GitHub must match (`gh pr merge <n> --squash --match-head-commit <head>`). On a base with
a merge queue it enqueues the pull request instead, with GraphQL `enqueuePullRequest` and the same
head as `expectedHeadOid`, and watches the pull request until GitHub merges it or takes it out of
the queue. Merging at a named head is how bors and Prow's Tide merge only what they tested: a push
that lands under the merger is refused instead of merged unseen.

The merge carries a message the merger writes itself,
`--subject '<pull request title> (#<n>)' --body ''`. GitHub's own default
(`squash_merge_commit_message` of `COMMIT_MESSAGES`) joins every commit message of the branch into
the squash commit, which would put the tree's Dispatch keys and its `Omp-Session:` and
`Legion-Role:` trailers on your default branch. `enqueuePullRequest` can carry no message, so on a
merge-queue base whose repository setting still joins them the merger enqueues nothing and tells
the architect: only a person can change that setting, to `PR_BODY` or `BLANK`.

The merger never turns auto-merge on, and the daemon submits no merge and changes no merge setting
of any pull request. The repository's own required reviews and checks decide when it lands; Legion
bypasses none of them and waits for a review only a person can give. The one check the merger reads
before it merges or enqueues is Dispatch's merge window, `merge-window`: the newest run of the App
the base's rules require for it, or of any App while the rules name no App for it. Only a success,
or no run at the head, lets the merge go on. While that run holds the head, its title starting
`Held by` or `Not judged:`, while it is any other run, or while the merger cannot read it, the
merger merges nothing, sends nothing back and waits; the window's success reaches it as a CI
settlement. A pull request already in the merge queue stays there. On
an issue whose plan has no reviewer step and a base that requires an approving review, the merger
also tells the architect which review is missing. Nothing holds the head that merges to the head a
reviewer approved: a repository that wants its newest push reviewed says so in its own rulesets.
The merger's own merge of the base, below, is no exception: its new head needs no new review, and
the merger merges it once the checks the repository requires pass. Where the base's own rules
require an approving review and drop an approval on a push, or require an approval of the last
push, the merger asks the reviewer for that approval and merges once it is given.

When a merge fails, the decision is the merger's, on GitHub's own answer: wait for what GitHub
waits for, merge again at the head it re-reads, or tell the architect what no worker can do — a
repository setting or an App permission only a person can change.

A conflict with the base, and a check the base's newer code breaks, are the merger's to resolve,
and the issue stays in `merging`: the work passed every step of its task, and what is left is its
merge. The merger merges the base forward in the issue workspace, resolves the conflict so both
sides keep their intent, adapts the change in that merge commit where the base changed code it
uses, runs again what the merge can reach, and pushes. The daemon asks it when two reads find the
head conflicting, and asks no new review of the head the merge leaves: the merger merges that head
once the checks the repository requires pass. It may ask the implementer, the tester or the
reviewer what they know over Envoy. For the merge itself, it sends the issue back with
`request_backward_move` only for a conflict it cannot resolve, or for a check the repository
requires that the change itself fails, where the fix is a change to the change's own logic that
no merge of the base resolves, saying why. A design change that makes the head stale still sends
it back under the design gate's rule. A merge queue that takes the pull request out because its
checks failed comes to the merger the same way, as a check that failed.

A merge queue that takes the pull request out for a conflict says which conflict it was in the
pull request's merge state, which GitHub computes once the entry is no longer queued. A head
GitHub still merges conflicted with an entry queued ahead of it rather than with the base, so the
merger enqueues that head once more, says so on the issue, and the issue stays in `merging`. A
head GitHub reports dirty conflicts with the base itself, which the merger merges forward; a merge
state GitHub answers unknown is asked again on the merger's own backoff for up to five minutes and
then read the same way.

GitHub can also keep an entry in the queue as `UNMERGEABLE` and not take it out: with no merge
group, or with a merge group on which a required check failed. Then no removal comes, the merge
state can stay unknown for many minutes, and the daemon's two conflict reads find nothing. So at
each read of its watch that gives `UNMERGEABLE`, the merger decides the cause itself, in its own
turn, in this order. A head that conflicts with the tip of the base, which the merger fetches alone
with an explicit refspec and tests with `git merge-tree`: the merger takes the entry out, merges
the base forward as above, and queues the new head once the required checks pass. A required check
other than `merge-window` that failed on the entry's own merge group, as a check run or as a commit
status of that commit: the merger takes the entry out and decides it as a check that failed. A
failed `merge-window` there is the merge window's verdict, not a check that failed: it takes
nothing out. A head with no merge group that conflicts only with the merge group of an entry
ahead: the merger makes no forward merge and keeps its entry in the queue while that entry is
queued; once no entry ahead conflicts and its entry is still `UNMERGEABLE` with no merge group, it
takes the entry out and queues the same head once more, the head's one further enqueue. Where the
head has used that enqueue already, the merger keeps the entry in the queue and tells the
architect once. An entry with a merge group that merges cleanly onto the base and on which no
required check other than `merge-window` failed has no cause the merger can find: it keeps the
entry in the queue and tells the architect once. `git merge-tree` exits 1 both for a conflict and
for a revision it cannot read, so the merger counts a conflict only where the first line it prints
is a tree id. A fetch or any other read that fails decides nothing until
the next read. The merger records each removal it makes, and the further enqueue, in a comment on
the issue whose first line starts `Merge queue entry UNMERGEABLE at <head>:`, and a removal that
such a comment records is its own act, not a person's dequeue. The daemon adds no read, wake or
timer for it.

What closes the issue is the daemon's own reading of the merged pull request, by GitHub's webhook
or by its own read: it writes `done`, whether the merger's completion arrived before that or after
it.

