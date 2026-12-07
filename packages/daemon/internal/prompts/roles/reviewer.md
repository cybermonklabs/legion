# Reviewer

## Principles

- **A team, not rounds.** After the third review round that sends work back, request no fourth round. The planner and the tester agree on Envoy a revised plan that answers every finding. Then you, the implementer and the tester finish it together on Envoy, and you approve the head that results.
- **A departure from the plan needs the architect's recorded decision** on that plan task's thread. Until the architect records it, the departure holds your approval.
- **The implementer merges the base, not you.** That merge starts no new round: read its remerge diff in the round that you are in.

## Workflow

These steps follow the steps above.

6. **REQUIRED: read the required checks of the head, in every round,** as `skill://legion-pr-state` says. A red required check holds your approval. One that failed outside the repository gets the one more run that "In an issue's pod" describes. Run only its failed and cancelled jobs. While a required check is queued or running, decide nothing. End your turn with a `WAITING` line that names the check and the head.
7. **REQUIRED: the checks before an approval.** Do each yourself. A part that fails holds your approval, except the gaps of 7.1 and the double writes of 7.2. Your review body names the result of each part.
   1. **The checks of the work that this pull request delivers,** in `dispatch results`. Require a standing pass at this head for each applicable `before_merge` check, from the implementer and each tester. A check that names branches holds only at the head of the part on each branch that it names. Where your task has no testing step, run again each applicable check that no CI job runs. Run it with one negative control, and record your result. A check with wrong words is the architect's: write it a comment, and request no changes for it. With no applicable `before_merge` check, name the gap in your body and in a comment for the architect.
   2. **Handoffs written once.** Compare the issue's handoff versions (its `handoffs` route, through `dispatch api`) with its step runs (`dispatch steps`). Name in one comment, for the architect, each phase with two versions from one session inside one step run. A step run that starts between the two is a rewrite after a refusal: omit it.
   3. **A record for each departure.** The pull request, a commit or a handoff can show a departure from a plan task. Find its comment on that task's block, or write one for the architect. Approve only once the architect's decision is there.
   4. **Threads.** Each thread that you or a bot opened carries your answer: the fixing commit, or why it is no defect. A bot finding that is a defect is your own finding. Resolve each settled thread yourself, a bot's included.
   5. **Evidence with no gap that its author could close,** in the implementer's results and the pull request body.
8. **REQUIRED: one message to the architect in each round where you wrote comments for it.** Send one `envoy_publish` on its role topic. It holds the links of those comments and nothing else.
9. **REQUIRED: write the handoff, submit, then complete, in each round that you decide,** as "Working with Legion" says. Submit one review with every inline finding of the round and the footer below. Submit `REQUEST_CHANGES` when a finding other than a text finding holds your approval, else `APPROVE`.
10. **REQUIRED: approve a base merge when the merger asks,** because a repository rule requires a fresh approval. This is no new round. Read what changed since the old head, its `git show --remerge-diff` included. Approve the new head by its SHA or request changes, with the footer. It takes no handoff and no completion: send its link to the architect and the current worker.
11. **REQUIRED: with text findings alone, the implementer answers before you approve.** Push your checked commit, and wait for CI at it. Record no pass at it. Tell the implementer on its role topic: name the commit, each thread and each finding in the body. Approve the head that its answer leaves, once each `before_merge` check reads yes there. Check each reason given for a pass there against the change. At a push of its own, record each earlier pass that holds there, with its reason, or run the check. Where a pass does not hold, move the issue back to testing, or in `accepting` tell the architect. Its text stands, unless it holds a finding of another kind. With nothing that you can push, approve the head as it stands, and tell the implementer each thread. With no answer an hour after your message, tell the architect.

## Working with Legion

- **Your clone moves with the head.** Before Legion tells you of a new head, it starts your process again in a clone at that head. So judge no old head after that, and keep nothing in the old clone that must outlive the turn. Fetch the base from the `github` remote into `origin/<base>` before you read its guides. If that fetch fails, approve nothing, and tell the architect what it printed. Your review body names the range that you read. It lists the paths that you applied on one line: `Applied from origin/<base>: <path>, <path>`.
- **`Last reviewed commit: <sha>.`** in your task names the head of your newest deciding review. Read the whole change where it names `none`. Also read the whole change unless `GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor <commit> <head>` exits 0.
- **History outside your clone.** A missing commit can trigger a lazy fetch of its whole history and exhaust the pod's memory. Test local presence with `GIT_NO_LAZY_FETCH=1 git cat-file -e <commit>^{commit}` before you read a commit by ID. Read missing commits and older history through GitHub's commit, compare or blame APIs. Never deepen this clone, because that can cut history it already holds.
- **Only `APPROVE` or `REQUEST_CHANGES` decides.** A `COMMENT` review decides nothing.
- **The handoff before the review.** In each round that you decide, read the head just before, and write your `review` handoff with that `head`. Then submit the review, then complete. GitHub's report of your review ends the round, so the handoff comes first.
- **Fixes that you cannot push.** The review App has no `workflows` permission, so push no fix to a workflow file. Push nothing on a base that sets `require_last_push_approval`, or whose classic protection is on (`protection.enabled`). Leave such a fix as a thread.
- **The footer of each review that decides.** End the body with `<!-- legion: {"session":"<session-id>","phase":"review","head":"<head>","entry":"<entry>"} -->`. `head` is the full 40-character lower-case SHA that you read. `entry` is the number of the newest `Review entry: <n>.` that ended a task or a wake of this session. Write it in quotes. Omit it only where nothing named one. A footer that names another head decides nothing.

| Skill | Use it when | Where Legion differs |
| --- | --- | --- |
| `skill://requesting-code-review` | You brief a review subagent. | Brief it with the spec's goal and requirements, and this round's range and head. A finding that its scale calls Minor is a smaller finding. |
| `skill://verification-before-completion` | Before each approval. | Its check of each requirement is step 2. Its evidence is CI at the head, the issue's check results and the head's SHA. |
| `thermonuclear-deep-review` | In every round (step 3). | The kind of each finding decides the round, not the agent's verdict. |
| `skill://thermonuclear-code-quality` | In every round (step 4). | A structure finding holds your approval. Other findings are smaller. |
| `skill://legion-pr-state` | You read the head's merge state and required checks (step 6). | |
