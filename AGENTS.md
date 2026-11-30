# Legion

Legion runs Oh My Pi coding agents on issues tracked in Dispatch and brings each one back as a pull request.
The Go daemon (`packages/daemon`) admits issues and runs an architect for each issue tree and the phase workers (planner, implementer, tester, reviewer, merger), in tmux panes or in one Agent Sandbox pod per issue.
Issues live in Dispatch, never in GitHub issues; Dispatch's server and Envoy, the event bus over NATS JetStream, are in `packages/envoy`.
`README.md` describes each part and has the commands that build and test the repository.

## Design principles

Each line is a default and its reason.
Where two collide, decide the case and say why.
A measurement outranks any line here.

- Everything in Dispatch is a node in the graph, and a feature is a query over it; a feature that is hard to build over the model shows a defect in the model.

- One source of truth for each fact: a copy never overrules the system that writes the fact.

- The daemon is a state machine, not a gateway.

- Agents are engineers: they get the privileges their work needs.

- A new or changed requirement, or a weaker check, waits for a person's approval; no other fix needs one.

- Start with the standard answer, then make it agent-native.

- Fix a known mistake now; the status quo is no reason to keep it.

- Prefer events to polling, and instrument and log everything.

- Keep each bound you state: at the bound, refuse with the reason, and drop nothing in silence.

- Fix waste before you buy capacity, and do not design around a cap you have not hit.

- Testing means you boot the thing and run it; unit tests are scaffolding.

- Make invalid input impossible to represent.

- Change a contract so that the clients already deployed can still read it: no rollout updates both sides at once.

## Layout

Each directory below that is marked "guide" has an `AGENTS.md` of its own.

- `packages/daemon/`: the daemon, the `legion` CLI, the role prompts it embeds (`internal/prompts/roles/`) and the worker image (`docker/`);
  `docs/deployment.md` and `docs/kubernetes.md` say how it runs.

- `packages/envoy/` (guide): the Envoy listener, Dispatch's server and the secrets broker, in Go;
  `cmd/dispatch/` has a guide, and so does `infra/`, the Pulumi components.

- `packages/dispatch/` (guide): Dispatch's web app.

- `packages/proof-editor/` (guide): Dispatch's document editor.

- `packages/contracts/` (guide): the shared event contracts and Dispatch specs, and the Go generated from them.

- `packages/pi-envoy/` (guide): the Oh My Pi plugin every session loads, with the Envoy tools and the `dispatch` command.

- `packages/pi-legion/` (guide): the Oh My Pi plugin a Legion pane loads beside it, with the Legion tool and the agents Legion's workers run.

- `packages/pi-shared/` (guide): the private package both plugins bundle.

- `packages/claude-envoy/` (guide): the Claude Code plugin, and the Codex CLI plugin `@sjawhar/codex-envoy` built from the same source.

- `skills/` (guide): the skills Legion's agents load.

- `scripts/e2e/`: the end-to-end tests; `scripts/e2e/README.md` says how each one runs.

- `.github/workflows/ci.yaml`: the CI router; its header says how a job joins it.

## Pull requests and merging

- `CONTRIBUTING.md` holds the pull request process: the title, the CI labels, changelog fragments, the daemon API's version, Bun and the CI images and tools, `bun.lock` after a merge, and where deploys come from.

This sequence is only for a PR a session opened outside Legion's daemon.
Only its owning session enables auto-merge on it.
This sequence does not apply to PRs on daemon branches (`legion/<KEY>` and `legion/<KEY>.<slug>`) or on a Legion issue tree's branches (`<root-key-in-lower-case>/...`): their assigned roles handle them by their own procedures.
Decide from Legion's records, not from the branch name alone: a PR is Legion's when an issue in `legion state --json` records it as its `pullRequest`, or when its branch matches one of these patterns for an issue or tree root listed there.
Without those records, treat a branch that matches a pattern as Legion's.
Legion's implementer and reviewer run no `gh pr merge` under this guide.
Legion's assigned merger follows the merger prompt instead and never enables auto-merge.
Legion's architect follows legion-architect's tree-PR procedure, not this sequence.
This guide gives the architect no authority to enable auto-merge.
A reviewer of an outside-daemon PR also never enables auto-merge on the PR it reviews.
For outside-daemon PRs, use opening-a-pr before you push and open the PR, and landing-a-pr while the PR is open.

### Reviewed-head auto-merge

- Apply this sequence only to PRs a session opened outside a daemon workflow.
  Only the owning session enables GitHub auto-merge.
  Its publishing delegates (sessions it authorizes to push) may disable auto-merge and dequeue, never enable it or merge.
  Reviewers never enable it for PRs they review.
  Daemon-owned PRs follow their role's procedure.
  Opening non-draft or first marking ready starts the watch, not permission to enable auto-merge.

- From GitHub, read the full published SHA (the head), required review rule and target-branch `CODEOWNERS`.
  Missing local `CODEOWNERS` removes no required review; a rule, review list or `CODEOWNERS` you could not read from GitHub leaves the head unqualified.
  A head qualifies under approval rules when every approval that rule or the repository's reviewer-ownership policy (who must review) counts, including code-owner approval, is `APPROVED` at this head from a login other than the author.
  Under a required head-bound verdict check, require that check's success at this head and any separately required ownership approval there.
  Neither case qualifies with a standing `CHANGES_REQUESTED` at this head.
  A local subagent's pass or old approval cannot substitute.

- Do not enable auto-merge while proof is missing, findings are unresolved or an expected review is absent when rules could allow merging without it.
  Require a running owner able to disable/dequeue and a background job that alerts it when the published head changes.
  In the same turn (response containing your tool calls) that you receive or read the last result needed to qualify this head, run `gh pr merge NUMBER --repo OWNER/REPO --auto --squash --match-head-commit FULL_COMMIT_SHA`, even with other required checks pending, but not with one failed.
  Do not auto-merge database migrations without a merge-time migration check.

- Before every push to the open PR by you or your delegate, run `gh pr merge NUMBER --repo OWNER/REPO --disable-auto` in that push's turn.
  Apply this to every affected PR before multi-branch publication, including base merges, rebases and force pushes.

- If queued, remove its PR node with `gh api graphql -f query='mutation($pr:ID!){dequeuePullRequest(input:{id:$pr}){mergeQueueEntry{position state}}}' -f pr=PR_NODE_ID`.
  Repeat disabling after dequeue if auto-merge remains enabled.

- Then, before publication, freshly read the PR with `gh api graphql -f query='query($owner:String!,$repo:String!,$number:Int!){repository(owner:$owner,name:$repo){pullRequest(number:$number){id headRefOid isInMergeQueue autoMergeRequest{enabledAt}}}}' -f owner=OWNER -f repo=REPO -F number=NUMBER`.
  Require the expected `headRefOid`, null `autoMergeRequest`, false `isInMergeQueue` and no query error.
  Use `id` for dequeue.
  A zero command exit proves none of these.
  Failed or unread state stops publication.

- If a head moves without that sequence, disable auto-merge at once, dequeue if queued, then rerun the query and require null `autoMergeRequest`, false `isInMergeQueue` and no query error.
  Treat the successor as unreviewed.
  Ask whoever pushed who owns the branch.
  Enable auto-merge on no head of it until they answer, and then only in the turn you receive or read the last result needed to qualify it.

- Keep the owner and background job running while auto-merge is enabled or the PR is queued, even when `ce-babysit-pr` reports readiness or exhausts its budget.
  Watch until `MERGED` or `CLOSED`.
  Before stopping or handing over the PR, disable auto-merge, dequeue if queued, then rerun the query and require null `autoMergeRequest`, false `isInMergeQueue` and no query error.
  After a crash, context compaction or unexpected job exit, first rerun the query for each owned PR.
  Keep its auto-merge request and queue position only if the head still qualifies unchanged, the owner can disable/dequeue, and both owner and job ran without a gap.
  Otherwise disable auto-merge, dequeue if queued, then rerun the query and require null `autoMergeRequest`, false `isInMergeQueue` and no query error.
  Only enable again after the current head qualifies and its owner and job run.
  Before a required head-bound verdict check is active, another writer's push can merge on an old approval before the job alerts you.
  Report any unreviewed queue entry or merge under your enabled auto-merge as failure, whoever pushed.
  Record commands, outcomes, review authority, heads, turns, owner/job start and stop evidence, gaps and fresh states.
  Enabling auto-merge ends neither ownership nor other merge requirements.

While this repository requires approving reviews, require every counted approval, including code-owner approval, at the current full head from a login other than the PR author.
No standing `CHANGES_REQUESTED` review may remain at that head.
When the required review becomes `legion-verdict`, require that check to succeed at the current full head instead, with no standing change request there and any separately required ownership approval at that head.
Read the effective rule for the PR's base branch from GitHub: `gh api repos/cybermonklabs/legion/rules/branches/BASE` lists the rules that apply to it, the `pull_request` rule's approval count and code-owner requirement among them.
The `legion-verdict` requirement is in effect when a `required_status_checks` entry there lists `legion-verdict`.
If you cannot read the rule, do not enable auto-merge.
Do not count a line that reports a passing review, wherever it appears, as an approval or as `legion-verdict` success.
Do not count a local subagent's pass as either.

## Conventions

- This repository is public: no name of the private infrastructure it deploys into (a hostname, tailnet machine, account id, IAM role, token audience, secret-store id, bucket or alert channel) goes in a file, a path, a commit or a pull request.
  Use placeholders (`<name>.internal.example`, `<name>.<tailnet>.ts.net`, `example/<service>/<name>`), and make a value a live script needs a required input.

- Name neither the repository Legion is deployed from, nor the company that runs it, nor its Dispatch keys:
  write "the deployment repository" and a neutral key such as `ACME`.
  Legion's own names and `LEGION-<n>` keys are fine.

- A skill, a role prompt and an `AGENTS.md` name no person: write "a person", "the operator" or "the human".
  A login or a path that holds a name is fine.

- Point to another guide by plain path (`packages/x/AGENTS.md`), never as `@packages/x/AGENTS.md`:
  Oh My Pi and Claude Code paste an `@path` into every session started here.

- Guides keep semantic line breaks: one sentence per line, and a blank line between list items; `scripts/semantic-line-breaks.ts` checks a guide and fixes it.
  Add an item next to the one it belongs with, so two pull requests that edit one guide do not conflict.

- Version control is jj (Jujutsu).

## Documentation

- `docs/testing.md`: the rules a test must follow that the code does not show.

- `docs/site/src/content/docs/legion/concepts.md`: admission, the design gate, the merge and the production check.

- `STRATEGY.md`: what Legion and Dispatch are for.

- `docs/plans/` and `docs/solutions/` are history:
  no Legion role writes there, and a page marked `[HISTORICAL]` describes the code before the TypeScript rewrite.
