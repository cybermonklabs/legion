---
title: "Envoy: how events reach Dispatch, Legion and the agents"
description: The Envoy listener and NATS under it, how GitHub webhooks, Slack mentions and Dispatch events reach subscribers, replying in Slack, topics, the notices of a role message Envoy did not deliver, the NATS grant a Legion daemon needs, running the listener, and running Envoy on one machine.
sidebar:
  label: Envoy
  order: 9
---

Envoy carries events between GitHub, Slack, Dispatch, Legion, and agent sessions. It has two parts:

- **NATS JetStream** holds the events. Events are messages on subjects under `notifications.`;
  the `ENVOY_NOTIFICATIONS` stream keeps those of GitHub, Slack, Dispatch, Legion and each
  session's inbox for 72 hours, and team topics (`notifications.team.<name>`) with them.
  GitHub continuous integration bodies and Dispatch receipts have their own streams. Role
  messages travel over core NATS and are not kept for a later subscriber, but the listener's
  forward of a role message to its current holder is kept on that holder's inbox, and a role
  message no live session can take is kept for one hour for the next session that holds the
  role. Envoy also keeps its own state in JetStream key-value buckets:
  which session is subscribed to what (`envoy_interests`), each session's registration and when it
  last registered (`envoy_sessions`), who holds each role (`envoy_roles`), and pull request check
  results (`envoy_ci_state`). Shared listeners keep the stream and their buckets at or above
  the deployment's `ENVOY_NATS_REPLICAS` ([Keeping the stream](#keeping-the-stream)).
- **The listener** is an HTTP service in front of it. It takes webhooks in, publishes them as
  events, and delivers events to the agent sessions that subscribed to them. Agents and Legion
  call its `/v1` API to subscribe, publish, claim roles, and send messages. For each session it
  keeps a durable consumer on the stream and delivers the stored messages from it in order, each
  marked delivered only when the session has it, so a session that was down or disconnected gets
  them when it is back ([Messages a session missed](#messages-a-session-missed)).

## How GitHub events arrive

GitHub sends webhooks to the listener's public route `/webhook/github`, for example
`https://envoy.internal.example/webhook/github`. Point one of these at it:

- **The GitHub App's webhook.** Set the App's webhook URL to that route. This is the usual
  setup: one webhook covers every repository the App is installed on, and Dispatch, which holds the
  App's key, asks GitHub to redeliver deliveries that failed. `scripts/github-apps/envoy.json` is
  that App's manifest, with its events and read permissions.
  [Running Legion](/legion/legion/running-legion/#the-github-apps) describes registration.
  The merge window needs a separate permission grant before it can post a [`merge-window` check run](/legion/dispatch/server/merge-window/#the-merge-window-check-run).
  A Dispatch that sets `DISPATCH_CLOSE_PULL_REQUESTS=on` closes stale pull requests, and for that
  the installation also needs `pull_requests: write`, which Dispatch uses through a token of one
  repository alone.
- **A repository webhook**, for a repository the App is not on.

Either way the webhook's secret must equal the listener's `ENVOY_GITHUB_WEBHOOK_SECRET`. The
listener checks each delivery's signature, turns it into an event, and publishes it under the
repository's topic:

```text
notifications.github.<owner>.<repo>.pr.<n>            pull request opened, updated, closed, merged
notifications.github.<owner>.<repo>.pr.<n>.comment    comments
notifications.github.<owner>.<repo>.pr.<n>.review     reviews
notifications.github.<owner>.<repo>.pr.<n>.mention    comments that mention the trigger (@legion)
notifications.github.<owner>.<repo>.pr.<n>.checks     a commit's checks have all finished
notifications.github.<owner>.<repo>.merge_group      queue group checks requested or destroyed
notifications.github.<owner>.<repo>.repository       repository lifecycle or visibility
notifications.github.unknown.unknown.installation   installation deleted or suspended
notifications.github.unknown.unknown.installation_repositories  repositories removed
notifications.github.unknown.unknown.github_app_authorization   authorization revoked
notifications.github.<owner>.<repo>.push.branch.<ref> a branch push
notifications.github.<owner>.<repo>.workflow.<file>.<action>  a workflow run with no pull request
notifications.github.<owner>.<repo>.default_branch.workflow.<file>.<action>.<event>  the same run, when it ran on the default branch
notifications.github.<owner>.<repo>.job.<run_id>.completed    a finished Actions job on the default branch, of a run with no pull request
notifications.github.<owner>.<repo>.ci.<event>.<action>       a CI delivery whole, GitHub's body as its payload
notifications.github.<owner>.<repo>.stream.<n>.<type>         a watched pull request's GitHub Event Streams event (cipher's)
```

An agent session receives `ci` and `stream` topics only when its subscription names that kind.
For example, `notifications.github.<owner>.<repo>.>` takes repository events other than those two
kinds. To follow one, use `notifications.github.<owner>.<repo>.ci.>` or `….stream.>`. A wildcard
in the owner or repository position does not replace the kind name. The Legion daemon names
`stream.>` for each repository it reads; Dispatch's intake excludes both kinds.

With `ENVOY_GITHUB_BODIES=on`, pull request, review and push envelopes carry `github_event` and
`github_body`. The body keeps the fields Dispatch decodes and uses to check the delivery's identity.
It keeps push commit entries intact because Dispatch reads them as raw JSON.
If the projection does not fit, `github_body_omitted` identifies the delivery's object instead.
Other events do not carry these fields. The capped `payload` is unchanged.

With `ENVOY_GITHUB_CI_COPIES=on`, the webhook listener stores the full body of a continuous integration (CI) delivery in `ENVOY_CI_COPIES` for up to 12 hours.
It copies `workflow_job`, `workflow_run`, `check_run`, `check_suite`, `merge_group`, `status` (using its state in place of the action), and a pull request's `enqueued` and `dequeued` actions.
Only the merge window's App (`ENVOY_MERGE_WINDOW_APP_ID`) can supply a `status` copy.
A body past the bus's maximum payload is stored as a marker that names the delivery and object.
Dispatch reads a body-free receipt for every copy from `ENVOY_CI_RECEIPTS`, which retains receipts for up to 72 hours.

Follow `notifications.github.<owner>.<repo>.ci.>` explicitly to receive these events; an ordinary repository wildcard receives neither the copy nor the receipt.
The webhook listener writes session references and receipts only when a registered `ci` subscription matches the delivery. The subscription still matches while its session is disconnected.
A session follows a single notification stream: its listener resolves the stored reference to the available body or marker on the existing topic, then delivers the body-free receipt.
If the body or marker has expired, the session can still receive the receipt for up to 72 hours.
The copy's `source_event_id` is GitHub's delivery GUID and its deduplication key is
`github-ci.<GUID>`. A normalized envelope of the same delivery uses `github.<GUID>`.

The GitHub push payload's optional `forced` field carries the strings `"true"` or `"false"`,
from GitHub's Boolean flag.
A push from an older listener can omit it.

The pull-request (`kind: "pr"`) payload carries `draft` as `"true"` or `"false"`.
`stack_read: "true"` means the listener read stack membership: a stack supplies
`stack_number`, `stack_base_ref`, `stack_position` and `stack_size`, while absent
stack fields mean no stack. An older listener's payload without `stack_read`
does not clear membership already recorded in Dispatch.
A `dequeued` payload, of a pull request that left the merge queue, also has `reason`: why it
left, as GitHub words it, such as `MERGE` where it left by merging. GitHub sends a `reason` with
the auto-merge actions too. A payload of any other action has no `reason`, and neither does one
from a listener older than the key.

A session whose interest names the pull request by its number and matches
`notifications.github.<owner>.<repo>.pr.<n>.merge_state` (for example `pr.<n>.>` or
`pr.<n>.merge_state`) is told when the pull request's head conflicts with its base. An interest
that does not name the number, such as `notifications.github.<owner>.>`, owes no read and is not
told. The listener does
not broadcast this event on the GitHub subject: it stores one copy for each subscribed session on
that session's own consumer, once for each head, from GitHub sources (`source: "github"`). The
payload (`kind: "merge_state"`) has `repo`, `number`, `url`, `head_sha`, `base_ref`,
`mergeable` (`CONFLICTING`) and `confirmed_at`. Dispatch confirms a conflict with two reads of one
head and base at least a minute apart. A push to the head or base, a new subscription and the
listener's merge-state store becoming ready each owe a read. No periodic read covers a lost
GitHub delivery.

See [Merge-state reads](/legion/dispatch/server/merge-state-reads/) for the store, retry schedule and limits.

The `checks` settlement leaves out the check suites of the verdict App (`ENVOY_VERDICT_APP_ID`)
and every `legion-verdict` run: the App's suite is the empty one GitHub makes on each push, and
`legion-verdict` is the Legion daemon's own output, not a CI result. A `legion-verdict` run of
another App is no verdict, so it is dropped too. A commit status named `legion-verdict` is no check
run: it stays in the settlement's `statuses` as an entry of its own.

A `merge_group` payload has `kind`, `action`, `repo`, `head_sha`, `head_ref`,
`base_sha` and `base_ref`. Its action is `checks_requested` or `destroyed`.
A `destroyed` payload also has `reason`, why GitHub destroyed the group: `dequeued`,
`invalidated` or `merged`. A `checks_requested` payload has no `reason`, and neither does a
`destroyed` one from a listener older than the key.
Dispatch records the group for its merge window; Legion's intake treats it as
no workflow fact.

Repository authority events use numeric repository ids, not repository names, to end cached authority.
The supported repository actions are `created`, `deleted`, `renamed`, `transferred`, `publicized`, `privatized`, `archived` and `unarchived`.
The payload carries `kind`, `action`, `repository_id`, current `repo` and optional `installation_id`, all as strings.
Installation events carry `installation_id` and the comma-separated `repository_ids` that GitHub lists.
Their actions are `deleted`, `suspend` and, for `installation_repositories`, `removed`.
If that list exceeds 2,048 characters, `repositories_truncated: "true"` replaces it and Dispatch invalidates every repository.
An authorization revocation carries the sender's numeric `github_user_id`.

The listener publishes one envelope per delivery through the existing JetStream path.
Unknown delivery fields do not change its meaning, and unsupported actions publish nothing.
Dispatch records delivery deduplication and durable invalidation before it acknowledges the message.
A failed durable write is retried.
Neither a publicized event nor a delayed event grants source access.
The `dispatch_github_authority` notification prompts hot-cache eviction, with durable generation checks after a reconnect.
The browser stream carries the ownerless `github_repository.invalidated` event.

A dot in an owner, repository, or ref name is written `_` in the subject, so `acme/site.io` is
`notifications.github.acme.site_io`. A redelivered webhook is recognised and stored once: an event
is keyed by its `X-GitHub-Delivery` GUID. The webhook overlap check measures whether copies
delivered through separate App webhooks share a GUID.

A workflow run's payload names the run's trigger event as `event` (`schedule`, `push`,
`workflow_dispatch` and GitHub's others), beside its `run_id`, `head_branch`, `status` and
`conclusion`. A run whose `head_branch` is the repository's `default_branch`, and whose head
repository is the repository itself rather than a fork, is published a second time on its
`default_branch.workflow` topic, which ends in that event: a subscriber to
`notifications.github.acme.widgets.default_branch.workflow.nightly_yaml.completed.schedule` hears
each finished scheduled run of `nightly.yaml` on `acme/widgets`' default branch and no other run.
The copy is published before the `workflow` envelope, with the same payload and dedupe key, so a
session that follows both topics is handed the run once, on the copy's topic. A copy whose topic
would be longer than the bus takes is not published, the listener logs the run, and the `workflow`
envelope still goes out.

The listener logs one `github published` line for each topic of each delivery it publishes, with
the delivery's GUID, its event and action, the topic, the key, the hook target's id
(`X-GitHub-Hook-Installation-Target-ID`, an App's id for an App's webhook), `result=stored` or
`result=duplicate`, the stream's answer, and `resent=true` where that answer came to the bus's
resend after the connection's loss took its first send's answer, which counts as `stored` since
the first send may have stored that copy. A comment or a review also logs a `github sender` line,
which names the sender and the hook target's type and id. The body's signature covers neither
`X-GitHub-Delivery` nor the two hook-target headers, so the lines write what they hold of them
quoted: the `github sender` line `target_type`, `target_id` and `delivery`
(`target_type="integration" target_id="5341240"`), the `github published` line `target_id`,
`delivery` and `key`, the key being built from the delivery, the `github ci lane` line
(`stored`, `duplicate` or `marker`, which a `workflow_job` or `workflow_run` delivery logs once
the CI lane holds it) `delivery` and `target_id`, and the `github mention detected`
line `delivery`. A merge group's `github published` line also names, after `resent`, the group's
head and base SHA and ref and a destroyed group's reason, quoted as the envelope's payload holds
them (`head_sha`, `head_ref`, `base_sha`, `base_ref` and `reason`, which is `reason=""` for
`checks_requested`). A CI copy's `github published` line also names, after `resent`, the
delivery's `object_id` and `change_key`, as its `github delivery identity` line does: for a
`workflow_job`, the job's id and its status and conclusion.

For each verified delivery with a valid JSON body, the listener logs `github delivery identity`
with `delivery`, `event`, `action`, `repository`, `object_id`, `change_key`, `target_id`,
`payload_digest`, `member_digests`, `head_sha` and `parent`. A review or review comment names its commit, not
the pull request's current head; `parent` names the pull request or issue a review or comment
belongs to. Both fields are empty when the event has no such value. The digest is SHA-256 of the
raw signed body with its top-level `installation` member and its comma removed.
`member_digests` names each other top-level member, query-escaped, with the first 8 bytes of the
SHA-256 of its value's raw bytes in hex, as `name:digest` joined by commas
(`action:c7f013e0beed1c8a,…` for `"action":"opened"`), so of two Apps' copies of one event whose digests
differ, it shows which top-level member differs. It is empty when a member's name repeats or the
body is not a JSON object. Each successful
CI observation store logs `github recorded` with
`delivery`, `target_id`, `kind`, `repository`, `object_id`, `head_sha`, `status` and `conclusion`.
A `check_run` or completed `check_suite` delivery that names no pull request (GitHub lists only
open pull requests on a check run, so a run that ends or is rerun after its pull request merges
names none) goes onto every record the listener already holds of that commit, under any spelling
of the repository; it makes no record. Each record it changes logs one `github recorded` line with
the same fields, plus `number`, that record's pull request, and `held="true"`; a record that
already holds the run changes nothing and logs no line, and a record past its bounds keeps none
of it: its refusal logs `github ci record refused` (or `github ci suite record refused`), the line
the webhook-refused alarm counts. The delivery goes on to the commit's other records and then to
any envelope and configured CI copy. While the listener's copy of the CI records cannot be served
(until it has read them whole after a start, or after it has stopped following them for longer
than its 2-minute stale bound), the delivery gets a 503 (`github ci record failed`, or
`github ci suite record failed` for a suite) and publishes neither an envelope nor a CI copy.
The redelivery sweep asks for it again.
A `workflow_run` delivery that names no pull request goes onto the same records with what it
says of its check suite: the event that started its run, its workflow file, its run id and its
attempt with that attempt's start. Each record it changes logs a `github recorded` line with
`pr`, that record's pull request, `suite_id`, `workflow_event`, `attempt` and `held="true"`; a
record past its bounds logs `github ci suite event record refused`, and while the copy cannot be
served the delivery gets a 503 (`github ci suite event record failed`).
A `status` delivery of the webhook of the listener's own App (`ENVOY_MERGE_WINDOW_APP_ID`: hook
target type `integration` and that App's id) goes onto the records the listener holds of its commit
the same way, in `success`, `failure` or `error` alone, and is logged `github ci status record
refused` or `failed` the same way; a `pending` status, one whose delivery lists one to nine
branches none of which is at the commit, and a `status` delivery of any other webhook change no
record. Dispatch's own CI record keeps every state of each status, `pending` included, and no
creator (the [CI intake](/legion/dispatch/server/ci-intake/) guide).
Body-derived string fields in these two lines are cut to their first 256 bytes before quoting;
`member_digests` is not cut, since a cut list would leave members out.
A delivery that finishes successfully logs `github delivery outcome` with `delivery`, `target_id`
and `effect`: `published`, `ci-recorded` or `ignored`. A CI-branch outcome also has `records`, the
number of successful stores, including zero when all observations were ignored. A delivery
that names no pull request is `published` if it publishes a regular envelope (such as a finished
Actions job on the default branch). Otherwise it is `ci-recorded` with the `records` count if it
changes any held records, or `ignored` if it changes none. A stored CI copy changes the outcome
to `published` only for `workflow_job` and `workflow_run`. A failed delivery logs no outcome,
though it may have recorded or published some observations before the failure.
Fields in these lines are quoted except the numeric `records`.

A failed delivery's line, `github publish failed: <error>` (or `refused`, `in process`, or a CI
record's `github ci record failed: <error>`), names after the error the delivery, its event and,
for a publish, the topic that failed: `delivery="<guid>" event="<event>" topic=<topic>`. A
redelivery's failure logs the same line behind `redelivery <delivery>: `. A Slack event's
`slack publish failed` line names its `event_id`, its type and its topic the same way.

When a repository has been renamed, the listener publishes each of its events a second time under
the former name, for every pair `ENVOY_GITHUB_REPOSITORY_RENAMES` configures as
`<former owner>/<name>=<current owner>/<name>`. The copy differs from the first publish only in
its topic: the same `event_id`, the same `dedupe_key`, the same payload. A client drops the copy
by `event_id`, so a session subscribed under both names sees the event once. It goes one way
only: the events of the current name are published under the former name, never the reverse.

The current name of a pair is matched without case, but the former name is written into the
subject exactly as the value spells it, so spell it as GitHub spelled that repository, capitals
included: a NATS subject is compared with case, and another spelling sends every copy to a
subject nothing subscribes to. The listener names each pair's copy subject prefix in its
start-up log.

## How Slack mentions arrive, and how an agent replies

A Slack app sends its events to the listener's public route `/webhook/slack`, which the listener
mounts when `ENVOY_WEBHOOKS` lists `slack`. Set the app's Event Subscriptions request URL to it, for
example `https://envoy.internal.example/webhook/slack`, and subscribe it to the `app_mention` bot
event (its `app_mentions:read` scope). The listener checks every delivery's signature against
`ENVOY_SLACK_SIGNING_SECRET`, the app's signing secret, before it reads the delivery as JSON,
Slack's `url_verification` challenge included, and answers `401` to one that does not match. The repository's
`packages/envoy/internal/intake/receiver/legion-app-manifest.yaml` creates such an app: the `app_mentions:read`,
`chat:write`, `channels:history` and `groups:history` bot scopes and the `app_mention` bot event.
The standalone intake receiver also serves `/webhook/slack`: it checks the raw signature against its own `ENVOY_SLACK_SIGNING_SECRET` and stores the request before it answers.
Nothing delivers a mention it stores to a session until the intake processor runs, so keep the app's request URL on the listener until then.

The two history scopes are what a thread read needs: Slack's `conversations.replies`, which an
agent calls to read the thread of a mention posted inside one, needs
`channels:history` in a public channel and `groups:history` in a private one, and answers
`missing_scope` without them. An app made from an earlier version of the manifest, which listed
only `app_mentions:read` and `chat:write`, does not hold them: an operator adds them to the app's
bot scopes and reinstalls the app to the workspace.

A mention of the app is published under the Slack team's and channel's ids, and a mention inside a
thread a second time under the thread's root, its timestamp's dot written `_`:

```text
notifications.slack.<team>.<channel>.mention                  every mention in the channel
notifications.slack.<team>.<channel>.thread.<root ts>.mention  a mention inside that thread
```

Its payload carries `channel_id`, `user_id`, `text`, `ts`, `thread_ts` (inside a thread) and
`bot_id` (when a bot posted it).

An agent in one of Legion's own pods (the daemon's controllers and workers) replies in a thread, or
posts a new message in a channel, with the `slack_post` tool, as the same Slack app. The listener
holds no Slack token: the tool asks the [Secrets Broker](/legion/broker/) for the agent secret
`LEGION_SLACK_BOT_TOKEN`, the app's bot token (`xoxb-…`), through the broker's own client
(`agent-secrets LEGION_SLACK_BOT_TOKEN --reason … --wait 0s -- <poster>`), which puts it in the
environment of the one process that calls Slack's `chat.postMessage`, never the session's. Store
the token in the broker's store with owner `shared` and tier `agent`, so the broker grants it at
once to the Legion daemon's pods, its controller's included. The tool and this token serve Legion's
own pods: any other agent session posts with the Slack secret and the tool its deployment's
instructions name. The app needs the `chat:write` bot scope and must be added to each channel it
answers in. A request still waiting
for approval, or denied, posts nothing, and the tool says which; Slack's own refusal comes back as
Slack's error code, such as `not_in_channel`. A message is at most 4,000 characters, and the tool
sends each one once, because a message whose answer was lost may already be in Slack. A session
whose credential names no private Dispatch project posts into any channel the app has been added
to: the tool does not know which project a channel belongs to. Once the token carries the tag
`project-channels=slack`, a session whose credential names a private project gets it only behind
the broker's airlock, which spends it on `POST /api/chat.postMessage` to a channel that project's
owner named and on nothing else, so such a session posts only to its project's channels and cannot
read a thread with the token
([A private project's secrets](/legion/broker/concepts/#a-private-projects-secrets)).

## How Dispatch's events arrive

Dispatch publishes every change it records to NATS itself, under the thing it belongs to:

```text
notifications.dispatch.issue.<PROJECT>.<KEY>.<type>      an issue in a project
notifications.dispatch.issue.<KEY>.<type>                an issue, e.g. issue.updated, ask.answered
notifications.dispatch.document.<PROJECT>.<slug>.<type>  a project document
notifications.dispatch.project.<PROJECT>.<type>          project settings
```

Dispatch publishes issue events, including events for documents owned by an issue, on both issue subjects.
Both copies carry the same event ID and dedupe key, so a host that follows both shows the event once.
If the stored event has no project, Dispatch publishes it only on the key-only issue subject.

Unlinked project documents and project settings keep their own subjects.

A Legion run's records go out on a family of their own:

```text
notifications.dispatch.record.<PROJECT>.<KEY>.<type>     a Legion run's step.recorded and plan.recorded
```

Each write of a step record or of a run's plan that sets a field appends one `step.recorded` or `plan.recorded`; a write that sets none appends none.
The event is a row of Dispatch's event log that no issue owns, so it never moves the issue's `last_seq`: no `expected_sequence` fence, no unread mark and no list of the issue's events sees it, and no Legion daemon receives it.
It carries `id`, `issue_key` and `project` (the issue the record is about), `type`, `seq` 0, `quiet: true` and the payload: the record as its route answers it (`GET /api/v2/issues/<KEY>/steps` for a step, but with `plan_document` null, since a write does not read the plan), with `id` the workflow node's id and `changed` the fields of the record that write set.
`changed` names each field the write stored, a field it stored as null among them: a default plan's first write names `artifact_id` and `version`, which it stores empty.
So a reader learns each run's plan, when each run of a step started and ended, its result, and the step a failed or stopped run sent the issue back to (`returned_to`).
A run's `attempt` is its place among the issue's runs of its task, step and kind as that write left them: a later write of another run of the same step can move it with no event of its own, so a reader that needs it current orders those runs by `generation`, then `started_at` (a run with none first), then `id`.
The records wake no session, and a session's Envoy plugin shows them only to a Legion controller; a controller that wants them subscribes to `notifications.dispatch.record.<PROJECT>.<KEY>.>`.
A session receives the records of a project it holds and no other, as it receives an issue's events.
A record can reach a reader twice, since the outbox sends a failed send again, and the records of one run can arrive out of order, since each write's record is sent on its own: keep one copy per event `id`, and take a run's newest write by event `id`, which rises with the order the run's writes committed in.
An event past the largest message the bus takes, as a plan of thousands of tasks can be, goes out as Dispatch's stand-in: its payload holds only the payload's short fields (the record's `id`, `issue` and `changed` among them) and `payload_omitted: true`, and the event keeps its `id`.
A reader that needs the rest uses `GET /api/v1/events/log?after=<id - 1>&limit=1` and checks that the returned `id` matches the notification.
The global event logs and the live and resumed WebSocket feeds omit step and plan records whose issues the reader cannot see when Dispatch queries the event.
The visible records in this family have `issue_key` null in the log and name their issue in `payload.issue`.
An agent that wants a run's state reads `GET /api/v2/issues/<KEY>/steps`.

Each build says whether it publishes the records: its `notifications.dispatch.server.started` announcement carries `emits`, `["step.recorded", "plan.recorded"]` for a build with these events, and `emits_fields`, the fields the build adds to events that existed before it, each `<event type>:<field>`, and Dispatch stores both lists in the build's row of `server_build_announcements`.
A row without the lists is a build that publishes neither event and adds no field.
While a release rolls, a process of the release before that holds the outbox reads a record row as a row with no owner and settles it unpublished, so the writes it settles reach no message; after a rollback it settles so every record row the newer build wrote and had not yet published.
A build is announced only once every process serves it, so the writes of a roll forward come before the newer build's `announced_at`, and those of a rollback after the `announced_at` of the build rolled back from.
A reader that needs every write therefore reads from `server_build_announcements`, which outlives any bus message, which builds publish the records, and takes the writes around each change of build from the step and plan tables.

All of them are kept in the stream. Some are also delivered straight to an agent:

- An issue with a route sends its waking events to that role or session.
- Every session that follows an ask gets its answer, edits, resolution, and replies on its own
  inbox topic.
- A person's reply to a comment reaches every session that wrote a comment in its thread, and
  every session that wrote the document the thread is on. A person's new comment on a document
  reaches every session that wrote the document. Each arrives on the session's own inbox topic.
  A session leaves a thread with `dispatch unfollow --comment <id>` (`DELETE
  /api/v1/comments/{id}/followers/{session_id}`, where `{id}` is any comment of the thread): the
  thread's later replies, their edits and deletes, the edit and delete of its first comment, and,
  where the session wrote that first comment, the thread's resolution and reopening no longer
  reach it, whether it wrote in the thread, wrote the thread's document, or wrote the issue's spec
  on an issue with no route and no session claim. A reply that mentions it still does, as the
  mention. The session that holds the issue's claim still gets every reply until it releases the
  claim, and a session the issue is routed to gets them while the route names it. A later comment
  of the session in the thread rejoins it,
  and so does `dispatch follow --comment <id>` (`PUT` on the same path), which also lets a session
  hear a thread it never wrote in. Each change appends `thread.follower_added` or
  `thread.follower_removed`, naming the thread's root comment (`comment_id`), the session and who
  made the change (`by`); a person can move any session, which then hears of it on its inbox
  topic. An ask's thread is the ask's: its comments answer `409 ASK_THREAD`, and
  `dispatch unfollow --ask <id>` leaves it.
- The session holding an issue's claim gets, on its own inbox topic, a person's answers,
  hand-backs and resolutions of asks, comments (new, edited, resolved or reopened) and messages on
  that issue. A message a person sends to one session reaches only that session. Dispatch reads
  the claim when it publishes the event, so a retry after the claim changed hands reaches the new
  holder.
- On an issue with no route and no session holding its claim, a person's comment, and its edit,
  reach every session that wrote the issue's spec (its primary document), on its own inbox topic.

Following an ask or a comment thread returns `400 FOLLOWER_INPUT` if the trimmed session ID contains a dot, a wildcard (`*` or `>`), whitespace, or a control character.
Dispatch uses the ID as one UTF-8 token of its NATS address, so a slash is allowed.
Unfollowing an ask or leaving a comment thread can still remove an older entry with an invalid ID.
Dispatch skips an invalid stored direct destination without dropping the event for its other recipients.

A session reached more than one of these ways gets one copy. A new comment that mentions a session
arrives there once, as the mention, when the mention reached it; when the mention's send fails,
the session still gets the comment on its own inbox topic, as the route, a follower, an author or
the claimant. While the mention is still being sent, for up to a minute, Dispatch holds that copy
back and checks again a few seconds later. One copy is not guaranteed: when the mention's receipt
times out, or its send is stranded for over a minute, Dispatch records it as failed though it may
have landed, and when a process stops between a mention's claim and its send, Dispatch sends the
comment on the session's inbox topic once that claim lapses and sends the mention again, so the
session can get the comment twice, once as the mention and once on its inbox topic. A session
treats the second copy as the same comment. A comment's edit reaches every one
of these sessions, mentioned or not; a resolution or reopening reaches the route, the claimant, the
ask's followers and the thread root's author (unless that author left the thread), mentioned or
not. Neither is held back with the new
comment: while the new comment waits on its mention, an edit to it can arrive first. A session that
gets an edit, resolution or reopening of a comment it has not seen yet should expect the comment
to follow. Anything else on an issue, including every event an agent makes outside an ask the
session follows, reaches an agent only if the agent subscribes to it.
[Dispatch for agents](/legion/dispatch/for-agents/#what-reaches-you) covers this from the agent's
side. Because the stream keeps them, an agent whose connection was down when one of these was
published still gets it when it reconnects
([Messages a session missed](#messages-a-session-missed)).

An issue with no priority of its own takes the priority of the nearest issue above it that has
one. When a write to another issue changes that priority, or the issue it comes from (a change or
a clear of an own priority above it, a move or a detach of an issue above it), Dispatch appends
one `issue.updated` on the issue, in the same transaction as the write and with the writer as its
actor, and publishes it on the issue's topic. Its payload is the whole issue, and its `changed`
names `resolved_priority`, `priority_from` or both, whichever moved, and nothing else: an own P0
set or cleared on an issue under a P0 issue names only `priority_from` on each issue under it that
takes its priority from it, since their priority stays P0. The event is quiet: its envelope says
`quiet: true`, it wakes no route or claimant, and a session subscribed to the issue's topic is not
shown it. The stream keeps it, so a reader that follows each issue's priority, such as the Legion
daemon, reads it there.

Dispatch appends one `check.state_changed` on an issue each time the state of one of its
`before_merge` checks at a head changes or the failed CI runs to report change. The optional
`failed_ci_run_ids` lists completed job failures for the notice. `results` names only the
results that determine the check's standing. The daemon uses the failed run IDs, not the results,
to avoid sending the same failure to the same worker twice for one task and head.

A release of Dispatch that withheld the event still stored
each state, and the first start of a release that appends it publishes one event for each of
those stored states. None of them is a change anybody made then, so each such event carries
`quiet: true` in its payload and its envelope, and a session subscribed to the issue's topic is not
shown it. A check's state of no result (`state: no`, `reason: no_result`) before any CI run of the
check ended at the head carries `quiet: true` the same way where the check held no state at the
head, as each check of a push's new head does and as a check a version of the Verification
document adds does at each open head, or where the check already held a state of no result there:
it tells a session of no change it can act on. A state of no result that replaces a pass, a fail
or `unknown`, or that follows a CI run that ended proving nothing (`neutral`, `skipped`,
`cancelled`), is not quiet. The `yes` of a check new at a head that already holds states, as a
check a version of the Verification document adds is, carries `quiet: true` too, since a check
added alone makes no head ready; its fail and its `unknown` do not. Where a version removes a
check and no check's own event at a head carries the head's new set, Dispatch publishes the set
form (`check: null`) there, and it carries `quiet: true` unless the removal made that head ready:
every state the head still holds is `yes`, and a check it lost was not `yes` there. At a head a
removal made ready no event is quiet, whichever carries its new set. No other state that
changes after that start is quiet. The stream keeps every one, so a reader that follows each
issue's check states, such as the Legion daemon, reads them there.

Every `ask.*` event payload (`ask.opened`, `ask.edited`, `ask.answered`, `ask.resolved`,
`ask.handed_back`, `ask.asked_of`, `ask.anchor_refreshed`, `ask.follower_added`,
`ask.follower_removed`, `ask.rewriting` and `ask.rewrite_failed`) carries `scope_artifact_id`: the
UUID of the document whose question map the
event changes at the time of the write — the document the ask's block is on, else the document its
anchor names, else the project document that owns it, else its issue's primary specification. It is
one id, the ask's own document, not every document holding a copy of the ask. Events written before
the field existed, or during a rollout by a pod of an older build, omit `scope_artifact_id`, as does
an ask belonging to no document; subscribers treat it as optional, and the delivery card holds it
back as bookkeeping alongside `thread_logins` and `references_changed`.

## Topics and subscriptions

| Topic | What it is |
| --- | --- |
| `notifications.agent.<session_id>` | One session's inbox. Direct messages, ask follow-ups, replies in threads it wrote in and has not left, comments on documents it wrote, a person's answers, comments and messages on an issue it has claimed, comments on an issue with no route and no session claim whose spec it wrote, and claim changes arrive here. |
| `notifications.role.<role>` | A role, held by one session at a time. The listener forwards each publish to the live holder's inbox and answers once the stream stores the forward. If there is no live holder and no successful handoff, the listener can keep an eligible message for one hour. The next live holder in that hour gets it. A message published directly on NATS without a source session can still be kept, but no sender gets a notice if it expires. |
| `notifications.dispatch.issue.<PROJECT>.<KEY>.>` | Events of one Dispatch issue in the named project. |
| `notifications.dispatch.issue.<KEY>.>` | Every event of one Dispatch issue. |
| `notifications.github.<owner>.<repo>.pr.<n>.>` | Every event of one pull request. |
| `notifications.legion.<project>.controller` | A Legion project's controller, from a Legion daemon of an earlier release. A current daemon sends its controller notices to the controller's role, `notifications.role.legion-<project>-controller`, once the controller's session holds that role live. |
| `notifications.slack.*.<channel>.mention` | Every mention of the Slack app in one channel, whatever the team. |
| `notifications.envoy.exceptions.<topic>` | A delivery to `<topic>` that failed, or a role send the API refused `404` because nobody holds `<topic>`'s role, with the reason. |
| `notifications.team.<name>` | A team topic you name, such as `notifications.team.deploy-squad.all`. The stream keeps it like every other notification topic, so it reaches each session subscribed to it once, from that session's own consumer, also one that was away or restarted, and a session that subscribes later gets nothing published before it followed. A publish through the listener is answered once the stream stored it. A publish to a `notifications.` topic no stream subject captures is refused by name, since nothing would store it for a session to read; so is a publish to a topic outside `notifications.`. For a subscription to such a `notifications.` topic, the listener answers 200, and nothing reaches the session on it until a stream subject captures it. |

The `envoy_subscribe` and `envoy_unsubscribe` tools add `notifications.` to a short topic before
they send it to the listener. For example, `github.acme.widgets.pr.7.>` is sent as
`notifications.github.acme.widgets.pr.7.>`. The listener registers only `notifications.` topics;
a topic whose first token is a wildcard is not registered. A subscription to `<subject>.>` also
covers `<subject>` itself, so subscribing to a pull request's `.>` gets its lifecycle events as
well as its comments and checks.

The listener's publish route (`POST /v1/messages/publish`) and send route
(`POST /v1/messages/send`) take the sources `dispatch` and `github` from almost no caller, since a
session shows a message under either as Dispatch's delivery or as GitHub's event, and the source
`legion-daemon` from no caller: a Legion daemon publishes its GitHub API use, the `github_rate`
messages on `notifications.envoy.github_rate.<account>._`,
`notifications.envoy.github_rate._app.<app id>` and
`notifications.envoy.github_rate._none.legion-daemon`, straight to NATS on its own connection, and
a reader takes each as that daemon's. The publish route refuses a body whose `source` is
`dispatch`, `github` or `legion-daemon` with `400` naming `source`, on every topic. Of the refusals
of the topic, only those of a field that needs a role topic (`keep_for`, `connected_only`,
`dispatch_post`) answer first. Its two exceptions are Dispatch's delivery of a post
(`dispatch_post`) and a role publish under source `dispatch` that asks for a keep time
(`keep_for`), each of which it takes from Dispatch's own verified principal (below). It still
refuses a topic under `notifications.dispatch.`, `notifications.github.`, `notifications.ci.` or
`notifications.envoy.github_rate.` with `400` naming `topic`, under any other source. The send route refuses sources `github` and
`legion-daemon` with `400` naming `source`, and takes source `dispatch` only from a request whose
identity token proves Dispatch's principal (`ENVOY_DISPATCH_PRINCIPAL`): any other caller, and
every caller of a listener that names no principal, is refused `403` naming `source`, before the
target is read. The request line of a refused send (`listener send`) records its status and its
source. A refused message is not
stored and reports no wake, and every other source (`agent`, `human`, `envoy`, `slack`,
`whatsapp`, `ghostwispr`) is taken as before. An edge listener answers first by its own rule:
`403` `sender_not_session` for every source but `agent`. The listener's start log names whom its
send route takes source `dispatch` from, on its `listener role marks:` line: Dispatch's principal
alone, or no caller while `ENVOY_DISPATCH_PRINCIPAL` is unset. Every Dispatch send carries source
`dispatch`, so a Dispatch whose own listener names no `ENVOY_DISPATCH_PRINCIPAL`, or that presents
no identity of its own (`ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` in
Dispatch's settings), sends no direct message through the listener's send route. A message to a
session that no store of the listener knows still goes, since Dispatch publishes it on the
session's subject itself (`queueForUnknownSession`).

An issue's topic, a session's inbox and a role's lane each have a second form that names the
project too: `notifications.dispatch.issue.<PROJECT>.<KEY>.>`, `notifications.agent.<PROJECT>.<session_id>`
(`_` for no project) and `notifications.role.<PROJECT>.<role>`. While Envoy moves to it, a session
receives each event in either form, whichever form it subscribed with. A subscription or a role
claim that names the form without the project is kept as written and answered with a warning that
names the new form; nothing is refused for it yet.

A publish to a role through the API resolves the role's holder, waits for the stream to store the
forward to it, and answers `200` naming the holder and its `holder_state`. If no live session
holds the role and no daemon takes a handoff, the listener can keep an eligible message for one
hour. It answers `202` with `kept: true`, `kept_reason` and `kept_until`, the end of that hour in
Unix milliseconds. The reason is `unclaimed` when nothing claims the role. If the claim's holder
is not `live`, the reason is `holder_lapsed`, and the answer also names the holder, its
`holder_state` ([The session list](#the-session-list)) and its `last_seen`. That claim stands: nothing is
forwarded to the holder and nothing releases the claim, so a holder that is `unresponsive` keeps
its role. The next session to hold the role live before `kept_until` is handed each kept message
once, in the order the messages were kept, and that can be the same holder when it answers
again. If no session takes a message by then, the listener drops it and sends the sender's
session a dead letter, when the publish named that session, unless it drops the message more than
an hour late. The dead letter is an Envoy message on the session's agent subject that names the
role, the message's event id, its first line, why Envoy dropped it, and when Envoy kept it and
dropped it. A dead letter quotes nothing of a message from Dispatch. A comment or a message is
named by its id and its `dispatch://` reference, where its event carries them, because its author
can edit or delete it; any other message from Dispatch, such as an ask's, an issue's or a delivery
receipt, is named by its event id alone. The listener also sends one when it drops a kept message
inside its hour because the live holder does not take the message's delivery mode, and
`envoy_role_dead_letters_total` counts both. A kept message is dropped one hour after it was first
kept, also when a takeover copied it from a holder that did not read it: the copy keeps that time.
A Legion daemon's role publish under its own session also asks for a receipt: once the role
holder's session answers the message done to the listener that relays it, which is the message
delivered into that session, the listener stores an Envoy message on the daemon's report subject,
`notifications.legion.<project>.reports`, under the key `envoy.receipt.<role>.<forward id>`,
naming the session that took the message, the role, the message's event id, its first line, when
Envoy kept it or stored it for that session, and when the session took it. The daemon's dead
letters go to that subject too; every other sender's dead letter stays on its agent subject. A
shared listener may publish every project's report subject and an edge listener only those of the
projects it serves; no session may publish one, and the publish route refuses it. The
stream storing the message for the holder is no receipt: a holder that loses the role before its
session answers the message sends none, and on a shared listener the message goes on to the role's
next holder or to its dead letter. An edge listener cannot move a message on, so it sends a former
holder's session every message on its subject, at least once under one event id, and loses none.
No other sender gets a receipt. A dead letter's key opens with `envoy.dead-letter.`, so a sender
tells the two apart, and
a daemon's dead letter and receipt each carry the key the daemon gave the message in
`source_dedupe_key`. A copy that Dispatch answers for sends neither. A role publish whose forward
the stream may hold is never answered `504`: it is answered `200`, or `503` with code
`maybe_stored`. A publish that repeats a dedupe key while its first copy is still kept stores
nothing new, and is answered with that first copy.
While a kept message has at least 20 minutes of its hour left and no live session holds the
role, the listener raises the role's wake report again every five minutes, so a released Legion
role comes back to take it. A sender that keeps its own queue can send `keep: false`.
With no live holder and no successful handoff, the listener then returns `404` with reason
`unclaimed` or `holder_lapsed`. A keep that fails usually returns the same refusal.
By default, an otherwise eligible role publish receives `404` when no live session holds the role,
no handoff succeeds, and the request names no `source_session`, no `dispatch_post` and no `keep_for`.
The error says why the listener kept nothing: no session could receive a dead letter.
For these publishes the listener reads the holder from the leaders of the role and session buckets.
A lagging copy of either bucket cannot cause a refusal of a message that a live holder can take.
`ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1` lets the listener keep such a publish from an older
daemon and answer `202`.
For such a publish, an omitted `handoff` field does not request a handoff.
If the kept copy expires, no sender receives a dead letter.
The setting does not change Dispatch's `dispatch_post` delivery, which can be kept without a source session.
That delivery is Dispatch's publish of a comment's mention or a targeted message for a role, which the listener hands to the role's daemon, delivers to a live holder or keeps for the role.
Only Dispatch's verified principal (`ENVOY_DISPATCH_PRINCIPAL`) may send that field.
Other callers receive `403`.
With a role publish that asks for a keep time (`keep_for`, below), it is one of the two publishes the route takes under the source `dispatch`.
If a Dispatch copy expires, the listener stores an expiry notice for Dispatch instead of a dead letter.
The one failed keep that is not a `404` is a
keep while the stream does not capture the role's kept lane `notifications.envoy.kept.role.<role>`,
as during a hub move's quiesce. When a read of its subjects made for the request confirms that, the
listener sends nothing and answers the `503` with `Retry-After: 1` that says the message was not
sent and may be sent again later. When no such read confirms it, because the subjects the listener
holds still capture the lane or the read cannot be made, and the listener is connected to NATS
within the two seconds a keep may take, the keep goes through JetStream, where no stream answers
it, and the listener answers the `503` with `Retry-After: 1` that says the message bus did not
answer.
Neither costs the sender anything or raises an exception, unless an earlier forward of the same
send failed without a refusal: that forward may have stored the message, so the send costs one. The
listener asks before it raises the role's wake report,
so a refusal it finds then raises none. A send that Dispatch marks with a role, which the listener
would keep, is answered the same way. The same message sent again is kept once the stream captures
the kept lane again. A dead letter refused so is sent
again by a later walk, and a repeated wake report by the next sweep. A keep made while the listener
has no connection to NATS, and gets none back within those two seconds, sends nothing whatever the
stream captures: the role publish is the `404` above, with its exception, and a send that Dispatch
marks with a role is the `503` with `Retry-After: 1` that says the message bus did not answer. Each
costs the sender one, for the role's wake report. If the holder does not take
the message's delivery mode, the refusal is
`403`; and if the stream has not stored the forward to a live holder within four seconds, it is
`504` naming the holder, with the reason `delivery_failed`, and that message is not kept: send it
again, and the listener reads the holder again. A forward stored so long after the listener read
the role's holder that the holder may have lost the role meanwhile is answered by what the
listener finds: `200` when the role's claim still names that holder, which reads the forward
itself; `504` when the claim names another session or none and the listener withdrew the
forward, so send it again; `200` when the role's next holder already has a copy on its way; and
`503` with `code: "maybe_stored"` when the listener could not read the claim or make the
withdrawal, where a retry may give the holder the message twice under two event ids. One case is
still lost: a retry under the same key after a `504` that resolves the forward's first holder
again meets the withdrawn forward as a duplicate and is answered `200`, and if the listener took
the forward off that holder's subject while another session, or none, held the role, nobody
receives the message. A later release of the listener closes that case. A role
message published straight onto NATS, not through the API, is kept the same way when no live
session holds the role, and also when the listener could not read the role's claim, in which
case it is forwarded once a later read finds a `live` holder inside the message's hour, with no
exception meanwhile; otherwise it is forwarded once, and if the stream stores no forward for the
holder the listener publishes an exception naming the reason: `no_holder` or `delivery_failed`.
Either way the forward to the live holder is stored on
the holder's inbox, and it counts as delivered once the stream has stored it, so a holder that
restarts or loses its connection gets the forward once when it is back. No session answers a
receipt for one.
Dispatch can ask for a keep time of its own on a role publish and on a send it marks with a role:
`keep_for`, a Go duration such as `3h` or `90m`, a whole number of minutes from 1 minute to 3
hours. A Legion daemon can ask for one on a role publish to a role of its own project too, of at
most one hour, Envoy's keep: its notice core keeps no message of its own and asks Envoy to keep
each notice for the time it waits on the notice's recipient. The listener takes that field from
Dispatch's verified principal (`ENVOY_DISPATCH_PRINCIPAL`) and from a Legion daemon's own broker
token alone, and answers `403` naming it to every other caller, and to a daemon for another
project's role. A listener that names no Dispatch principal takes it from a Legion daemon's token
alone. A publish to a topic that is not a role's and a send with no role are
refused `400` naming `keep_for`, and so is a value that does not parse, is not a whole number of
minutes, or is below 1 minute or above the caller's bound, whose refusal names both bounds. When no
live session holds the role and no Legion daemon takes the message, the listener keeps a message
under source `dispatch` for that time though it names no `source_session`, and answers `202` with
`kept_until` at the end of that time; a marked send whose role's claim names the target while the
target is not live is kept the same way. A daemon names its own session as the sender of the
message it asks a keep time for, and a daemon's message that names none is refused `404`, as any
such publish to a role nobody holds is, unless `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1`.
Each keep time has a kept lane of its own, `notifications.envoy.kept.for.<minutes>.role.<role>`,
so a message ends at its own end and never waits behind one kept for longer. A session that holds
the role live before then is handed the message, and a session that takes the role from it before
it read the message is handed it in turn, with the same keep time. When the time ends with no
session taking it, the listener stores an expiry notice for Dispatch with the send's own dedupe
key and the keep time (below), and sends no dead letter. A daemon's message is the daemon's own:
when its time ends untaken, the listener sends the daemon's session a dead letter, and Dispatch
hears nothing. A repeat of the send's key while its
message is kept stores nothing new and names the first `kept_until`. A request with no `keep_for`
keeps the message for one hour on the role's default lane.
A role publish can also set `connected_only: true`, as a send can: when no live session takes the
publish, it is refused `409`, with nothing handed off and nothing kept.
A send or a role publish that no live session takes can go to a stopped Legion agent's daemon
instead. Where the Legion agent registry names the target session (for a role, the role's newest
session) and the answering record of its project last said it answers, the listener hands the
message off on `notifications.legion.<project>.agents.<session>`. It does so in place of the
`404`, the stored `stopped` answer, the `202` keep or the exception. For a send, it also takes the
place of the `403` for the message's delivery mode and of the `503` for an agent subject that the
stream does not capture. The caller reads a `200` with
`recipient` set to the session. A send's `200` also carries `recipient_state: "gone"` and an empty
`state`, and a role publish's `200` carries no `holder`. While the stream, as the listener last
read its subjects, does not capture the hand-off subject itself, as during a hub move's quiesce,
the listener sends nothing and answers the `503` with `Retry-After: 1` that says the message was
not sent and may be sent again later, and the refused hand-off costs the sender nothing. Nothing
is stored, so nothing is handed off later by itself: the same message sent again is handed off
once the stream captures the subject again and the listener has read that, at its next read of
the stream's subjects, which it makes every minute. Each Legion daemon with an `envoy_url` writes
its agents to the registry and its answering record every minute, under its `envoy_token_file`
bearer or, with none, its own secrets-broker token, which the listener takes for its own project's
entries and record alone; every other session's broker token is refused. The record says the
daemon does not answer, as no daemon runs an answer loop, so the listener hands nothing off. A
role is handed off to its newest session whether its issue has left the workflow or not. A
message handed off raises
no wake report, and costs its sender what its publish stored, as a send's own publish does. For a
role the registry holds no entry
for, the listener keeps the message for the role's first holder and wakes the role. A kept copy
that Dispatch answers for, a copy Dispatch's outbox kept, a copy of a publish that names a
Dispatch post or a copy kept for a time Dispatch asked (`keep_for` under source `dispatch`), can
end with no session taking it: its hour or its keep time ends, or the role's live holder does not
take its delivery mode. The listener then stores an expiry notice for
Dispatch. When the listener had begun to forward the copy and never confirmed that forward, the
notice says so (`forward_unconfirmed`), because the holder may already have the message. An edge
listener hands nothing off: its grant
(`natsgrant.Edge`) publishes the agent topics and its own projects' role topics
(`notifications.agent.>`, `notifications.role.<project>.>`) but neither the hand-off subject
`notifications.legion.<project>.agents.<session>` nor the kept lane `notifications.envoy.kept.>`, so
a role publish through an edge listener to a role nobody holds is answered as it was before the
hand-off: `404`, with nothing kept.
A role send the API refuses `404` also raises one exception on
`notifications.envoy.exceptions.notifications.role.<role>`, naming the reason it refused:
`unclaimed` when nothing claims the role and nothing was kept, or `holder_lapsed` when the claim's
holder is no longer live and nothing was kept. A publish the listener hands off is not refused, so
it raises none. That exception is only a bus signal: nothing re-sends a refused publish except the
Legion daemon's own outbox notice, whose row retries by itself.

Before it sends a comment's mention or a targeted message, Dispatch reads the listener's lookup of
its target: `GET /v1/registry/<session_id>?include=unresponsive,stopped` for a session, and
`GET /v1/roles/<role>` for a role. Each lookup says on its `404` whether a Legion daemon takes a
send. The session lookup's `404` carries `handoff: true` when a send to that session would now be
handed to its daemon: the Legion agent registry names the session, the answering record of its
project last said it answers, and the session has no record within the gone horizon. The role
lookup's `404` for a role no live session holds carries `answering: true` when the role is a
Legion role token whose project's answering record last said it answers, whether or not a session
of the role has run. Each field is left out when it is false, and the send and publish routes'
`404`s never carry it. An edge listener, which hands nothing off, sets neither, and Dispatch reads
a field that a listener of an earlier release leaves out as false.

After a session's `404` with `handoff`, Dispatch sends to that session through the listener,
whatever the delivery mode, and the attempt records the listener's answer: `sent` to that session
when the listener hands the message off, and the reply the daemon posts as that session answers
the attempt. After a role's `404` with `answering`, Dispatch publishes the message on the role's
topic, on its own identity, with `keep` and naming the post it delivers (`dispatch_post`), and the
attempt records what the listener's answer names: `sent` to the session a `200` names, the role's
stopped session the listener handed the message to (`recipient`) or a live session that took the
role meanwhile (`holder`), or `queued` with no session for a `202`, while the listener keeps the
copy for the role's first holder. Dispatch chooses no stopped session itself, and names the
session the listener returns by its own record of session titles. When the listener's expiry
notice of a kept copy reaches Dispatch, Dispatch records each attempt the copy carried that no
session answered as `failed`, with no envelope, so a person can retry it. When the notice says
`forward_unconfirmed`, the attempt's error says the holder may already have the message, and the
targeted message's card warns beside its Retry that sending it in a different mode delivers it
again. A notice that reaches Dispatch before it has recorded the attempt settles it all the same:
Dispatch records the end of the copy (`kept_delivery_expiries`), and records the attempt `failed`
when its send reports. A target whose lookup carries neither field, and a send the listener then
refuses or only stores for the stopped session, keeps the answer the listener gave. Each Legion
daemon's answering record says it does not answer, so no lookup carries either field.

An event Dispatch routes to a role that no live session holds is kept on the role for one hour,
as a role message is. When that hour ends with no session taking it, Dispatch keeps the event
for the role again, up to three times in all; a session that holds the role by then is sent it
instead. If the third keep also ends with no session taking it, Dispatch stops and appends a
`role.undelivered` event to the event's own issue, document or project. That event names the
event, the role and how many times it was kept, and it shows in that issue's history. It
notifies no route, so it is never itself sent to the role. Dispatch also posts a message on the
issue, or on the issue of the document the event is about: one message for each role in each
hour, posted when that hour ends, naming every event the role did not take on that issue in the
hour. Dispatch writes the message itself, so it is not sent to the role either.

### What a restored session gets

A released Legion role gets the messages kept for it when it comes back. The release ends the
role's process. A pi-envoy stop that finishes gives back each role claim the process holds, and
then deletes the session's record. Once the claims are given back the role has no claim, so a
message to it is kept as `unclaimed` at once. A stop that gives back nothing leaves the claim
standing. claude-envoy's stop gives back nothing and only deletes the record, an older pi-envoy's
stop gives back nothing, and so may a pi-envoy stop whose request to give the claims back is not
answered in time, since the stop goes on without the answer. Such a stop still
deletes the record when its request reaches the listener, and the holder then reads `gone`. A
message to the role is then kept as `holder_lapsed`, and as `unclaimed` once the role claim
reaper releases the claim, at its first pass after the claim's last renewal is older than the
live window. When such a stop deletes nothing either, the record stays. The holder then reads
`live` for the live window after its last heartbeat, and a message to the role is forwarded to
it, not kept. Past the live window the holder reads `unresponsive`, and a message to the role is
kept as `holder_lapsed`. The record reads `gone` at the gone horizon, or at its 5-minute age in a
session bucket an older listener created, about when the live window ends. The role claim reaper
releases the claim at its first pass after that, and a message to the role is kept as
`unclaimed` from then. Each kept message wakes the role. While the answering record of the role's
project says it answers, the listener can hand a message to a role whose newest Legion session is
gone to that session's daemon (above). A message it hands off is not kept or refused `404`, and it
raises no wake report. When the role comes
back, its session registers again or claims the role, and either one hands it each message kept
for the role whose hour has not ended, as an Envoy card that carries `kept_at`, the time Envoy
kept it. The card can arrive before the task the daemon gives the woken role. `envoy_inbox` lists
it, but the inbox is the memory of the running process, so in a new pod it starts empty and holds
only what that process received. To check one message:

- The session's transcript holds the card with that event id and `kept_at`.
- The listener's log holds the forward of that event id, `listener role forwarded` with
  `kept_at`, or the line that drops it,
  `listener dropped a kept role message older than the keep window`.
- The sender's session holds the dead letter that names that event id when no session took the
  message, when the publish named that session and the listener did not drop the message more
  than an hour late. A Legion daemon's session holds the receipt that names it once the holder's
  session took it.

## Messages a session missed

Every message a session gets comes from a durable consumer the listener keeps for it on the
stream: one per Oh My Pi session (`@sjawhar/pi-envoy`) and per Claude Code session
(`claude-envoy`), filtered on the session's inbox and on each topic it follows
that the stream keeps. The listener that owns the session sends it those messages in the order
they were published, on `notifications.envoy.deliver.<session_id>`, a subject the stream does not
keep, and marks each one delivered only when the session answers that it has it. No session takes
its messages from a NATS subscription of its own, so a message published while the session was not
running, was restarting or had lost its connection, or while its listener restarted, reaches the
session once when it is back, up to 72 hours later.
The one exception is a message so close to the NATS payload limit (1 MiB by default) that its
delivery, the message with the listener's headers, is past that limit. The listener accepts no such
message from a sender that waits for its answer: a send, a publish on a topic the stream keeps and
a role send's forward to a live holder are answered `413` when the message, with the most bytes
those headers can take (264 bytes beside the subject the message is stored on), is past the limit,
and the answer names the message's size, its delivery's size and the limit. A message past the
limit itself is answered `413` naming its size with its headers and the limit, whoever holds the
role it names and with or without a keep, and a GitHub or Slack delivery past either bound is
refused `422`. A message stored another way can still be in that band, such as a message Dispatch's
outbox sends, a role message kept for the role's next holder, or one stored under a larger limit.
The session gets a notice in its place: a message from Envoy (`source` `envoy`) on the message's
own topic, under the same headers and reply subject, whose summary begins
`a message too large to deliver:` and whose payload names the message's stream sequence, its size,
its delivery's size and the limit, and its event id, topic, source, sender session, summary and
GitHub repository where they fit. The topic is kept whole up to the longest subject NATS takes,
and one that is empty or longer gives way to the subject the message was stored on. The event id,
source, sender session and summary are each cut to one line of 160 characters. A repository
longer than GitHub allows and a role the notice would have to cut are left out, and each is kept
whole otherwise. A notice that is still too large is sent bare: with none of the message's texts,
and the subject the message was stored on as its topic. The payload's `cut` names each text the
notice does not carry as the message held it. The session answers the notice as it would the
message: its `done` marks the message delivered, and a `nak` has the message sent again, and so
the notice again. The listener marks nothing delivered on its own, and logs one warning for each
notice it sends, naming the session, the stream sequence, the event and the topic, so a `nak`, or
a restart of the session's delivery before the session answered, sends the notice and its warning
again. The messages after it still arrive.
The one message no notice stands for is one on a NATS server whose payload limit cannot hold even
the bare notice with the listener's headers: the listener sends nothing, starts the session's
delivery again at the first message it has not marked delivered, as after any send that fails,
and leaves that message undelivered, so it holds back the messages after it. Through an edge
listener's relay socket a notice reaches the session only when the message it stands for is one
the session's own token may receive, and only as the notice the listener builds of the message the
stream holds; a notice the socket cannot check that way is answered `nak`, so it comes again later.
A session registers no port of its own, and the listener opens no connection to a session: a
registration naming a port above 0 is refused `400` naming the `port` field, and the answer's
`port` is always 0.

The listener deletes the consumer when the session deregisters. Otherwise it deletes it once the
session's registration record, quiet long enough to read `gone` (`ENVOY_SESSION_GONE_HORIZON`, an
hour by default), has left the `envoy_sessions` bucket. The record leaves the bucket at the session
reaper's first pass after the horizon (within one `ENVOY_SESSION_REAP_INTERVAL`), which tries to
delete the consumer with the record, or earlier when the bucket's `ENVOY_SESSION_MAX_AGE` drops it
first, which deletes nothing. Once the cache finds that lapse, the listener's consumer sweep makes
its first attempt at the next `ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL`, with a list of the stream's
consumers. A pass deletes at most 256 consumers and leaves the rest to later passes. A pass skipped
because the listener's copy of the sessions is not to be trusted arms the next trusted pass, even
if the sweep had settled with no cause. A failed list, a read of the bucket's leader that did not
answer, a record the bucket still holds or a delete the server refused keeps a cause for a later
pass too. A grant refusal alone creates no new cause unless the pass drops a binding list it held.
A failed delete is tried again by the consumer's name at the next interval, with no list, on every
listener, the edge included.
The cache reports a lapse when its deadline removes a record or when a completed read removes a
row it found no evidence of, even if the disconnect and refill fell entirely between sweep
intervals. Every such read removal reports a lapse regardless of its local deadline: server and
local clocks have no declared skew bound. Delivered delete or purge markers and malformed values
report no lapse, and an unchanged refill arms no list.
In the fixed consumer naming mode (`ENVOY_CONSUMER_NAMES` unset or `fixed`), the sweep lists
only for such a lapse or after a pass that could not finish.
Its first pass after each gain of the machine's durable binding uses the session relays' list
from that gain, so a start adds no second list and later trusted intervals with no cause list nothing.
In the fresh mode every trusted pass lists, with a cause or none, since that list also ends the
selection bucket's replay mode and deletes each session's retired consumer names.
A listener that runs the sweep's passes and has held the session consumers' grant also tries, by
name at the next interval and with no list, the consumer of each session whose record it saw
another listener delete: that listener may have deleted no consumer, since one whose NATS user may
not manage session consumers has its delete refused.
An edge listener runs the retry by name but no sweep pass.
A consumer that no delete of the listener's reaches goes at the server's inactive threshold, which
records no resume point: only the listener's own delete records one.
What outlives the consumer is the place in the stream the session had reached: before each delete
the listener records that place on a lane of the stream
only it reads, `notifications.envoy.resume.<session_id>`, which the stream keeps for its 72 hours,
which no session may follow and which the publish route refuses. A session that comes back is
given a new consumer starting where the old one stopped: at the lower of the resume point its own
plugin kept and that record, or at the record alone when the plugin has none, as after a `/clear`
or a fresh install, and never past the stream's end. So it is handed what was published while it
was away. Its plugin's delivery ledger drops a message it already wrote, so each message is
written once, within the ledger's limits: 72 hours and 20,000 frames (`DELIVERY_LEDGER_TTL_MS`
and `DELIVERY_LEDGER_LIMIT` in `packages/envoy-client/src/delivery-ledger.ts`).

- **What comes this way:** the session's inbox, `notifications.agent.<session_id>` (direct
  messages, Dispatch deliveries, and the forwards of role messages to a role it holds), and the
  topics it follows that the stream keeps, such as an issue's
  `notifications.dispatch.issue.<KEY>.>`.
- **What does not:** anything published on a topic before the session followed it, and anything
  on a topic that no stream subject captures.
  The listener refuses by name a publish to such a `notifications.` topic, since no session would
  ever receive it.
  For a subscription to it, the listener answers 200, and the session receives on it what the
  stream stores once a stream subject captures it.
- **When a message counts as delivered:** an Oh My Pi session answers once the message is in its
  session file.
  A Claude Code session answers once its plugin has put the message into the session's
  conversation: the row the plugin's mod added to the turn running, the prompt it submitted while
  the session was idle, or, under Legion's bridge, once Claude Code took the message as a user
  message.
- **Nothing runs late:** a BTW delivered before, or published before the session's connection
  began, starts no side turn: an Oh My Pi session shows it as one inert notice, and a Claude Code
  session passes it over, since the question was asked while the session was not taking messages.

Both plugins ping NATS every 10 seconds and drop a connection that leaves two pings unanswered, so
a connection that stops answering without closing, as when the network path under it freezes, is
left within 30 seconds and redialed. On the reconnect the session registers again, and its
listener sends it what it had not answered yet, from the oldest, so what was published meanwhile
reaches it once.

The listener manages these consumers only when its NATS user may (the `envoy-infra` grant for a
listener, `ListenerPermissions`, includes it). A registration it cannot give a consumer is refused
by name — `503` with reason `no_grant`, `consumer_limit` or `consumer_error`, `409` with
`not_requested` or `invalid_session_id` — and nothing is registered, so a session nothing delivers
to never appears live. `consumer_limit` is the stream at its `max_consumers`: it can hold no
further consumer, so that session receives nothing until an operator raises the cap. There is no
second path: no session receives from a plain NATS subscription.
A session's own NATS user may subscribe to every session's delivery subject, so a client holding
one can read another session's delivery frames and answer one as delivered; it may read no other
notification topic.

- **What comes back after a break:** everything the consumer holds, in the order it was published:
  messages on the session's inbox topic, `notifications.agent.<session_id>`, and on the topics it
  follows, such as an issue's `notifications.dispatch.issue.<KEY>.>` or a team's
  `notifications.team.<name>`, up to 72 hours old.
  When the stream was recreated, or the consumer was created below the stream's oldest message, the session is told once that messages may be missing.
  The session is also told when the next sequence after its resume point on the current stream is below the stream's first sequence.
  This resume-point gap is told once for each stream and resume point.
- **Nothing runs late:** a person's Send or Aside, a Steer or a BTW that comes back this way is
  shown as a message only, since a person's input run late could act on an old instruction. The
  session does not take it as the person's turn and does not answer a BTW. A BTW that comes back
  starts no turn at all: an Oh My Pi session shows it as one inert notice once it is idle (a turn
  running when it comes back ends first), and a Claude Code session passes it over.
- **Once:** the session records what it was shown, in its transcript (Oh My Pi) or in a state
  file per session (Claude Code), so a restart or resume does not show a message again (up to
  20,000 messages shown in 72 hours). An Oh My Pi session counts a message shown only once its
  transcript holds it: a message handed over while a turn runs waits in memory until the turn
  takes it, and one still waiting when the session stopped is shown after the restart. A crash
  between showing a message and recording it can show that message twice; it is never lost. A
  message the session fails to show three times is replaced by one notice naming it and saying
  how to read it.
- **A person's message once:** a Claude Code session records each attempt it has handled in
  `${CLAUDE_PLUGIN_DATA}/turns/<session id>.json`, written before it asks Dispatch to accept the
  attempt and kept across a restart, so a frame that names a recorded attempt arrives as a card
  and no restart spends an attempt twice.
  The same file maps each delivered row of the conversation to the Dispatch message it is, which
  is what shows a person's own message once in the live view.

## The session list

`GET /v1/sessions` lists the `live` sessions, and the `unresponsive` ones as well when it is asked
with `include=unresponsive`; `GET /v1/registry/<session_id>` answers for one and takes the same
selector, so without it an `unresponsive` session is a `404` that still names that session's
`state` and `last_seen`.
`GET /v1/sessions?ids=<id>,<id>` lists only the named sessions, in the same rows and under the
same selector, and leaves out an id that names no session it would list. It takes at most 200
distinct ids (`listenerwire.MaxSessionQueryIDs`), and refuses more with `400` naming the bound and
`ids`, and a request that sends `ids` more than once with `400` naming `ids`.
Besides each session's id, title, directory, topics and roles, each answer carries the
session's `state` and its `last_seen`, and the plugin the
session registered through, which every registration sends:

| Field | Oh My Pi | Claude Code |
| --- | --- | --- |
| `plugin` | `@sjawhar/pi-envoy` | `@sjawhar/claude-envoy` |
| `plugin_version` | the published package's version (a source checkout reports its committed `package.json`, which names no release: a release commits nothing, and the build job writes the version into the manifest it packs) | the published `@sjawhar/claude-envoy` version Claude Code installed, or `source` when it runs from outside Claude Code's plugin cache (a checkout, `--plugin-dir`) |

A session whose plugin predates the two fields shows neither. The `envoy_sessions` tool of the
Oh My Pi and Claude Code plugins shows them too.

### Live, unresponsive, gone

A session's `state` is computed from `last_seen`, the time it last registered, and from nothing
else: not from its presence in the list, not from a process, a terminal pane or a transcript's
modification time.

| State | What it means |
| --- | --- |
| `live` | It registered within the live window, `ENVOY_SESSION_LIVE_WINDOW` (5 minutes by default). |
| `unresponsive` | It last registered longer ago than the live window but inside the gone horizon, `ENVOY_SESSION_GONE_HORIZON` (1 hour by default). **It is not dead.** It keeps its role claims and its issue claims, a message sent to it is stored and reaches it when it answers again, and nothing starts a replacement for it. |
| `gone` | It last registered before the gone horizon, or Envoy holds no record of it. |

The listener keeps a copy of the session records. `GET /v1/sessions` answers from that copy and
measures each session's age at the current time, with one exception. When the copy stops following
its bucket, through a lost NATS connection or while the listener reads the bucket again, the copy
cannot see the heartbeats that could renew a session. If the copy completed a read of its bucket
before that moment, the listener still answers from it within the copy's stale bound, 2 minutes
from that moment or half the bucket's `MaxAge` when that is shorter (see
[Health and readiness](#health-and-readiness)), and `GET /v1/sessions` measures each age at that
moment. So a session that read `live` then is still listed `live`. A session that stopped
registering after that moment can also stay listed until a completed read restores following or
the copy passes that bound. A copy still on its first read gets no such exception. Once a completed
read restores following, it measures each age at the current time again. Every other answer about
a session measures its age at the current time throughout. So during that time
`GET /v1/registry/<id>`, a role answer's `holder_state`, `last_seen` in a 404 and a Legion agent's
`live` field can call a session `unresponsive` that `GET /v1/sessions` still lists `live`.

The role claim reaper, a deregistration, an unsubscribe and an edge listener's registration of
another project's role release a role claim. The reaper keeps a claim renewed inside the live
window whatever its holder's session record says: a holder renews its claim by registering, and
the process that holds it keeps the role. Past that window the reaper weighs the claim on its
holder's session, as it always has: it keeps the claim while that session is not yet `gone` and
releases it once it is, for a claim that names a process and one that names none alike, so an
`unresponsive` holder keeps its role. The one claim the reaper releases while its holder's session
still answers is one a hand-back marked, and then only once its own renewal has lapsed, since no
registration renews a marked claim. The reaper runs every `ENVOY_ROLE_CLAIM_REAP_INTERVAL` (5
minutes by default), a period of its own and not the session reaper's. No lookup, publish or
failed delivery releases one. A Legion role whose agent process exits is `gone` at once, so its
successor's soft claim takes the role without waiting out the live window; that claim replaces the
holder, it does not release the claim.

A role is held by a process, not by a session id alone. A claim records the client instance that
made it and the moment that process last answered for it, which is every registration that
process sends, so a second process that resumes a live session's id is refused the role that
session holds (`409` naming the session), and its hand-back of the role's topic frees nothing,
while the process holding the claim keeps the role through both. Such a hand-back does not take
the lane topic out of the record either, because one interest record serves every process under
one session id and that topic is the interest half of a claim that still stands, written there
by the claim itself: `POST /v1/interests/unsubscribe` answers in `removed` each topic the request
named that the record no longer holds, one it never held included, which is not always the list
the request named. The second process is granted
the role once the first stops answering for the claim and the live window passes, and only while
the listener can tell that the first process stopped, and not that the listener itself failed to
renew the claim: the claim reads the same either way. So the listener refuses that one grant and
claims nothing, rather than hand a live holder's role away, while it cannot read its own view of
the role claims (a listener that has just restarted is still filling it), while that view's
last full read of the role claims is more than 2 minutes old (see
[Health and readiness](#health-and-readiness)), and while the listener's own renewal of that role
for its holder failed inside the live window. In the first case the answer is the bus-unavailable
`503` with `Retry-After: 1`. In the other two NATS did answer, and the answer is the `409` the
second process gets while the first still answers for the claim: it names the claimant's own
session as the holder, carries no `Retry-After`, and its error opens with
`envoy: the role grant guard refused the claim` and names which of the two cases it is. Both
Oh My Pi and Claude Code wait out that `409`, where a `503` stops a relaunched Legion pane after
two attempts. Claude Code waits for at most the live window and 10 seconds. A refusal for a
failed renewal ends one live window after the last failure, so it ends inside that wait unless
one of the listener's calls to NATS for that session fails again more than about 10 seconds
into the wait. A claim from the
process the standing claim already names is granted in all three cases, since it takes the role
from nobody. `GET /v1/roles/<role>` answers the holding process's `client_instance_id` beside the
holder's session id where the claim names a process, and leaves
the field out where it names none, which is how a refused claimant tells its own session id
held by another process from a different session.

A registration renews every claim its own process holds, whatever topics it carries. What says a
role was given up is the claim itself: a hand-back that could not free the claim — a release of
that role's lane topic stating no client instance, the shape a client built before this change
sends, or any caller that leaves the instance out, so any process of the session can send it —
marks the claim instead, whether it names a process or none, no registration renews a
marked claim, and the reaper frees the role at its next pass past the live window: one live
window plus up to one reap interval, about ten minutes with the defaults above.
`GET /v1/roles/<role>` answers `handed_back: true` for such a claim,
on the 200 and on a lapsed holder's 404 alike, and leaves the key out otherwise. Both Oh My Pi
and Claude Code read a marked claim as a role they do not hold, so a holder whose claim names its
process and was marked this way claims the role again at its next heartbeat and has it back, the
fresh record carrying no mark. A soft claim over a marked claim that names no process is refused
until its renewal is older than the live window, or the reaper frees it; the way back is an
outright claim (no `soft`), which lands at once. A release that states no client
instance frees no claim, and no release but the administrator's force frees a claim that names
no process. A registration that states no client instance at all renews the claims of its own
session that name no process, so the claim of a client that states none is kept while it runs. A
registration that names a process adopts a claim that names none only at the first heartbeat
after the claim was written, before any registration that states no process has renewed it —
any process of the session, not only the one that took the role; after such a renewal no
registration takes it. A release
that loses its conditional delete to a record written since is not reported as a release: the
claim is read again, a record still naming that same session and that same process, and carrying
the same `grant_id`, is its own holder's renewal, and the delete goes out again at the revision
that renewal left, three deletes in all. A claim renewed under every one of them is left standing
and fails the request naming the role, so a client that is handing a role back sends the hand-back
again rather than leaving the role held while its own registrations renew the claim. A claim
granted again since the release read the claim, to any process, the one the release states
included, and in any millisecond, is no claim the release read: it is left standing, as the
hand-back's mark leaves it.

Dispatch judges a role route's holder by the same two windows, and both processes carry the same
values: give every listener of a deployment and Dispatch's server the same
`ENVOY_SESSION_LIVE_WINDOW` and `ENVOY_SESSION_GONE_HORIZON`. With a horizon only the listener
carries, Dispatch counts the event of a holder that listener still calls `unresponsive` as sent
with nothing to send, and the event reaches that holder never.

So read `state`, never the length of the list: a session missing from the default list has not
ended, and a session that reads `unresponsive` is working.

Whether a session is delivered to through its own consumer, read from its row: `delivery` is
`consumer` when its listener holds that consumer and relays it, which is every session a current
listener registers. It is the empty string for an entry an earlier listener left on the core
path, and the key is missing altogether on a listener older than the field.

## Notices of a role message Envoy did not deliver

Envoy reserves two subjects under its kept lane, `notifications.envoy.kept.>`, for notices that a
role message it kept ended undelivered: `notifications.envoy.kept.daemon.<PROJECT>.<role>`, a
notice to the Legion daemon of project `<PROJECT>` about a message to that role, and
`notifications.envoy.kept.session.<project>.<sid>`, a notice to a session. The stream stores both,
as it stores the whole kept lane, and like the rest of the lane they are Envoy's own. Envoy
registers no session's interest in them, the publish route refuses them, and no session's
consumer takes them. A host user (`natsgrant.Host`) holds `notifications.>`, so a deployment that
renders one exposes these subjects to every session on that host. Beside the listener's and
Dispatch's own users, whose grants cover every notification topic, the grant meant to publish on
the kept daemon lane is the one the role service's deployment adds. A
reader takes a notice's project from the token after `daemon.` or `session.` alone, never from the
role or the session id. Nothing publishes on either subject yet: both are for a role service this
release does not include, and nothing reads the session subject. The daemon of each project reads
its own subject through its fourth durable consumer
([below](#the-nats-grant-a-legion-daemon-needs)).

Each notice has one id, `role-expired:<publication id>:<nonce>`. The id is opaque: a reader
applies a notice once by the whole id and parses none of it, so two notices about one message that
differ only in the nonce are two notices. A notice to the daemon carries the id in its stored
message's `Nats-Msg-Id` header, and so does such a notice to Dispatch on a role's expiry subject,
`notifications.envoy.kept.expired.<role>`; the `dedupe_key` of either body stays the key of the
original message. A notice to a session is a dead letter from source `envoy` on the sender's agent
subject, as the listener's own are ([above](#topics-and-subscriptions)), with the id as both its
`event_id` and its `dedupe_key`, so the session's client applies it once by its `event_id`. The
letter carries an id of up to 192 escaped bytes whole, and a longer one as its longest prefix that
fits beside a mark and a hash of the whole id, so two ids still render apart.

A notice names one of three reasons, an open set: `expired`, the message's keep ended before
Envoy saw a session take it, a forward the session never confirmed included; `lost`, Envoy lost
the message and will not deliver it; and
`recipient_refused`, the session that held the role took the message and refused it. The daemon
acts only on a notice whose original message is a notice its own outbox sent to an architect of
its project, and by the reason alone. For `lost` it queues its notice again, as it does after a
forward the listener could not make (`delivery_failed`), with the same delays and the same limit
on copies. For `expired` and `recipient_refused` it queues nothing and ends its notice undelivered
with one warning, `outbox notice ended undelivered: Envoy reported it <reason>`. A `lost` notice,
or an exception on `notifications.envoy.exceptions.notifications.role.>` that would queue a copy,
whose original message names a negative count of copies sent queues nothing either, and ends its
notice with one warning, `outbox notice not re-held: it names a negative count of copies sent`.
The daemon keeps the key it published each architect's notice under for 7 days, past Envoy's
72-hour stream, since a `lost` notice can come after the stream has dropped the message; a notice
whose key it no longer keeps is not one it settles. A `lost`, `expired` or `recipient_refused`
notice about a send of the daemon's own that it does not settle, whose dedupe key begins
`legion-outbox:`, `legion-answer:` or `legion-update-ask:`, applies nothing and writes one
warning, `stored notice of this daemon's own send that it does not settle: nothing is queued again
and nothing ends`. That warning names the notice's dedupe key, its reason and its lane, the issue
and kind where its summary names them, and its read state where it carries one. Such a send is an
outbox notice to the controller or to another lane, an answer, an update ask, or an architect's
notice whose key is past those 7 days; a notice of any other key writes nothing. A reason it does
not know is logged once at warning, `outbox notice report of a reason this daemon does not know:
nothing is queued again and nothing ends`, with the reason and the original message's dedupe key;
nothing else happens, and the notice is acknowledged, so the next one goes on. An exception on
`notifications.envoy.exceptions.notifications.role.>` whose reason the daemon does not know is
logged the same way and changes nothing. The daemon applies each notice in the transaction that
marks its id applied, and acknowledges it only once that transaction has committed, so a notice
delivered again after a restart is applied once.

A notice can carry `read_state`, an open string, beside its reason. Present, it says that Envoy
cannot tell whether the message was read before it ended: `unknown` marks a message Envoy
imported, or one it recovered whose earlier receipt may be lost. Absent, the notice is the
ordinary one. Readers keep a present value as it came, the empty string included. It never
changes an outcome: the daemon acts on the reason whatever `read_state` says, and names the value
beside the reason on the line it writes. A dead letter that carries it says that Envoy cannot tell
whether a session read or handled the message, and does not say that no session held the role.

## The NATS grant a Legion daemon needs

Legion's daemon reads Dispatch, GitHub and listener events, and Envoy's notices to it, from the
stream through four durable consumers per project: `legion-go-<project>-dispatch` (filtering
`notifications.dispatch.issue.>` alone), `legion-go-<project>-github` (filtering each repository
the project works in),
`legion-go-<project>-wake` (filtering `notifications.legion.wake`, the listener's shared wake
subject) and
`legion-go-<project>-kept` (filtering `notifications.envoy.kept.daemon.<project>.>`, the notices
[above](#notices-of-a-role-message-envoy-did-not-deliver)). Each takes explicit
acknowledgements: the daemon acknowledges a message once it has handled it.
The listener reports three kinds of wake on `notifications.legion.wake`: `role_message` for a
role with no live holder,
`agent_message` for a direct message to a gone session, and `followed_topic` for a message on a
topic a gone session follows, naming the session and the subject. A shared listener reports a
followed-topic wake at most once for a session and a subject in each five minutes, and an edge
listener or a listener of an earlier release reports none. The listener also publishes
`listener_ready` to say that it is reporting. The daemon sends its own notices to roles and to the
controller through the listener's HTTP API, not over NATS.

The listener stores each wake of a known project a second time, on that project's own wake
subject, `notifications.legion.<project>.wake`, so that a daemon can read its own project's wakes
there. The two copies are one envelope with one event id, but for its topic, which names the
subject that holds the copy.
The shared copy's stream message id is the report's key, and the project copy's is that key, a
colon and the project's subject.
A report counts as stored only when both copies are stored.
A role wake's project is the token in its role's name, `legion-<project>-…`.
An agent or followed-topic wake's project is the `legion_project` in the session's `legion_agents`
entry. One message to a gone session stores one `agent_message` wake on each
subject, whichever listeners judge it. A wake of no project the listener knows, of a role that is
not a Legion role or of a session whose entry is missing or could not be read, goes on
`notifications.legion.wake` alone, and the listener counts it on
`envoy_listener_wakes_without_project_total`, by `kind` and by `cause` (`not_a_legion_role`,
`no_entry` or `unread`); the five possible series read 0 from the listener's start.
`unread` includes a failed or timed-out read, a registry that is not open, and an entry that does
not decode.
Each listener counts each no-project wake it decides, whether or not the publish succeeds.
`listener_ready` names no project and goes on `notifications.legion.wake` alone at the listener's
start and every five minutes.
So a daemon that reads only
`notifications.legion.wake`, as every daemon does today, still gets every wake and every
`listener_ready`. The listener's publish route refuses every wake subject, the shared one and each
`notifications.legion.<token>.wake` for any one token, with `400` naming the subject.
An edge listener's earlier `403` can refuse it first.
Neither refusal stores a message or raises a wake.

A daemon whose `legion.yaml` sets `consumer_names: fresh` keeps those four names, and its hand-off consumer's `legion-go-<token>-answers`, as logical names
only: each creation of a durable is a consumer named `<logical name>~<id>`, never made twice,
carrying the metadata `envoy.logical=<logical name>`, and the logical name's row in the daemon's
own `intake_consumers` table selects the one it reads. Every call on such a name goes on a NATS
connection of its own, named `<logical name>/<id>` and followed by the daemon's build token,
` legion@<commit>`, as its own connection's name is. The grant below covers those names as it
covers the fixed ones. The daemon deletes none of those names: a name it retired is the
operator's `envoy-infra consumer-names cleanup` to delete. An absent key, or one with no value
(null), is the fixed names above, as `fixed` is, and an empty string or any other value stops the
daemon at its start.

For those consumers, the NATS user the daemon connects as needs these permissions:

When `envoy-infra:gcp:NatsHub` or `envoy-infra:gcp:ClusteredNatsHub` renders this user, its
`daemon` field set to `true` selects `core.DaemonPermissions()`, which is this table and nothing
more. That set cannot hold the delete of the daemon's earlier consumers (below), so a daemon user
of either hub that should delete them sets `permissions` instead: the table's entries and that
delete.

| Publish | Subscribe |
| --- | --- |
| `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` | `notifications.envoy.exceptions.notifications.role.>` |
| `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` | `_INBOX.>` |
| `$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.>` | |
| `$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>` | |
| `$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>` | |
| `$JS.ACK.ENVOY_NOTIFICATIONS.>` | |
| `notifications.envoy.github_rate.>` | |

The `$JS.ACK` row is the subject a consumer acknowledges a message on. The `github_rate` row is the
daemon's publish of its GitHub API use, each minute ([Running
Legion](/legion/legion/running-legion/)), and no other notification subject; the notification
stream acknowledges each such message on `_INBOX.>`. Replies to the API requests come
back on `_INBOX.>`. The stored-message get (`STREAM.MSG.GET`) is how `legion state` reads each
consumer's oldest waiting message, whose time is the consumer's lag, and how the daemon confirms
its Dispatch consumer has nothing waiting before admission releases the roots it held for that
consumer to catch up; it only reads, one message at a time. A daemon whose user lacks it still
runs. NATS does not answer a request it refuses, so the daemon's state shows each consumer with
messages waiting as `unavailable: read the oldest waiting message: context deadline exceeded`, its
waiting count still shown and the other consumers unchanged; a reconcile reads the Dispatch
consumer as not idle and holds the roots its listing shows behind their log, the hold poller
releases them on the consumer's own count, and the daemon's log names the refused subject.

Once its consumers are open, the daemon also deletes at each start the consumers its earlier
releases made for its project and the running release no longer opens: today
`legion-go-<project>-dispatch-server`, which releases v13.19.0 to v19.29.3 opened on Dispatch's
`server.started` announcement. It sends one `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.<consumer>`
request for each name and nothing before it, and a delete answered "consumer not found" counts as
done. The table holds no consumer delete, since the delete names the project and
`core.DaemonPermissions()` takes none. So a `gcp:NatsHub` or `gcp:ClusteredNatsHub` user with
`daemon: true` is refused the delete at every start, and so is a daemon the NATS auth service
admits by its service token, which the service answers with the same set. A user of either hub
that should delete sets `permissions` in place of `daemon` (both hubs refuse a user that sets
both): the table's entries, and
`$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server` for its project.
A daemon whose user lacks the delete still starts. NATS does not answer the delete it refuses, so
the daemon waits two seconds for it, logs `NATS refused the daemon a permission` with the subject
at error and `intake: an earlier release's durable consumer's delete was not answered in time` at
warn, and leaves the consumer on the stream. The server logs a `Publish Violation` naming the
subject, which an `aws:NatsService`'s `auth-error` log filter counts into its `AuthErrors` metric.
A release that renames one of the daemon's consumers adds the old name to those deletes, so its
delete goes into the grant before that release reaches the daemon.

The consumer subjects end in `>`, so the grant reaches every consumer of `ENVOY_NOTIFICATIONS`,
not just the daemon's four: a holder of the daemon's seed can read, recreate with another filter,
and drain any consumer of the stream, every host's listener consumer and another project's daemon
consumers included, so only each daemon's own filter keeps another project's notices from it. It
can also create a push consumer whose delivery subject is any subject at
all, so it can send the stream's messages to subjects it may not publish to itself: role lanes,
other clients' inboxes, `agentstream.*.control`. Treat the daemon's seed as a credential of the
whole stream and of every subject a push consumer can deliver to. Its `_INBOX.>` subscription
also receives every reply any client on the server gets, key-value reads and watch updates
included, such as the listener's `envoy_roles` and `envoy_sessions` watchers.

When `envoy-infra:gcp:NatsHub` or `envoy-infra:gcp:ClusteredNatsHub` renders this user,
`daemon: true` selects `core.DaemonPermissions()`, the table without the earlier consumers'
delete, and `permissions` names the table's entries with that delete; a user sets one of the two.

The `$JS.API` subjects are chosen by the NATS client library, not by Legion's code: the same
consumers written against another client library ask for different ones. So a grant is proven by
running the daemon's consumers under exactly that grant, against a real server, and watching for a
refusal: create them all, restart onto them, have Dispatch and GitHub events, a wake report and a
stored notice acknowledged, and read their lag as `legion state` does. The daemon logs every
refusal at error as
`NATS refused the daemon a permission: its NATS user lacks that grant`, with the operation and the
subject. `packages/daemon/internal/daemon/nats_permissions_test.go` in the repository runs that
proof against the server images the hub runs, and `docs/kubernetes/configuration.md` says how the daemon's
credential is configured.

## Running the listener

The listener is `envoy-listener` in the `ghcr.io/cybermonklabs/legion/envoy` image. Pin it by digest and
verify it as [Running Dispatch](/legion/dispatch/running-dispatch/) shows.

It needs nats-server v2.15.0 or later, and the hub this repository deploys runs v2.15.4. An
earlier server loses a message it is pushing to the listener's durable consumer as that
consumer's only subscriber goes, as at a restart or a cut connection: it miscounts that push and
drops the message at the ack wait, with no redelivery, so a session never receives it.

| Setting | What it is |
| --- | --- |
| `ENVOY_MACHINE_ID` | Required. Names this listener; its durable consumer is `listener-<machine id>`. A space in the id is a hyphen in the name, and a `.`, `*`, `>`, `/` or `\` is `%` and two hex digits, so `host.example.internal` names `listener-host%2Eexample%2Einternal`. The listener refuses to start with an id that holds `%`, since that id can name another machine's durable. |
| `ENVOY_INSTANCE_ID` | Names this process among the listeners that run for one machine id. Every JSON line the listener writes carries it as `instance`, beside `machine_id`, and the listener's main NATS client is named `envoy-listener <instance>`. Unset or empty, the listener takes the host name, which in Kubernetes is the pod's name, and refuses to start when the host name is empty or cannot be read. |
| `NATS_URLS` | Required. Comma-separated NATS addresses, such as `nats://<nats-host>:4222`. A URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`. |
| `NATS_NKEY_SEED_FILE` | The NATS user to connect as, as a file holding its seed. |
| `ENVOY_ALLOW_REMOTE_NATS` | Set to `1` when NATS runs on another machine; otherwise the listener refuses it. |
| `ENVOY_NATS_SOCKS5_PROXY` | A SOCKS5 proxy, as `host:port` (for example `127.0.0.1:1055`), that every NATS connection goes through, each server's host name handed to the proxy unresolved. Needs `ENVOY_ALLOW_REMOTE_NATS=1`, since the proxy decides which server a connection reaches. |
| `ENVOY_LISTEN_HOST`, `PORT` | Where to listen. Defaults: `127.0.0.1` and `9020`. |
| `ENVOY_PROXY_PORT` | An optional second port for a trusted TCP proxy. This port requires a PROXY protocol v1 or v2 TCP header and uses the peer address from that header. Only trusted proxies may reach it. The main port does not read PROXY headers. Both ports use the same authentication. |
| `ENVOY_TRUSTED_PROXY_RANGES` | The proxies whose `X-Forwarded-For` the listener reads its caller from, such as an internal Application Load Balancer's proxy-only subnet: comma-separated CIDRs, IPv4 or IPv6, each written as the network it names and none `/0`; an entry refused, an IPv4-mapped IPv6 prefix among them, refuses startup, naming its position. From a peer in them, the caller is the entry second to last of the one `X-Forwarded-For` line, the client the proxy appended, an IPv6 client by its /64; every entry left of it is the client's own text and chooses nothing. That address is the caller record's `peer` and the broker token check's per-address bucket. A request from such a peer without that line is answered `400`, and one without a broker token that verifies (no credential, the `ENVOY_API_TOKEN` bearer, an identity token, or a broker token the broker refuses) `401`, counted in `envoy_listener_proxy_refusals_total` by route and logged with its forwarded caller: every machine that reaches the proxy reaches the listener through it. A body-less request from such a peer that a route answers `503` gets its DPoP proof back, so the balancer's one retry of it is served. A peer outside the ranges is served as before. Unset, a listener that is no edge trusts no proxy, and every caller is its connection's address; an edge listener (`ENVOY_EDGE_PROJECTS`) trusts Google's front ends whether this is set or not. |
| `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION` | Set to `1` for old daemons that do not include `source_session` in role publishes. If the role has no live holder, the listener can keep the publish for one hour. For these publishes, the listener hands the message to a stopped role's daemon only if the publish explicitly requests a handoff. The default behavior stays unchanged. |
| `ENVOY_API_TOKEN` | The bearer token `/v1` callers must send. |
| `ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE` | Also accept Kubernetes service-account tokens from that issuer for that audience. Set both or neither. The listener reads the issuer's discovery document in the background and when such a token needs it, never before it starts: while the issuer cannot be read, the listener serves everything else and answers such a token `503` with `Retry-After`, so its caller tries again. A listener started then still becomes ready, so watch `/healthz`'s `oidc` field or the `envoy_listener_oidc_issuer_discovered{issuer="cluster"}` gauge, which read `false` and `0` until the issuer is read. |
| `ENVOY_OIDC_ACCOUNTS` | The service accounts whose tokens the OIDC pair admits, as `system:serviceaccount:<namespace>:<name>` subjects separated by commas or spaces. Unset or empty, every account the issuer signs for is admitted; a value that names no account, only spaces or commas, refuses startup, and so does a stray comma that leaves an entry empty. Any pod of a cluster can get a token for any audience, so set it on a listener that takes no shared token. |
| `ENVOY_OIDC_GOOGLE_AUDIENCE`, `ENVOY_OIDC_GOOGLE_ACCOUNTS` | Also accept a Google identity token that Google signed for that audience, for a caller that runs on Google Cloud and holds no Kubernetes token, such as a Cloud Run service. The accounts are service account addresses separated by commas or spaces; the token must name one of them, with its address verified, so the caller asks its metadata server for the token with `format=full`. Set both or neither. Google's discovery document is read as the issuer's above: while it cannot be read, such a token is answered `503` and the listener serves everything else, and `/healthz`'s `google` field and the gauge's `issuer="google"` series report it. |
| `ENVOY_DISPATCH_PRINCIPAL` | Dispatch's own account: a `system:serviceaccount:<namespace>:<name>` subject the OIDC pair admits, or a Google service account address the Google pair admits. A listener Dispatch sends through must name it, and Dispatch must present its own identity to that listener (`ENVOY_ACCOUNT_TOKEN_FILE`, or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` on Google Cloud), or Dispatch sends no direct message through the listener's send route: every Dispatch send carries the source `dispatch`, which `/v1/messages/send` takes only from a request whose token proves this account. A message to a session that no store of the listener knows still goes, since Dispatch publishes it on the session's subject itself (`queueForUnknownSession`). Other callers that send source `dispatch` get `403` naming `source`, as do all callers while this value is unset. Only a request whose token proves this account may carry `role` (on a send), `dispatch_post` (on a publish) or `keep_for` (on either); a Legion daemon's own broker token may also carry `keep_for` on a role publish, which makes no publish Dispatch's own. Other callers that send one of these fields get `403`, as do all callers but that daemon's token while this value is unset. If the role moved to another live holder, the listener keeps the message for that holder and answers `202` with `kept`. If the role has no live holder, no Legion daemon takes the send, and the send names neither a `source_session` nor a keep time (`keep_for`), the listener keeps nothing and answers `404` with `role_not_kept`. The publish route's `404` omits the code. If the send names a `source_session` or a keep time, the listener keeps it and answers `202`. The start log's `listener role marks:` line names this account as the one caller whose send may carry `role` and source `dispatch`, or no caller while this value is unset. A value no configured identity pair can prove prevents startup. |
| `ENVOY_ALLOWED_HOSTS` | Comma-separated host names or addresses, with no port, that a listener with no bearer serves `/v1` to besides loopback. Set it to each name clients reach such a listener by, such as a forward to it. |
| `ENVOY_PROOF_ORIGINS` | Comma-separated origins the listener is reached at beside `ENVOY_PUBLIC_URL`, such as a second name while its callers move to it: a broker token's DPoP proof may name any of them, or `ENVOY_PUBLIC_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming it. It is one of the broker-token settings, so it refuses startup without `ENVOY_AGENT_SECRETS_URL`. |
| `ENVOY_NATS_REPLICAS` | The deployment's replica count, a whole number from 1 to 5; default `1`. The shared listener creates the `ENVOY_NOTIFICATIONS` stream with this many copies, and so each bucket it opens that it keeps no copy of (`legion_agents`, and `envoy_dpop_proofs` on a listener that takes broker tokens). No listener creates a bucket it copies (`envoy_interests`, `envoy_roles`, `envoy_sessions`, `envoy_known_sessions` and `envoy_ci_state`): `envoy-infra buckets create` makes those, with this many copies when the variable is set for it or `--replicas` says so. The shared listener raises the stream and every bucket it opens, the copied ones included, when it finds fewer copies, at start and every 30 seconds after ([Keeping the stream](#keeping-the-stream)). More than 1 needs a clustered NATS: a single server refuses it, and the listener then exits at start with an error naming the variable. Any other value refuses startup. Give every shared listener and each `envoy-infra buckets create` the same value. Dispatch reads it only for its webhook redelivery bucket. |
| `ENVOY_STREAM_MAX_BYTES` | The `ENVOY_NOTIFICATIONS` stream's size limit, a positive whole number of bytes. At the limit, the stream refuses every new message and keeps earlier messages until they reach their age limit. The listener answers a refused GitHub webhook `503`; Dispatch's redelivery sweep retries on doubling backoff until GitHub records the delivery or 72 hours have passed since its first failed attempt. Dispatch's outbox retries its event, and agent sends get `stream ENVOY_NOTIFICATIONS is full`. Size the limit above what the stream takes in 72 hours at its busiest, with room to spare. Unset, the listener creates the stream without a limit and preserves any configured limit. Set, it raises a smaller limit at start and every 30 seconds; it never lowers one. A limit larger than the server can reserve makes the listener exit at startup with an error naming the variable. Give every shared listener the same value. Dispatch does not read it. See [Keeping the stream](#keeping-the-stream). |
| `ENVOY_NOTIFICATIONS_RETENTION` | `limits` (default) leaves deployed retention unchanged. `interest` switches only after the session listener's retention durable (`keep-to-max-age-g<stream generation>`) covers every notification subject, so notifications survive without an active consumer. Any other value refuses startup. Enable `interest` only after every consumer runs a build that supports it. Set it on the session listener; the listener beside Dispatch makes no retention change. Enable it in production only after the pinned NATS build passes the production-shaped load test with consumer deletes, restart, leader change and the switch itself. On nats-server 2.15.4, a consumer delete held every publish for up to 16 seconds, a restart or leader change was still unhealthy after about 30 minutes, and the switch checked the stream against every consumer. For rollback, remove `interest` from all listeners, change the stream to limits retention, then roll back the binary; keep the durable. See [Keeping the stream](#keeping-the-stream). |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | How many messages one agent session may send through this listener in a minute, sends and publishes together: a whole number from 0 to 60000. Unset, blank or `0` sets no limit. A message past the limit is answered `429` with a sentence that says when the session can send it again ([The sender limit](#the-sender-limit)). Any other value refuses startup with an error that names the variable. |
| `ENVOY_SENDER_MESSAGE_BURST` | How many of those messages one session may send at once: a whole number of 1 or more. Unset, it equals the rate. Set with no rate, or with a rate of `0`, it refuses startup, and so does any other value. |
| `ENVOY_CONSUMER_NAMES` | How the listener names its session consumers and its own durable: `fixed`, the default and the value when unset, keeps `s-<session id>` and `listener-<machine id>`; `fresh` gives each creation a new name, which a selection record in the `envoy_session_consumers` bucket names, and refuses every consumer call until that bucket, its sentinel and the cutover's marker exist. `/healthz` reports it as `consumer_names`. Any other value refuses startup. The listener beside Dispatch, which connects as Dispatch's NATS user, stays `fixed` until that user's grant reads the bucket (Dispatch's fresh-names change adds the read): run `fresh` before that and its start's durable check is refused and it exits; and run the session consumers' convert before that, and its refused read of the marker counts as no marker, so it creates its converted `listener-<machine id>` again. |
| `ENVOY_LISTENER_ROLE` | `host` for a host's listener, which connects as the NATS user that host's sessions share; unset otherwise. Such a listener runs fixed names for good and reads no cutover marker, and refuses `ENVOY_CONSUMER_NAMES=fresh`. That user may not create or change a stream, so such a listener reads `ENVOY_NOTIFICATIONS` at its start and ends naming it when the server holds none; a listener of a user of its own makes it. It also refuses `ENVOY_SESSION_MAX_AGE` and adopts the age the session bucket carries. Any other value refuses startup. |
| `ENVOY_SESSION_LIVE_WINDOW` | How long after its last registration a session reads `live`, as a Go duration; default `5m`. Past it the session reads `unresponsive`, which is not dead ([Live, unresponsive, gone](#live-unresponsive-gone)). It is also how long a role claim stands renewed after its holder's last registration: a claim renewed inside it is kept, and the process that holds it keeps the role. Dispatch's server reads it too and judges a role route's holder by it, so give every listener of a deployment and Dispatch the same value. |
| `ENVOY_SESSION_GONE_HORIZON` | How long after its last registration a session reads `unresponsive` before it reads `gone`, as a Go duration; default `1h`. The role claim reaper releases a claim only once its holder's session is `gone`, and then only when nobody renewed that claim inside the live window; the one claim it releases while its holder's session still answers is one a hand-back marked. An unsubscribe, a deregistration and an edge listener's registration release a claim as well ([Live, unresponsive, gone](#live-unresponsive-gone)). Keep it below the session bucket's maximum age (`ENVOY_SESSION_MAX_AGE`), or a record the bucket expires first reads `gone` before the horizon. A listener whose bucket's age is at or below the horizon logs a warning at its start. Dispatch's server reads it too and judges a role route's holder by it, so give every listener of a deployment and Dispatch the same value: a horizon only the listener carries has Dispatch count an event sent to a holder the listener still calls `unresponsive`, with nothing sent ([Live, unresponsive, gone](#live-unresponsive-gone)). |
| `ENVOY_SESSION_REAP_INTERVAL` | How often the session reaper deletes the records of `gone` sessions, and settles the session bucket's maximum age, as a Go duration; default `1m`. |
| `ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL` | The interval of the listener's consumer sweep, as a Go duration; default `5m`. A session that deregisters has its consumer deleted with its registration, and a session whose record the session reaper deletes has its consumer's delete tried with that record. One that simply ended — its pane closed, its box rebooted — and whose record the bucket's `ENVOY_SESSION_MAX_AGE` dropped first deregisters nothing, so this sweep is what frees the slot it holds: its first attempt at that consumer comes at the first interval after the cache finds the record lapsed, by its deadline or absent from a completed read ([Messages a session missed](#messages-a-session-missed)). In the fixed naming mode a pass lists the stream's consumers only after such a lapse, or after a pass that could not finish; a pass over an untrusted copy arms the next trusted pass even if no cause stood. An unchanged refill arms nothing. In that mode the first pass after a listener task gains its machine's durable binding reads the list that gain made, so a fleet whose sessions all live and whose copies stay trusted costs no list after it. In the fresh naming mode every trusted pass makes its own list, after the binding's list has arrived, to end replay mode and delete retired consumer names. A pass deletes at most 256 consumers, each checked against the `envoy_sessions` bucket before it goes, and runs only on a shared listener's task that holds its machine's durable binding, over a copy of the sessions it can trust; the rest, and those a leader read that did not answer or a refused grant left, wait for a later pass. A consumer whose delete failed is tried again by its name at the next interval, with no list, on every listener; an edge listener runs that retry and no pass. |
| `ENVOY_ROLE_CLAIM_REAP_INTERVAL` | How often the role claim reaper looks for role claims nobody has renewed inside the live window whose holder is `gone`, or which a hand-back marked, and releases them, as a Go duration; default `5m`. Besides the reaper, only an unsubscribe, a deregistration and an edge listener's registration release a claim ([Live, unresponsive, gone](#live-unresponsive-gone)), and the reaper keeps a claim its holder still renews whatever that holder's session record says. While `ENVOY_SESSION_MAX_AGE` is below `ENVOY_SESSION_GONE_HORIZON`, keep it at or above that age: a record the bucket expires reads `gone` before the horizon, so a shorter period takes a merely stalled holder's role that much sooner. Once the maximum age covers the horizon no record goes early, and the period only says how long past the horizon a `gone` holder keeps its role: keep it well inside the horizon instead. |
| `ENVOY_SESSION_MAX_AGE` | The `envoy_sessions` bucket's `MaxAge`, as a Go duration: how long a registration record survives in NATS. No listener creates the bucket: `envoy-infra buckets create` makes it from its topology row, at this setting's age where it is set for the create and otherwise at `2h`, an hour past the default gone horizon ([Running Envoy on one machine](#running-envoy-on-one-machine)). Set, the listener applies this age to the bucket at its start and on every pass of its session reaper; unset, it leaves the bucket's age as it is. A bucket an older build created keeps its `5m` until this setting raises it. A listener whose bucket's age is at or below `ENVOY_SESSION_GONE_HORIZON` logs a warning at its start that names both values. `/healthz` reports the age in use as `session_max_age` and the gone horizon as `session_gone_horizon`. |
| `ENVOY_WEBHOOKS` | Which webhook routes to mount, for example `github,slack`. With `github` the listener publishes GitHub's lane (`notifications.github.>`). Two kinds of NATS user may publish on it directly: on a NATS whose users envoy-infra renders, a `listenerMachineId` user with `githubWebhook: true`; on a hub whose NATS auth service admits the listener, a `webhook-listener` entry of `BROKER_NATS_SERVICES`. Under any other user those publishes are refused. No session can have a message stored under that lane by a stream's subject transform either: neither a host user that it shares with the host's listener nor a session the auth service admits holds a stream's create or update. |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | Required with `github`: the webhook secret. |
| `ENVOY_REVIEWER_APP_ID` | The former name of `ENVOY_VERDICT_APP_ID`, read only while that is unset or blank. A value of it that is not a GitHub App id is logged at WARN and matches no App. |
| `ENVOY_VERDICT_APP_ID` | Required with `github`, unless the former `ENVOY_REVIEWER_APP_ID` is set: the id of the GitHub App that writes `legion-verdict`. The listener records a `tester` or `architect` check run only from that App, and no `legion-verdict` run from any App. It leaves the App's own check suites out of the CI record in every action, and logs `ci: left out the verdict App's own check suite` or `ci: left out the verdict App's own legion-verdict run` for each of the App's own, so a head settles beside the suite GitHub makes the App on each push, and the daemon's own verdict wakes no role. A value that is not a whole number above 0 with no leading zero refuses startup. Give Dispatch the same value as `DISPATCH_VERDICT_APP_ID` so both programs accept `tester` and `architect` check runs from the same App. |
| `ENVOY_MERGE_WINDOW_APP_ID` | Read with `github`: Dispatch's numeric GitHub App id, the App that posts the merge window's runs. Only the listener marks a run, and only when its name is `merge-window` and this App posted it; Dispatch's CI reconcile marks no run and keeps this App's `merge-window` runs out of a record's runs by App (`checks_by_app`). A marked run takes no claim away. On a settled head it re-arms the record, and the listener settles the head again, naming the run. Unset or blank, the listener marks no run. A record's newest run of the name keeps the mark it holds at every write of the same `CheckRunID`, including an absent mark; an older run the record keeps beside it takes the mark from any copy that carries one. A malformed nonempty value refuses startup: use a positive whole number with no leading zero. Give it Dispatch's `DISPATCH_APP_ID`. |
| `ENVOY_MERGE_BOT_APP_ID` | Read with `github`: the numeric id of the GitHub App that posts the merge bot's `merge-bot` runs. Only the listener marks a run as the merge bot's own, and only when its name is `merge-bot` and this App posted it; the record keeps the mark as `merge_bot`, and the listener logs `merge bot run marked` with the head and the run id. Dispatch's CI reconcile marks no run and keeps the `merge-bot` runs of App 5341240, the App it posts them from, out of a record's runs by App (`checks_by_app`). The run passes only after the head's group passed, so a marked run re-arms nothing: it takes no claim away and settles no settled head again. Unset or blank, the listener marks no run. A record's newest run of the name keeps the mark it holds at every write of the same `CheckRunID`, including an absent mark; an older run the record keeps beside it takes the mark from any copy that carries one. A malformed nonempty value refuses startup: use a positive whole number with no leading zero. A listener or Dispatch replica of an earlier release drops `merge_bot`, after which the run re-arms a settled head as an ordinary run: set it in an apply of its own, after every listener and Dispatch replica runs the release that keeps the mark, and unset it before rolling either below that release. |
| `ENVOY_GITHUB_MENTION_TRIGGER` | The mention that publishes a `.mention` event. Defaults to `@legion`. |
| `ENVOY_CI_LANE` | Read with `github`: `on` stores each GitHub `workflow_job` delivery, of every action (`queued`, `waiting`, `in_progress`, `completed`), on the CI lane, `notifications.ci.<owner>.<repo>.workflow_job`, and each `workflow_run` delivery, of every action (`requested`, `in_progress`, `completed`) and whether or not it names a pull request, on `notifications.ci.<owner>.<repo>.workflow_run`, in the stream `ENVOY_CI_EVENTS`, keyed on GitHub's delivery GUID, so a redelivery within 2 minutes leaves one message. A run is stored after its `notifications.github` envelopes, which are as they are with the switch unset, so a failure of the CI lane holds back none of them, and GitHub's redelivery republishes them as duplicates the notification stream drops. A delivery whose body holds no `workflow_job` or `workflow_run` object, as its `X-GitHub-Event` names, is answered `422` and not stored, since the signature does not cover that header. The webhook listener alone publishes there: every other listener's NATS user is denied the lane, and Dispatch's user, whose grant still holds it, publishes nothing there. At start the listener creates `ENVOY_CI_EVENTS` and ClickHouse's durable `clickhouse-ci` exactly as their topology row declares them when the hub lacks them; a hub that holds either keeps it as it is, and the listener logs each way it differs from the row. The durable has no replica count of its own and keeps as many copies as the stream, so a held stream of fewer copies still takes it. A refused read or create ends the start, naming the refused call; one that draws no answer, or the answer "temporarily unavailable" or "no suitable peers", as while the stream has no leader or a hub server restarts, is tried again until the start's 36 s hang guard passes. The row has three replicas, so use it only on a hub of three or more servers. A delivery whose publish the stream does not confirm is answered `503` so GitHub can redeliver it. An envelope past the hub's maximum payload is stored as a marker whose payload holds `body_omitted` and names the event, delivery, repository, job or run, its run's attempt and head commit without the body; a reader skips a marker or reads that job or run from GitHub. `envoy_webhook_ci_lane_total` counts each delivery by `event`, `action` and `result`. Unset or blank, the listener stores no `workflow_job`, publishes `workflow_run` on GitHub's lane alone and makes no call on the stream or its durable. Any other value refuses startup. |
| `ENVOY_SLACK_SIGNING_SECRET` | Required with `slack`: the Slack app's signing secret. |
| `ENVOY_WEBHOOK_BODY_BUDGET` | The bytes of webhook body the listener holds at once across every webhook route; default 64 MiB. A delivery that finds no room within its route's short wait is answered `503` with `Retry-After: 1`. |

A listener on anything but loopback refuses to start without `ENVOY_API_TOKEN`, the OIDC pair, the
Google pair or the broker-token settings, unless `ENVOY_API_ALLOW_UNAUTHENTICATED=1` says that
something else fences its port, as the clustered hub's NetworkPolicy fences its listener's port.
Such a listener whose only credential is the broker token and that has no flag requires a broker
token: it serves no `/v1` request that presents no broker token it verifies, whatever its
`Authorization` header or `Host`; such a request gets `401`, or `415` first where its body is not
JSON. With the flag it serves those requests, counted as `none`.
A listener that requires no credential serves `/v1` only to a request whose `Host` is `localhost`,
a loopback address or a name in `ENVOY_ALLOWED_HOSTS`, and answers any other `Host` with a JSON
`421`, so a page that rebinds its own name to the listener's address cannot use the API.
Keep the API private: only `/webhook/...` needs to be reachable from GitHub and Slack.

The Google identity-token branch accepts both `https://accounts.google.com` and
`accounts.google.com` as Google's issuer, including when the projected-token verifier is also
configured. Both spellings require a listed, verified account address; addresses are compared
without case.

`/metrics` counts every `/v1` request the listener admits in `envoy_listener_requests_total`, by
`credential` — `shared_token`, `none` (a listener with no bearer, which admits a request with no
credential), `none_broker_token` (that listener, taking no broker token, admitting a request that
presents one, unverified), `oidc`, `google` or `broker` — and by `path`, the route that served it.
A request admitted on the shared token, with no credential or on an unverified broker token also
logs a warning, at most once a minute for each credential and caller address, naming the route,
the caller's address and its `user_agent`, and how many admissions from that address it held back
since its last line, so every caller that still uses one of them can be found and moved to a
credential the listener verifies. What an address held after its last line is reported in one more
line, marked `idle`, and the address is then forgotten. That line is written only when a new
warning line from any caller arrives at least two minutes after the address's last line and at
least a minute after the listener last looked for quiet addresses: two to three minutes after it
while other callers' lines keep arriving, and not before the next new line while none does.
A listener that requires a broker token counts each request it refuses for want of one from a peer
outside `ENVOY_TRUSTED_PROXY_RANGES` in `envoy_listener_direct_refusals_total`, by `path`, and
names its caller in the same way, once a minute, as `listener: request refused without a broker
token`; a refusal through a trusted proxy is counted in `envoy_listener_proxy_refusals_total`.

`envoy_store_full_refusals_total` counts each write of the listener that a full store refused, once,
by `store`, the store's stream as the hub's stream series name it (`ENVOY_NOTIFICATIONS`, or
`KV_<bucket>` for a bucket), and by `method`, the write it refused: `publish`, `window_publish`
and `window_request` for a stream, and `put`, `create`, `update`, `delete` and `purge` for a
bucket. Each store the topology declares has a series at 0 for each of its methods from the
listener's start, so the first refusal is an increase. The listener's bus client counts it where it
reads the server's refusal as a full store, so every route and every write of the listener's own
is counted, and no delivery and no other refusal is. A route answers the refusal 503 with
`Retry-After: 1` and an error that opens `envoy: the message bus refused the message because its
stream is full`, a bucket's refusal as well as the notification stream's.

A listener that takes broker tokens also exports `envoy_listener_broker_token_live_peak`, the
most distinct tokens whose introspection answers were live at once since it started, counted
whether or not its answer cache had room for them, and `envoy_listener_broker_token_cache_capacity`,
the answers that cache holds at most (44,000). The capacity must stay at least twice the peak.
Neither has a sample before the listener's NATS connection opens the spent-proof bucket. A
listener answer is kept until the moment the listener sent its introspection, on its own clock,
plus the answer's `valid_for`, at most eight seconds.

Raising a bucket to `ENVOY_NATS_REPLICAS` copies is an update of the bucket's stream, so the
listener's NATS user needs `$JS.API.STREAM.UPDATE.KV_<bucket>` for each of its buckets beside the
info and create it already holds; the `envoy-infra` grant for a listener includes it. Under a grant
without it, a start that finds a bucket with fewer copies waits 10 seconds and exits with an error
naming the bucket and the variable:
`raise KV_envoy_interests: ENVOY_NATS_REPLICAS=3: context deadline exceeded`.

### Keeping the stream

Shared listeners alone create and reconcile `ENVOY_NOTIFICATIONS` in a deployment.
Set `ENVOY_NATS_REPLICAS` and `ENVOY_STREAM_MAX_BYTES` alike on every shared listener.
A start never writes fewer copies or a smaller limit than it found.
But JetStream's stream update has no compare-and-swap: a concurrent start can write back old subjects, copies, limit, retention or metadata it read before another start's update.

A shared listener runs a keeper that reads the stream every 30 seconds and puts back copies below its `ENVOY_NATS_REPLICAS`, a limit below its
`ENVOY_STREAM_MAX_BYTES` or none (when set), a consumer cap below the 24000 its binary carries, a
missing `envoy_stream_id`, and the 72-hour age and duplicate window and the discard policy (the
same in every release), and adds back each subject its own build carries that the stream lacks,
unless it overlaps a subject the stream has or is a role lane. It logs a WARN line
`envoy nats keeper restored the stream` with, for example,
`restored="replicas 1 -> 3, max_bytes -1 -> 2000000, max_consumers 1000 -> 24000, envoy_stream_id added as <id>, subjects added notifications.legion.>"`.
It never lowers the copies, the limit or the cap, so raising the limit of a full stream with
`nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>` takes effect at once and stays. It only
adds subjects and never removes or replaces one, so two releases with different subject
lists do not switch the stream back and forth, and a subject a concurrent write dropped comes
back within 30 seconds from the keeper of the release that carries it. A stream that still
carries a role-lane subject is left to a start, which moves the role lanes off. It also raises
the buckets its listener opens back to `ENVOY_NATS_REPLICAS` (`envoy nats keeper raised a bucket`,
with `replicas="1 -> 3"`). A pass that fails logs `envoy nats keeper could not restore the stream`
or `envoy nats keeper could not raise a bucket` and is tried again 30 seconds later; it never
stops the program. A bucket the program's NATS user may not read or update under its grant, such
as `envoy_known_sessions` on a hub whose users' render predates its grant, is the exception: the
keeper logs the refusal once at WARN, `envoy nats keeper may not raise a bucket under its grant;
it asks again after the backoff`, with the refused request in `error` and
`probe_again_in="10m0s"`, and asks about that bucket once every ten minutes rather than every
pass, so neither the hub nor the program logs a permissions violation for it every 30 seconds. A
refusal of the other request, the update after the read or the read after the update, is logged
again. When the server answers the refused request itself, with an error too, the keeper logs
`envoy nats keeper's grant now covers a bucket the server refused it`, then that error's
`envoy nats keeper could not raise a bucket` if it was one, unless the answer is that the bucket
is not there; a read that finds the bucket at its copies sends no update and so says nothing of a
refused one. An ask that fails for another reason logs `envoy nats keeper could not raise a
bucket` as usual.

The session listener's keeper also holds the stream's retention durable, `keep-to-max-age-g<stream
generation>` ([`ENVOY_NOTIFICATIONS_RETENTION`](#running-the-listener)): each pass first reads it
and creates it when it is missing, before it writes the stream, and with `interest` set switches
the stream to interest retention once it exists (`envoy nats stream retention switched; the
retention durable keeps every non-CI message to the stream's age`, once). When the session listener
takes the durable on at its start, it also deletes each lower generation's retention durable that
its own covers (`envoy nats older retention durable deleted`) and leaves one that keeps more
(`envoy nats older retention durable left in place: it keeps subjects this generation's does not`,
WARN); a keeper pass deletes none. A stream subject, GitHub's `ci` kind aside, that neither this
durable nor a lower one still on the stream covers leaves the stream as it is (`envoy nats stream
retention not switched: no retention durable covers these subjects of the stream`, WARN, once).
A durable of this build's name with other settings is left as it is and blocks the switch (`envoy
nats retention durable differs from this build; the stream's retention is left as it is`, ERROR,
once). A grant that refuses the durable is logged (`envoy nats
stream retention left as it is: this user's grant does not reach its retention durable; it asks
again after the backoff`) and asked again after ten minutes. A failed step logs one of `envoy nats
retention durable not created before the stream's ensure`, `envoy nats retention durable not
created before the keeper's stream pass`, `envoy nats stream not ensured once its retention
durable was taken on; the keeper and the next reconnect try again` or `envoy nats stream retention
not switched; the keeper tries again`, all WARN. A listener that has not created this generation's
durable, the listener beside Dispatch among them, leaves an interest stream that a lower generation
stamped as it is (`envoy nats stream runs interest retention at a lower generation and this client
has not created its generation's retention durable, so it leaves the stream as it is`), so no
subject arrives before a durable covers it.

Dispatch and edge listeners do not reconcile the notification stream.

The consumer cap is the one of these the binary carries rather than reads from a setting: 24000,
the most session consumers the stream holds at once. What keeps the count under it is not the cap
but the deletes: a session's consumer goes with its deregistration or with its record at the
session reaper's pass, and the listener's sweep makes its first attempt at the consumer of every
other session that reads `gone` at its first `ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL` after the
cache finds the record lapsed, by its deadline or absent from a completed read of the bucket.
A pass deletes at most 256 consumers. A copy of the sessions not to be trusted arms the next
trusted pass even with no prior cause; the cap, a leader read that did not answer or a refused grant
leaves the rest to later passes. A failed delete is tried again by name at the next interval. So
what the stream carries is the live sessions, those that ended without deregistering within about
the last `ENVOY_SESSION_GONE_HORIZON` and one sweep interval, those a pass left to a later one, and
whatever a long-running hub still holds from before that sweep, which drains 256 a pass. What a
stream whose cap reads
`-1` or `0` means is the NATS
server's: from nats-server 2.15 the server caps such a stream at its own default of 1000, and
every server before that leaves it with no limit at all. So a start and the keeper raise a `-1`
or `0` to 24000 only on 2.15 or later, where that 1000 is the limit sessions run into, and leave
it as it is on an older server, which has no such limit to fix; a cap that is already a positive
number below 24000 is raised on every server. The keeper reads the server's version on each pass,
so a stream left as it is has its cap written at the first pass after the server is upgraded to
2.15. That rule assumes a server configured as the hub's is: the 1000 is the NATS server's own
server-wide default, `default_max_consumers`, and nothing in the listener checks it. A server
started with `jetstream { limits { default_max_consumers: <n> } }` puts that number in place of
the 1000; at `-1`, or at a number above 24000, a stream with no cap allows more consumers than
this binary's cap, so a start and the keeper lower it to 24000 rather than raise it. An account
holding its own positive `max_consumers` applies it to every stream of the account: above 24000
it is lowered the same way, and below 24000 the server refuses any stream whose cap is above the
account's, so the listener's create and its raise are both refused. An account `max_consumers`
of `-1` counts as not set and changes nothing. No deployment described here sets either: the
hub's `nats.conf` carries `max_file_store`, `max_memory_store` and `store_dir` and no `accounts`
block. An operator who sets one of them and wants a larger limit sets it on the stream instead,
with `nats stream edit ENVOY_NOTIFICATIONS --max-consumers=<n>` above 24000 and within any
account limit, which a start and the keeper leave as it is. Setting the cap on a stream the
server already holds needs nats-server v2.12.5 or later: every server before it refuses an
update that changes `MaxConsumers` with
`nats: stream configuration update can not change MaxConsumers` (measured on v2.10.29, v2.11.0 and
v2.12.0). That stops the listener's start with an error naming `max_consumers` and that version.
A create carries the cap on
every version, and a stream already at the cap needs no change. So a deployment whose NATS is
older than v2.12.5 and whose stream holds a positive cap below 24000 upgrades the NATS server
first, keeping its store, and the next listener start sets the cap; a deployment whose stream
carries no cap is refused nothing and takes the cap at the first start or pass after its server
reaches 2.15.

During a rollout with mixed settings the stream can therefore sit below the setting for up to 30
seconds after the last start. To lower the copies, or to lower or remove the limit, change the
setting in every program first, then run `nats stream edit <stream> --replicas=<n>` or
`nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>` (`-1` for none); otherwise the next pass
puts it back. Lowering the cap
(`nats stream edit ENVOY_NOTIFICATIONS --max-consumers=<n>`, which also needs nats-server v2.12.5
or later) needs every program's binary carrying the lower cap first, for the same reason.

nats-server v2.15.1 keeps no id of a message the full stream refused, so a retry under that id is
refused the same way while the stream is full and stored once it has room, with no operator step.

A send, a topic publish or a role send that the stream answers as a duplicate of another
request's copy, a repeat under the same idempotency key, is answered `200` with `duplicate: true`
and an answer read from that stored copy. When the listener cannot read that copy back, the
answer is `503` with `Retry-After: 1` and the body `envoy: the stream already knows this message's
id, and no stored copy of it was read: …`, and the same request again gets the copy once it can
be read. The stored copy is answered whole, its `event_id` included, to its own request and to
its own sender: the same `source` and the `source_session` the copy names and, where the request
presents a secrets-broker token, the session the token proves. A copy that names no session is
whole only to its own request, since no caller can prove it owns it. Anyone else repeating the key
gets nothing the other sender wrote. A request that sends the header `Envoy-Reads: key-taken`
learns only that the key is taken: the copy's `event_id`, its times, its topic, its dedupe key and
the reply it asks for. Any other request gets the envelope the listener built for it, with
`duplicate: true`, as every repeat got before this answer existed, so a client of an earlier
release still reads it. The TypeScript clients (`envoy-client`, and the `pi-envoy` and
`claude-envoy` tools through it) send the header on a send or a publish that names its session,
and report the shorter answer as not delivered, naming the copy's `event_id`. Dispatch sends it
and records the answer as a duplicate. The Legion daemon reads only the status.

### The sender limit

`ENVOY_SENDER_MESSAGES_PER_MINUTE` and `ENVOY_SENDER_MESSAGE_BURST` limit how many messages one
agent session sends through a listener, on `/v1/messages/send` and `/v1/messages/publish`
together. The listener keeps one count for each sending session. The count starts at the burst and
gains one message every 60 seconds divided by the rate, up to the burst. The listener reads the
count after the request's own checks and before it reads a session, finds a role's holder,
reports a wake or stores the message. At 0 it refuses the message. The message is then not
stored, is not kept for a later holder of a role and reaches no session, and no wake is reported
for it.

The refusal is HTTP `429`. `Retry-After` gives the whole seconds, rounded up and at least 1, until
the count holds one message again. The JSON body holds `reason: "sender_rate_limited"`,
`retry_after_seconds` (the same seconds), `messages_per_minute`, `burst`, and an `error` that is
this sentence with the values filled in:

```text
Your sending is rate limited. This message was not sent. This listener lets one session send <rate> messages a minute and <burst> at once. You can send it again after <seconds> seconds.
```

Where a value in the sentence is 1, its noun is singular: `1 message a minute`, `after 1 second`.

Each client shows the agent that sentence: the Oh My Pi tools `envoy_send` and `envoy_publish`
and the Claude Code tools return it as the tool's error, and `envoy-send` prints it and exits 1.
No client sends the refused message again by itself. The one exception is the stall notice that
Legion's Oh My Pi plugin sends for a stuck tool call: it waits the seconds the refusal names and
sends the same notice again, at most 3 times. The request's log line has the outcome
`sender_rate_limited` and the field `sender`, which names the session the limit counted. The line
of each message that cost its sender one has that field too, and no other line has it.

The sender is the session that a secrets-broker token proves, else the request's `source_session`.
The listener counts only a message whose `source` is `agent` or absent and that has a sender. It
does not count a message with another source, such as Dispatch's (`dispatch`) or Envoy's own
(`envoy`). It does not count a message with no sender either, which is how the Legion daemon sends
its notices.

A secrets-broker token names the session that the listener counts. A caller that presents one
and names another session in the body gets `403`. A caller that the listener admits on a bearer, or
with no credential where `/v1` is open, names the sender itself in `source_session`. Such a caller
can send under another session's id and spend that session's count, which then takes up to
`burst × 60 ÷ rate` seconds to fill again. That caller can already send messages as that session.

A token does not make a message with another `source` count. The agents' own Envoy tools send
the source `agent` and give the agent no argument for it, so the limit counts each of their
messages that has a sender. A caller that writes its own request can give another source, so the
limit is not a security boundary.

A counted message costs one when the listener stores it, may have stored it or reports a wake for
it, whatever the answer is, except where this section says it costs nothing. A role send answered
`504` costs one whether or not a forward went out, also when the window ended before the first
forward. The listener does not tell a `504` that forwarded nothing from one whose forward the
stream may hold. A `503` after the listener sent the
message to the stream, such as a write whose acknowledgement did not arrive in time, costs one
too, since the stream may hold it. So does a write whose acknowledgement the connection's loss
took and no resend answered. When the connection's loss takes a publish's acknowledgement, the
bus sends the publish again under the same `Nats-Msg-Id` once the connection is back, within the
request's budget, so the stream keeps one copy. A write under an expected sequence and a write
with no `Nats-Msg-Id` are sent once and answer the loss. Under a held lock, or on the session
consumers' client, whose callers all hold one, the caller sends the publish again itself once the
connection is back; a send there that went to a connection the client had already replaced sent
nothing, and is made at once on the current connection when it is up, or answers the loss, unsent,
when it is down. `/v1/messages/send` and `/v1/messages/publish` answer that `503` with
`code: "maybe_stored"` and `Retry-After: 1`. A retry under the same event-naming key is answered
from the stored copy if the first send landed, with `duplicate: true`, and costs nothing. If the
first send stored nothing, the retry stores the first copy and costs one. A message the listener
refuses before any store or wake report
costs nothing, such as a `400`, a `403`, a `413` or a `503` before the listener sent anything,
one while it waits for NATS to reconnect among them. A repeat that the listener recognises costs
nothing too: one the stream answers as a `duplicate`, a repeat of a role message kept for the
role's next holder, and a repeat of a role forward the route made in the last 10 minutes. So does
an echo, a role message from the session that holds the role. So does a role message whose keep
for the role's next holder stored nothing because the stream does not capture the role's kept lane,
answered with a `503` as above, though its wake report went out. A `duplicate` that answers the
listener's own second send, the bus's resend after the connection's loss took the first send's
answer or a publish made again after an unanswered send was refused as still in process, costs one,
since the first may have stored the message. A role send's echo, repeat, `403` or keep that stored
nothing costs nothing only while the send has made no forward. After an earlier forward of the same
send it costs one, as any answer then does, since that forward may have stored the message. A
repeat that finds the count at 0 is refused as a new message is, because the listener reads the
count first.

Each listener process keeps its counts in its own memory. So each replica of a listener keeps its
own count for a session, and a restart fills each count again. The start log states the limit in
one line, `listener sender limit: <rate> messages a minute, <burst> at once, for each agent session
in this process`, or `listener sender limit: none`. Where the rate is 1, the line reads
`1 message a minute`. The `envoy-infra` components take the two values as the inputs
`senderMessagesPerMinute` and `senderMessageBurst` ([With Pulumi](#with-pulumi)).

### With Pulumi

The `envoy-infra` Pulumi plugin runs the listener on a Docker host from a Pulumi program in any
language, as the component `envoy-infra:host:Listener`, and a NATS server for it on Google Cloud,
as `envoy-infra:gcp:NatsHub` on one VM or as `envoy-infra:gcp:ClusteredNatsHub`, three NATS
servers on a GKE cluster that also runs the session listener as a workload of its own, which the
component's optional tailnet hosts forward to. It also deploys Dispatch on Google Cloud as
`envoy-infra:gcp:Dispatch`, which runs the Dispatch workloads, served over a tailnet, at a public
origin or inside the cluster alone. That component makes its own Autopilot cluster and private
Cloud SQL instance, or uses a cluster, an instance, or both, that another program makes. A hub
user with `dispatchMachineId` renders the NATS user `envoy-dispatch` shares with its listener. Its
[README](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md) says how to
install it, what each component deploys and which settings it sets.

### Health and readiness

`GET /healthz` needs no credential:

| Answer | Meaning |
| --- | --- |
| `200` `starting` | The listener is still binding its durable consumer: with `ENVOY_CONSUMER_NAMES` `fixed`, the default, and with `fresh` once the `envoy_session_consumers` bucket admits consumer calls. |
| `503` `not_ready` | With `ENVOY_CONSUMER_NAMES=fresh` only: the listener has not bound its durable consumer, and cannot, because the `envoy_session_consumers` bucket is missing, its sentinel `envoy.bucket` is absent, malformed or of another family, or the cutover is not done. The body names `bucket` and `reason`, and `key` for each but the missing bucket (the listener's `startingSelectionHealth`). |
| `200` `healthy` | Everything answers. The body includes the consumer's lag; `session_max_age`, the `envoy_sessions` bucket's maximum age in use as a Go duration string such as `"2h0m0s"`; `session_gone_horizon`, the gone horizon the listener judges a session record by, in the same form; and `role_claim_repair`, how fresh the listener's copy of the role claims is (below). |
| `200` `degraded` | A passing key-value failure the listener is retrying, or a role claim view that answers no read: its watcher's first scan has not delivered every claim, so `GET /v1/sessions` and `GET /v1/registry/<session_id>` answer the bus-unavailable `503` until it has. Both repair themselves, so the answer stays `200`. A key-value failure's body carries `status` and `error` alone, and the listener checks nothing after it, so it can stand in front of a lost durable consumer. The role claim view is checked last, after every check that can answer `unhealthy`, and its body keeps the `healthy` body's fields. Also `role claim repair unavailable` when the listener's last full read of the role claims is more than 2 minutes old while the view answers: its body keeps the `healthy` body's fields too, and `GET /v1/sessions` still answers `200` from the copy. Before the first full read completes the view answers no read, so the answer is then `role claim view unavailable`. Also `KV watch rebuild unavailable` when the listener has not rebuilt its key-value watches for a minute after a NATS reconnect: its caches serve what they last held, and the answer stays a `200` because the container health check and the readiness probe both read `/healthz`, so refusing would take out the one listener still serving those caches and replace it with one that rebuilds into the same failure with empty caches. Also a running listener whose check found a key-value bucket it copies missing, while every other check passes: the body names the bucket under `missing_buckets` and the repair in `error`. The operator creates it through the [`envoy-infra buckets` runbook](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#envoy-infra-buckets), since no listener creates a bucket it copies. Until then, the listener answers each write that needs the bucket `503`, serves reads from its copy for at most 2 minutes, serves every other route, and logs the ERROR `listener KV bucket is missing` every 30 seconds. The answer stays a `200` because taking this listener out of service would bring in one that waits at its start for the same bucket and serves nothing. `envoy_known_sessions` is the one exception: missing at the start or later, it is named here too, but the listener starts without it, logs it once at WARN and not the ERROR, and answers each registration with no 30-day record written, since no delivery depends on that bucket. Also `<cache> KV read unavailable`, where the cache is `interest`, `session`, or `CI` on a listener with the GitHub route, when no read of that cache's bucket has completed for the copy's stale bound (2 minutes, or half the bucket's maximum age when that is shorter) since a read that could not read the newest record of its keys from the stream's leader, or did not get that record from its consumer in time, or when a read has waited that long for that record. Only those reads count: a read whose scan timed out, for one, does not. The tests in `read_err_paths_test.go` and `read_err_wait_test.go` of `packages/envoy/internal/kvwatch` pin each of these cases, and some tests pin more than one. A copy past that bound is not served, and the listener reads the bucket again by itself: 5, 10, 20 and 40 seconds after each read that counts, then once a minute, until a read completes. Also `known session KV read unavailable` when the same holds for the `envoy_known_sessions` store, which then answers no record: a send to a stopped session answers `404`, and a publish carries no recipient counts. Both bodies keep the `healthy` body's fields, and the listener checks both after every check that can answer `unhealthy` and before the role claim view. A role claim read that does not complete is reported as `role claim view unavailable` or `role claim repair unavailable` instead. |
| `503` `waiting` | The listener's start found a key-value bucket it copies missing (`envoy_interests`, `envoy_roles`, `envoy_sessions`, and `envoy_ci_state` on a listener with the GitHub route; never `envoy_known_sessions`, which no start waits for) and waits for it: every `/v1` route and webhook answers `503` `service starting` until the operator creates the bucket as the [`envoy-infra buckets` runbook](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#envoy-infra-buckets) describes. The body names the buckets under `missing_buckets` and the repair in `error`, and the listener logs the ERROR `listener KV bucket is missing` every 30 seconds. A probe or health check that reads `/healthz`'s status takes the listener out of service, and `docker compose up --wait` fails; a liveness or startup probe on `/livez` restarts nothing. |
| `503` `unhealthy` | NATS is unreachable, the subscription or a cache watcher stopped, the durable consumer is gone, or the durable consumer is `not bound to this listener's subscription`, which a durable deleted and created again under the listener leaves. `role lane subscription inactive` when the role lane's own connection is down or holds no valid subscription, since no role message is forwarded then. While that lasts, the listener's self-health check logs `self-health probe failed` every 30 seconds, and logs `self-health recovered` once the lane is back; it never restarts the listener for it. An alert should match the line's `msg`: its `error` reads `role lane subscription inactive` alone only while nothing else fails. When the NATS server refused the lane's subscription on a connection that stays up, as a configuration reload that takes the grant away does, each check sends the subscription again, in the shared queue group and then in the machine's, as the lane's start does. So a reload that gives the grant back brings the lane back with no restart, and one that takes away only the shared group's grant leaves the lane in the machine's group. While the grant stays missing, each check costs one subscription, one refusal from the server and one `envoy nats async error` line in each of the two groups, every 30 seconds. `nats credential refused: …`, naming the refusal, while the listener's start waits for NATS to admit its credential (below). |

`role_claim_repair` says how fresh the listener's copy of the role claims is. The listener reads
every role claim from NATS again one minute after each full read completes, and each such read
puts back a claim the copy lost and takes out one NATS no longer holds:

| Field | Meaning |
| --- | --- |
| `completed_at` | When the last full read of the role claims completed, RFC 3339 in UTC; `null` until one has. |
| `age_seconds` | How long before the answer that read completed; `null` until one has. |
| `bound_seconds` | `120`. A read older than this makes the answer `200` `degraded` with `role claim repair unavailable`. Before the first read completes, the answer is `200` `degraded` with `role claim view unavailable` instead. |
| `put_back` | How many claims that read put back into the copy. |
| `took_out` | How many claims that read took out of the copy. |

That `degraded` answer is never a `503`, so a readiness probe keeps the listener in service.
Meanwhile `GET /v1/sessions` still answers `200` from the copy, and a claim of a role held under
the claimant's own session id is refused with a `409` naming that session rather than granted (see
[Live, unresponsive, gone](#live-unresponsive-gone)). `/metrics` reports the same read as
`envoy_role_claim_repair_completed_timestamp_seconds`, `envoy_role_claim_repair_put_back` and
`envoy_role_claim_repair_took_out`, with no sample before the first read completes, so an alert can
watch the timestamp's age. No setting changes the minute or the 2-minute bound.

`GET /livez` needs no credential either. It answers `204` and reads nothing: no flush to NATS, no
cache ping and no read of the durable consumer. A liveness or startup probe reads it, so a bus
outage, a warming cache or a start that waits for its credential restarts no listener. Readiness
stays on `/healthz`, whose status tells a starting or waiting listener from a serving one.

A NATS server that refuses the listener's credential as it starts, at the connect or at the
`ENVOY_NOTIFICATIONS` stream's reconcile, does not end the start at once: a hub refuses a new nkey
until each of its servers has reloaded the configuration that names it, about a minute later. The
listener tries again after 1 second, doubling each wait up to 10 seconds, for up to 180 seconds
from its first try. The same wait, under the same 180 seconds, covers the start's later connects,
the role lane's and the session consumers', each on a connection of its own: one can meet a server
that has not reloaded after another got in through one that has. Meanwhile `/healthz` answers
`503` `unhealthy`, naming the last refusal, and `/livez` answers `204`. Once a server admits it, the
start goes on as usual, and `/healthz` stops naming the refusal as soon as that connect gets in. A
try in progress at 180 seconds may still succeed, and no try begins after it on a refusal: when the
last try begun by then is refused, the listener exits `1`, its last line naming its credential (an
nkey user by its public key) and the last refusal. A connect made after the 180 seconds tries ten
times, a second apart, as before. A dial that fails for any other reason, whenever it fails, ends
the start only after ten tries a second apart, as before, so a connect begun near the 180 seconds
still makes them. A reconcile that fails for any other reason, such as `ENVOY_NATS_REPLICAS` above
`1` on a single server, ends the start at once, and so does a step after a connect that got in, such
as the role lane's subscribe; such a line names the step that failed, and the credential only when a
server refused it. An edge listener (`ENVOY_EDGE_PROJECTS`) only reads the stream and opens no role lane.
It waits out a refused credential at the connect, or a grant that refuses the read, in the same way.
A read that times out or fails for another reason ends its start at once.
If NATS confirms the stream is absent, it exits with `edge mode: the server holds no ENVOY_NOTIFICATIONS stream, and an edge listener may not create it: a shared listener creates it`.

`GET /readyz` needs no credential.
It answers `503 {"status":"starting"}` until `/v1` opens.
A listener with a GitHub webhook also answers `503` with `error: "ci cache refilling"` until it has a usable copy of the CI record bucket.
Readiness then answers `503 {"status":"unavailable","error":"nats unavailable"}` while the bus does not answer, and `200 {"status":"serving"}` otherwise.
Use `/readyz` for a probe that decides whether to send traffic.
Unlike readiness, `/healthz` can answer `200` `starting` from the listener's first answer
while `/v1` still answers `503`: with `ENVOY_CONSUMER_NAMES` `fixed`, and with `fresh` once its
bucket admits consumer calls; a start waiting for a required copied bucket answers `503` `waiting`
naming it in `missing_buckets` instead, and a fresh start that the bucket refuses answers `503`
`not_ready` (the listener's `healthzHandler`).
For a load balancer that uses a GKE standalone network endpoint group, configure its health check to use `/readyz`: the group can keep an endpoint whose pod readiness probe fails.

After a NATS reconnect the listener rebuilds the key-value watches its caches read through. A
rebuild that fails is tried again within seconds, so one that fails and then succeeds inside that
minute leaves the listener `healthy` and logs a warning rather than an error; only a rebuild that
has not succeeded for a minute is logged as an error and makes `/healthz` answer `200` `degraded`,
naming the rebuild and how long it has gone without succeeding.
Page on that error line rather than using liveness to restart a listener that cannot reach the bus.

`/v1` opens before `/healthz` leaves `starting`: as soon as NATS is connected, every key-value
bucket the listener copies exists, and the session and subscription caches are loaded. Until then
`/v1` answers `503` `service starting`, and while the start waits for a missing bucket `/healthz`
answers `503` `waiting`.
During a rolling deploy, the new listener can serve `/v1` while the old one still holds the durable consumer.
The new listener tries to bind every two seconds.
If a GitHub webhook's CI cache is still filling, the 135-second bind deadline starts when that cache can serve or its watch fails.

The two list reads, `GET /v1/sessions` and `GET /v1/interests/`, answer `503` with
`Retry-After: 5` and the code `refilling` whenever the listener cannot stand behind its session or
interest copy: before `/v1` opens, before the copy's first complete read, and once the copy has not
followed its bucket for longer than 2 minutes (half the bucket's `MaxAge` when that is shorter),
such as through a NATS outage. That answer is "try again", never an empty list: a session missing
from it is not a session that ended, and neither is one whose row reads `unresponsive`. A read of
the bucket again keeps every row until it completes.

`GET /v1/interests/?subject=<subject>` lists only the interests that follow the subject, stopped
sessions included, each with only its topics that match the subject, in the spelling the session
stored them, and leaves out an interest with none. A topic matches when it, or its other name
form, matches the subject as given, as NATS matches a subscription: the rule by which a message
published on that subject is delivered. So `notifications.dispatch.issue.TEST.>`, which follows
every issue of project `TEST` in the project form, matches
`notifications.dispatch.issue.TEST.TEST-2.marker` and not `notifications.dispatch.issue.TEST-2.marker`.
`GET /v1/interests/<session_id>?subject=<subject>` answers one session's row with its topics
narrowed the same way, and `topics` is `[]` when none matches. With no `subject`, or an empty one,
both answer every topic. The list answers the same `refilling` `503` as the whole list, and an
edge listener refuses it as it refuses the whole list; at the edge a session reads its own row
alone, with the topics of its token's projects alone, before the narrowing.

Give the listener about 30 seconds to stop after `SIGTERM`. It stops taking requests, lets
deliveries in progress finish, then exits with a non-zero code so a restart policy brings it back.

## Running Envoy on one machine

`packages/envoy/deploy/compose/` runs Envoy on one Linux machine as production runs it, behind the NATS auth callout.
It runs the auth service (`envoy-broker`) on a Postgres of its own, the machine's token issuer (`envoy-identity issuer`), one NATS server with JetStream, the role service (`envoy-role-service`) and the listener.
Three one-shot jobs prepare them: `init` writes the setup's keys and passwords, the database job makes its databases and users, and the provisioning job makes its stores.
The services talk over a Docker network of the setup's own.

Run the setup with `single-node.sh`, as the steps below show.
Use only that script: a `docker compose up` on the release's own files, or `scripts/up-dispatch.sh`, makes no installation, and a `docker compose up` can replace the hub of a setup with the same project name.

A session reaches a private project only through a verified grant naming that project.
For a public project that its grant does not name, the role service needs a fresh answer from Dispatch.
Choose the installation that matches the machine:

| Your machine | What to do | `ENVOY_PROJECT_ACCESS_MODE` |
| --- | --- | --- |
| It has no Dispatch | [Install the setup with a new Dispatch](#install-the-setup-with-a-new-dispatch) | `public`, or leave it out |
| It runs a Dispatch from `dispatch.compose.yml` on the host's network | [Install the setup without Dispatch](#install-the-setup-without-dispatch), then [adopt your Dispatch](#adopt-a-dispatch-that-already-runs) | `named-only`, then `public` |
| You want no Dispatch, and will name each project the sessions may reach | [Install the setup without Dispatch](#install-the-setup-without-dispatch) | `named-only` |

An empty `ENVOY_PROJECT_ACCESS_MODE`, or any other value, is refused.
A public setup with a Dispatch setting missing is refused too, and never becomes `named-only` by itself.
The lifecycle selects `single-node.named-only.compose.yml` for named-only installations and passes `ENVOY_ROLE_PROJECT_ACCESS_MODE=named-only` to the running role service.
Public installations instead pass `ENVOY_ROLE_PROJECT_ACCESS_URL` and `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE`, without `ENVOY_ROLE_PROJECT_ACCESS_MODE`.
The base `single-node.compose.yml` alone selects neither runtime form, so the role service refuses to start from it alone.
When resolving the release files directly, combine the base with exactly one of `single-node.named-only.compose.yml`, `single-node.dispatch.compose.yml` or `single-node.host-authority.compose.yml`.
These forms do not replace the installed lifecycle.

**A machine that runs the earlier one-machine setup,** whose NATS takes no credential, already has the Compose project `envoy-single-node` and the volume `envoy-single-node_nats-data`.
`install` refuses, and changes nothing, while its project has a container or one of the setup's own volumes exists with no installation recorded; so does `adopt`.
No command removes the earlier setup or moves its data, so choose:

- Keep it: give every `single-node.sh` command `--project <another name>`, and set ports in `.env` that it does not use.
  Put that name in place of `envoy-single-node` in the `docker compose` commands and volume names below.
- Remove its containers and volumes yourself, once you no longer need its messages, and then install.

The setup publishes only these ports, each on `127.0.0.1`:

| Setting | Default | What answers there |
| --- | --- | --- |
| `NATS_PORT` | `422` | The hub's client port |
| `ENVOY_BROKER_PORT` | `930` | The auth service, where a session trades its token |
| `ENVOY_LISTENER_PORT` | `920` | The listener |
| `ENVOY_DISPATCH_PORT` | `910` | A new Dispatch's web app, sign-in and API |

Each is below 1024, where only root binds a port on Linux, so no local user can take one while its service is down and read what a client sends it.
The issuer, Postgres and the role service publish no port.
The setup serves plain HTTP and NATS on loopback, with no TLS.

No GitHub or Slack webhook arrives, so no pull request or check events reach the sessions.
The setup stores no agent secrets: its auth service runs with no secret store (`BROKER_SECRETS_STORE=none`), so it answers each read or write of a secret with a refusal, and a session that needs a secret gets it some other way.

### What the machine needs

- Linux with a rootful Docker Engine (one that runs as root, with no user-namespace remap), its Compose plugin, `python3`, `curl`, `pgrep` and `sudo`.

- An OS user for the sessions, with no Docker access.

- Another OS user who runs `single-node.sh`, called the Dispatch user below.
  It needs access to the Docker Engine, which gives it root's reach over the machine.

- The release to run, as a full 40-character commit or a published version such as `1.2.3`, optionally followed by `@sha256:<digest>`.
  [Running Dispatch](/legion/dispatch/running-dispatch/) shows how to read a digest and verify it.
  `latest` and a locally built tag are refused.

- A release of the sessions' plugin whose client has the `issuer-socket` identity.
  An earlier release gets no credential on this setup.

- Disk: the hub takes the byte limits that production's stores declare, and the machine's free disk is the real limit.
  `envoy-infra topology list --json` prints `fileStore`, the bytes the declared stores can reserve.
  The stores use what traffic writes into them, so watch the free space of the disk that holds Docker's volumes.
  A full disk stops JetStream's writes, and every message send then fails until there is room.

A setup with a Dispatch also needs:

- A PostgreSQL database for Dispatch, with a user and a password, that you run apart from the setup.
  It needs [the extensions Dispatch's migrations use](/legion/dispatch/running-dispatch/#running-it-on-your-machine), and its URL must have [the form the deployer accepts](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#auto-deployer).
  The setup takes a dump before it changes Dispatch, and no other backup.

- [A sign-in client](/legion/dispatch/running-dispatch/#signing-people-in) that lists `<DISPATCH_SERVER_URL>/auth/callback`.
  After each start of Dispatch, `single-node.sh` reads `/healthz` at the address Dispatch listens on.
  Where `DISPATCH_SIGNIN_ISSUER` is set, it also checks that `/auth/start` names that callback, both there and at `DISPATCH_SERVER_URL`, so this machine must reach that address.

- Bun, at the version in the release's `.bun-version`, for the sessions' user.
  [The check that a public role message arrives](#check-that-a-public-role-message-arrives) runs on it.

### Copy the release and prepare the machine

1. Copy the release's `compose` and `scripts` directories, side by side, and give the Dispatch user the `compose` directory:

   ```sh
   sudo install -d -o root -g root -m 0755 /opt/envoy-single-node
   git -C <checkout> -c tar.umask=0022 archive <release> packages/envoy/deploy/compose packages/envoy/deploy/scripts \
     | sudo tar -x -C /opt/envoy-single-node --strip-components=3
   sudo chown <dispatch-user>: /opt/envoy-single-node/compose
   ```

   `git archive` takes the files as the release has them, without the checkout's own changes or its `.env`.
   Nothing after this step reads the checkout or builds an image.
   The copy and the image must come from one release, because the compose files run commands and flags of their own release's image.
   Only root, the setup's user and the Dispatch user may write the `compose` directory, its `.env` or a directory above them: another writer could choose the next image or move Dispatch's token directories.
   The Dispatch user needs to write there, since an upgrade replaces `.env`.

2. On a first install, make the settings file, as the Dispatch user:

   ```sh
   cd /opt/envoy-single-node/compose
   install -m 0600 single-node.env.example .env
   "${EDITOR:-vi}" .env
   ```

   Set `ENVOY_IMAGE_TAG` to the release you copied, as `<commit>@sha256:<digest>` where you have the digest, and `ENVOY_MACHINE_ID` to what `hostname -s` prints.
   Then add the settings of the setup you chose, which its section below lists.
   The file holds passwords, so keep it closed to other users.

3. Prepare the machine as root:

   ```sh
   sudo /opt/envoy-single-node/compose/single-node-install.sh --sessions-user <sessions-user> --dispatch-user <dispatch-user>
   ```

   It reserves the setup's own uid, the system user `envoy-single-node`, which every service of the setup but `init` and Dispatch runs as.
   Dispatch's container runs as the image's user `envoy`, whose uid is never the same.
   It makes the state directory, `/var/lib/envoy-single-node` unless `--state-dir` names another, owned by root with mode 0711, and in it:

   | Directory | What it holds | Who can enter it |
   | --- | --- | --- |
   | `sessions/` | The issuer's socket for sessions | The setup's user and the group `envoy-sessions`, whose one member is the sessions' user |
   | `private/` | Dispatch's two token directories: `dispatch-nats/` for the hub, `dispatch-account/` for the listener | The setup's user and the group `envoy-dispatch`, whose one member is the Dispatch user |
   | `project-authority/` | The socket where an adopted Dispatch says whether a project is public | Dispatch's container and the role service |
   | `issuer-public/` | The socket where an adopted Dispatch reads the issuer's public keys | The issuer and Dispatch's container |
   | `installation/` | The installation's record, its journal and the ten newest dumps taken before a change | The Dispatch user |
   | `installation/guard/` | The record that Dispatch's container checks at each start | The Dispatch user and Dispatch's container |

   It writes those paths and the uids and gids into `.env`; do not set them by hand.
   It refuses a rootless Docker Engine or one with a user-namespace remap; a published port at or above `net.ipv4.ip_unprivileged_port_start`, naming the setting; one user as both the sessions' user and the Dispatch user; a group with another member; one directory for both of Dispatch's tokens; a state directory on a tmpfs or under `/run`, `/dev/shm`, `/tmp` or `/var/tmp`, which a reboot or a logout empties; and a path that another user can write.
   It warns where the sessions' user is root or in the group `docker`.
   Run it again after you change the sessions' user or the ports: it checks every owner and mode and never makes a directory again.
   It refuses another Dispatch user than the one it was first given.
   Each user takes its new group at its next login, so log the Dispatch user in again before the next step.

Run every `single-node.sh` command below as the Dispatch user, from `/opt/envoy-single-node/compose`.

### Install the setup with a new Dispatch

The new Dispatch runs on the setup's network, beside the role service.
Its database must hold no table yet, and a container must reach it: `localhost`, a `127.` address and the setup's own Postgres are refused.

1. Add these to `.env`, with the [sign-in settings](/legion/dispatch/running-dispatch/#signing-people-in) of your sign-in client:

   ```sh
   DATABASE_URL=postgres://<user>:<password>@<host>:5432/<database>?sslmode=require
   ENVOY_DISPATCH_DATA_VOLUME=<a new Docker volume name>
   DISPATCH_SERVER_URL=<the address a browser opens>
   DISPATCH_AGENT_TOKEN=<what openssl rand -hex 32 prints>
   ```

   For a browser on this machine alone, `DISPATCH_SERVER_URL` is `http://127.0.0.1:910`, with `DISPATCH_INSECURE_COOKIE=1`.
   For any other browser, put your HTTPS front door before `127.0.0.1:910` and set its address.

2. Install:

   ```sh
   ./single-node.sh install
   ```

`install` refuses a database that holds tables, and a data volume that exists.
It then makes the volume, writes Dispatch's signing key into it, starts the setup's services, checks Dispatch's credentials and starts Dispatch.
It records the installation once Dispatch is healthy and its sign-in names the right callback.
That does not show that a role message arrives ([Check that a public role message arrives](#check-that-a-public-role-message-arrives)).

The volume and the database are Dispatch's identity and its data.
The volume is external to the setup, so no command of the setup deletes it; back up both.

Dispatch reaches the hub at `nats://nats:4222` and the listener at `http://listener:9020`.
The role service asks it about a project at `http://dispatch:8766`, with a token of its own for the audience `envoy-dispatch`.
These settings of Dispatch, which the setup makes, admit that token:

```text
DISPATCH_OIDC_ISSUER=machine=http://issuer:8080
DISPATCH_OIDC_AUDIENCE=envoy-dispatch
DISPATCH_PROJECT_VISIBILITY_READERS=system:serviceaccount:envoy:role-service=machine
```

They let the role service read `GET /api/v2/projects/{key}/public-visibility` and nothing else, and give no list of projects.
The answer is the key and `public`, or the key and `private`.
A project that is private, one that is being made private and one that does not exist get the same `private` answer.
When Dispatch cannot answer, the send is answered `unavailable`: neither an earlier answer nor the hub's list of private projects stands in for it.

### Adopt a Dispatch that already runs

`adopt` keeps the Dispatch you have, on the host's network, and connects it to the role service.
It keeps Dispatch's Compose project, browser address, database, data volume, signing key, other settings and updater.
A database that only the host's loopback reaches still works.
Dispatch's image changes to the release you name, so Dispatch restarts.
How long it is down has not been measured.

The role service then asks Dispatch over a Unix socket in `project-authority/`, and Dispatch reads the issuer's public keys over another in `issuer-public/`.
Each request on the first still needs the role service's own token.
No request goes through Dispatch's browser port, and none falls back to TCP.
The logical issuer stays `http://issuer:8080`, including its advertised key URL; signature, issuer, audience and subject checks are unchanged.
The issuer's public-only socket is not the sessions' token socket.
Both clients mount socket directories read-only, not individual socket files, so server restarts can replace their sockets without replacing a mount.
Only each server may create directory entries; connecting clients cannot replace them.

Before you start:

- `single-node.sh` has [installed the setup without Dispatch](#install-the-setup-without-dispatch), and Dispatch's running container uses it: `NATS_URLS=nats://127.0.0.1:<NATS_PORT>`, `ENVOY_URL=http://127.0.0.1:<ENVOY_LISTENER_PORT>`, and the installer's `DISPATCH_NATS_TOKEN_DIR` and `ENVOY_ACCOUNT_TOKEN_DIR`.
  Make that install with `./single-node.sh install` and no project file, so that the sessions keep public scope.
  After it, set those four in Dispatch's `.env` and start that Dispatch again the way you do now.
  That moves Dispatch to the setup's hub and listener, which `adopt` does not do for you.
  `adopt` refuses a setup that was started with `docker compose` alone.
- People reach Dispatch over HTTPS, or its listen address and browser origin both name loopback or the tailnet.
  An HTTP origin may use `localhost`, a `*.ts.net` name or a loopback or tailnet IP address.
  A short browser hostname is allowed only when Dispatch itself listens on a tailnet IP address.
- Each service token that callers present to Dispatch has the audience `envoy-dispatch` and comes from a named issuer in `DISPATCH_OIDC_ISSUER`.
  Dispatch checks one audience for every issuer, so another audience or an unnamed issuer needs a change of its own first.
- Dispatch's `.env`, its compose files and every directory above them can be written only by root, the setup's user and the Dispatch user, and the Dispatch user can write the directory of that `.env`.

Then set `ENVOY_PROJECT_ACCESS_MODE=public` in the setup's `.env`, or remove the line.
Do not name a database or a data volume for adoption: it takes both from the Dispatch that runs.

1. Read the risk, and approve the browser address as root.
   A port above 1024, such as the default `8766`, is one that any local user can take while Dispatch is down, and so read what a browser then sends there.
   An address other than loopback stays open to every machine that reaches it.
   Adoption keeps both as they are, and an approval names one exact address, port and image:

   ```sh
   sudo install -d -o root -g root -m 0755 /etc/envoy-single-node
   sudo tee /etc/envoy-single-node/adoption-approval.json >/dev/null <<'EOF'
   {"installation": "<dispatch-project>", "browser_host": "127.0.0.1", "browser_port": 8766, "image": "<release>"}
   EOF
   ```

   Keep this file root-owned, readable by the Dispatch user, and not writable by a group or other users.
   Every ancestor must also be root-owned and not group- or other-writable.

   `<dispatch-project>` is Dispatch's Compose project, and `<release>` is exactly the image's selector in the next command.
   No command writes this file or takes the address it finds as approved.

2. Adopt, naming every compose file that Dispatch runs from, in order:

   ```sh
   ./single-node.sh adopt \
     --image-tag <release> \
     --dispatch-project <dispatch-project> \
     --dispatch-env-file <dispatch-directory>/.env \
     --dispatch-file <dispatch-directory>/dispatch.compose.yml \
     --approval-file /etc/envoy-single-node/adoption-approval.json \
     --updater-unit <unit>.service
   ```

   Give each path in full, and repeat `--dispatch-file` for each further file.
   Name the setup's own override files with `--override-file`, unless `single-node.sh install` recorded them.

   `--updater-unit` names the systemd service, a user's or the system's, that runs `scripts/autodeploy.sh` for this Dispatch.
   That script must be of this release, and its `COMPOSE_DIR` must be the directory of Dispatch's `.env`; adoption refuses an older one, so update it first, and leave it disabled where it was.
   Leave the option out only where no updater runs.

`adopt` waits for a deployment in progress to end, stops the updater, and only then reads the database's migrations and takes a dump.
It then restarts the setup's own services on their new settings, so Dispatch can lose its hub and listener connections for that time, but goes on serving.

Before it stops Dispatch, it refuses:

- an approval that does not match;
- compose files that do not describe the running container, its settings and its mounts;
- compose files that would give the new Dispatch another value for a setting that adoption does not make, such as its trusted proxy ranges;
- a hub or a listener that is not this setup's;
- an address open to other machines with neither HTTPS nor a tailnet;
- another audience, or an unnamed issuer;
- a malformed trusted proxy range, or a range that trusts every address;
- a token, a socket directory or a data volume that is not as the setup needs it;
- an image that lacks a migration the database has applied.

After a refusal, Dispatch serves as before, and the updater is as it was.

Otherwise it stops Dispatch and starts the new one with the same signing key, and records the adoption once Dispatch is healthy and its sign-in names the same callback.
An updater that was running then runs again, and one that was stopped or disabled stays so.

From then on Dispatch's `.env` holds its image in `ENVOY_DISPATCH_IMAGE_TAG`, and the migrations that image runs against in `ENVOY_DISPATCH_IMAGE_SCHEMA`.
To go back, the journal holds the image, settings and migrations of the Dispatch that was running, read from its container and never from `ENVOY_IMAGE_TAG`.
An upgrade of the setup does not move an adopted Dispatch, even where both read one `.env`.

### Install the setup without Dispatch

Set `ENVOY_PROJECT_ACCESS_MODE=named-only` in `.env`.
The lifecycle passes `ENVOY_ROLE_PROJECT_ACCESS_MODE=named-only` to the running role service through `single-node.named-only.compose.yml`; missing authority settings alone do not select that mode.
Leave out every setting that gives the setup a Dispatch to ask, which this mode refuses: `ENVOY_DISPATCH_DATA_VOLUME`, `ENVOY_DISPATCH_IMAGE_TAG`, `ENVOY_ROLE_PROJECT_ACCESS_URL`, `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE`, `ENVOY_ROLE_PROJECT_ACCESS_SOCKET`, `ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL`, `DISPATCH_PROJECT_VISIBILITY_SOCKET` and `DISPATCH_OIDC_ISSUER_SOCKETS`.
An override must preserve the role service's explicit named-only mode and add no other `ENVOY_ROLE_PROJECT_ACCESS_*` setting, even with an empty value.
The role service refuses to start with neither explicit named-only nor the URL and token-file pair, or with both selections.
A `DATABASE_URL` in the same `.env` is for a standalone Dispatch alone; the setup does not read it in this mode.

The mode grants no project.
By default the sessions' account has only public scope (`BROKER_EXCHANGE_JOB_ACCOUNTS=system:serviceaccount:envoy:sessions=public`), and with no Dispatch to ask, each role message for a project is answered `unavailable`.
Name the project the sessions may reach in a file of your own, such as `/opt/envoy-single-node/compose/projects.yml`, that only root and the Dispatch user can write:

```yaml
services:
  broker:
    environment:
      BROKER_EXCHANGE_JOB_ACCOUNTS: system:serviceaccount:envoy:sessions=EXAMPLE
```

Then install with it:

```sh
./single-node.sh install --override-file /opt/envoy-single-node/compose/projects.yml
```

The setting takes one project key, as here, or `public` and then private project keys, as in `public,EXAMPLE`.
Every session on the setup can reach the projects it names, private ones included, and with no Dispatch a message for any other project is answered `unavailable`.
The same file gives the sessions of a public setup a private project, with the second form.

### Point the sessions at the setup

Give each session one environment file, such as `~/.config/legion/envoy-single-node.env`:

```sh
NATS_AUTH=broker
AGENT_SECRETS_MACHINE_IDENTITY=issuer-socket
AGENT_SECRETS_ISSUER_SOCKET=/var/lib/envoy-single-node/sessions/issuer.sock
AGENT_SECRETS_URL=http://127.0.0.1:930
AGENT_SECRETS_KEY_DIR=/home/<user>/.local/state/envoy-single-node
```

and point the sessions at the setup in `~/.config/legion/envoy.json`:

```json
{
  "dispatch": { "enabled": false },
  "envoy": {
    "enabled": true,
    "url": "http://127.0.0.1:920",
    "natsUrls": ["nats://127.0.0.1:422"]
  }
}
```

At each trade, the session's client sends the issuer's socket its current session id and the thumbprint of its key, which it keeps in `AGENT_SECRETS_KEY_DIR` (mode 0700).
The issuer registers that id for a pod of its own at the auth service and answers a pod token, which the client trades for its broker token at once and keeps only in memory.
That socket gives a token for a session and for nothing else, and the two sockets an adopted Dispatch uses give no token.
Run the sessions as the user you named to the install script, with the environment file's settings in their environment, and with no Docker access.
The Go tools `cipher`, `natsprobe` and `envoy-probe` do not know this identity, so do not give them this file.
A client that has no session id of its own must set `AGENT_SECRETS_SESSION`; with neither, the identity refuses the trade.

Each service has tokens of its own, which the issuer replaces before half their life has passed.
A service's tokens are on a volume that only the service, the issuer and `init` mount, in files of mode 0600; the role service's token for the hub and its token for Dispatch are two files.
Dispatch reads its two tokens from host directories, each in a file `token` of mode 0644: `DISPATCH_NATS_TOKEN_DIR` for the hub (`envoy-nats`) and `ENVOY_ACCOUNT_TOKEN_DIR` for the listener (`envoy-listener`).
The directory above both is closed to the sessions' user.

### Check that a public role message arrives

`install`, `adopt`, `/healthz` and `/readyz` show that the services run.
None of them shows that a role message for a public project arrives, so do not report that it does until you have seen one arrive on the Dispatch image that is running.
After an adoption, the adoption must be recorded too: `installation/state.json` then holds `"topology": "host"`.

The check is one role message to a project that Dispatch holds as public, from a session with public scope alone, read at both ends.
It passes when all four of these agree on the message's id:

- the role service's durable answer, `delivered`, under the sending session's own identity;
- the forward that the role service gave the listener's executor, naming the session that holds the role;
- the stored copy of the message on its stream;
- the holder's receipt of that copy.

1. As the Dispatch user, copy the check's program out of the setup's image, and again after each upgrade:

   ```sh
   cd /opt/envoy-single-node/compose
   image=$(docker create ghcr.io/cybermonklabs/legion/envoy:<release>)
   docker cp "$image":/usr/local/share/legion/single-node-role.js .
   docker rm "$image"
   ```

2. As the sessions' user, send one message between two new sessions, with no Docker access:

   ```sh
   set -a
   . ~/.config/legion/envoy-single-node.env
   ENVOY_URL=http://127.0.0.1:920
   ENVOY_NATS_URL=nats://127.0.0.1:422
   set +a
   program=/opt/envoy-single-node/compose/single-node-role.js
   project=<the key of a public project>
   role=delivery-check
   id=$(cat /proc/sys/kernel/random/uuid)
   sender=check-sender-$id
   holder=check-holder-$id
   cd "$(mktemp -d)"
   cat >envelope.json <<EOF
   {"event_id": "$id", "source_event_id": "$id", "dedupe_key": "$id", "trace_id": "$id",
    "source": "agent", "source_session": "$sender", "sender": {"session_id": "$sender"},
    "topic": "notifications.role.$project.$role",
    "issued_at": $(date +%s%3N), "payload_summary": "Public role delivery check"}
   EOF

   AGENT_SECRETS_SESSION="$holder" bun "$program" receive --session "$holder" --project "$project" --role "$role" \
     --publication "$id" --sender "$sender" >receipt.json 2>receive.log &
   receiver=$!
   until grep -q '"ready":true' receive.log; do kill -0 "$receiver" || break; sleep 1; done
   AGENT_SECRETS_SESSION="$sender" bun "$program" send --session "$sender" --project "$project" --role "$role" \
     --publication "$id" --envelope envelope.json >answer.json
   wait "$receiver"
   cat answer.json receive.log receipt.json
   ```

   `receive` claims the role for the holder, waits 30 seconds for the message, and gives the role up when it ends.
   It refuses a role that another session holds.
   `receipt.json` holds the event with the `stream` and `sequence` of its copy, written only after the holder has handled it.
   `answer.json` holds what the role service answered the sender.
   Each command exits 0 only with a receipt, or with an answer of `delivered` or `stored`; an error is one code on standard error, in `receive.log` for the holder.

3. As the Dispatch user, read what the setup stored, with the `session` and `publication` that `answer.json` holds:

   ```sh
   docker compose -p envoy-single-node -f /var/lib/envoy-single-node/installation/base.compose.json \
     exec -T role-service envoy-infra roles admission show --session <session> --publication <publication> \
     --servers nats://nats:4222 --token-file /run/envoy/token/nats
   ```

   It changes nothing and prints one line of JSON, or exits 1 with the reason and prints none.
   It judges nothing either, so compare these fields yourself:

   | Field | What the check needs |
   | --- | --- |
   | `caller` | `kind` is `session`, and `identity` and `session` are the sender |
   | `project`, `role` | The project you sent to, and `<project>.delivery-check` |
   | `answer` | `outcome` is `delivered`, and its holder's `session` is the holder; `answered_at` is set |
   | `action` | `kind` is `forward`, and its holder's `session` is the holder |
   | `copy` | `present` is `true` and `relation` is `own`; `stream_id` and `sequence` equal `stream` and `sequence` in `receipt.json` |

   `action` is what the executor was asked to do, and `copy` is what it stored.

4. As the Dispatch user, read the image that Dispatch runs, since the check holds for that image alone:

   ```sh
   docker inspect --format '{{.Config.Image}} {{.Image}}' $(docker ps -q \
     --filter label=com.docker.compose.project=<dispatch-project> --filter label=com.docker.compose.service=dispatch)
   ```

   `<dispatch-project>` is `envoy-single-node` for a Dispatch that `install` made, and its own Compose project for an adopted one.

The sender's answer proves none of the four by itself, and an `answer` that is `null` or `stored` is not the `delivered` that the check needs.
Until all four have been read, the check is not done, and public delivery on this installation is unverified.

Where an override gives the sessions private projects too, as `public,EXAMPLE` does, add `--scope-projects EXAMPLE` to `send`; the hub refuses a list that is not the sessions' own.
Check with a public project that the list does not name, since the role service asks Dispatch nothing about a named one.
To send the same message again, run `send` with the same id and the unchanged `envelope.json`; a new check takes a new id.

A send that fails is no reason to roll back a Dispatch that is healthy: leave it serving, with its updater as it was, and find out why.
Each new Dispatch image needs the check again.

### Start, stop, update and upgrade

Run each command as the Dispatch user, from `/opt/envoy-single-node/compose`:

| Task | Command |
| --- | --- |
| Start it, with its Dispatch | `./single-node.sh start` |
| Stop it and its Dispatch, keeping their data | `./single-node.sh stop` |
| Move Dispatch alone to another image | `./single-node.sh update --image-tag <release>` |
| Upgrade the setup | Copy the new release (step 1 of [Copy the release and prepare the machine](#copy-the-release-and-prepare-the-machine)), run the install script again, then `./single-node.sh upgrade --image-tag <release>` |
| Apply a changed setting of Dispatch | Change Dispatch's `.env`, then `./single-node.sh update` |
| Apply a changed setting of the setup | Change the setup's `.env`, then `./single-node.sh upgrade` |

With another `.env` or Compose project, give every command `--env-file <absolute path>` and `--project <name>`.
`single-node.sh` records the override files that the setup was installed with and uses them on each `start`, `update` and `upgrade`; to change the list, give `upgrade` each `--override-file <absolute path>` of the new one.

`start` refuses a setting that changed since the installation was recorded, and names it.
No command changes an adopted Dispatch's browser address or port, or either Dispatch's database or data volume.

The auth service and the provisioning job always run one release: a configuration that gives them two is refused, and the job starts once the auth service is healthy.
The hub runs a copy of its configuration that it makes when it starts, on the volume `hub-applied`.
An upgrade that changes the configuration restarts the hub before the provisioning job runs, and the job refuses to run against a hub that has an older one.
That job runs `envoy-infra topology apply`, which can wait before it stores a newly protected family of subjects, until no connection admitted under older rules can remain.
The first start can take up to 20 minutes longer.
Let it finish.

The role service connects to the hub twice under its own token, as `role-service-rpc` for requests and as `role-service-storage` for its records, and to Postgres as a user of its own.
Its `/readyz` answers 503 until it can read its generation and its stores.
`ENVOY_ROLE_FIRST_USE_MOVES=false` leaves a role with no lease on the listener's delivery.

A Dispatch that `install` made moves with each upgrade of the setup until `update --image-tag` pins it in `ENVOY_DISPATCH_IMAGE_TAG`; `update` with no image pins nothing.
Where an upgrade has moved the setup and the new Dispatch then fails, Dispatch goes back to its previous image and is pinned there.
An adopted Dispatch moves only with `update`.

`scripts/autodeploy.sh` runs `update` for an installed Dispatch, and moves nothing else.
`install` and `adopt` write the setting it reads, `ENVOY_INSTALLATION_STATE`, into Dispatch's `.env`; do not set or remove it by hand.
The updater and `single-node.sh` never change one Dispatch at the same time.
No command starts an updater that was stopped or disabled, and you can still move Dispatch with `update` while it is off.

After a reboot, Docker starts each long-running service by itself, in no order, and runs no one-shot job again.
Each service waits until what it needs answers, its token among them, and each job's output is on a volume, which a restart keeps.

Each start of an installed Dispatch, by `single-node.sh`, the updater, Docker at boot or `docker compose` on the files in `installation/`, runs `envoy-infra single-node dispatch-guard` first in its container.
The guard refuses to serve when a setting, a mount, the signing key or the browser address is not the recorded one, when either of Dispatch's tokens cannot be read, or when the database has a migration that the image lacks.
It then starts Dispatch with `DISPATCH_REQUIRE_KNOWN_SCHEMA=1`: Dispatch checks the applied migrations before it migrates, and once more just before it serves, while it holds the lock that every migration takes.
Until that last check passes, Dispatch serves nothing.
It gives the lock and the check 5 seconds together, then stops without serving, and Docker starts it again.
`dispatch.compose.yml` and `scripts/up-dispatch.sh` refuse to start a Dispatch whose `.env` sets `ENVOY_INSTALLATION_STATE`.
A refused container restarts and refuses again, so read why with `docker logs`.

### When a change is interrupted or fails

`single-node.sh` writes each step of a change to a journal in `installation/`, and prints it.
After a crash, a reboot or a killed command, run:

```sh
./single-node.sh recover
```

For a first install that did not finish, it tells you to run `install` again, and for an upgrade of the setup, the `upgrade` command to run again.
Otherwise it ends the change to Dispatch.

Run an unfinished `install` again with the same `--project`, `--env-file` and `--override-file` options, access mode, `DATABASE_URL` and `ENVOY_DISPATCH_DATA_VOLUME`; you may correct `ENVOY_IMAGE_TAG`.
If one of the others differs, `install` refuses the volumes that the first try made.
Every try refuses a container in the project that `single-node.sh` did not start.

Before the old Dispatch was stopped, `recover` leaves it serving and puts the updater back as it was.
After the change was recorded, it only puts the updater back.
In between, it stops the new Dispatch, confirms that it stopped, and reads the database's migrations:

- **The migrations are unchanged:** it starts the previous Dispatch, with its previous image and settings, checks it, and puts the updater back.
- **They changed, or it cannot read them or confirm the stop:** it starts nothing and leaves the updater stopped.
  The previous image must not run against the newer database.
  Go forward, with an image that has every applied migration: `./single-node.sh recover --image-tag <release>`, and for an adoption also `--approval-file`, with an approval of that image.

A change that fails while the command runs ends the same way.
Nothing restores the dump by itself, and the dump does not make the previous image safe.
A Dispatch that went back, or that waits for a way forward, shows nothing about public delivery.

### Reset and restore

NATS keeps the event stream, Envoy's buckets and the role stores in the volume `envoy-single-node_nats-data`, and Postgres keeps the auth service's state and the role holder generation in `envoy-single-node_postgres-data`.
Dispatch's database and its data volume are apart from both.

The role service numbers role holders under a generation, and a destination that recorded a higher generation refuses a lower one.
So never start the setup at or below a generation that a destination you keep has recorded.
While the setup runs, this prints the generation it holds:

```sh
docker compose -p envoy-single-node -f /var/lib/envoy-single-node/installation/base.compose.json \
  run --rm --no-deps --entrypoint envoy-infra provision roles generation show \
  --object 'postgres://role_generation@postgres:5432/role_generation?sslmode=disable&passfile=/run/envoy/database/pgpass'
```

Compare it with what each destination recorded: after an earlier restore, a destination can hold a higher one.

**To delete the setup's own data and start again,** find the highest generation that any destination you keep has recorded, then:

```sh
./single-node.sh stop
docker compose -p envoy-single-node -f /var/lib/envoy-single-node/installation/base.compose.json down -v
./single-node.sh start --retained-generation <that generation>
```

`down -v` deletes the setup's keys, passwords, stores and generation.
It keeps Dispatch's database, data volume and signing key.
`start` makes the generation one above the number you give, and reads it back, before any job provisions a store or any service serves.
Without the option it refuses, since the setup no longer has a generation of its own.
Give `0` only when no destination recorded a generation.
When you do not know the highest one, do not start the setup: after a guess that is too low, those destinations refuse its role holders.

**Never restore `envoy_role_leases` alone.**
This setup restores `envoy_role_leases` only as part of the whole NATS store (`envoy-single-node_nats-data`).
Neither setup writes the closing key.
Each step here that restores, removes or recreates `envoy_role_leases`, an empty recreation included, stops the listener and every other program that runs the old path before the bucket is absent or moving, in a way that a restart of Docker or of the machine does not undo (`./single-node.sh stop` stops the setup's `listener` and `dispatch`, and `restart: unless-stopped` keeps stopped containers down across restarts).
Start them again only once `role-service` answers `/readyz` 200, whose start finds `stamp` missing and recovers; otherwise an old-path listener can write a claim of generation 0 into the new bucket and destinations refuse its effect.
An ordinary start where `envoy_role_leases` still holds its `stamp` needs no such order.

**To recreate only `envoy_role_leases` empty** (when only that bucket is lost):

1. Run `./single-node.sh stop` and keep any external listener or other old-path program stopped persistently across restarts.
2. Do not restore `envoy_role_leases` from backup; while those programs stay stopped, run `./single-node.sh start` (which runs `provision` to recreate the empty bucket via `topology apply`, starts `role-service` and waits for `/readyz` 200 so recovery completes, and only then starts `listener` and `dispatch`).
3. Start any external old-path program only once `role-service` is ready.

**After restoring either setup volume, or after an unclean machine stop,** stop the setup first (`./single-node.sh stop`) and keep sessions and any external old-path programs stopped persistently while restoring the volume, then raise the generation before serving:

```sh
./single-node.sh stop
docker compose -p envoy-single-node -f /var/lib/envoy-single-node/installation/base.compose.json up -d --wait broker
docker compose -p envoy-single-node -f /var/lib/envoy-single-node/installation/base.compose.json \
  run --rm --no-deps --entrypoint envoy-infra provision \
  roles generation advance --recovery-id restore-$(date -u +%Y%m%dT%H%M%SZ) \
  --object 'postgres://role_generation@postgres:5432/role_generation?sslmode=disable&passfile=/run/envoy/database/pgpass'
```

`advance` raises the generation by one and prints it.
While the printed number is not above every generation that a destination recorded, run it again; each run takes a new recovery id.
Then start the setup (`./single-node.sh start` runs `provision` and waits for `role-service` to answer `/readyz` 200 before starting `listener` and `dispatch`):

```sh
./single-node.sh start --retained-generation <the highest generation any destination recorded>
```

`start` refuses while the generation is below the number you give.
For another project or state directory, use its own names in these commands; `base_config` in `installation/state.json` is the file's path.

### What the setup does not protect

The setup separates its principals only from processes that can neither run Docker nor run as root.
A process that can do either can read every volume, and so every service's token, key and password.
The Dispatch user is such a user.
Sessions of one OS user can read each other's key directory, and any process of that user can reach the issuer's socket and get a token for any session id.
So run sessions as an OS user with no Docker access, and run nothing else as that user.

Two more ways get past the low ports: a process that holds `CAP_NET_BIND_SERVICE`, and any process once `net.ipv4.ip_unprivileged_port_start` is lowered after the install.
Either can take a published port while its service is down, and read what a client then sends there.
An adopted Dispatch on a port above 1024 never had that protection, and each restart of it is such a moment.

Docker's network is no boundary against a process on the machine, which can reach a container's address.
The hub, the auth service, the listener, Postgres and Dispatch's answer about a project each check a credential there.

A setup that serves other machines, or that runs where any user can bind a low port, needs TLS, which this one does not have.
