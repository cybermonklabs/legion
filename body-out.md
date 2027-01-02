**Outcome:** each thing in Dispatch has one name on its screens, in the help and the output of `dispatch`, in the server's refusals, in the skills, in the role prompts and on the docs site.

**Why:** "Needs you", "Blocked on you" and "Waiting on me" were three names for one thing, and "Needs you" itself meant three things. A link between two issues had five names, and "priority" meant both P0 to P3 and a goal of the company. Somebody new had to learn which names are the same (INFRA-10508).

**Change:**
- **Your turn:** a group or a list of what is your turn is "Waiting on you". A count of the asks in it is "Asks waiting on you". Asks that can wait on anyone are "Open asks".
- **Between issues and in a spec:** an issue "needs" another and is "needed by" it. What a spec says must be true is a "statement", on the label of its block too. The `- [ ]` lines of a document are a "checklist", P0 to P3 is the "priority level", and a question put to a person is an "ask". No command, flag, field of `--json`, address, code or stored value changed, and the block in a document is still `:::requirement`.
- **The server's refusals** say the same words. Their codes did not change. The refusal that `dispatch ask` gives for a repeated ask, new since #17374, says "ask" too. The API reference and its page of problem types use these words, and name a field, a code or a stored value as it is.
- **Small repairs:** "All versions" starts at the left edge of the menu Version and the arrow keys reach it. On a phone, "Download" names its version. "No priority level" wraps on a narrow screen with large letters, where it pushed the page wider than the screen. A card of the Board says "1 open ask", not "1 open asks". A done issue with a long key still shows its checklist count at 1440 px, where the longer word pushed it out.
- **The docs page Documents** has five corrections. Two are steps of the repair of a broken document, where a person could lose text. The picture of the Inbox on the broker's walkthrough is new, and `docs/site/media/broker/rig.sh`, which takes those pictures, starts again.

**Proven by:** a seeded Dispatch of this branch, where three readers who did not write the change looked for an old word, and a program listed every line of 61 addresses at two widths that holds one. One read its pages at 1440 px and most of them at 390 px, one read the help of all 74 commands and 26 outputs (both at `c96e072949ac`), and one read what the joins of `main` added (at `d7398a330416`). I read the shared Filter panel of the Board and the List myself, at `a8282bc550a1` and both widths. What they found is fixed here, except in the places that **Verification** names. An agent wrote a spec with one statement and its check from the changed skill alone, and `dispatch spec-form` found no fault in it.

**Lands with it:** sjawhar/proof-sdk#5 at `aebfeaff24f4`, one line: the name of a checkbox in a document. `packages/proof-editor` pins that commit, and the pull request is merged after the review.

**Not proven:**

- Four videos of the docs site still show old words. A pull request of their own replaces them: #22092.
- On the docs page Documents, one correction says that the saved file keeps a short table row as it was. That is read from `artifact_versions.go` and `pmdoc/table.go`, and my trial shows only the padded row on the page.

## Verification

Old words stay in three places on purpose: today's issue page, which INFRA-1196 replaces; the conversation tree, which #21079 changes; and the words for follow and subscribe, which INFRA-10505 changes. An agent with no title still shows its identifier, `session:…`. An address such as `?section=needs-you` stays too, because links to it exist. The pages about Legion keep "waiting line", because `legion state` prints that name and its JSON holds it as `waitingLine`.

A long key such as `WAREHOUSE-10498` in the Issues list, which this issue also asked for, stays on one line since #21711.

In the editor's Insert menu the block is now "Checklist", so `/check` finds it and `/task` does not.

This is new to read since `aaa17d015e0f`:

- **The join with today's `main`** (#22770): one generated file had a conflict, and the generator made it again.
- **#23362's commit:** `a781a1d9cc6f` is #23362's commit, unchanged. #22770 gave `refuseCICheckBlocks` a new argument, and the skill scenarios did not know it, so `ci` failed on `main`'s code.
- **F22, causes that hold another program's words:** the page and the command leave "session" where it describes the next noun, as in "the session token".
- **F23:** the test that looked for the word "session" in every recorded cause is gone, with its two Bazel entries.
- **F24, the API descriptions:** the routes of an agent's conversation and of broadcasts, the Inbox state, an issue's timeline and list, a withdrawn result, an issue's constraints, a dismissed thread and an artifact's text say "agent" throughout. Codex's "takes no messages yet" does too.
- **The last places, from the goal check, the review and the tester:** an approval in the Inbox is "waiting on you" (it was "awaits you"), a `requirement` block that stands outside the spec is a "statement" on the issue page, and "the agent is not subscribed" answers an unsubscribe. A task or an issue "needs" another, in a notice, a refusal, an API description and the metrics' help. Nine more API descriptions say "agent". A stored cause such as "no live session file-sync" reads "no live agent file-sync", since a word of the id is no noun.
- **The last list of the goal check:** about 75 more sentences of the API reference say "agent". So do the refusals that name who holds an issue ("agent planner-7 (Planner) claimed this issue at …"), the refusal of a follower that gets no replies, those of a handoff and a check-in, and the comment on a pull request that Dispatch closes. On the issue page, a check that serves something else says "Not a spec statement", and the Verification tab says "What this says it serves is not a statement of the spec."
- **Two repairs of `ci` at `dce87948b5cb`:** `details-more.test.tsx` has the four lines that the formatter wants. The live retention test of `claude-envoy` has the seven lines of #22522, unchanged: round 2 could read no saved position, because round 1 did not wait for it.
- **Four causes of a failed delivery:** the page and the command showed "session" for a CI finding whose fix another agent took, for an audience that Dispatch could not read, and for the two causes that name the send ("the send to session …"). `CAUSE_SESSION_PATTERN` matches them now, so rows that are stored already read "agent" too. The stored text of the first is again that of `main`.
- **The join with `main` at `81a9b21091d0`:** #21934 leaves out the followers that a reader may not see, and its sentences say "agent" here. Solved by hand: `for-agents.md` and `inbox-and-asks.md` of the docs, `dispatch_followers.ts`, and five files of the followers' routes. `route_api_v1_issues_{key}_asks+get.go` and `v2_asks.go` had no conflict and got the word too.
- **Four refusals that printed a stored kind:** a reference to an agent, a finding under a node that is no lens, a pointer of the wrong kind, and a move to gone say "an agent" and "a statement".
- **Three refusals:** the edit of another author's post, and both refusals of a reader outside a direct conversation, name "agent {id}". `no_role` in the API reference says "a pass recorded with no role", since a person's pass counts too.
- **Two lines of the prompt that each role of an issue's pod reads:** "Human partner" stands as a word that a skill uses, and "Issues that yours needs" is the head of both lines on that subject.

This was new to read at `aaa17d015e0f`, since `f43f2ab57415`:

- **The join at `81aa4dd5281e`** (direct conversations became Comments, #11493; #21794 and #15419): `main`'s behaviour and form, with our words. Solved by hand: `dispatch/agents.md`, `dispatch/inbox-and-asks.md` and `legion/concepts.md` of the docs; `dispatch_ask.ts`, `dispatch_comment.ts` and `dispatch_read.ts` of `packages/contracts`; `dispatch-commands/conversation.ts` of the command; `message_delivery.go`, `conversation_nodes.go`, `move_post.go` and four files of `testdata/v1-member-bytes`; and in the web app `send-status.ts`, `use-session-switch.ts`, `CommentDeliveryList.tsx`, `ConversationTab.tsx`, `delivery.ts`, `ComposeDialog.tsx`, `page-words.ts`, `event-description.ts` and `DocumentList.tsx` with their tests. Nothing of the retired message path came back.
- **Four later joins**, at `ed1e51c4ebf4`, `e79a98642b4a`, `6f460253a42b` and `0e4f9c2a9532`: solved by hand in two tests. `worker_wait_stop_test.go` is `main`'s with our sentence "Every issue that yours needed", and `dispatch-v2.test.ts` of `packages/pi-legion` is `main`'s.
- **The join at `50aa0c3a908c`** (#22543, the rules for checks and short specs): nine texts solved by hand, each with `main`'s new rules in our words. They are the role prompts `architect.md`, `common.md`, `planner.md`, `reviewer.md` and `tester.md`, and `SKILL.md`, `approved-specs.md`, `conversation-tree-commands.md` and `conversation-tree.md` of `skills/dispatch-writing-specs`. Two sentences of its `anti-patterns.md` say "statement" too. It brings #22683, which `//:release_paths_test` needed.
- **F17, replies of the plugins:** what Claude Code, Codex and Oh My Pi answer to a message, a command, a side question or a stop says "this agent". The replies that the server or a plugin compares keep their text: those of a stopped delivery (`STOP_NOT_SAVED`), of a moved session, and six of a command.
- **F18 and F21, the server:** three refusals and the descriptions of the API routes say "agent" where somebody acts because they opened the ask or wrote the post. Where a credential proves or names a session, "session" stays.
- **F19, agents that work by command:** `command_words.go` of the daemon finds its two sentences with "requirement" and with "statement", so a stored task and a new one both get the instruction by command.
- **F20, the cause of a failed delivery:** one pattern in `packages/contracts` replaces the list of whole sentences. The page, the command and, through a generated constant, the server read each stored cause through it, also the causes that the plugins write and "does not advertise". The stored text does not change.
- **F1 to F6 of the review:** each finding is answered in its thread with its commit.
- **F7, causes of a role:** Dispatch stores "no session took it" and "no session holds this role", and compares them. They keep their text. A reader gets "no agent …" from `deliveryCauseText` in TypeScript and from `Account.ReaderReason` in Go.
- **F8 to F11, refusals:** the server's messages and the description of each code say agent, ask, statement, accept and "needs". An address, a field, a code and a state name keep their text, in code marks where a sentence needs them.
- **F12 to F16:** the field names of `as-of`, the help of `dispatch read`, the saved list of answers, the two judges of the skill scenarios and the broker's video rig. `session-answers.ts` now finds an older list by drawing the saved items in the older words, and then prints today's. A test holds a deleted item, an old line that a person quotes, and a list at the size limit.
- **The API reference** is written from the server's descriptions, which changed in 60 route files and in the code list. No generated file is edited by hand.
- **The reports of a shell command** that a person sends from Dispatch say "the agent". Six replies keep "session", because the server knows the end of a command by their text.

This was new to read at `f43f2ab57415`, since `ef28347cfafe`:

- **The join at e63bc97123e4** (the shared badge buttons, #21647, and the divided Agents page): `components/design-controls.tsx`, `components/list/priority.tsx`, `features/issue/badge-select.ts`, `features/agents/AgentsPage.tsx`, `AgentRow.tsx`, `ui/AskCountPill.tsx` and `packages/design/src/ui/PickerTrigger.tsx`. Solved by hand: they have `main`'s form and our words. The button in `PickerTrigger.tsx` can grow in height, so that "No priority level" still wraps on a narrow screen with large letters.
- **The join at b558856c552a** (#21168, #21874 and the links that open a row of the conversation): solved by hand in `conversation.ts` of the command, `for-agents.md` and `issues-and-projects.md`.
- **The join at 8da8ba15a22f** (the card that leads with its answer, #21536): no conflict, and no old word in its text.
- **The join at b06f1d51fd79** (the Inbox's Labels filter, #21818): solved by hand in `inbox-and-asks.md`, `inbox/grouping.ts`, `agents/AgentRow.tsx`, `agents/agent-groups.ts` and `agent-view/use-session-switch.ts`. They have `main`'s form and our words.
- **The join at `c49cd642ce7a`** (the shared list pane, #21424, and the role prompts with the word `task_by_command`, #20648): solved by hand in `architect.md`, `controller.md`, `agents.md` of the docs, `agent-view/AgentConversationPage.tsx` with its test, `agent-view/send-status.ts`, `issue-threads/ThreadsTab.tsx`, `dispatch-execute.ts` and `document-targets.ts` of `packages/envoy-client`, and the imports of `Inbox.tsx`, `CommentsTab.tsx`, `PlanTab.tsx`, `board-model.ts` and `requirement-slots.test.ts`. They have `main`'s form and our words. In `list-pane/useListKeys.ts` the key's label says "Pick an option of the open ask". `e2e/inbox-filter-view.e2e.ts` opens the filter by its new name. The fixture `my-answers-head-v2.json` got the field `labels`, which #22032 added to the answer and left out of the fixture. The recorded answer in `dispatch-v2.test.ts` of `packages/pi-legion` lacked the same field and has it now.
- **The join at `fcb281e9559d`** (the card header's shared priority list, #21998): solved by hand in `CardHeader.tsx` of `packages/design` and in its browser test. They have `main`'s form and our words, so the list on a card says "Search priority levels" and "No priority level matches that." The comparison pictures that both sides had changed are taken again.
- **The join at `1615465ca05f`** (the shared line of a failed read, #21366): no conflict. Three of its new tests looked for the old words, in `DocumentList.test.tsx`, `failed-read-retry.e2e.ts` and `agent-view-history.e2e.ts`. They look for the new ones now.
- **The join at `d18753870036`** (the issue's timeline, #22343, and the sign-in and message pages in files of their own): solved by hand in `issues-and-projects.md`, `web/src/app.tsx`, `inbox/head-more.tsx`, `issue-page/page-words.ts` and `plan-filter/PlanFilterBody.test.tsx`. They have `main`'s form and our words. The timeline says the same words as the rest now: a task "needs" another, a milestone is "waiting on you", and its questions are "Asks".
- **The join at `a1cba3df4b16`** (the Inbox divided into six more files, #22279, and the rule for a second approval, #22451): solved by hand in `architect.md`, `architect-child.md`, `approved-specs.md` and the imports of `Inbox.tsx`. They have `main`'s form and our words, so a person approves a spec again "only when the wording of a statement changes".
- **The later joins of `main`**, up to `6b8ce1623e3a`: solved by hand in `merge-bot-shadow.ts` and `NodeRow.tsx` (imports alone) and in `issues/nodes/node_state.go`. #22024 moved that file's functions to a package of their own, and our words in its refusals moved with them. `gen-go.ts` wrote `dispatch_tool_dispatch_api_generated.go` again. Three pictures of the Inbox are taken again, because `main` gave the row under the mouse a grey ground (#21724). Each differs from `main`'s by our words alone.
- **The timeline's browser test** (shard 1076) did not start on `main`: #22343 added its file of plans with no entry in `e2e/browser-reads.bzl`. The entry is here, because this change edits the words that the test reads.
- **Text that an older release saved:** two programs find their own text by its words, and this change had changed those words. Without the repair, a resumed session of the Claude Code plugin printed a message that it had taken already, and an architect's notice held its guidance two times. Both find the older words too now, `session-answers.ts` and `WithOwnerAcceptanceGuidance` in `effects_tasks.go`, and a test holds the older sentence of each.
- **The review of an outside reader and of the tester:** the broker's judge reads the part `Statements` of a spec, the sentence of a declined ask says "chose not to answer this ask" and keeps "Do not ask this question again", and the daemon's tasks, the command's results, two helps and the docs site lost their last old words.
- **The label of a statement in a document:** it was still "Requirement", under the heading "Statements". It is "Statement" now in the editor, in the Inbox, in a comment and in a preview, from one line of `typed-block-drawing.ts`.
- **Three lines that said something false or old:** on the new issue page, the empty list of Threads under "Waiting on you" says "No unread reply is waiting on you.", since it holds unread replies alone. The link above a document counts "2 open asks", where it said "2 open decisions". The list of credential requests says "No agent named."
- **A decision that a person kept** says "Agreed" where no name follows, in Spec and in Details, where it ended with "Agreed by". Where a name follows, it is "Agreed by alice" as before.
- **Why a delivery failed:** the pages and `dispatch read` say "no live agent …" and "no agent confirmed in time that it read it". The stored causes keep their text, because the servers compare it. `deliveryCauseText` of `packages/contracts` makes the exchange in one place, and `--json` shows the stored text. An issue's thread and a row of Conversation drew the stored cause as it was. They say the same words now, and `ThreadRecord.test.tsx` holds it.
- **Who acted for a person:** an answer that an agent gave for a person says "alice, acting through agent …" in the Inbox, in Search, in the activity list and in the command. It said "session". The identifier is the same and still fits `--session`. `session-answers-takes.test.ts` holds that a list that an older release saved is still found.
- **Two notes in the server's guides,** which move here from #21927: when a statement that takes an array of keys needs its plan measured (`packages/envoy/AGENTS.md`), and how to lay out an answer type that replaces a JSON field of an embedded model (`packages/envoy/cmd/dispatch/AGENTS.md`).

@@RUNS@@

**Whole suites:** all 256 shards of `//packages/dispatch:e2e_full` and the whole list of web, command, contracts, prompt, docs and Go targets ran on the head before these joins; after each join the targets that it changed ran again.

@@RED@@

- **Left to CI at this head:** `bun_test_controller_p0_t36`, `_t38` and `_texts`, `bun_test_judge_docker`, `bun_test_judge_fallback`, `bun_test_launch_network` and `bun_test_visible_world` of `packages/pi-legion`. They need user namespaces, which neither the pod nor the remote route gives.

The design rules and the format ran in the pod, and the Bazel targets on the remote route.

## Contract change census

What changed for a reader is the text of an answer. The list of each old and new line, for the Go command of INFRA-3469, is the artifact [changed-output.md](dispatch://INFRA-10508/artifact/changed-output-md).

| What | Who writes it | Who reads it | What each reader needs |
| --- | --- | --- | --- |
| The text of `dispatch read`, `issues`, `inbox`, `open-asks`, `requirement`, `check`, `issue blocker` and the others in the list | `packages/envoy-client/src/dispatch-commands` | `packages/dispatch/e2e/acceptance/create-document.sh` read `Documents:` | It reads `Artifacts:` now |
| The same | the same | `superfans/scanners/slotwait.py` in `theorem-labs/agent-infra` reads `Key:` and `Status:`; `packages/bet-eval` in `theorem-labs/proof-evals` reads `Assignee:` | Nothing: these lines did not change |
| The same | the same | `skills/morning/SKILL.md` in `theorem-labs/aengus-claude-config` tells an agent that `dispatch inbox` prints "Needs you N" | Its owner can write "Asks waiting on you N". Until then the agent finds the line by its count |
| The messages of refusals | `packages/envoy/internal/dispatch` | The pages and `dispatch` print them. Each program that acts on a refusal reads its `code` | Nothing |
| The heading `## Statements` of a spec, `## Requirements` before | `skills/dispatch-writing-specs/SKILL.md` | `packages/envoy/internal/cipher/judge/spec.go`, which gives the judge of a secret request the Summary and this part | It takes both names |
| The name `proof-sdk-upstream` | sjawhar/proof-sdk#5, one line: the label of a checkbox | `packages/proof-editor` | The raised pin is in this pull request |
| The briefs that an older daemon saved with the old sentence of a spec view | `packages/daemon/internal/workflow` | `legacyViewSentence` in the same package | It still finds the old sentence, so a saved brief gets its new input commits |
| The notice of an acceptance that an older daemon saved | the same | `WithOwnerAcceptanceGuidance` in the same package | It puts today's guidance in place of the older one |
| A stored cause of a failed delivery | Envoy's listener, Dispatch's `rolesend`, and the plugins | `deliveryCauseText` in `packages/contracts` (the page, the command), `rolesend.ReaderWords` (the server), and `Tell`, which compares the stored text | None to the stored text. Both readers use `CAUSE_SESSION_PATTERN` |
| The task text and the prompts that an agent by command reads | `packages/daemon/internal/prompts` and `internal/workflow` | `packages/daemon/internal/claim/command_words.go` | It finds the sentences with "requirement" and with "statement" |
| The list of what people wrote to a session, in the file that an older plugin left | `packages/envoy-client/src/session-answers.ts` | `recoverSessionAnswersSnapshot` there, and `hooks/session-hook.ts` of `packages/claude-envoy` | They find the older words too, and print today's |

Searches: `rg` over this repository for each old line of the list, and GitHub code search over `cybermonklabs`, `theorem-labs` and `sjawhar` for "Needs you", "Waiting on human", "marks no requirements", `dispatch inbox`, `dispatch open-asks`, and `blocked_by` beside `dispatch read`.

**Rollout:** no order. The command prints its own words, whichever server answers. An older command against the new server prints the new messages of refusals. The broker reads the part `Statements` of a new spec when it judges a request for a secret, and the older name `Requirements` too. A broker older than this change reads only the Summary of a spec in the new outline, so it can refuse a secret that a statement allows until it is deployed.

Checks: `dispatch results --issue INFRA-10508` at 6cf6e285da7660aaacc48dbf3fe19459d73e9f18

