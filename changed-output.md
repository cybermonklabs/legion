# Output that changed

INFRA-10508 changes words in what `dispatch` prints and in what its server answers. This list is for the Go command, which must print the same.

No command, flag, exit code or error code changed, no key of `--json` or of `details`, and no stored value. `requirement`, `blocked_by`, `blocks`, `human` and `settled` stay in JSON and in addresses.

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
| `ask`, `check`, `handoff` and each other command that prints the reminder of stale asks | `waiting on human` | `waiting on person` |
| `read` of a task of a plan, the line of a task that needs it | `needs` | `needed by` |
| `answers`, an accepted command with no recorded end | `not known (the session recorded no outcome)` | `not known (the agent recorded no outcome)` |
| `read`, `answers`, `answer`, `review`, and a like ask that `ask` finds | `{name}, acting through session {id}` | `{name}, acting through agent {id}` |
| `requirement`, `check` | `State: settled.` | `State: accepted.` |
| `requirement`, `check` | `State: gone.` | `State: deleted.` |

## Sentences

| Where | Old words | New words |
| --- | --- | --- |
| `comment` and `message`, the advice after many posts | "with no human response", "until a human replies" | "with no reply from a person", "until a person replies" |
| `request-approval`, each sentence of it | "the human" | "the person" |
| `request-approval` with an open block | "an open block is a question the human has not decided yet" | "an open block is an ask the person has not decided yet" |
| `request-approval` and `doc-edit`, what to do when the document is not ready, and what `request-approval` says when no ask reached the person | "Once the human has agreed", "did not hand the ask to the human" | "Once the person has agreed", "did not hand the ask to the person" |
| `ask` with an id that is no id | "to read this session's open asks" | "to read your open asks" |
| a delete of a statement, a check or a supersession that the caller may not make | "a session deletes only a proposal" | "an agent deletes only a proposal" |
| who may post a status | "the session that holds the claim", "a session the issue is routed to" | "the agent that holds the claim", "an agent the issue is routed to" |
| `issue blocker`, when the answer of a write did not come | "whether the links of {KEY} changed", "changes no link" | "whether the issues that {KEY} needs changed", "changes nothing" |
| `dispatch login`, an act that needs a person | "clearing a priority" | "clearing a priority level" |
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
| a comment sent to an agent | `Posted comment {id} … to session {id}` | `Posted comment {id} … to the agent of session {id}` |
| delivery of a message | "that session is stopped", "it reached that session as" | "that agent is stopped", "it reached that agent as" |
| why a delivery failed, in `read` and in what `comment` and `message` print (`--json` leaves the stored cause as it is; `deliveryCauseText` in `packages/contracts/src/dispatch-api-constants.ts` holds each pair) | "no live session {id}", "no session confirmed in time that it read it", "no session holds this role", "no running session holds this role", "no session took it" | the same with "agent" |
| `requirement` and `check`, each refusal and hint | "requirement" | "statement" |
| `read --view conversation`, the closing notes | "requirement", "your open questions" | "statement", "your open asks" |
| `ask` and `read`, declined asks | "holds a question a person declined to answer", "holds {n} questions a person declined to answer" | "holds an ask a person declined to answer", "holds {n} asks a person declined to answer" |
| related checks | "Answered questions in other projects:" | "Answered asks in other projects:" |
| the reminder of stale asks | "this session authored" | "you authored" |
| `issue blocker` on an old server | "Read the issue's blocked-by links with" | "Read the issues that it needs with" |
| the retired flag `issue-update --blocked-by` | "it replaced the issue's whole list of blocked-by links, and a link left out of the list was dropped" | "it replaced the whole list of the issues that the issue needs, and an issue left out of the list was dropped"; "adds one", "removes one", "each keeps the others" |
| the line `Legion:` of `read` (new on 1 January) | "it waits for its blockers", "it waits for {KEY}", "as number {n} of {m} in the line" | "it waits for the issues it needs", "it needs {KEY}", "as number {n} of {m} in the queue" |
| the line `Retired:` of a document | "so no list of this issue's documents names it" | "so no list of this issue's artifacts names it" |
| the first line of `read --artifact` | `Document: {KEY} / {name}` | `Artifact: {KEY} / {name}` |
| `dispatch results`, who a pass is from | "from a session with no role of the issue" | "from an agent with no role of the issue" |
| a project's list that changed while it was read | "The list of project {KEY}'s documents changed" | "The list of project {KEY}'s artifacts changed" |
| `ask` that an earlier answer may settle (new on 1 January) | "No question was created and nobody was notified.", "Your question would go to {person}." | "No ask was created and nobody was notified.", "Your ask would go to {person}." |
| `ask` that was not compared (new on 1 January) | "the search for earlier questions failed", "the model that compares the questions failed", "this Dispatch server does not compare questions yet" | the same with "asks" |
| `project` | "a question without an explicit recipient" | "an ask without an explicit recipient" |
| values read from a cache (`as-of`) | "whether a session runs now", "another session may take the claim", "a requirement or a check", "the session's answers list", "the session of each delivery", "the Needs you count" | "agent" for "session", "statement" for "requirement", "the count of Waiting on you" |
| the report of a shell command that a person sent | "A person ran this shell command in this session from Dispatch."; "this session is still running !{line}."; "this session is shutting down."; "the session is no longer current."; "the session was stopped before the command started."; "the launcher runs shell commands for this session."; "the session could not start the command in time" | "A person ran this shell command here from Dispatch."; "the agent is still running !{line}."; "the agent is shutting down."; "the agent is no longer current."; "the agent was stopped before the command started."; "the launcher runs shell commands for this agent."; "the agent could not start the command in time" |
| the help of `read` | "a document summary", "one document" of a project or an issue, "Project key owning the document", "A project alone lists its documents" | "an artifact summary", "one artifact", "Project key owning the artifact", "A project alone lists the artifacts that no issue holds" |
| a topic of Envoy that the help of `follow` names | "the sessions that follow", "the sessions subscribed" | "the agents that follow", "the agents subscribed" |

These replies of an agent keep "session", because the server knows the end of a command by them: "this session is no longer the one open here.", "ran in this session and printed nothing.", "The session's model is now {x}", "The session's thinking level is now {x}", "runs only in the session's own terminal", "this session closed before the command ran."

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
| what an agent reads when a person declines its ask (`dispatch_words`) | "chose not to answer this question" | "chose not to answer this ask"; "Do not ask this question again" stays |
| `ASK_KIND_FIXED`, `SUMMARY_INPUT`, an approval request already open | "the human" | "the person" |
| who may edit, resolve or retract an ask; who retracts a check's result; check-ins | "the session that", "the asking session" | "the agent that", "the asking agent" |
| a claim that another agent holds | "ask that session to release it", "any human can" | "ask that agent to release it", "any person can" |
| the agent that holds an issue, in `ISSUE_CLAIMED`, `CLAIM_CONTENDED` and the `ENVOY_UNAVAILABLE` of a claim | "session {id} ({title}) claimed this issue at {time}"; "session {id} ({title}) holds the claim on {KEY}"; "the Envoy listener did not say whether session {id} ({title}) is still working" | "agent {id} ({title}) claimed this issue at {time}"; "agent {id} ({title}) holds the claim on {KEY}"; "the Envoy listener did not say whether agent {id} ({title}) is still working" |
| `FOLLOWER_INPUT` | "what you write here doesn't reach session {id}" | "what you write here doesn't reach agent {id}" |
| a handoff or a check-in from a caller that may not write it | "is written by an agent session under a bearer token"; "is recorded by the agent session the check-in names" | "is written by an agent under a bearer token"; "is recorded by the agent the check-in names" |
| `NOT_AUTHOR`, an edit or a delete of another author's post | "Dispatch records session {id} as its author, and this request writes as session {id}" | the same with "agent {id}"; a person stays "person {login}" |
| a status that an agent without a title set | "a session" | "an agent" |
| the comment on a pull request that Dispatch closed | "no running session claims it"; "claim it from a running session" | "no running agent claims it"; "claim it from a running agent" |
| a broadcast, and a message taken as a turn | "session" | "agent" |
| a page of an agent's history that does not come | "the session did not answer" | "the agent did not answer" |
| the scope `p0` | "a priority from 1 to 3", "priority 0" | "a priority level from 1 to 3", "priority level P0" |
| a check run of the merge window | "which waits on it through blocked_by" | "which needs it" |
| a block that points at a requirement, `ErrBlockPointer` and the form of a block reference | "a requirement of an issue's conversation tree" | "a statement of an issue's conversation tree" |
| a reference to an agent, a role or a person where a node is needed, `INVALID_REFERENCE` | "{x} names a session, which the reference graph holds no node for" | "{x} names an agent, …" |
| a pointer of the wrong kind, and a finding under a node that is no lens, `INVALID_POINTER` | "a requirement" | "a statement" |
| a new version that would lose an approved block | "requirement" | "statement" |
| a request for a change plan | "priority", "blockers" | "priority level", "the issues they need" |
| the notes of a change plan | "which issue blocks which"; "{A} blocks {B}"; "“{A}” cannot wait for “{B}”"; "the priority", "a blocker to remove" | "which issue needs which"; "{B} needs {A}"; "“{A}” cannot need “{B}”"; "the priority level", "an issue it no longer needs" |
| who may answer, follow, accept, reply to or read: `FOLLOWER_FORBIDDEN`, `FOLLOWER_NOT_FOUND`, `ACCEPT_*`, `REPLY_FORBIDDEN`, `THREAD_FORBIDDEN`, `SESSION_REQUIRED`, `BROADCAST_*`, `PARENT_APPROVER_REQUIRED`, `NO_TASK_READY`, `RUN_REPORT_FORBIDDEN` | "session may accept only its own delivery"; "session may reply only to its own delivery"; "session {id} is not the session of this direct conversation"; "session {id} is not in this direct conversation and did not replace its session"; "session does not follow this ask"; "Only the session that holds the child's parent architect claim" | "an agent may accept only its own delivery"; "an agent may reply only to its own delivery"; "agent {id} is not in this direct conversation"; "agent {id} is not in this direct conversation and did not replace its agent"; "the agent does not follow this ask"; "Only the agent that holds the child's parent architect claim" |
| a direct post | "a direct post goes to its session alone"; "is a direct post to your session" | "a direct post goes to its agent alone"; "is a direct post to you" |
| a stop of an agent's turn | "the session did not answer the stop request in time"; "no session is listening for the stop request" | "the agent did not answer the stop request in time"; "no agent is listening for the stop request" |
| why Dispatch did not deliver an event to a role: its comment, its refusals and a comment's list of deliveries | "no session took the role"; "find the session that should hold role" | "no agent took the role"; "find the agent that should hold role" |
| `ASK_HOLDS_STATE` | "an ask holds the question's state"; "no ask holds this question yet" | "an ask holds its state"; "no ask stands for this block yet" |
| an issue whose needs changed during a write | "the issues that wait for {KEY} changed" | "the issues that need {KEY} changed" |
| a child that is parked | "Another session parked this child." | "Another agent parked this child." |
| a rewrite that stopped | "could not read the question" | "could not read the ask" |
| what a page or the command shows for a delivery that failed: each cause that Envoy or Dispatch stored | "the session is stopped", "no session took it in time (`expired`)", "session {id} ({title}) does not advertise {mode}", "This session could not save in time …", "the recorded session no longer holds the active CI fix for this finding", "could not read the receiving session's audience", "the send to session {id}: …", "no message can go to session \"{id}\": …" | the same sentence with "agent" for "session". "no live session {id}" reads "no live agent {id}". "session" stays where it describes the next noun, as in "the session token has expired". The stored cause stays as it was |
| a role that the listener gives to another agent, `ENVOY_UNAVAILABLE` | "the listener does not name this session as the current role holder" | "the listener does not name this agent as the current holder of the role" |
| `SUBSCRIBER_NOT_FOUND`, `NOT_REMOVABLE` | "session is not subscribed"; "session is subscribed only via a broader topic ({topic})" | "the agent is not subscribed"; "the agent is subscribed only via a broader topic ({topic})" |
| the notice that a plan no longer holds a task | "removed a task it depends on. {task} still waits for that task's result." | "removed a task it needs. {task} still needs that task's result." |
| a plan that binds one pull request to two tasks | "make sure the next task depends on the work or the merge task" | "make sure the next task needs the work or the merge task" |
| the agents that a broadcast leaves out | "{name} no live session" | "{name} no live agent" |

The description of each code in the list of problem types, and the reference pages of the API, use the same words. No field, code, parameter or stored value in them changed.

## Replies of an agent's program

These are the answers that the plugins for Claude Code, Codex and Oh My Pi give to a message, a command, a side question or a stop.

| Old words | New words |
| --- | --- |
| "This session already holds {n} queued messages."; "This session already holds {n} pending Dispatch messages." | "This agent already holds {n} …" |
| "this session has no link to Claude Code"; "this session has no reachable Claude Code mod"; "this session has no current turn state …"; "this session has no verified tmux pane" | the same sentence with "this agent" |
| "Another Claude Code hook changed the words of this message, so the session did not get it as you wrote it." | "… so the agent did not get it as you wrote it." |
| "its result is not known. The session stopped before it recorded one, …" | "its result is not known. The agent stopped before it recorded one, …" |
| "The models this session offers: {list}."; "This session lists no model to pick." | "The models this agent offers: {list}."; "This agent lists no model to pick." |
| "a Codex session runs only the commands typed at its own terminal; nothing was sent" | "a Codex agent runs only …" |
| "sender not recorded: a person, another session, Dispatch or a notice" | "sender not recorded: a person, another agent, Dispatch or a notice" |
| "{command} was not run: this session's host cannot run typed input from Dispatch; nothing was sent."; "… this session's agent, version {v}, cannot run commands …" | "… this agent's program cannot run typed input …"; "… this agent's program, version {v}, cannot run commands …" |
| "The command was not run: this session could not start it within 60 seconds." | "The command was not run: the agent could not start it within 60 seconds." |
| "This session cannot tell whether the command ran before, … Ask the session first, …" | "This agent cannot tell whether the command ran before, … Ask the agent first, …" |
| what Oh My Pi asks an agent that stops: "waiting on a human" | "waiting on a person" |
| what Claude Code reads of a message that came during its last request: "A person sent this session {n} messages through Dispatch" | "A person sent you {n} messages through Dispatch" |
