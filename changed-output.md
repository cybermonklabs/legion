# Output that changed

INFRA-10508 changes words in what `dispatch` prints and in what its server answers. This list is for the Go command, which must print the same.

Nothing else changed: no command, flag, exit code or error code, no key of `--json` or of `details`, and no stored value. `requirement`, `blocked_by`, `blocks`, `human` and `settled` stay in JSON and in addresses.

`{x}` stands for a value.

## Lines of a list or a record

| Command | Old | New |
| --- | --- | --- |
| `read`, `issues` | `tasks 1/4` | `checklist 1/4` |
| `read` | `Documents:` | `Artifacts:` |
| `read` | `Priority: {P1}` | `Priority level: {P1}` |
| `read` | `Coverage: the spec marks no requirements` | `Coverage: the spec marks no statements` |
| `read` | `(that session is unresponsive: messages wait for it)` | `(that agent is unresponsive: messages wait for it)` |
| `read` | `(that session is not running right now)` | `(that agent is not running right now)` |
| `read` | `blocked_by {issue}` | `needs {issue}` |
| `read` | `blocks {issue}` | `needed by {issue}` |
| `read` | a node's kind `requirement` | `statement` |
| `read --view conversation` | `[requirement, proposed]` | `[statement, proposed]` |
| `inbox` | `Needs you {n}` | `Asks waiting on you {n}` |
| `inbox` | `Later {n}` | `Snoozed {n}` |
| `open-asks` | `Waiting on human ({n}):` | `Waiting on person ({n}):` |
| `open-asks` | `There are no unanswered asks for this session.` | `You have no unanswered asks.` |
| `answers` | `People's answers for this session were {left out}` | `People's answers for you were {left out}` |
| `answers` | `No person wrote to this session in the last 72 hours.` | `No person wrote to you in the last 72 hours.` |
| `answers` | `{n} items people wrote to this session in the last 72 hours` | `{n} items people wrote to you in the last 72 hours` |
| `issue-update` | `priority -> P1` | `priority level -> P1` |
| `issue-update` | `priority cleared` | `priority level cleared` |
| `issue blocker add` | `already blocked by` | `already needed` |
| `issue blocker remove` | `not blocked by` | `not needed` |
| `issue blocker` | `blocked by {links}` | `needs {links}` |
| `next-issue` | `No todo issue in {P} is free of open asks and unfinished blockers.` | `No todo issue in {P} is ready. An issue is ready when it has no open ask and each issue it needs is done.` |
| the merge bot's shadow report | `no priority` | `no priority level` |
| `comment`, and an approval request in `read` | `waiting on human` | `waiting on person` |
| `read`, `answers`, `answer`, `review`, and a like ask that `ask` finds | `{name}, acting through session {id}` | `{name}, acting through agent {id}` |
| `requirement`, `check` | `State: settled.` | `State: accepted.` |
| `requirement`, `check` | `State: gone.` | `State: deleted.` |

## Sentences

| Where | Old words | New words |
| --- | --- | --- |
| `comment` and `message`, the advice after many posts | "with no human response", "until a human replies" | "with no reply from a person", "until a person replies" |
| `request-approval`, each sentence of it | "the human" | "the person" |
| `request-approval` with an open block | "an open block is a question the human has not decided yet" | "an open block is an ask the person has not decided yet" |
| `request-approval`, coverage | "what the spec's requirements lack"; "Mark each requirement the spec states with a requirement block" | "what the spec's statements lack"; "Mark each statement of the spec with a requirement block" |
| `doc-edit` that would remove an open ask block | "the human's question would leave their Inbox unanswered" | "the person's ask would leave their Inbox unanswered" |
| `follow` and `unfollow` of an ask or a thread | "reach this session directly", "no longer reach this session" | "reach you directly", "no longer reach you" |
| an 8-character ask id that matches none or several of your own asks | `ask id {x} matches none of the asks on this session` | `ask id {x} matches none of your own open asks`, `ask id {x} matches {n} of your own open asks` |
| `dispatch result` with no `--role` under a role of its own | "records the role that this session holds on {KEY}" | "records the role that you hold on {KEY}" |
| `comment --reply-to` of a direct post | "only for the session it was sent to" | "only for the agent it was sent to" |
| a slug or a name that no artifact has | `document "{x}" not found by slug; this issue's documents:`, `this issue's {n} documents and files include:` | `artifact "{x}" not found by slug; this issue's artifacts:`, `this issue's {n} artifacts include:` |
| a name that several artifacts have | `"{x}" names {n} documents on this issue` | `"{x}" names {n} artifacts on this issue` |
| a message sent to an agent | `Sent message {id} to session {id}` | `Sent message {id} to the agent of session {id}` |
| the list that an agent's host shows it at a start | `[Dispatch: what people wrote to this session in the last 72 hours` | `[Dispatch: what people wrote to you in the last 72 hours` |
| delivery of a message | "that session is stopped", "it reached that session as" | "that agent is stopped", "it reached that agent as" |
| why a delivery failed, in `read`, `--json` leaves the stored cause as it is | "no live session {id}", "no session confirmed in time that it read it" | "no live agent {id}", "no agent confirmed in time that it read it" |
| `requirement` and `check`, each refusal and hint | "requirement" | "statement" |
| `read --view conversation`, the closing notes | "requirement", "your open questions" | "statement", "your open asks" |
| `ask` and `read`, declined asks | "holds a question a person declined to answer", "holds {n} questions a person declined to answer" | "holds an ask a person declined to answer", "holds {n} asks a person declined to answer" |
| related checks | "Answered questions in other projects:" | "Answered asks in other projects:" |
| the reminder of stale asks | "this session authored" | "you authored" |
| `issue blocker` on an old server | "Read the issue's blocked-by links with" | "Read the issues that it needs with" |
| the retired flag `issue-update --blocked-by` | "it replaced the issue's whole list of blocked-by links, and a link left out of the list was dropped" | "it replaced the whole list of the issues that the issue needs, and an issue left out of the list was dropped" |
| the line `Legion:` of `read` (new on 1 January) | "it waits for its blockers", "it waits for {KEY}", "as number {n} of {m} in the line" | "it waits for the issues it needs", "it needs {KEY}", "as number {n} of {m} in the queue" |
| the line `Retired:` of a document | "so no list of this issue's documents names it" | "so no list of this issue's artifacts names it" |
| the first line of `read --artifact` | `Document: {KEY} / {name}` | `Artifact: {KEY} / {name}` |
| `dispatch results`, who a pass is from | "from a session with no role of the issue" | "from an agent with no role of the issue" |
| a project's list that changed while it was read | "The list of project {KEY}'s documents changed" | "The list of project {KEY}'s artifacts changed" |
| `ask` that an earlier answer may settle (new on 1 January) | "No question was created and nobody was notified.", "Your question would go to {person}." | "No ask was created and nobody was notified.", "Your ask would go to {person}." |
| `ask` that was not compared (new on 1 January) | "the search for earlier questions failed", "the model that compares the questions failed", "this Dispatch server does not compare questions yet" | the same with "asks" |
| `project` | "a question without an explicit recipient" | "an ask without an explicit recipient" |
| values read from a cache (`as-of`) | "whether a session runs now", "another session may take the claim", "a requirement or a check", "the session's answers list", "the session of each delivery", "the Needs you count" | "agent" for "session", "statement" for "requirement", "the count of Asks waiting on you" |

The help of each command changed too. The Go command reads it from the generated files of `packages/envoy/internal/dispatch/toolspec`, which hold the new text. `dispatch task start` prints "Read your task assignment from Dispatch".

## Answers of the server

The server writes "statement" for the kind `requirement` and "accepted" for the state `settled` in a sentence, through `KindWord` and `StateWord` in `packages/envoy/internal/dispatch/graphstore/reasoning.go`. The code of each refusal is the same.

| Code or place | Old words | New words |
| --- | --- | --- |
| `NODE_GONE`, `NODE_NOT_GONE`, `NODE_NOT_PROPOSED`, `NODE_NOT_SETTLED`, `NODE_OPERATION_INPUT`, `NODE_NEEDS_SOURCE`, and the moves of a node | "requirement"; "settled", "settles", "unsettled" | "statement"; "accepted", "accepts", "made a proposal again" |
| `DEPENDENCY_CYCLE` | "would wait on itself through blocked_by and parent links"; "through issue and plan dependencies" | "would need itself through needs and parent links"; "through the needs of issues and plan tasks" |
| an issue that names itself | "cannot be blocked by itself" | "cannot need itself" |
| `ASSIGNEE_NOT_ALLOWED` | "the question" | "the ask" |
| `ASK_EDITED`, `ASK_NOT_OPEN`, `ASK_KIND_INPUT`, a rewrite not taken | "the question" | "the ask" |
| what an agent reads when a person declines its ask (`dispatch_words`) | "chose not to answer this question", "Do not ask this question again" | "chose not to answer this ask", "Do not open this ask again" |
| `ASK_KIND_FIXED`, `SUMMARY_INPUT`, an approval request already open | "the human" | "the person" |
| who may edit, resolve or retract an ask; who retracts a check's result; check-ins | "the session that", "the asking session" | "the agent that", "the asking agent" |
| a claim that another agent holds | "ask that session to release it", "any human can" | "ask that agent to release it", "any person can" |
| a broadcast, and a message taken as a turn | "session" | "agent" |
| a page of an agent's history that does not come | "the session did not answer" | "the agent did not answer" |
| the scope `p0` | "a priority from 1 to 3", "priority 0" | "a priority level from 1 to 3", "priority level P0" |
| a check run of the merge window | "which waits on it through blocked_by" | "which needs it" |
| a block that points at a requirement, `ErrBlockPointer` and the form of a block reference | "a requirement of an issue's conversation tree" | "a statement of an issue's conversation tree" |
| a new version that would lose an approved block | "requirement" | "statement" |
| a request for a change plan | "priority", "blockers" | "priority level", "the issues they need" |
| the notes of a change plan | "which issue blocks which"; "{A} blocks {B}"; "“{A}” cannot wait for “{B}”"; "the priority", "a blocker to remove" | "which issue needs which"; "{B} needs {A}"; "“{A}” cannot need “{B}”"; "the priority level", "an issue it no longer needs" |
