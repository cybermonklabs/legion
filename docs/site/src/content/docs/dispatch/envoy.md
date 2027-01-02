---
title: "Envoy: how events reach Dispatch, Legion and the agents"
description: The Envoy listener and NATS under it, how GitHub webhooks, Slack mentions and Dispatch events reach subscribers, replying in Slack, topics, the notices of a role message Envoy did not deliver, the NATS grant a Legion daemon needs, running the listener, and running Envoy on one machine.
sidebar:
  label: Envoy
  order: 9
---

Envoy carries events between GitHub, Slack, Dispatch, Legion, and agent sessions. It has three parts:

- **NATS JetStream** holds the events. Events are messages on subjects under `notifications.`;
  the `ENVOY_NOTIFICATIONS` stream keeps those of GitHub, Slack, Dispatch, Legion and each
  session's inbox for 72 hours, and team topics (`notifications.team.<name>`) with them.
  GitHub continuous integration bodies and Dispatch receipts have their own streams. Envoy also
  keeps state in JetStream key-value buckets, such as pull request check results
  (`envoy_ci_state`). Listeners keep the stream at or above the
  deployment's `ENVOY_NATS_REPLICAS` ([Keeping the stream](#keeping-the-stream)).
- **The listener** is an HTTP service in front of it. It takes webhooks in and publishes them as
  events. Programs call its `/v1` API to publish, to send messages, and to read which sessions run
  and who holds a role.
- **The services for sessions.** Fan-out copies each event into the mailbox of each session that it
  is for, the read service hands the session its mailbox, and the role service keeps and delivers
  the messages to a role. So a session that was down or disconnected gets its messages when it is
  back ([Messages a session missed](#messages-a-session-missed)).

A program that is no agent gets messages with the command `envoy-follow`
([Follow Envoy's topics from a program](/legion/dispatch/follow-from-a-program/)).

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
notifications.github.unknown.unknown.installation   installation created, deleted, suspended, unsuspended or its new permissions accepted
notifications.github.unknown.unknown.installation_repositories  repositories added or removed
notifications.github.unknown.unknown.github_app_authorization   authorization revoked
notifications.github.<owner>.<repo>.push.branch.<ref> a branch push
notifications.github.<owner>.<repo>.workflow.<file>.<action>  a workflow run with no pull request
notifications.github.<owner>.<repo>.default_branch.workflow.<file>.<action>.<event>  the same run, when it ran on the default branch
notifications.github.<owner>.<repo>.pr_workflow.<n>.<file>.<action>  a workflow run that GitHub associates with pull request <n>
notifications.github.<owner>.<repo>.job.<run_id>.completed    a finished Actions job on the default branch, of a run with no pull request
notifications.github.<owner>.<repo>.ci.<event>.<action>       a CI delivery's copy, with the fields Dispatch's CI intake reads
notifications.github.<owner>.<repo>.stream.<n>.<type>         a watched pull request's GitHub Event Streams event (cipher's)
notifications.github.<owner>.<repo>.readiness                a changed branch ruleset, which can change whether a pull request is ready
notifications.github.<owner>.<repo>.body                     a pull request, review or push delivery once more, with its whole github_body
```

With `ENVOY_GITHUB_REPOSITORY_CACHE=on`, the webhook listener publishes on `notifications.github.repository_cache` after a branch push, repository rename or transfer, or default branch edit.
The payload names the repository and either the exact branch that moved or the repository's GitHub ID.
The daemon subscribes to this subject so it can recheck the affected value on demand, and passes each notice to the repository's cache, which fetches from GitHub on it.
While the setting is unset, nothing is published there, and the daemon learns of the change when what it knows is old enough to be checked again: 30 minutes for the head of a branch, and 24 hours for a repository's default branch or a new name.
A repository cache then fetches when an issue pod names a tip it lacks, or one hour after its last fetch.

An agent session receives `ci`, `stream`, `readiness`, `body` and `pr_workflow` topics only when its subscription names that kind in the kind position, the token after the repository.
For example, `notifications.github.<owner>.<repo>.>` and `notifications.github.<owner>.<repo>.*` take repository events other than those kinds,
and `notifications.github.<owner>.<repo>.pr.<n>.>` takes no `pr_workflow` topic.
To follow one, use `notifications.github.<owner>.<repo>.ci.>`, `….stream.>`, `….readiness`, `….body` or `….pr_workflow.<n>.>`.
The owner and repository may be wildcards (`notifications.github.*.*.body`), but a wildcard in the kind position does not replace the kind name.
Dispatch's intake leaves out `ci`, `stream`, `body` and `pr_workflow` and names two specific subjects itself, `….stream.*.merge_conflict` and `….readiness`.
Of the `readiness` messages it applies a ruleset's alone: it acknowledges those of check runs and commit statuses, which a listener of an older release still sends while its CI copies are on, and the merge window reads these checks from GitHub and the CI record.
While its NATS grant refuses those filters, Dispatch's intake uses the one filter `notifications.github.>`;
it then receives the `body` copies and `pr_workflow` topics too and acknowledges each without decoding it, so neither changes a merge window.

With `ENVOY_GITHUB_BODIES=on`, pull request, review and push envelopes carry `github_event` and
`github_body`. On the delivery's own envelopes (its `pr`, `review`, `mention` and `push` topics)
the body keeps only the fields their readers take: those Dispatch's merge window decodes, the
action, and the fields used to check the delivery's identity. Of a push's commits it keeps each
commit's `added`, `removed` and `modified` lists. It leaves out a pull request's and a review's
`html_url` and a push's `compare`, so a reader that needs more reads the body copy below.
If the projection does not fit, `github_body_omitted` identifies the delivery's object instead.
Other events, except the four kinds below, do not carry these fields. The capped `payload` is unchanged.
A `repository_ruleset` delivery of the webhook of the merge window's App
(`ENVOY_MERGE_WINDOW_APP_ID`) goes out as a `….readiness` envelope that carries no GitHub body:
its payload (`kind` `ruleset`) names the repository as `repo`, or, for an organization's ruleset,
the organization as `org` on the subject `notifications.github.<org>.~organization.readiness`.
It only starts the merge window's decisions, which read the branch's rules from GitHub.
The listener then publishes each pull request, review and push delivery once more, last, after the
delivery's CI copy records, on its repository's `body` subject under its current name alone: the
envelope the stream holds for the delivery, with the same `event_id`, `trace_id` and `issued_at`
when GitHub sent the delivery again, and the whole projection as `github_body`. The whole
projection keeps every field the event's decoder reads, push commit entries intact, and the fields
ctx-memory reads: the repository's and the installation's `id`, a pull request's `id`, `url`,
author `id` and `type` and assignees' `login`, a review author's `id` and `type`, and of an
edited pull request's `changes` the `title` and `body` it names, each as `{}`, without the old
text. A ruleset's readiness envelope gets no copy. A reader that needs the whole body reads that
subject. The copy is the whole projection, or the `github_body_omitted` marker where the copy does
not fit within the hub's max payload less 8 KiB, the hub refuses it as too large, or the delivery's
own envelope went as the marker. The omission is shared across a delivery's own envelopes: once one
goes as the marker, each one after it takes the same marker, even where its own cut would fit (a
mentioning review's `….pr.<n>.mention` envelope comes before its `….pr.<n>.review` envelope); the
ones before it keep their cut body. The listener logs `github body copy omitted` (`copy=marker`)
with the delivery, the topic, the marker's `body_bytes` and the reason when it stores a marker copy.
A copy write that fails for any other cause than its size fails the delivery (HTTP 503), so a
redelivery can store the copy. An attempt whose copy the hub refuses
even as the marker (its limit fell since the delivery's own envelope was stored) adds no copy, and
the delivery still goes; a copy an earlier attempt stored stays. After the delivery's required
work, the merge-state record included, and only with the time that work left, the listener then
logs `github body copy omitted` (`copy=left_out`) once, unless a bounded lookup finds a copy the
stream already holds. That lookup reads the body subject only over the time of the attempt that
stored the delivery's own envelope, widened by a minute on each side, for at most 5 seconds; a
copy stored outside that window, a lookup that fails and one with no time left read as no copy, and
the line is logged.

With `ENVOY_GITHUB_BODIES=on`, `issues`, `issue_comment`, `pull_request_review_comment` and
`sub_issues` envelopes also carry `github_event` and `github_body`. Each of the delivery's own
envelopes (its `issue`, `comment`, `mention` and `sub_issue` topics) carries the fields ctx-memory
reads to build the delivery's record, and no others, so ctx-memory reads none of these objects
from GitHub:

- every kind: the action, the repository's `id` and `full_name`, and the installation's `id`
- an issue: its `number`, `title`, `body`, `html_url`, `state`, `created_at`, `updated_at`, author
  `login`, `id` and `type`, assignees' `login`, and `pull_request` (as `{}`) where GitHub sends it
- an issue delivery that holds `changes`, such as an edit or a transfer: the `title` and `body`
  they name, each as `{}`, without the old text
- a comment: the issue's or pull request's `number`, and the comment's `id`, `body`, `html_url`,
  `created_at`, `updated_at` and author `login`, `id` and `type`

Of a `sub_issues` delivery the body keeps only the issue of the delivery's own repository:
`parent_issue` for `sub_issue_added` and `sub_issue_removed`, `sub_issue` for `parent_issue_added`
and `parent_issue_removed`. The other issue can be in a repository whose readers must not see it.
Values stay as GitHub sent them: an `assignees` list of `[]` stays `[]`, and an author of `null`
stays `null`.

ctx-memory requires all of these fields but the repository's `full_name` and `id`, the
installation's `id`, an issue's `created_at` and `changes`, and `pull_request`. ctx-memory reads an
issue whose body lacks `created_at` from GitHub. A body that lacks a required field goes as
`github_body_omitted` on each envelope. Its `body_omitted` names the field, and its `number` and
`object_id` name the item (the issue's or comment's `id`). These kinds get no `body` copy, because
their own envelopes carry the whole projection.

With `ENVOY_GITHUB_CI_COPIES=on`, the webhook listener stores a copy of a continuous integration (CI) delivery in `ENVOY_CI_COPIES` for up to 12 hours.
Leave it off until every Dispatch process runs the release that [searches needs by changed commits](/legion/dispatch/server/ci-lane/#needs-by-changed-commits).
The copy holds only the members of the body that Dispatch's CI intake reads, as GitHub sent them, except that a check run's `output.title` and `output.summary` each keep at most their first 2,000 characters; `githubbody.ProjectCICopy` names the members of each kind.
It copies `workflow_job`, `workflow_run`, `check_run`, `check_suite`, `merge_group`, `status` (using its state in place of the action), and a pull request's `enqueued` and `dequeued` actions.
Only the merge window's App (`ENVOY_MERGE_WINDOW_APP_ID`) can supply a `status` copy.
A copy past the bus's maximum payload is stored as a marker that names the delivery and object.
Dispatch reads a body-free receipt for every copy from `ENVOY_CI_RECEIPTS`, which retains receipts for up to 72 hours.
A receipt names its copy by sequence and by the epoch of the `ENVOY_CI_COPIES` stream that holds it: the stream's creation time in Unix microseconds.
The listener takes the epoch before it publishes the copy, and after the stream acknowledges the copy it asks the stream's leader for the epoch again.
It stores the receipt only when that answer is the epoch it took before the publish.
When the answer is another epoch or no stream, or the read fails, the delivery gets a 503 and that attempt stores no receipt; `envoy-dispatch redeliver-webhooks` asks GitHub to send failed deliveries again.
The listener stores the copy, its receipt and the CI lane's message before it writes its own CI records and before it notifies any session.
So a delivery whose record write is refused with a 503, and that GitHub never sends again, is still whole in Dispatch.
When the copy, the receipt or the lane's message is not stored, the listener still writes its records and publishes the delivery's envelopes, and then answers with the error of the store.

This check has a limit after a recreation.
A reply to a stream delete is evidence only about the server that sent it: a member that sees no group leader can send it, and so can the metadata leader when every peer of the group is offline, and nothing retires every former replica.
A server that still holds the deleted stream and counts itself its leader can then answer the read first with the old epoch, and the receipt names the old epoch with the new stream's sequence.
Dispatch still applies the copy when its consumer reads it from the new stream.
If that copy is lost first, the receipt cannot repair it: either Dispatch never records the delivery's CI state from events, or it keeps the receipt open and the merge window does not merge that head commit until a new push or until the operator clears the receipt.
When an answer names an epoch whose stream a newer one had replaced before the read was sent, the listener logs the WARN line `CI copy stream identity: a read answered the epoch of a replaced stream` and counts it in `envoy_listener_ci_copy_stale_epoch_answers_total`.
Before you delete or recreate `ENVOY_CI_COPIES`, and when you see that line, follow [Recreating `ENVOY_CI_COPIES`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#recreating-envoy_ci_copies).

Follow `notifications.github.<owner>.<repo>.ci.>` explicitly to receive these events; an ordinary repository wildcard receives neither the copy nor the receipt.
The webhook listener writes references and receipts only when a topic that a session follows matches the delivery's `ci` subject. The topic still matches while its session is disconnected.
A session's program reads the stored body by its reference. Where the body has ended or is too large, the session receives the message without it.
Each is kept for up to 72 hours, and a session that has not received it by then is told that messages may be missing.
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

A session that follows a topic that names the pull request by its number and matches
`notifications.github.<owner>.<repo>.pr.<n>.merge_state` (for example `pr.<n>.>` or
`pr.<n>.merge_state`) is told when the pull request's head conflicts with its base. A topic
that does not name the number, such as `notifications.github.<owner>.>`, owes no read and its
session is not told. The listener does
not broadcast this event on the GitHub subject: it stores one copy for each session that follows
the pull request, once for each head, from GitHub sources (`source: "github"`). The
payload (`kind: "merge_state"`) has `repo`, `number`, `url`, `head_sha`, `base_ref`,
`mergeable` (`CONFLICTING`) and `confirmed_at`. Dispatch confirms a conflict with two reads of one
head and base at least a minute apart. A push to the head or base, a new subscription and the
listener's merge-state store becoming ready each owe a read. No periodic read covers a lost
GitHub delivery.

The subject of that copy is the session's inbox, `notifications.agent.<session_id>`.
With `ENVOY_GITHUB_MERGE_STATE_FORM=on` on the webhook listener, it is `notifications.github._._.merge_state.<session_id>.<owner>.<repo>.<n>`, which reaches that session alone.
The payload and the message id are the same on both subjects.

See [Merge-state reads](/legion/dispatch/server/merge-state-reads/) for the store, retry schedule and limits.

The `checks` settlement leaves out the check suites of the verdict App (`ENVOY_VERDICT_APP_ID`)
and every `legion-verdict` run: the App's suite is the empty one GitHub makes on each push, and
`legion-verdict` is the Legion daemon's own output, not a CI result. A `legion-verdict` run of
another App is no verdict, so it is dropped too. A commit status named `legion-verdict` is no check
run: it stays in the settlement's `statuses` as an entry of its own.

The payload's `check_run_details` lists distinct current or unresolved check runs, including runs with the same name.
Each detail keeps its own outcome, check-run id, App, suite, URL, and recorded workflow identity.
`run_counts` counts current outcomes and unresolved membership; `failing_checks` links current failed runs.
`superseded_run_ids` names the recorded runs that others replaced; a run in neither it nor `check_run_details` is not shown to be replaced.
The short summary uses the run-level census, and says that the result is incomplete before any count where a run is unresolved.
The existing `check_runs`, status groups, `check_runs_by_app`, and `concluded_runs` remain name-level compatibility data, not evidence that every run passed.

Derive counts from complete readable nonempty details, even when supplied counts are unreadable.
Absent, empty, null, or unreadable details mean unknown run-level counts and result, even beside green legacy fields.
Only successful current entries in a complete readable nonempty detail list support an all-passed report.
A GitHub Actions suite holds settlement until its newest attempt has completed and GitHub's own run count shows that every member is recorded.
A run of a rerun that still reads unfinished after that is listed and counted as running or queued, and where a webhook has written the record the listener asks Dispatch to read its result from GitHub.
[Ordering pull request check settlements](https://github.com/cybermonklabs/legion/blob/main/skills/envoy/references/check-settlement.md) says how a consumer counts, keeps and orders these runs.

A `merge_group` payload has `kind`, `action`, `repo`, `head_sha`, `head_ref`,
`base_sha` and `base_ref`. Its action is `checks_requested` or `destroyed`.
A `destroyed` payload also has `reason`, why GitHub destroyed the group: `dequeued`,
`invalidated` or `merged`. A `checks_requested` payload has no `reason`, and neither does a
`destroyed` one from a listener older than the key.
Dispatch records the group for its merge window.

Repository authority events use numeric repository ids, not repository names, to end cached authority.
The supported repository actions are `created`, `deleted`, `renamed`, `transferred`, `publicized`, `privatized`, `archived` and `unarchived`.
The payload carries `kind`, `action`, `repository_id`, current `repo` and optional `installation_id`, all as strings.
Installation events carry `installation_id`, the installation's `account` login and the comma-separated `repository_ids` that GitHub lists.
Their actions are `deleted`, `suspend`, `created`, `new_permissions_accepted` and `unsuspend`, and, for `installation_repositories`, `removed` and `added`; `added` lists `repositories_added`.
If that list exceeds 2,048 characters, `repositories_truncated: "true"` replaces it and the event names every repository of the installation.
On such an event for an action that ends authority, Dispatch invalidates every repository.
An `added` event also names the added repositories, as `owner/name`, in the comma-separated `added_repositories`.
The actions `created`, `new_permissions_accepted`, `unsuspend` and `added` grant the App authority: on them Dispatch ends no authority and invalidates nothing.
On a grant, Dispatch marks each enabled architecture source that the grant reaches, in the transaction that claims the delivery, and asks GitHub nothing.
For `added`, those are the sources of the repositories that `added_repositories` names; for the other grants, the sources of the installation or of its `account`.
The mark makes a source whose last read GitHub refused for the App's access due for a read once that refusal is 5 minutes old.
An authorization revocation carries the sender's numeric `github_user_id`.

The listener publishes one envelope per delivery through the existing JetStream path.
Unknown delivery fields do not change its meaning, and unsupported actions publish nothing.
For an action that ends authority, Dispatch records delivery deduplication and durable invalidation before it acknowledges the message.
A failed durable write is retried.
Neither a publicized event nor a delayed event grants source access.
The `dispatch_github_authority` notification prompts hot-cache eviction, with durable generation checks after a reconnect.
The browser stream carries the ownerless `github_repository.invalidated` event.

A dot, white space, a `*`, a `>` or a control character in an owner, a repository, a ref name or a workflow's file name is written `_` in the subject, so `acme/site.io` is `notifications.github.acme.site_io`.
A redelivered webhook is recognised and stored once: an event is keyed by its `X-GitHub-Delivery` GUID.
The webhook overlap check measures whether copies delivered through separate App webhooks share a GUID.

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

A workflow run that GitHub associates with a pull request (its `pull_requests` list is not empty) has no `workflow` envelope.
It is published instead on `notifications.github.<owner>.<repo>.pr_workflow.<n>.<file>.<action>`,
once for each of the first two pull requests the run lists, with the `workflow` envelope's payload and dedupe key.
The listener logs `github pull request workflow copies dropped` with the numbers of any others,
and `github pull request workflow copy dropped` for a copy whose topic would be longer than the bus takes.
A subscriber to `notifications.github.acme.widgets.pr_workflow.42.pr_yml.completed` hears each finished run of `pr.yml` for pull request 42,
and reads its `run_id`, `run_attempt`, `head_sha` and `conclusion`.
A run on the default branch that GitHub associates with a pull request, and whose event is not `pull_request` or `pull_request_target`,
keeps its `default_branch` copy and its `workflow` envelope, and its `pr_workflow` envelopes go between them.
GitHub lists no pull request for a run of a fork's pull request, so that run stays on its `workflow` topic.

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
any envelope. The listener finds these records in its own copy of the CI records. While that copy does
not follow the store (until the listener has read them whole after a start, and again after a new
login to NATS, for example), it asks the store's leader for the records of the commit instead, for at
most four deliveries at one time. Only when that request fails, or has no answer within four seconds
with the wait for its turn included, does the delivery get a 503 (`github ci record failed`, or
`github ci suite record failed` for a suite). Such a delivery publishes no envelope, but its CI copy is
stored. The redelivery sweep, where Dispatch runs one, asks for it again if the App's webhook sent it.
Once the copy follows the store again, one line, `ci store asked in place of a copy that did not follow
it`, counts the deliveries that asked the store (`reads`), those that found a record (`found`) and those
that failed (`failed`). A delivery that found one record while the store could not read another one
counts in both.
A `workflow_run` delivery that names no pull request goes onto the same records with what it
says of its check suite: the event that started its run, its workflow file, its run id and its
attempt with that attempt's start and end. Each record it changes logs a `github recorded` line with
`pr`, that record's pull request, `suite_id`, `workflow_event`, `attempt` and `held="true"`; a
record past its bounds logs `github ci suite event record refused`. While the listener's copy does not
follow the store, it finds the records in the same way as above, and only a failed request gives the
delivery a 503 (`github ci suite event record failed`).
A `status` delivery of the webhook of the listener's own App (`ENVOY_MERGE_WINDOW_APP_ID`: hook
target type `integration` and that App's id) goes onto the records the listener holds of its commit
the same way, in `success`, `failure` or `error` alone, and is logged `github ci status record
refused` or `failed` the same way; a `pending` status, one whose delivery lists one to nine
branches none of which is at the commit, and a `status` delivery of any other webhook change no
record. Dispatch's own CI record keeps every state of each status, `pending` included, and no
creator (the [CI intake](/legion/dispatch/server/ci-intake/) guide).
Body-derived string fields in these two lines have each credential of a known form replaced by
`[redacted]`, and are then cut to at most 256 bytes, at a character boundary, before quoting;
`member_digests` is not cut, since a cut list would leave members out.
A delivery that finishes successfully logs `github delivery outcome` with `delivery`, `target_id` and `effect`: `published`, `ci-recorded` or `ignored`.
A CI-branch outcome also has `records`, the number of successful stores, including zero when all observations were ignored.
A delivery that names no pull request is `published` if it publishes a regular envelope (such as a finished Actions job on the default branch).
Otherwise it is `ci-recorded` with the `records` count if it changes any held records, `published` if it publishes another envelope, or `ignored`.
A `workflow_run` delivery that names a pull request is `published` when it publishes a `pr_workflow` envelope.
A stored CI copy changes the outcome to `published` only for `workflow_job` and `workflow_run`.
A failed delivery logs no outcome, unless only its merge-state record failed, though it may have recorded or published some observations before the failure.
Fields in these lines are quoted except the numeric `records` and `attempt`.

An unread error returned while recording a CI observation makes the delivery answer `503`
and publishes no envelope, but its CI copy is stored.
Other readable records of the commit still take the observation.
This read error takes precedence over a record-bound refusal, regardless of their order.
A refusal at an overflow-marked record's own bound permits the delivery to continue; a
storage-size refusal answers retryable `503`.
A new record is not created while its pending attempts are listed but unread.
Existing records still take updates without that creation-time read.
The precheck and post-create application of pending attempts are separate.
If a new fault interrupts the latter, an ERROR names the pending key; that error does not
retry the delivery or prove later recovery.

Each CI record has a bound of 384 KiB. A write that would take a record past it stores the record's
run list compressed, as `packed_runs`: every check run with its result, its link, its times and its
attempt. The record drops no run, so a run that a later one replaced keeps its own result and link
where a further re-run makes it current again. A packed record says `runs_whole` false beside the
list and holds a suite `packed_runs` that never completes. So a listener that cannot read the list
settles nothing from the record, while it still records the head's deliveries, and a Dispatch that
cannot read it takes no CI result from the record. Two readers need no list, since the record holds
the newest run of each check name beside it: the merge window, where CI events do not serve Dispatch,
and the copy that Dispatch keeps of a merged commit's runs. A record has no whole run list where it
holds that suite and no packed list that can be read, where an entry of the list names no run, where
the list takes more than 4 MiB unpacked, and where an earlier build dropped the runs of a suite and
marked it `trimmed_attempt` or `trimmed_through`. Dispatch then takes no CI result from the record,
though those two readers still take its newest run of each check name, and a completed suite that
lacks its runs holds the head, until a listing of the head brings the runs back. Until then this
listener writes the suite `packed_runs` in the record, so that no earlier listener settles what is
left.

A head's settlement has a bound of its own, 983,040 bytes, and lists each current run and the id of
each replaced one. A head with several thousand check runs can pass it while its packed record still
fits. The listener shortens no settlement to make it fit, so such a head gets no further one, not even
one that gives each check name's newest run alone. A settlement published before stays the head's
last, and can say that every check passed although one has failed since. The listener measures the
settlement when it publishes it, not when it records a delivery: while one workflow run's start is
not recorded yet, no run of its jobs' names counts as replaced, so the settlement lists each of them
in full. Past the bound the listener logs `checks settlement refused` and keeps the refused state's
hash in the record as `refused_hash`. The record still takes every later delivery, and the listener
tries the settlement again once what it reports changes: the head's current runs, suites or
statuses, its list of runs becoming whole, or the merge window's result. While the record lacks a
workflow run's start or attempt, or its list of runs is not whole, the listener asks Dispatch to read
the head, at the growing pauses of a held head.

Where the packed record would pass its bound, or the list takes more than 4 MiB unpacked and so is
not packed, the record keeps none of the delivery's observation and is marked overflowed. Where the
mark itself would pass the bound, the record also drops its run history, which no reader reads from
an overflowed record, and may then pass the bound by the mark's 18 bytes, to at most 393,234 bytes.
A record that is larger still, as one stored before this bound can be, is emptied: its checks,
suites, statuses and claim go too, and it keeps its head, its overflow and webhook marks, and its
count of settlements. The bucket sets no value limit of its own, and the NATS server's `max_payload`
is 1,048,576 bytes. A claim of a settlement and Dispatch's hold of a verify request are writes of
the record too: one that would take it past its bound marks it overflowed in the same way, publishes
nothing and logs `ci record refused a settlement's mark past its bound` once. A delivery's refusal
logs `github ci record refused` (or its `suite`, `suite event` or `status` form), the line the
webhook-refused alarm counts, whose error names the record's key,
`<owner>.<repo>.pr<number>.<sha>`. The delivery goes on and is answered `200`, as a redelivery of it
would meet the same full record. A redelivery that meets the refusal again logs the line behind
`redelivery <delivery>: `, which the alarm does not count, so the alarm counts each delivery's first
refusal only. An overflowed record refuses in the same way each later
write that would change it; a refused job-attempt or dropped-run note logs `github CI job attempt
refused` or `github dropped CI run note refused`, which the alarm also counts, and the note still
goes onto the commit's other records. Dispatch reads an overflowed record as one that holds no whole
run list, and the record stays overflowed until the bucket's age limit removes it, 7 days after its
last write, or the pull request gets a new head. A size refusal from NATS itself leaves no mark and
answers `503`, so a redelivery can store the delivery once NATS accepts it.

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
`chat:write`, `files:read`, `channels:history` and `groups:history` bot scopes and the `app_mention` bot event.
An installation that uses the standalone intake receiver sends Slack webhooks to the receiver's `/webhook/slack` route.
The receiver checks the signature and stores the request in the cloud queue.
The listener reads that queue and passes the delivery through the same Slack handler.

A session gets a mention only while Envoy knows the whole list of private projects that Dispatch writes, since a
Slack message names no project. Until that list stands, the mention waits. After 72 hours it ends, and the session is not told.
So an Envoy without Dispatch gives no session a mention.

The two history scopes are what a thread read needs: Slack's `conversations.replies`, which an
agent calls to read the thread of a mention posted inside one, needs
`channels:history` in a public channel and `groups:history` in a private one, and answers
`missing_scope` without them. An app made from an earlier version of the manifest, which listed
only `app_mentions:read` and `chat:write`, does not hold them: an operator adds them to the app's
bot scopes and reinstalls the app to the workspace.

`files:read` is what a file read needs: Slack serves a file posted in a channel, at its
`url_private` on `files.slack.com`, only to a bot token that holds the scope, and answers any other
request with a redirect to its sign-in page. With it, every session that the broker grants the token
to can download every file in every channel, private channel and direct message the app is in, and
read a file's record with `files.info`. `files.list`, which lists them, answers only where the
broker grants the token outside its airlock: behind the airlock, the proxy refuses it (below). A
session whose credential names a private project is left out only once the token carries the tag
`project-channels=slack` (below); without the tag it gains the same access. An app made before the
manifest listed the scope does not hold it: an operator adds it to the app's bot scopes and
reinstalls the app to the workspace.

A mention of the app is published under the Slack team's and channel's ids, and a mention inside a
thread a second time under the thread's root, its timestamp's dot written `_`:

```text
notifications.slack.<team>.<channel>.mention                  every mention in the channel
notifications.slack.<team>.<channel>.thread.<root ts>.mention  a mention inside that thread
```

Its payload carries `channel_id`, `user_id`, `text`, `ts`, `thread_ts` (inside a thread) and
`bot_id` (when a bot posted it). A message that carries files adds `file_count`, the number of
its files, and `files`, a list of the first ten, each an object of the file's `id`, `name`,
`mimetype` and `url_private`: the payload never holds a file's content or a token.

An agent in one of Legion's own pods (the daemon's controllers and workers) replies in a thread, or
posts a new message in a channel, with the `slack_post` tool, as the same Slack app. The listener
holds no Slack token: the tool asks the [Secrets Broker](/legion/broker/) for the agent secret that
`SLACK_POST_SECRET_NAME` names, the app's bot token (`xoxb-…`), through the broker's own client
(`agent-secrets <secret>=SLACK_POST_BOT_TOKEN --reason … --wait 0s -- <poster>`), which puts it in
`SLACK_POST_BOT_TOKEN` of the one process that calls Slack's `chat.postMessage`, never the
session's. That `NAME=VARIABLE` form needs `agent-secrets` from cybermonklabs/legion#6752 on: an
older client asks the broker for the whole word, and the tool reports that nothing was posted.
The operator sets the variable in the daemon's pods under `runtime.kubernetes.pod.env`, as in
`SLACK_POST_SECRET_NAME: LEGION_SLACK_BOT_TOKEN` (under the tmux runtime, in
`runtime.tmux.pane_env`), and stores the token in the broker's store with owner `shared`, tier
`agent` and `--requesters` naming the service the daemon's pods prove, such as
`--requesters legion-daemon`, so the broker grants it at once to that service's sessions, the
Legion daemon's pods and its controller's among them, and to no other. Under the tmux runtime a
pane's token acts for the person its box's exchange entry names and proves no service, so there
the list names that person, which also admits that person's other sessions. Without that list, the
broker grants a shared agent-tier secret to any session that asks. Where the variable is unset,
empty or not an uppercase secret name (capital letters and digits joined by single underscores),
the tool asks the broker nothing and posts nothing. The app's token serves Legion's own pods: a
deployment sets `SLACK_POST_SECRET_NAME` in any other agent session to its own Slack bot's secret,
or leaves it unset there and names another Slack tool in its instructions. The app needs the
`chat:write` bot scope and must be added to each channel it answers in. A request still waiting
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

An agent reads a file the same way: the broker's client puts `LEGION_SLACK_BOT_TOKEN` in the
environment of one `curl`, which sends a `GET` of the file's `url_private` with the token in an
`Authorization: Bearer` header, and the session never holds the token. The `envoy` skill's
`references/sources.md` holds the command. Where the broker grants the token behind its airlock,
the airlock puts the token only into calls to the hosts that the secret's proxy entry names, so
that entry names `files.slack.com` beside `slack.com`. Once the token carries the tag
`project-channels=slack`, a session whose credential names a private project cannot read a file
with it, as it cannot read a thread.

Legion posts only in Slack channels and never sends a person a direct message. The tool refuses a
`channel` that is not a channel's id, one starting with `C`, before it asks the broker for
anything: a direct message's id (`D…`), a person's (`U…` or `W…`, which Slack delivers as a direct
message), a `G` id, which Slack gives a group direct message, or a channel's name. It then reads
the conversation with Slack's `conversations.info` and posts nothing when Slack calls it a direct
message or a group direct message (`is_im` or `is_mpim`) or the read fails, since Slack says only
those fields, and not the id's prefix, tell a group direct message from a channel. The one failed
read it posts after is the airlock's `403 CHANNEL_NOT_ALLOWED`, which a private project's grant
answers to every call but its post; the proxy then asks Slack about the post's channel itself.
Behind the airlock, the broker's proxy carries only a short list of exact calls of
`LEGION_SLACK_BOT_TOKEN`, whoever's grant it is: a few reads, this post to a `C` id, and a file's
download. Before a post that carries the grant's placeholder, it too checks the channel by
`conversations.info`.
So a session that spends the token through `agent-secrets` with its own call cannot send a direct
message either
([A private project's secrets](/legion/broker/concepts/#a-private-projects-secrets)).

## How Dispatch's events arrive

Dispatch publishes every change it records to NATS itself, under the thing it belongs to:

```text
notifications.dispatch.issue.<PROJECT>.<KEY>.<type>      an issue, e.g. issue.updated, ask.answered
notifications.dispatch.document.<PROJECT>.<slug>.<type>  a project document
notifications.dispatch.project.<PROJECT>.<type>          project settings
```

Dispatch publishes each event of an issue, or of a document that an issue owns, once, on the subject that names the issue's project.
Only `check_in.changed` is not published there: it goes to the sessions it names (below).
A session that follows the issue by its key alone, `notifications.dispatch.issue.<KEY>.>`, gets the event too, because Envoy matches either form of the topic.
A program that reads the stream itself finds the event only on the subject that names the project.

Unlinked project documents and project settings keep their own subjects.

To print the next document event published within 30 seconds, run `go run ./cmd/natstail -subject 'notifications.dispatch.document.>' -count 1` from `packages/envoy`.
Set `ENVOY_ALLOW_REMOTE_NATS=1` where `envoy.json` names a server on another machine.
Where that server requires a user, also set `NATS_NKEY_SEED_FILE` or `NATS_SERVICE_TOKEN_FILE`: `natstail` never uses `envoy.natsSeed`.

Workflow records go out on a family of their own:

```text
notifications.dispatch.record.<PROJECT>.<KEY>.<type>     step.recorded, plan.recorded and milestone.recorded
```

Each write of a step record or of a run's plan that sets a field appends one `step.recorded` or `plan.recorded`; a write that sets none appends none.
A change to a milestone, including removal, appends one `milestone.recorded` with `issue`, `id` and `removed` in its payload.
When an estimate changes, `expected_change` gives its `before` and `after` values, with null for an absent estimate.
Each event is a row of Dispatch's event log that no issue owns, so it leaves the issue's update time, sequence and unread mark alone.
On the subject, the event carries `id`, `issue_key` and `project` (the issue the record is about), `type`, `seq` 0, `quiet: true` and the payload.
A step or plan carries the record as its route answers it (`GET /api/v2/issues/<KEY>/steps` for a step, with `plan_document` null), with `id` the workflow node's id and `changed` the fields of the record that write set.
`changed` names each field the write stored, a field it stored as null among them: a default plan's first write names `artifact_id` and `version`, which it stores empty.
So a reader learns each run's plan, when each run of a step started and ended, its result, and the step a failed or stopped run sent its task back to (`returned_to`).
A run's `attempt` is its place among the issue's runs of its task, step and kind as that write left them: a later write of another run of the same step can move it with no event of its own, so a reader that needs it current orders those runs by `generation`, then `started_at` (a run with none first), then `id`.
While a project is private, Dispatch's event lists and its live feed give a reader who does not see every project the run's place at the read among the runs that the reader sees.
A listener cannot count them, so while a project is private, a frame leaves `attempt` out.
The records wake no session, and a session's Envoy plugin shows them only to a Legion controller; a controller that wants them subscribes to `notifications.dispatch.record.<PROJECT>.<KEY>.>`.
A session receives the records as it receives an issue's events.
A record can reach a reader twice, since the outbox sends a failed send again, and the records of one run can arrive out of order, since each write's record is sent on its own: keep one copy per event `id`, and take a run's newest write by event `id`, which rises with the order the run's writes committed in.
An event past the largest message the bus takes, as a plan of thousands of tasks can be, goes out as Dispatch's stand-in: its payload holds only the payload's short fields (the record's `id`, `issue` and `changed` among them) and `payload_omitted: true`, and the event keeps its `id`.
A reader that needs the rest uses `GET /api/v2/events?after=<id - 1>&limit=1` and checks that the `id` of the event in `items` matches the notification.
The global event logs and the live and resumed WebSocket feeds show a record only to readers who can see its issue.
The stored step, plan and milestone records have a null `issue_key` and name the issue in `payload.issue`.
An agent that wants a run's state reads `GET /api/v2/issues/<KEY>/steps`.
A check-in reminder, `check_in.reminded`, is also a record of the issue and no event of the issue: its `issue_key` is null and `payload.issue` names the issue, so it moves no unread mark.
Dispatch publishes it on no subject, so no session gets it; a reader of the issue's project sees it in the global event logs and the live and resumed WebSocket feeds.

Each build's `notifications.dispatch.server.started` announcement carries `emits`, currently `["step.recorded", "plan.recorded", "milestone.recorded"]`.
It also carries `emits_fields`, the fields the build adds to events that existed before it, each `<event type>:<field>`.
Dispatch stores both lists in the build's row of `server_build_announcements`.
A row without the lists is a build that publishes none of these records and adds no field.
While a release rolls, a process of the release before that holds the outbox reads a record row as a row with no owner and settles it unpublished, so the writes it settles reach no message; after a rollback it settles so every record row the newer build wrote and had not yet published.
A build is announced only once every process with a current heartbeat serves it, so the writes of a roll forward come before the newer build's `announced_at`, and a rollback in the middle of a roll announces nothing; a process whose heartbeat has lapsed can still write after that time.
A reader that needs every write therefore reads the tables `workflow_nodes` and `workflow_tuples`.

All of them are kept in the stream. Some are also delivered straight to an agent:

- An issue with a route sends its waking events to that role or session.
  Dispatch reads the route when it publishes the event, normally up to about 125 ms after the commit, and later when it tries again.
  So a role set as the route right after a person created the issue can get `issue.created` too.
- Every session that follows an ask gets its answer, edits, resolution, and replies on its own
  inbox topic.
- A person's reply to a comment reaches every session that wrote a comment in its thread, and
  every session that wrote the document the thread is on. A person's new comment on a document
  reaches every session that wrote the document. Each arrives on the session's own inbox topic. A
  copy sent to a session because it follows the thread carries `follows_thread: true` beside the
  event, and the session's card says why it got the comment and how to leave.
  A session leaves a thread with `dispatch unfollow --comment <id>` (`DELETE
  /api/v1/comments/{id}/followers/{session_id}`, where `{id}` is any comment of the thread): the
  thread's later replies, their edits and deletes, the edit and delete of its first comment, and,
  where the session wrote that first comment, the thread's resolution and reopening no longer
  reach it, whether it wrote in the thread, wrote the thread's document, or wrote the issue's spec
  on an issue with no route and no session claim. A reply that mentions it still does, as the
  mention. The session that holds the issue's claim still gets the reply, and so does the session
  the issue is routed to: as both stand when the reply is written, or, with
  `DISPATCH_RECIPIENTS_AT_COMMIT=off`, when the outbox sends it. A later comment of the session in the thread rejoins it,
  and so does `dispatch follow --comment <id>` (`PUT` on the same path), which also lets a session
  hear a thread it never wrote in. Each change appends `thread.follower_added` or
  `thread.follower_removed`, naming the thread's root comment (`comment_id`), the session and who
  made the change (`by`); a person can move any session, which then hears of it on its inbox
  topic. An ask's thread is the ask's: its comments answer `409 ASK_THREAD`, and
  `dispatch unfollow --ask <id>` leaves it.
- The session holding an issue's claim gets, on its own inbox topic, a person's answers,
  hand-backs and resolutions of asks, comments (new, edited, resolved or reopened) and messages on
  that issue. A message a person sends to one session reaches only that session.
  The write records at the event's commit every session that the event goes to, whatever the reason.
  With `DISPATCH_RECIPIENTS_AT_COMMIT=off` Dispatch instead reads the claim's holder and the route when it sends the copy.
  A recorded session still gets that copy when, before Dispatch sends it, the session unfollowed the ask, left the comment's thread, or lost the issue's claim or its route.
  With either value, an edit written while a mention of its comment is still being sent waits for that mention where the session left the thread, or only wrote the document of an issue that another session claims: the session gets the edit if the mention fails, and nothing more if it arrives.
  A role route's copy reaches whoever holds the role when the copy is delivered.
  In every case Envoy withholds a private project's event from a session whose credential does not name that project.
- On an issue with no route and no session holding its claim, a person's comment, and its edit,
  reach every session that wrote the issue's spec (its primary document), on its own inbox topic.
- A `check_in.changed` event goes only to the sessions that its payload names, `session_id` and `previous_session_id`, on each one's own inbox topic, and on no topic of the issue.
  It shows no card and starts no agent turn, also for a Legion controller.

Following an ask or a comment thread returns `400 FOLLOWER_INPUT` if the trimmed session ID has more than 1,024 bytes, or contains a dot, a wildcard (`*` or `>`), whitespace, or a control character.
Dispatch uses the ID as one UTF-8 token of its NATS address, so a slash is allowed.
A limited member gets the same code for each session of which Dispatch knows no login that names the project of the question or the thread, or, where that is in no project, one that the member sees.
Unfollowing an ask or leaving a comment thread can still remove an older entry with an invalid ID.
Only a person can remove one whose ID has more than 1,024 bytes: Dispatch refuses what a session with such an ID writes in its own name with `400 ACTOR_KIND`.
Dispatch skips an invalid stored direct destination without dropping the event for its other recipients.

A session reached more than one of these ways gets one copy. A new comment that mentions a session
arrives there once, as the mention, when the mention reached it; when the mention's send fails,
the session still gets the comment on its own inbox topic, as the route, a follower, an author or
the claimant. While the mention is still being sent, Dispatch holds that copy back until the mention
has arrived or failed. One copy is not guaranteed: when the mention's receipt times out, Dispatch
records it as failed though it may have landed, so the session can get the comment twice, once as
the mention and once on its inbox topic. A Retry of a mention also sends the comment again,
with a higher attempt number, as a new request. A session treats every other further copy as the
same comment. A comment's edit reaches every one
of these sessions, mentioned or not; a resolution or reopening reaches the route, the claimant, the
ask's followers and the thread root's author (unless that author left the thread), mentioned or
not. Each waits behind the new comment while that comment waits on its mention. Anything else on an
issue, including every event an agent makes outside an ask the session follows, reaches an agent
only if the agent subscribes to it.
[Dispatch for agents](/legion/dispatch/for-agents/#what-reaches-you) covers this from the agent's
side. Because the stream keeps them, an agent whose connection was down when one of these was
published still gets it when it reconnects
([Messages a session missed](#messages-a-session-missed)).

An issue with no priority of its own takes the priority of the nearest issue above it that has
one. When a write to another issue changes that priority, or the issue it comes from (a change or
a clear of an own priority above it, a move or a detach of an issue above it), Dispatch appends
one `issue.updated` on the issue, in the same transaction as the write and with the writer as its
actor, and publishes it on the issue's topic. Its payload is the whole issue without its strategic
priorities (`advances`, `advances_revision`), which no published event holds, and its `changed` names
`resolved_priority`, `priority_from` or both, whichever moved, and nothing else: an own P0
set or cleared on an issue under a P0 issue names only `priority_from` on each issue under it that
takes its priority from it, since their priority stays P0. The event is quiet: its envelope says
`quiet: true`, it wakes no route or claimant, and a session subscribed to the issue's topic is not
shown it. The stream keeps it, so a reader that follows each issue's priority, such as the Legion
daemon, reads it there.

Dispatch appends one `check.state_changed` whenever the settled state, the supporting result
references or the failed CI runs to report of a `before_merge` check at a head change. The optional
`failed_ci_run_ids` lists completed job failures for the notice. `results` names only the
results that determine the check's standing. The daemon uses the failed run IDs, not the results,
to avoid sending the same failure to the same worker twice for one task and head.

A failed read of continuous integration (CI) leaves that check's last published state in place.
If a check has no published state, a failed read leaves it without one. Events for other checks
can still list it in the set. When repositories share the same commit, a failed read in one
also preserves the published state of that check at the commit in the others.
Dispatch retries the read.
A CI record that is missing or overflowed is no failed read: it is an answer, and Dispatch publishes
the check as `unknown` for `read_failed`.
The results routes report failures they encounter when they read CI, regardless of the last state published.
A reset of the event log publishes no state again: until a check's next event, only a change of its
state counts as a change.

Some `check.state_changed` events carry `quiet: true` in the payload and the envelope, and a session
subscribed to the issue's topic is not shown them. A check's state of no result (`state: no`,
`reason: no_result`) before any CI run of the check ended at the head is quiet where the check
held no state at the head, as each check of a push's new head does and as a check a version of the
Verification document adds does at each open head, or where the check already held a state of no
result there: it tells a session of no change it can act on. A state of no result that replaces a
pass, a fail or `unknown`, or that follows a CI run that ended proving nothing (`neutral`,
`skipped`, `cancelled`), is not quiet. The `yes` of a check new at a head that already holds states,
as a check a version of the Verification document adds is, carries `quiet: true` too, since a check
added alone makes no head ready; its fail and its `unknown` do not. Where a version removes a
check and no check's own event at a head carries the head's new set, Dispatch publishes the set
form (`check: null`) there. The form is quiet unless the removal can make the head ready.
Dispatch wakes followers if a removed check lacked a pass and every remaining check has a pass or
was last published with one. The last published state counts because a check's CI may be unread, and
because the check may leave before its new state is published. The results routes still read current
evidence. The stream keeps quiet events for readers that follow check states, such as the Legion
daemon.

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

### A message that can come twice

After a crash, a program can be unable to tell whether its agent had read a message.
It then shows the message again, with a line that says that it may be a repeat.
An agent can act twice on such a message, for example send a mail twice.

### Asking an agent to unsubscribe

`DELETE /api/v2/issues/<KEY>/subscribers/<session_id>`, or the same path under `/api/v2/artifacts/<id>` for a project document, asks a session's own program to end the session's subscription to that issue or document.
It is a request, not the end of the subscription:

- Dispatch appends one `subscription.remove_requested` event, without `pending: true`, and answers `202` with the write's recipients in `write_recipients`.
  Each call is a request of its own, also while another one is open; a call sent again under one `Idempotency-Key` is one request.
- Dispatch then asks Envoy to take the topics out of its list of what the session follows, unless the request is reported by then.
  If that fails, the request stands.
- The program reads its session's open requests with `GET /api/v2/agents/<session_id>/unsubscribe-requests`, ends what it follows, and reports each request with `PUT /api/v2/agents/<session_id>/unsubscribe-requests/<event_id>/report`.
  The report is a `subscription.removed` event with `reported: true` and the request's event in `request_event_id`.
  Dispatch sends it to no agent.

A person asks it for any session that they may see, at a browser or with a credential that holds the `person` scope.
A session asks it for itself alone, with a credential that proves the session.
A credential that neither holds that scope nor proves a session, such as the shared token, gets `403 OAUTH_SCOPE_REQUIRED`, whether or not it names one in `actor`, and Dispatch records nothing.
The session's subscription then ends in the agent's own program, or a person unsubscribes the agent on the page.

The Envoy plugins of Oh My Pi, Claude Code and Codex do this.
A Claude Code session that keeps no host records ends the topics when the request's message arrives and reports nothing, so the request stays open.
The program ends each request once: it takes the topics out of what the session follows, then out of Envoy's list of the session, and reports the request when Envoy has confirmed that or the session follows the topic again.
It asks for open requests at its start, after a gap in the session's messages, and at a new connection three days after Dispatch's last answer.
Where Envoy refuses, the request stays open, the agent is told once, and the program tries again at its next start.

A request has no time limit and nobody can take it back, so it also ends a subscription that the agent makes before its program acts.
Until the report, the subscriber lists show the session with `unsubscribe_requested: true`, also where Envoy's records name none of the topics any more, for as long as Envoy knows the session.
A reader who may not see a session, by the rule of the agents list, gets no row for it, and a request to unsubscribe it answers as for a session that follows nothing: `404 SUBSCRIBER_NOT_FOUND`, or Envoy's own failure.
A `subscription.removed` event without `reported: true` is a request too, and no sign that the agent has stopped.

## Topics and subscriptions

| Topic | What it is |
| --- | --- |
| `notifications.agent.<session_id>` | One session's inbox. Direct messages, ask follow-ups, replies in threads it wrote in and has not left, comments on documents it wrote, a person's answers, comments and messages on an issue it has claimed, comments on an issue with no route and no session claim whose spec it wrote, and claim changes arrive here. |
| `notifications.dispatch.agent.<PROJECT>.<session_id>` | Dispatch's messages to one session, where Dispatch's setting `DISPATCH_SESSION_COPY_FORM` is `on`. `<PROJECT>` is the event's project, or `_` for none. The session gets them as part of its inbox, with no subscription. With the setting unset, they arrive on the session's inbox topic above, but for what Dispatch sends to one session at `DISPATCH_SESSION_DELIVERY=envoy`, such as a direct message or a mention, which always arrives here. |
| `notifications.role.<PROJECT>.<role>` | A role, held by one session at a time, under the role's own project, or `_` where its name holds no project. Dispatch writes a role's topic in this form, whichever project the message is about. The role service keeps each message for up to 72 hours and gives it to the session that holds the role. |
| `notifications.role.<role>` | The old form, which names no project. Envoy reads it as the role under the project that a Legion role's name holds, and as the role under `_` for any other name. |
| `notifications.dispatch.issue.<PROJECT>.<KEY>.>` | Every event of one Dispatch issue. |
| `notifications.dispatch.issue.<KEY>.>` | The old form, which names no project. A session that follows it gets the same events. |
| `notifications.github.<owner>.<repo>.pr.<n>.>` | Every event of one pull request. |
| `notifications.legion.<project>.controller` | A Legion project's controller, from a Legion daemon of an earlier release. A current daemon sends its controller notices to the controller's role, `notifications.role.legion-<project>-controller`, once the controller's session holds that role live. |
| `notifications.slack.*.<channel>.mention` | Every mention of the Slack app in one channel, whatever the team. |
| `notifications.team.program.<name>` | Messages of a program of the deployment, under the source `program`. Envoy's publish route takes a message there from nobody. |
| `notifications.team.<name>` | A team topic you name, such as `notifications.team.deploy-squad.all`. The stream keeps it like every other notification topic, so it reaches each session subscribed to it once, also one that was away or restarted, and a session that subscribes later gets nothing published before it followed. A publish through the listener is answered once the stream stored it. A publish to a `notifications.` topic no stream subject captures is refused by name, since nothing would store it for a session to read; so is a publish to a topic outside `notifications.`, and one to a topic with a part between two dots that is empty or holds a `*`, a `>`, white space or a control character. On a subscription to such a `notifications.` topic, nothing reaches the session until a stream subject captures it. |

The `envoy_subscribe` and `envoy_unsubscribe` tools add `notifications.` to a short topic before
they send it to Envoy. For example, `github.acme.widgets.pr.7.>` is sent as
`notifications.github.acme.widgets.pr.7.>`. Envoy takes only `notifications.` topics;
it takes no topic whose first token is a wildcard. A subscription to `<subject>.>` also
covers `<subject>` itself, so subscribing to a pull request's `.>` gets its lifecycle events as
well as its comments and checks. Removing `<subject>.>` also removes `<subject>`, unless the agent
subscribed to `<subject>` by its own name: that subscription stays until the agent names it. A
person who removes a subscription in Dispatch ends the same topics.

Both tools answer with the same fields in Oh My Pi, Claude Code and Codex.

| Tool | Field | What it holds |
| --- | --- | --- |
| `envoy_subscribe` | `added` | The topics that the session follows from now on. |
| `envoy_subscribe` | `already` | The named topics that the session followed before. |
| `envoy_subscribe` | `refused` | Each `topic` that Envoy refuses for the session, with its `reason`. The session does not follow it. |
| `envoy_subscribe` | `warnings` | What is wrong with a named topic, for example that no stream captures it, or that it is empty. |
| `envoy_unsubscribe` | `removed` | The topics that the session no longer follows. |
| `envoy_unsubscribe` | `kept` | The topics that stay: the session's own inbox and the topics of its role. |
| both | `registration_error` | Why Envoy did not take the change. The session saves the change and tries again. Without this field, Envoy took it. |

Where the session's records do not hold the change yet, a restart can undo it. Claude Code and Codex
then say so in `warnings`, which `envoy_unsubscribe` has only in that case. Oh My Pi answers
`saved: false` instead.

Both tools are refused while the session stops, and `envoy_subscribe` is refused while inbound
messages are off. A refused call changes nothing.

The listener's publish route (`POST /v1/messages/publish`) and send route
(`POST /v1/messages/send`) take the source `dispatch` from Dispatch's own account alone and the source `github` from no caller, since a
session shows a message under either as Dispatch's delivery or as GitHub's event, and the source
`legion-daemon` from no caller: a Legion daemon publishes its GitHub API use, the `github_rate`
messages on `notifications.envoy.github_rate.<account>._`,
`notifications.envoy.github_rate._app.<app id>` and
`notifications.envoy.github_rate._none.legion-daemon`, straight to NATS on its own connection, and
a reader takes each as that daemon's. They take the source `program` from no caller either: a
program of the deployment publishes under it straight to NATS, on the topics under
`notifications.team.program.`. The publish route refuses a body whose `source` is
`dispatch`, `github`, `legion-daemon` or `program` with `400` naming `source`, on every topic. With
`ENVOY_LISTENER_SOURCE_CHECK` on, that `400` names `source_session` instead where the `source_session` is
a publisher's name, except on a topic under `notifications.team.program.`, `notifications.envoy.exceptions.`
or `notifications.legion.` (but for `notifications.legion.<project>.controller`). The refusal of a
field that needs a role topic (`connected_only`) answers first. Dispatch sends its messages to a
role to the role service itself, and gets `503` for one that it sends through the publish route. The publish route
refuses a topic under `notifications.dispatch.`, `notifications.github.`, `notifications.ci.`,
`notifications.envoy.` or `notifications.team.program.`, and a daemon's agent input
(`notifications.legion.<project>.input.v1.`), with `400` naming `topic`, under any other source. With
`ENVOY_LISTENER_SOURCE_CHECK` on, it judges the sender before such a topic: a `source` that may not
publish there is refused naming `source`, and a `source_session` that is a publisher's name is refused
naming `source_session`. Three of these keep the refusal that names `topic`: `notifications.team.program.`,
and `notifications.envoy.exceptions.` and a daemon's agent input, where only source `envoy` is refused
naming `source`. The send route refuses sources `github`,
`legion-daemon` and `program` with `400` naming `source`, and takes source `dispatch` only from a request whose
identity token proves Dispatch's principal (`ENVOY_DISPATCH_PRINCIPAL`): any other caller, and
every caller of a listener that names no principal, is refused `403` naming `source`, before the
target is read. The request line of a refused send (`listener send`) records its status and its
source. A refused message is not
stored, and every other source (`agent`, `human`, `envoy`, `slack`,
`whatsapp`, `ghostwispr`) is taken. Every Dispatch send carries source
`dispatch`, so a Dispatch whose listener names no `ENVOY_DISPATCH_PRINCIPAL`, or that presents
no identity of its own (`ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` in
Dispatch's settings), sends no direct message through the listener's send route. A message to a
session that the listener knows neither a list nor a presence of still goes where Dispatch has
NATS, unless it is `connected_only`, since Dispatch publishes it
on the session's subject itself (`QueueForUnknownSession`).

With `DISPATCH_SESSION_DELIVERY=envoy`, Dispatch sends no direct message through this route.
It asks the listener's endpoint `sends_resolve`, which judges the message as this route does, and then stores it on the stream itself, under the message id that this route would use and on the subject that this route uses for a send with a `project`.

On a send with the source `dispatch`, Dispatch's principal can set the optional field `project`: the key of the project that the message's event belongs to, or `_` for an event of no project.
With it, the listener stores the message on Dispatch's own subject for the session, `notifications.dispatch.agent.<project>.<session_id>`, and the envelope's `topic` is `notifications.agent.<project>.<session_id>`.
Without it, the listener stores the message on the session's inbox, `notifications.agent.<session_id>`.
The message id is the same on both subjects, so the stream stores a message and its repeat once, whichever subject each one names.
The listener answers `400` naming `project` to every other caller that sets the field, to a source other than `dispatch`, and to a value that is neither `_` nor a project key.
A listener whose NATS user may not publish under `notifications.dispatch.` answers `403` to such a send and stores no copy on the session's inbox instead.

An issue's topic, a session's inbox and a role's lane each have a second form that names the
project too: `notifications.dispatch.issue.<PROJECT>.<KEY>.>`, `notifications.agent.<PROJECT>.<session_id>`
(`_` for no project) and `notifications.role.<PROJECT>.<role>`. A session
receives each event in either form, whichever form it subscribed with. A subscription or a role
claim that names the form without the project is kept as written. The answer to a publish to a role in that form
carries a warning that names the form with the project.

Some subscriptions in the form without the project receive no event of an issue: those with a wildcard that fits only the subject without the project, such as `notifications.dispatch.issue.*.comment.created`.
The form that receives them is `notifications.dispatch.issue.*.*.comment.created`.

Dispatch writes a role's topic in the form with the project alone, with the role's own project or `_`: in the `topic` of a message for the role, and in the destinations that it records for an event.
It reads a stored destination in either form.
The publication id of a copy and the keys that order and match copies stay in the form without the project.

A publish to a role through the API goes to the [role service](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/role-service/README.md).
It stores the message, gives it to the session that holds the role, and keeps it for up to 72 hours while no holder confirms it.
The listener answers within four seconds:

| Answer | What it means |
| --- | --- |
| `200` | The message is stored for the session that the answer names as `holder`, with its `holder_state`. |
| `202` with `kept: true` | The message is stored, and no live session holds the role. The next session to hold it gets the message. |
| `404` with the reason `unclaimed` or `holder_lapsed` | Nothing is stored: no live session holds the role, and the request names no `source_session`, so nobody could hear that the message ended unread. |
| `409` | Nothing is stored: the request sets `connected_only: true` and no live session holds the role, or its key already names another message to the role. |
| `410` | The message under this key has ended unread. Send it under a new key if it still matters. |
| `403` | The holder cannot take the message's delivery mode, or the role works for a project that the request's credential does not name. |
| `413` | The message is larger than the role service keeps. |
| `429` | The sender sends too much ([The sender limit](#the-sender-limit)), or the role service limits it. |
| `503` with `Retry-After` | The role service took no message now. With the code `maybe_stored`, it may have stored this one. Send it again under the same key. |

An answer names a holder only where the caller may see that session.
A `404` for a role's name without a project also names each role of the same name that a session holds under a project, where the caller may see it.
The role service keeps each message by its own rule, so the listener refuses a publish that sets `keep_for`.
It also refuses one with `keep: false`, except from a Legion daemon or from a request that names no sender.

When a message to a role ends unread, the role service tells its sender: a session in its own mail, a Legion daemon on [its own subject](#notices-of-a-role-message-envoy-did-not-deliver), and Dispatch with a notice of its own.
A message that Dispatch sends to a role goes to the role service on Dispatch's own NATS connection, with `DISPATCH_ROLE_DELIVERY=service`.
The listener answers `503` to one that comes through its API.

`GET /v1/roles/<role>` names the live session that holds a role, with its `holder_state` and `last_seen`.
Where no live session holds the role, the answer is `404` with the reason `unclaimed` or `holder_lapsed`.
It is `503` while the role service gives no answer, and for Dispatch, which asks the role service itself.

Envoy keeps an event that Dispatch routes to a role while no live session takes it.
The role service's mailbox keeps the event for up to 72 hours while no holder confirms it.
Dispatch also stops retrying a role's copy 72 hours after its first try, before it sends again.
At either end, Dispatch stops and writes one comment.
An event of the controller feed has no retry limit.
The comment names the event and the role and says when Dispatch first tried to send it, or that the time is not known.
It says when Dispatch stopped, why, and what to do.
Where Envoy did not confirm whether a copy arrived, the comment says that Dispatch does not know whether the event reached the role.
It is on the event's issue, or on the issue of the document the event is about, or on the project document.
An event whose project document is deleted gets no comment, only a line in the server's log.
Dispatch writes the comment itself, so the comment notifies no route and is not sent to the role either.
A role of another project than the comment's is "a role of another project" there, and an event that tells of another project's issue, such as `child.status` or a check's result, is "an event" without its times and reason:
the server's log has the rest.

A comment or a message to a role gets such a comment too when it ends undelivered.
It can end when the role service kept it to its end, the role service gives a final refusal, or Dispatch gets no final answer before its retry deadline.
Dispatch stops retrying a post to a role at most 72 hours after its first try.
A comment or a message to another target keeps its existing bound: at most 24 hours after its write when first tried in that day, and otherwise at most 72 hours from the earlier of its write and its attempt's creation.
A post to a role that Dispatch never tried follows that same rule until its first try.
A message meant only for a running session still ends after its first day.
The comment is on the issue or the project document that the post is on.
It names the post and the role, says when Dispatch first tried to send the post, when it stopped and why, and what to do.
Where one of the tries may have arrived, the comment says that Dispatch does not know whether the post reached the role.
Dispatch writes none for a post that was deleted, for a mention that an edit took out, and for a post whose later attempt is on its way or arrived.
It also writes none where somebody who wrote the post, or asked for one of its tries, may not see a project that the role's name gives: only the server's log then tells that the post ended undelivered.
A role of another project is not named in this comment either.

## Messages a session missed

A session reads its messages at the NATS servers, with a login of its own.
No message needs the session to be there when it is published:

- Fan-out (`envoy-fanout`) copies each message of the stream into the mailbox of each session that
  it is for: one to the session's inbox or to another subject that names the session, and one on a
  topic that the session follows.
- The [read service](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/catchup/README.md) (`envoy-catchup`) hands the session its mailbox in order. The session
  confirms each message once it has it, and gets again what it has not confirmed.

So a message published while the session was not running, was restarting or had lost its connection
reaches the session once it is back, up to 72 hours later.

The NATS payload limit (1 MiB by default) bounds a message with its headers. The listener answers a
send or a publish past it `413`, naming the message's size and the limit, and a GitHub or Slack
delivery `422`.

A message that Dispatch sends to one session or to a role, such as a comment that mentions it, a direct message or an event of an issue routed to it, always fits into that limit.
Dispatch leaves 8 KiB of the NATS payload limit free in each of them.
One that does not fit that way arrives with its long parts left out: it keeps its ids, its project and its author, its payload carries `payload_omitted: true`, and the session's Envoy plugin reads the text from Dispatch, or names the route that reads it.
The plugin reads the text alone. So where a comment on an issue or a document also lost the replacement text of a suggestion or the passage it stands on, its card names them in `left_out`, with the route that answers the whole comment.

- **What comes this way:** the session's inbox, `notifications.agent.<session_id>` (direct
  messages and Dispatch deliveries), the messages to a role it holds, and the
  topics it follows that the stream keeps, such as an issue's
  `notifications.dispatch.issue.<PROJECT>.<KEY>.>`.
- **What does not:** anything published on a topic before the session followed it, and anything
  on a topic that no stream subject captures.
  The listener refuses by name a publish to such a `notifications.` topic, since no session would
  ever receive it.
  A session that follows it receives what the stream stores once a stream subject captures it.
- **When a message counts as delivered:** an Oh My Pi session answers once the message is in its
  session file.
  A Claude Code session answers once its plugin has put the message into the session's
  conversation: the row the plugin's mod added to the turn running, the prompt it submitted while
  the session was idle, or, under Legion's bridge, once Claude Code took the message as a user
  message.
- **Nothing runs late:** a BTW delivered before, or published before the session's connection
  began, starts no side turn: an Oh My Pi session shows it as one inert notice, and a Codex or
  Claude Code session shows it as a card. A Claude Code session that keeps no records passes it
  over, since the question was asked while the session was not taking messages.
- **What comes back after a break:** everything that the session has not confirmed, in the order it was published:
  messages on the session's inbox topic, `notifications.agent.<session_id>`, and on the topics it
  follows, such as an issue's `notifications.dispatch.issue.<PROJECT>.<KEY>.>` or a team's
  `notifications.team.<name>`, up to 72 hours old.
  Where messages for the session ended before it had them, the session hears once that messages may be missing.
- **Nothing runs late:** a person's Send or Aside, a Steer or a BTW that comes back this way is
  shown as a message only, since a person's input run late could act on an old instruction. The
  session does not take it as the person's turn and does not answer a BTW. A BTW that comes back
  is not asked: an Oh My Pi session shows it as one inert notice once it is idle (a turn
  running when it comes back ends first), and a Codex or Claude Code session shows it as a card,
  which starts a turn in an idle session. Where Dispatch already has its answer, a Codex or Claude
  Code session shows nothing. A Claude Code session that keeps no records passes it over.
- **Once:** the session records what it was shown, in its transcript (Oh My Pi) or in a record file
  (Codex and Claude Code), so a restart or resume does not show a message again. Oh My Pi's records
  stay as long as the conversation, and the plugin of Codex and Claude Code never removes its file.
  A Claude Code session that keeps no records remembers up to 20,000 messages shown in
  72 hours. An Oh My Pi session counts a message shown only once its
  transcript holds it: a message handed over while a turn runs waits in memory until the turn
  takes it, and one still waiting when the session stopped is shown after the restart. A
  message the session fails to show three times is replaced by one notice naming it and saying
  how to read it.
- **A repeat after a crash:** a crash can make the session show a message again; it is never lost.
  An Oh My Pi session shows a message again where its transcript did not hold it yet, and adds a line that begins `This may be a repeat`.
  A task subagent that stops before its model has answered a message to its own address gets that message once more, with the same line.
  If it stops again without an answer, its parent gets the message.
  A notice that gives an ended subagent's mail to its parent puts those words in a `repeat:` field instead.
  The line or field also comes with a message that the agent has not had, such as one still waiting when the session stopped, since the session cannot tell the two apart.
  A Codex or Claude Code session shows a message again only where its conversation does not hold it yet, and adds the same line where it cannot tell whether the agent had it.
  After `/new` or `/resume` outside a pod, a Codex session can also show a message that the session before it had shown, where that session cannot be read for a minute.
  A Claude Code session that keeps no records shows again a message that it had shown and not yet recorded, and adds no line.
  An agent can act twice on a message that shows again, for example send a mail twice.
- **A person's message once:** a Claude Code session records each attempt before it asks Dispatch to
  accept it, and keeps that across a restart, so no restart spends an attempt twice.
  It also records which Dispatch message each delivered row of the conversation is, which is what
  shows a person's own message once in the live view.
  Both are in its record file, or in `${CLAUDE_PLUGIN_DATA}/turns/<session id>.json` for a session
  that keeps no records.

## The session list

`GET /v1/sessions` lists the `live` sessions, and the `unresponsive` ones as well when it is asked
with `include=unresponsive`; `GET /v1/registry/<session_id>` answers for one and takes the same
selector, so without it an `unresponsive` session is a `404` that still names that session's
`state` and `last_seen`.
`GET /v1/sessions?ids=<id>,<id>` lists only the named sessions, in the same rows and under the
same selector, and leaves out an id that names no session it would list. It takes at most 200
distinct ids (`listenerwire.MaxSessionQueryIDs`), and refuses more with `400` naming the bound and
`ids`, and a request that sends `ids` more than once with `400` naming `ids`. An `ids` whose escape
does not decode is dropped as if it were not sent, so it does not count as a second `ids`.
`dir` and `title` keep a session whose directory or title holds the value, and `machine` one whose
`host` or `machine_id` is the value. `subagents=false` leaves out a session whose title ends
`(@<name> subagent)`, `untitled=false` one with no title, and `exclude_ids=<id>,<id>` the sessions
it names, such as the caller's own; `subagents` and `untitled` take only `true` or `false`, and
`exclude_ids` takes the bounds of `ids`. A request that sends `machine`, `subagents`, `untitled`,
`exclude_ids` or `limit` more than once, or one of them with an escape that does not decode or that
a semicolon that is not escaped joins to another pair (`title=a;limit=5` is `400` naming `limit`),
is `400` naming the key, and so is an empty `machine` (`machine=`). A query of more than 10,000
parameters, Go's default bound for a query (`net/url`), is `400`. `machine`, `subagents`,
`untitled` and `exclude_ids` apply after the caller's own view and the hold on private projects, so
what they keep or leave out tells nothing of a session the caller may not see. `ids` applies before
that hold, and `dir` and `title` once it has judged the session's own projects, before its roles and
topics.
`listenerwire.SessionsQuery` holds these keys for a Go client.

Without `limit`, the answer is one array of every session the selectors keep, in the order of the
session's id, from one read of the sessions' presences: each session comes once, however
sessions start, leave or change meanwhile. `include=unresponsive` adds the sessions whose newest
presence is older than the live window. `limit=<n>`, from 1 to 1000
(`listenerwire.MaxSessionPageLimit`), answers the first n of those sessions, cut after every
selector, the caller's own view and the hold on private projects have applied, in the same array,
and the header `Envoy-Total`: how many sessions those kept. An answer holds every session the
selectors keep when it has no `limit`, or when its `Envoy-Total` equals its row count. No answer
continues another: there is no next link and no token. An empty, malformed or out-of-range `limit`
is `400` naming `limit`.
While the listener cannot read which projects are
private, a request from any caller but Dispatch gets `503` with `Retry-After: 1` and no rows, its
body's `code` and `reason` both `private_projects_unknown`, once a listed session that `ids`, `dir`
and `title` keep needs that list to be judged, whatever `limit`, `machine`, `subagents`, `untitled`
or `exclude_ids` it sends.
Besides each session's id, title, directory, topics and roles, each answer carries the
session's `state` and its `last_seen`, and the plugin the
session names in its presence:

| Field | Oh My Pi | Claude Code |
| --- | --- | --- |
| `plugin` | `@sjawhar/pi-envoy` | `@sjawhar/claude-envoy` |
| `plugin_version` | the published package's version (a source checkout reports its committed `package.json`, which names no release: a release commits nothing, and the build job writes the version into the manifest it packs) | the published `@sjawhar/claude-envoy` version Claude Code installed, or `source` when it runs from outside Claude Code's plugin cache: a copy built with `bun packages/claude-envoy/scripts/build.ts --out <dir>` and loaded with `--plugin-dir <dir>`, the one way to run a checkout's plugin, since the checkout holds no `dist/` and ships the Dispatch skills only through that build |

The `envoy_sessions` tool of the Oh My Pi and Claude Code plugins shows the two fields too.

### Live, unresponsive, gone

Each process of a session sends its presence when it starts and every 90 seconds, and says when it ends.
A session's `state` is computed from `last_seen`, the time of its newest presence, and from nothing
else: not from its place in the list, not from a process, a terminal pane or a transcript's
modification time.

| State | What it means |
| --- | --- |
| `live` | Its newest presence is at most 5 minutes old. |
| `unresponsive` | Its newest presence is more than 5 minutes and at most 1 hour old. **It is not dead.** It keeps its issue claims, and a message sent to it is stored and reaches it when it answers again. |
| `gone` | Its newest presence is more than 1 hour old, or Envoy holds none of it, as after it said that it ended. |

The listener's two bounds are fixed.
Dispatch judges a role route's holder by `ENVOY_SESSION_LIVE_WINDOW` and `ENVOY_SESSION_GONE_HORIZON`, whose defaults are the same two values, so leave both unset.

So read `state`, never the length of the list: a session missing from the default list has not
ended, and a session that reads `unresponsive` is working.

`GET /v1/registry/<session_id>?include=unresponsive,stopped` also answers for a stopped session that Envoy still holds the list of topics of.
In each row, `delivery` is `consumer`.

## Notices of a role message Envoy did not deliver

`notifications.envoy.kept.daemon.<PROJECT>.<role>` carries a stored notice to the Legion daemon of
project `<PROJECT>` when a message the daemon sent to that role ends unread.
The role service stores it, and the daemon reads it through a durable consumer, which
keeps its place while the daemon is down ([below](#the-nats-grant-a-legion-daemon-needs)).

The subject lies under Envoy's kept lane, `notifications.envoy.kept.>`. So the stream stores it, the
publish route refuses it, and no session's mail brings
it. A host user (`natsgrant.Host`) holds `notifications.>`, so on a host whose deployment
renders one, every session can read the notices of every project, and none can write one: the user's
denies name the subject. The notice belongs to the project in the token after `daemon.`, whatever
project the role's name gives.

A notice's id is its stored message's `Nats-Msg-Id` header. The daemon reads none of its parts and
applies one id once: it applies the notice in the transaction that marks the id applied, and
acknowledges it only once that transaction has committed. The `dedupe_key` of the body is the key
of the original message, and `reason` says why that message ended:

- `expired`: no read of the message was recorded while Envoy kept it.
- `recipient_refused`: the session that held the role took the message and refused it.

What the daemon does depends on the original message:

- **A notice of its outbox to an architect.** The daemon queues no copy and ends that notice with one
  warning, `outbox notice ended undelivered: Envoy reported it <reason>`, which names the issue.
  Where that notice was a catch-up that named a person's decision or approval, nobody read it, so
  the daemon owes the architect that decision again, unless a later message has told it since. After
  `expired` it queues one new catch-up that names it. After `recipient_refused`, and for a tree
  whose architect can hear nothing now, as one that is done or waits for its slot, the architect's
  next start names it. While the tree is in the run that sent the catch-up, a decision that a newer
  approval has replaced does not come back as long as that approval stands. A request for changes on
  a later version ends it, and the older request may then come back beside the newer one. Once the
  tree was admitted again, and until its design step is registered again, the daemon no longer holds
  what may have replaced a decision: every request for changes, every answer and every approval that
  was kept as a decision comes back, and the catch-up tells the architect to read each. The approval
  that the admission keeps does not come back then: it stands already. An approval of a step that was
  not registered at the admission comes back, since the admission did not decide on it.
- **Another message of its own,** whose key begins `legion-outbox:`, `legion-answer:` or
  `legion-update-ask:`: an outbox notice to the controller, an answer, an update ask, or an
  architect's notice that the daemon no longer knows. It knows the key of such a notice for 7 days
  where the key names a creation time, and without an end where it names none. For each of these,
  the daemon ends nothing and writes one warning,
  `stored notice of this daemon's own send that it does not settle: nothing is queued again and
  nothing ends`, with the key, the reason and the lane, and the issue and kind where the summary
  names them.
- **A message of any other key.** The daemon writes nothing.

A reason the daemon does not know ends nothing. Where the original message is a notice to an
architect, the daemon logs the reason once at warning, `stored notice of a reason this daemon does
not know: nothing is queued again and nothing ends`. For any other message it writes nothing. It
acknowledges the notice either way, so the next one goes on.

## The NATS grant a Legion daemon needs

Legion's daemon reads Dispatch events, Envoy's wakes and notices of unread
role messages through five durable consumers per project.

- `legion-go-<project>-dispatch` reads `notifications.dispatch.issue.>` and, with unscoped intake,
  the `project.updated` and `project.access_changed` events of each project its issues' ranks depend on.
- `legion-go-<project>-wake` reads `notifications.legion.wake`, Envoy's shared wake subject.
- `legion-go-<project>-wake-project` reads the project's own public wake subject,
  `notifications.legion.<token>.wake`, where `<token>` is the project's letters and digits in lower case.
- `legion-go-<project>-private-wake` reads the project's own private wake subject,
  `private.<project>.notifications.legion.wake`.
- `legion-go-<project>-kept` reads `notifications.envoy.kept.daemon.<project>.>`, the
  [notices of unread role messages](#notices-of-a-role-message-envoy-did-not-deliver).

The daemon opens both readers of its project's own wakes at each start, whatever the project's privacy.
A wake that stands on two of these subjects acts once, by its event id.
A new or lost reader of the project's own wakes starts at the beginning of its subject, so a wake
that waits for its retry is not lost with the reader. A wake that the daemon applied, or that
somebody discarded with `legion intake discard`, does nothing when it is read again.
A wake for a session that this daemon does not know is acknowledged and stays unmarked, so that the
daemon of another project on the same database can apply it.

With `scoped_nats_intake` the daemon opens four more consumers, each under its own filter.
`legion-go-<project>-project` and `-project-access` read those Dispatch project events, and
`-private-dispatch` and `-private-project` read the daemon's own private subjects.
The daemon acknowledges each message once it has handled it.
Boot creates each of these new Dispatch consumers at the place that the daemon's database holds for it.
Where the database holds none, the consumer begins at the old Dispatch consumer's (`legion-go-<project>-dispatch`) acknowledgement floor plus one, or at the first message of its own subject where the old consumer already has its scoped filter.
Where the database holds none and the daemon has no old consumer, it starts them at the next message.

Two services of Envoy report wakes:

- **Fan-out** wakes a session that has unread mail and runs nowhere. It looks for the first time 60
  seconds after the mail came. A session runs nowhere once its newest presence is more than 300
  seconds old. Each absence gives one wake. Fan-out also sends one `delivery_ready` for a session
  once its mailbox has all that its first list of topics asks for.
- **The role service** wakes a role that has a message and no live holder (`role_message`).

The wake of a public project goes on two subjects: on `notifications.legion.wake`, and on that project's own wake
subject, `notifications.legion.<project>.wake`. The wake of a private project goes on
`private.<project>.notifications.legion.wake` and on no other subject. The wake of a session with no
project goes on `notifications.legion.wake` alone.
The daemon sends its own notices to roles and to the
controller through the listener's HTTP API, or to the role service itself with `role_service: true`.
The listener reports no wake.
The listener's publish route refuses every wake subject, the shared one and each
`notifications.legion.<token>.wake` for any one token, with `400` naming the subject.
It also refuses each topic that does not begin with `notifications.`, a private project's wake subject
among them.

The daemon uses these fixed consumer names.
The hand-off consumer uses `legion-go-<token>-answers`, where `<token>` is the project's letters and digits in lower case.
No daemon release opens `legion-go-<token>-answers` yet.
In `legion.yaml`, `consumer_names` accepts only `fixed`; an absent key or one with no value (null) uses that default.
The loader refuses `fresh`: the daemon's database pool refuses the statements outside a transaction that fresh names need.
Write `consumer_names: fixed`, or remove the key.
An empty string or any other value is refused.

For those consumers, the NATS user the daemon connects as needs the permissions of the table below.

When `envoy-infra:gcp:NatsHub` or `envoy-infra:gcp:ClusteredNatsHub` renders this user, its
`daemon` field set to `true` selects `core.DaemonPermissions()`, which is this table, and the hub
adds the publish denies of the protected consumers that a daemon does not own. That set cannot hold
the delete of the daemon's earlier consumers (below), so a daemon user of either hub that should
delete them sets `permissions` instead: the table's entries, that delete, and a copy of those
publish denies. A hub adds none of those denies to a `permissions` user's rules.
Without the copy, the user can create, drain and acknowledge every consumer of the stream. Take the
list from the configuration that the hub renders for a `daemon: true` user, and copy it again when
the hub's `protectedConsumers` or its `envoy-infra` release changes.

| Publish | Subscribe |
| --- | --- |
| `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` | `notifications.github.repository_cache` |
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
back on `_INBOX.>`.

With shared intake, `legion state` uses `STREAM.MSG.GET` to read the timestamp of a consumer's
oldest waiting message when the daemon does not hold the message. NATS does not answer a refused
request. In this case, `legion state` still shows the waiting count and reports the age as
unavailable. With scoped intake, the daemon reports the age only when it holds the message.

For repository recovery and admission holds, the daemon uses short-lived consumers to ask the
stream leader about matching Dispatch events. These requests use `CONSUMER.CREATE`. While the last
matching event is not confirmed, recovery changes nothing and tries again.
An unanswered probe cannot establish that a quiet consumer reached a hold's target.

The daemon does not ask for the stream's info, which can disclose subject names:
`$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` is in the grant, and no part of the daemon uses it.
The login of a `daemon/-/-` entry does not hold it.

Once its consumers are open, the daemon requests deletion of its project's retired
`legion-go-<project>-dispatch-server` consumer.
With unscoped intake it also requests deletion of the retired `legion-go-<project>-github` consumer.
It sends one `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.<consumer>` request for each name and
counts a "consumer not found" answer as done.
The table holds no consumer delete, since the delete names the project and
`core.DaemonPermissions()` takes none. So a `gcp:NatsHub` or `gcp:ClusteredNatsHub` user with
`daemon: true` is refused the delete at every start, and so is a daemon the NATS auth service
admits by its service token under a `daemon/-/*` entry, which the service answers with the same set.
A `daemon/-/-` entry grants the `-dispatch-server` delete for the account's own projects.
It grants no delete of `legion-go-<project>-github`, and a daemon with scoped intake asks for none, so
a consumer of that name from an earlier release stays on the stream. It holds back no message, and
nothing under that entry can read it.
A start under that entry deletes `legion-go-<project>-dispatch-server`, so do not start the daemon where messages wait in that consumer which `legion-go-<project>-dispatch` will not deliver.
That is so where they are older than the place of `legion-go-<project>-dispatch`, and where neither the hub nor the daemon's database has a place for it, since it then begins at the next message.
A user of either hub that should delete the retired consumers sets `permissions` in place of
`daemon` and includes the table's entries, the applicable delete subjects for its project and a
copy of the publish denies that the hub renders for `daemon: true`, as above.
A daemon whose user lacks the delete still starts. NATS does not answer the delete it refuses, so
the daemon waits two seconds for it, logs `NATS refused the daemon a permission` with the subject
at error and `intake: an earlier release's durable consumer's delete was not answered in time` at
warn, and leaves the consumer on the stream. The server logs a `Publish Violation` naming the
subject, which an `aws:NatsService`'s `auth-error` log filter counts into its `AuthErrors` metric.
A release that renames one of the daemon's consumers adds the old name to those deletes, so its
delete goes into the grant before that release reaches the daemon.

The builder's consumer subjects end in `>`, but the auth service and the GCP hubs add literal
denies for each configured protected durable that the daemon does not own.
The broker requires `BROKER_NATS_LEGION_PROJECTS` and `BROKER_NATS_LISTENER_MACHINE_IDS`, nonempty
space- or comma-separated lists of the hub's project keys and configured listener machine ids.
For static listener ids with interior spaces or characters a service entry cannot carry, give the machine-id list as `json=` followed by a JSON string array.
Render both before deploying a broker that requires them; it refuses absent, malformed, repeated
or inconsistent lists.
A daemon on this user or on a `daemon/-/*` entry still reaches every project's daemon durables and
unlisted consumers on the stream, so only its own filter keeps another project's notices from it.
It can also create a push consumer whose delivery subject is any subject at
all, so it can send the stream's messages to subjects it may not publish to itself: role lanes,
other clients' inboxes, `agentstream.*.control`. Treat the daemon's seed as a credential of the
whole stream and of every subject a push consumer can deliver to.
The wide grant may create such a consumer under any name but that of a configured protected durable that the daemon does not own, and it goes on delivering after the entry is narrowed.
So read the consumers of `ENVOY_NOTIFICATIONS` (`nats consumer report ENVOY_NOTIFICATIONS`, then `nats consumer info`), and look at each that has a delivery subject.
Keep `delivery-events`, `legion-state-events` and `delivery-jobs`, which are Dispatch's: an older Dispatch needs `delivery-jobs` during a roll and after a rollback.
Where you do not know who owns another one, ask first, and delete it only once you know that no service uses it.
The broker lets no login delete a consumer that has one of the daemon's own names (`packages/envoy/natsgrant/protected.go`), so such a one stays until a login from outside the broker that may delete it does so.
The daemon's `_INBOX.>` subscription
also receives every reply any client on the server gets, key-value reads and watch updates
included. Under a `daemon/-/-`
entry NATS itself refuses a daemon the stored notices of a project outside its account's exchange
projects.

At each start the daemon sets the filter of every consumer that its release opens, and the consumer keeps its place in the stream.
A consumer that its release does not open keeps the filter that it has, another project's included, and the scoped grant lets the daemon pull every consumer that the broker's release lists.
To read the filters, list the stream's consumers named `legion-go-<project>-*` and `legion-go-<token>-answers`, `<token>` the key's letters and digits in lower case, with their filters, as a NATS user that may read them (`nats consumer report ENVOY_NOTIFICATIONS`, then `nats consumer info`).
Each filter must be one of those that `DaemonConsumers` in `packages/envoy/natsgrant/daemon.go` gives that name.
Where such a filter differs, run a daemon release that opens the consumer.
No daemon release opens `legion-go-<token>-answers` yet.
Where that consumer exists with another filter, set the one that `DaemonConsumers` gives it by one consumer update, and do not delete the consumer.
Send the update under the daemon's own account, with replies below that account's own inbox prefix (`natsgrant.InboxPrefix`): its login may set that filter and no other.
Leave the consumer's other fields as they are, and read its filter and its place back.
Try this on a staging hub first, with messages that wait and messages in hand.
The start of a daemon under `daemon/-/-` is finished once each consumer that `DaemonConsumers` in `packages/envoy/natsgrant/daemon.go` names has the filter that it gives that name, and `legion-go-<project>-dispatch-server` is gone.
Each start asks the hub to delete that consumer, so restart the daemon where the list still shows it.
A `legion-go-<project>-github` that an earlier release left does not keep the start open: `DaemonConsumers` gives it no filter, and the scoped grant lets the daemon read none of it.

Before the entry becomes `-`, the broker must run `legion-envoy-v74.0.0` or later, and the daemon `legion-v42.0.12` or later.
An earlier broker still lets a daemon at `-` read `legion-go-<project>-github`.
An earlier daemon can open that consumer at its start, or read the info of `ENVOY_NOTIFICATIONS`.
At `-`, a broker of `legion-envoy-v74.0.0` or later refuses it the consumer, and one whose scoped grant does not hold `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` refuses it the info too.
A daemon that is refused either does not start, so upgrade the daemon before the broker.
With `role_service: true`, the daemon starts only with `scoped_nats_intake: true` and its own service token, and its error names the setting that is missing: only a `daemon/-/-` entry lets it send to the role service.
So to bring a daemon back to an earlier release, first take `role_service` out of its `legion.yaml`, then set its entry to `daemon/-/*`, then bring the daemon back.

Where the daemon already runs on the hub, keep the broker entry at `*` while enabling `scoped_nats_intake` on the daemon release.
Once it runs with the new calls, and the broker runs an Envoy release that lists each consumer of that daemon release, switch the broker entry to `-` and restart the daemon to replace its existing grants.
A project whose daemon does not run on the hub needs none of the steps under an entry that is still `*`.
Give the broker the entry `daemon/-/-` first, with the broker and the daemon at the releases above, and the broker on an Envoy release that lists each consumer of the daemon's release.
Then start the daemon with its own service token and `scoped_nats_intake: true`, and check as above that the start is finished.
Where an older daemon of the project ran on that hub before, this start takes over its consumers, and opens the new Dispatch consumers as above.

Before each opt-in to `scoped_nats_intake`, run `packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> --project <KEY> --context <kube-context> --daemon <namespace>/<deployment> <first-scoped-release-commit>`.
It checks the image pin and the image that each pod of the daemon's Deployment runs.
Opt in only on `GATE OPEN` (exit 0): `GATE SHUT` (exit 1) means the pin or a running daemon is older than the commit, and `UNKNOWN` (exit 3) means one of them could not be read.
A project whose daemon runs no pod gives `GATE SHUT` where its pin is too old, and `UNKNOWN` where its pin passes.
For a project with `replicas: 0` or `daemon: false` in the project manifest, the gate does not read the pin and gives `UNKNOWN` whatever the pin is.
On either `UNKNOWN`, before the first start, read from the commit of the pinned image that it holds the first scoped release's commit.

Before the first private project of a stack turns private intake on, all of these must hold:

- The start of its daemon under `-` is finished, as above.

- No daemon of the stack still has an entry with `*`, or the person who answers for the private projects has accepted that.
  Such a daemon can read every message of `ENVOY_NOTIFICATIONS`, and other clients' replies through `_INBOX.>`.
  It can also take messages from the consumers of another project's daemon and acknowledge them, so that the other daemon never gets them.
  The listeners keep that right to `_INBOX.>` until their account is separate.

- You have looked at each consumer of `ENVOY_NOTIFICATIONS` that has a delivery subject, as above, and at each `legion-go-<project>-github` that an earlier release left.

Keep private intake off while a consumer with a delivery subject has no known owner.
Keep it off too while a `legion-go-<project>-github` has a delivery subject, no filter, or a filter outside `notifications.github.>`.
A login from outside the broker must first correct or remove such a consumer: the daemon's own login may not.

When `envoy-infra:gcp:NatsHub` or `envoy-infra:gcp:ClusteredNatsHub` renders this user,
`daemon: true` selects `core.DaemonPermissions()`, the table without the earlier consumers'
delete, with the hub's denies of protected consumers. `permissions` names the table's entries, that
delete and a copy of those denies. A user sets one of the two.

The NATS client library chooses the `$JS.API` subjects.
Before you start the daemon under a new or changed NATS credential or grant, stop and ask the Legion owner which credential to use, where to mount it, and in what order to roll it out.
To check a grant, run the daemon under that grant against a real server.
Create the consumers, restart onto them, check that the daemon acknowledges a Dispatch event, a
wake report on each of its three wake subjects and a stored notice, and read their lag with
`legion state`.
The daemon logs every refusal at error as `NATS refused the daemon a permission: its NATS user
lacks that grant`, with the operation and subject.
See `packages/daemon/internal/daemon/nats_permissions_test.go` for permission checks against the
hub's server images.

## Running the listener

The listener is `envoy-listener` in the `ghcr.io/cybermonklabs/legion/envoy` image. Pin it by digest and
verify it as [Running Dispatch](/legion/dispatch/running-dispatch/) shows.

The hub that this repository deploys runs nats-server v2.15.4.

| Setting | What it is |
| --- | --- |
| `ENVOY_MACHINE_ID` | Required. The listener's name in its log lines, its metrics and its requests to the role service. In a NATS name a space in the id is a hyphen, and a `.`, `*`, `>`, `/` or `\` is `%` and two hex digits. The listener refuses to start with an id that holds `%`, is `ci-repairs`, or is longer than 246 bytes in that form. Where the hub's auth service admits the listener, its entry names the same id. Any number of listeners may run with one id. |
| `ENVOY_INSTANCE_ID` | Names this process among the listeners that run for one machine id. Every JSON line the listener writes carries it as `instance`, beside `machine_id`, and the listener's NATS client is named `envoy-listener <instance>`. Unset or empty, the listener takes the host name, which in Kubernetes is the pod's name, and refuses to start when the host name is empty or cannot be read. |
| `NATS_URLS` | Required. Comma-separated NATS addresses, such as `nats://<nats-host>:4222`. A URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`. |
| `NATS_NKEY_SEED_FILE` | The NATS user to connect as, as a file holding its seed. |
| `ENVOY_MESSAGE_ID_KEY_FILE` | The path of a file with the deployment's shared message id key: exactly 64 lowercase hexadecimal characters (32 random bytes), with no whitespace or trailing newline. The listener and Dispatch use it for derived storage ids; protocol ids stay clear. Give the writers the same key, and give no key to sessions or programs that run beside them. An empty path or a malformed key ends the start before anything is sent, even when NATS is unavailable. While the file cannot be read, the listener does not connect to NATS and publishes nothing: it logs `NATS connect failed; retrying` with this setting's name every 2 s, and starts once it can read the file. Dispatch refuses to start in each of these cases. Each NATS client's startup line `envoy message ID key` reports availability and the first 12 hexadecimal digits of SHA-256 over the file bytes, never the key or its path. Unset, derived storage ids keep their existing form. Before mounting it, upgrade every reader to a release that reads both forms without a key. Keep that compatible release floor after removing the key. The deployment owns the file and its mount; see [Keyed message ids](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#keyed-message-ids). |
| `ENVOY_ALLOW_REMOTE_NATS` | Set to `1` when NATS runs on another machine; otherwise the listener refuses it. |
| `ENVOY_NATS_SOCKS5_PROXY` | A SOCKS5 proxy, as `host:port` (for example `127.0.0.1:1055`), that every NATS connection goes through, each server's host name handed to the proxy unresolved. Needs `ENVOY_ALLOW_REMOTE_NATS=1`, since the proxy decides which server a connection reaches. |
| `ENVOY_LISTEN_HOST`, `PORT` | Where to listen. Defaults: `127.0.0.1` and `9020`. |
| `ENVOY_PROXY_PORT` | An optional second port for a trusted TCP proxy. This port requires a PROXY protocol v1 or v2 TCP header and uses the peer address from that header. Only trusted proxies may reach it. The main port does not read PROXY headers. Both ports use the same authentication. |
| `ENVOY_TRUSTED_PROXY_RANGES` | The proxies whose `X-Forwarded-For` the listener reads its caller from, such as an internal Application Load Balancer's proxy-only subnet: comma-separated CIDRs, IPv4 or IPv6, each written as the network it names and none `/0`; an entry refused, an IPv4-mapped IPv6 prefix among them, refuses startup, naming its position. From a peer in them, the caller is the entry second to last of the one `X-Forwarded-For` line, the client the proxy appended, an IPv6 client by its /64; every entry left of it is the client's own text and chooses nothing. That address is the caller record's `peer` and the broker token check's per-address bucket. A request from such a peer without that line is answered `400`, and one without a broker token that verifies (no credential, the `ENVOY_API_TOKEN` bearer, an identity token, or a broker token the broker refuses) `401`, counted in `envoy_listener_proxy_refusals_total` by route and logged with its forwarded caller: every machine that reaches the proxy reaches the listener through it. A body-less request from such a peer that a route answers `503` gets its DPoP proof back, so the balancer's one retry of it is served. A peer outside the ranges is served as before. Unset, the listener trusts no proxy, and every caller is its connection's address. |
| `ENVOY_LISTENER_SOURCE_CHECK` | `true` makes the listener refuse a send or a publish whose `source` may not publish on its subject, or whose `source_session` is a publisher's name. Unset, empty or `false`, the default, checks nothing; any other value refuses startup. Read [when to turn it on and off](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md#nats-routing-replicas-and-consumers) first. `/v1/messages/send` and `/v1/messages/publish` answer such a request `400` with the field and value, and store nothing. |
| `ENVOY_LISTENER_FINISHED_BODY_LIMIT` | Set to `1` to add a 1,000,000-byte finished-body limit on send and publish: the stored envelope, including its sender stamp, encoded again as one JSON string. Refusals are `413`, recorded `too_large` and counted separately from server payload refusals. Off by default. The server's wire limit applies in both modes. |
| `ENVOY_API_TOKEN` | The bearer token `/v1` callers must send. |
| `ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE` | Also accept Kubernetes service-account tokens from that issuer for that audience. Set both or neither. The listener reads the issuer's discovery document in the background and when such a token needs it, never before it starts: while the issuer cannot be read, the listener serves everything else and answers such a token `503` with `Retry-After`, so its caller tries again. A listener started then still becomes ready, so watch `/healthz`'s `oidc` field or the `envoy_listener_oidc_issuer_discovered{issuer="cluster"}` gauge, which read `false` and `0` until the issuer is read. |
| `ENVOY_OIDC_ACCOUNTS` | The service accounts whose tokens the OIDC pair admits, as `system:serviceaccount:<namespace>:<name>` subjects separated by commas or spaces. Unset or empty, every account the issuer signs for is admitted; a value that names no account, only spaces or commas, refuses startup, and so does a stray comma that leaves an entry empty. Any pod of a cluster can get a token for any audience, so set it on a listener that takes no shared token. |
| `ENVOY_OIDC_GOOGLE_AUDIENCE`, `ENVOY_OIDC_GOOGLE_ACCOUNTS` | Also accept a Google identity token that Google signed for that audience, for a caller that runs on Google Cloud and holds no Kubernetes token, such as a Cloud Run service. The accounts are service account addresses separated by commas or spaces; the token must name one of them, with its address verified, so the caller asks its metadata server for the token with `format=full`. Set both or neither. Google's discovery document is read as the issuer's above: while it cannot be read, such a token is answered `503` and the listener serves everything else, and `/healthz`'s `google` field and the gauge's `issuer="google"` series report it. |
| `ENVOY_DISPATCH_PRINCIPAL` | Dispatch's own account: a `system:serviceaccount:<namespace>:<name>` subject the OIDC pair admits, or a Google service account address the Google pair admits. A listener Dispatch sends through must name it, and Dispatch must present its own identity to that listener (`ENVOY_ACCOUNT_TOKEN_FILE`, or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` on Google Cloud), or Dispatch sends no direct message through the listener's send route: every Dispatch send carries the source `dispatch`, which `/v1/messages/send` takes only from a request whose token proves this account. A message to a session that the listener knows neither a list nor a presence of still goes where Dispatch has NATS, unless it is `connected_only`, since Dispatch publishes it on the session's subject itself (`QueueForUnknownSession`). Other callers that send source `dispatch` get `403` naming `source`, as do all callers while this value is unset. The listener takes no message of Dispatch's for a role: it answers `503`, and logs an ERROR that names the role. Dispatch sends such a message through the role service (`DISPATCH_ROLE_DELIVERY=service`). A value no configured identity pair can prove prevents startup. |
| `ENVOY_DISPATCH_ENDPOINTS` | `on` makes the listener answer the NATS requests that a Dispatch at `DISPATCH_SESSION_DELIVERY=envoy` makes of it; `off`, the default, answers none, and any other value refuses startup. Set it only on the listener beside Dispatch. `dispatch_endpoints` on its `/healthz` says whether it serves them ([the setting's conditions](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md)). |
| `ENVOY_ALLOWED_HOSTS` | Comma-separated host names or addresses, with no port, that a listener with no bearer serves `/v1` to besides loopback. Set it to each name clients reach such a listener by, such as a forward to it. |
| `ENVOY_PROOF_ORIGINS` | Comma-separated origins the listener is reached at beside `ENVOY_PUBLIC_URL`, such as a second name while its callers move to it: a broker token's DPoP proof may name any of them, or `ENVOY_PUBLIC_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming it. It is one of the broker-token settings, so it refuses startup without `ENVOY_AGENT_SECRETS_URL`. |
| `ENVOY_NATS_REPLICAS` | The deployment's replica count, a whole number from 1 to 5; default `1`. The listener uses this count when it creates the `ENVOY_NOTIFICATIONS` stream or one of its own buckets (`legion_agents`, `envoy_dpop_proofs`, and `envoy_merge_state` on a listener with the GitHub route). The operator provisions `envoy_ci_state` with `envoy-infra buckets create`, using this count when the variable is set for the command or `--replicas` says so. The listener raises the stream and all these buckets when it finds fewer copies, at start and every 30 seconds after ([Keeping the stream](#keeping-the-stream)). More than 1 needs a clustered NATS: a single server refuses it. Any other value refuses startup. Give every listener and each `envoy-infra buckets create` the same value. Dispatch reads it only for its webhook redelivery bucket. |
| `ENVOY_STREAM_MAX_BYTES` | The `ENVOY_NOTIFICATIONS` stream's size limit, a positive whole number of bytes. At the limit, the stream refuses every new message and keeps earlier messages until they reach their age limit. The listener answers a refused GitHub webhook `503`; Dispatch's redelivery sweep retries on doubling backoff until GitHub records the delivery or 72 hours have passed since its first failed attempt. Dispatch's outbox retries its event, and agent sends get `stream ENVOY_NOTIFICATIONS is full`. Size the limit above what the stream takes in 72 hours at its busiest, with room to spare. Unset, the listener creates the stream without a limit and preserves any configured limit. Set, it raises a smaller limit at start and every 30 seconds; it never lowers one. Give every listener the same value. Dispatch does not read it. See [Keeping the stream](#keeping-the-stream). A limit above the account's largest stream size makes the listener exit at start with an error naming the variable. |
| `ENVOY_NOTIFICATIONS_RETENTION` | `limits` (default) leaves deployed retention unchanged. `interest` switches only after the listener's retention durable (`keep-to-max-age-g<stream generation>`) covers every notification subject, so notifications survive without an active consumer. Any other value refuses startup. Enable `interest` only after every consumer runs a build that supports it. Enable it in production only after the pinned NATS build passes the production-shaped load test with consumer deletes, restart, leader change and the switch itself. On nats-server 2.15.4, a consumer delete held every publish for up to 16 seconds, a restart or leader change was still unhealthy after about 30 minutes, and the switch checked the stream against every consumer. For rollback, remove `interest` from all listeners, change the stream to limits retention, then roll back the binary; keep the durable. See [Keeping the stream](#keeping-the-stream). |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | How many messages one agent session may send through this listener in a minute, sends and publishes together: a whole number from 0 to 60000. Unset, blank or `0` sets no limit. A message past the limit is answered `429` with a sentence that says when the session can send it again ([The sender limit](#the-sender-limit)). Any other value refuses startup with an error that names the variable. |
| `ENVOY_SENDER_MESSAGE_BURST` | How many of those messages one session may send at once: a whole number of 1 or more. Unset, it equals the rate. Set with no rate, or with a rate of `0`, it refuses startup, and so does any other value. |
| `ENVOY_WEBHOOKS` | Which webhook routes to mount, for example `github,slack`. With `github` the listener publishes GitHub's lane (`notifications.github.>`). Two kinds of NATS user may publish on it directly: on a NATS whose users envoy-infra renders, a `listenerMachineId` user with `githubWebhook: true`; on a hub whose NATS auth service admits the listener, a `webhook-listener` entry of `BROKER_NATS_SERVICES`. On such a NATS, those publishes are refused under any other user but Dispatch's, or one whose `permissions` allow them. |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | Required with `github`: the webhook secret. |
| `ENVOY_REVIEWER_APP_ID` | The former name of `ENVOY_VERDICT_APP_ID`, read only while that is unset or blank. A value of it that is not a GitHub App id is logged at WARN and matches no App. |
| `ENVOY_VERDICT_APP_ID` | Required with `github`, unless the former `ENVOY_REVIEWER_APP_ID` is set: the id of the GitHub App that writes `legion-verdict`. The listener records a `tester` or `architect` check run only from that App, and no `legion-verdict` run from any App. It leaves the App's own check suites out of the CI record in every action, and logs `ci: left out the verdict App's own check suite` or `ci: left out the verdict App's own legion-verdict run` for each of the App's own, so a head settles beside the suite GitHub makes the App on each push, and the daemon's own verdict wakes no role. A value that is not a whole number above 0 with no leading zero refuses startup. Give Dispatch the same value as `DISPATCH_VERDICT_APP_ID` so both programs accept `tester` and `architect` check runs from the same App. |
| `ENVOY_MERGE_WINDOW_APP_ID` | Read with `github`: Dispatch's numeric GitHub App id, the App that posts the merge window's runs. Only the listener marks a run, and only when its name is `merge-window` and this App posted it; Dispatch's CI reconcile marks no run and, where Dispatch has `DISPATCH_APP_ID`, keeps this App's `merge-window` runs out of a record's runs by App (`checks_by_app`). On a settled head a marked run re-arms the record, and the listener settles the head again, naming the run. Unset or blank, the listener marks no run. A record's newest run of the name keeps the mark it holds at every write of the same `CheckRunID`, including an absent mark; an older run the record keeps beside it takes the mark from any copy that carries one. A malformed nonempty value refuses startup: use a positive whole number with no leading zero. Give it Dispatch's `DISPATCH_APP_ID`. |
| `ENVOY_MERGE_BOT_APP_ID` | Read with `github`: the numeric id of the GitHub App that posts the merge bot's `merge-bot` runs. Only the listener marks a run as the merge bot's own, and only when its name is `merge-bot` and this App posted it; the record keeps the mark as `merge_bot`, and the listener logs `merge bot run marked` with the head and the run id when a delivery that names the pull request marks its newest run of that name. Dispatch's CI reconcile marks no run and keeps the `merge-bot` runs of App 5341240, the App it posts them from, out of a record's runs by App (`checks_by_app`). The run passes only after the head's group passed, so a marked run re-arms nothing unless the record's newest run of its name is unmarked: it takes no claim away and settles no settled head again. Unset or blank, the listener marks no run. A record's newest run of the name keeps the mark it holds at every write of the same `CheckRunID`, including an absent mark; an older run the record keeps beside it takes the mark from any copy that carries one. A malformed nonempty value refuses startup: use a positive whole number with no leading zero. A listener or Dispatch replica of an earlier release drops `merge_bot`, after which the run re-arms a settled head as an ordinary run: set it in an apply of its own, after every listener and Dispatch replica runs the release that keeps the mark, and unset it before rolling the listener below that release. |
| `ENVOY_GITHUB_MENTION_TRIGGER` | The mention that publishes a `.mention` event. Defaults to `@legion`. |
| `ENVOY_GITHUB_REPOSITORY_CACHE` | Read with `github`: `on` publishes a repository's moved branch, rename, transfer or new default branch on `notifications.github.repository_cache`, for the daemons. Unset by default. Where Dispatch copies the bus to ClickHouse, set it only once the migrations `20261228093907` and `20261229200410` are recorded: before them, each branch push adds a lasting extra row to `events.github_deliveries`. Any other value refuses the start. |
| `ENVOY_CI_LANE` | Read with `github`: `on` stores each GitHub `workflow_job` delivery, of every action (`queued`, `waiting`, `in_progress`, `completed`), on the CI lane, `notifications.ci.<owner>.<repo>.workflow_job`, and each `workflow_run` delivery, of every action (`requested`, `in_progress`, `completed`) and whether or not it names a pull request, on `notifications.ci.<owner>.<repo>.workflow_run`, in the stream `ENVOY_CI_EVENTS`, keyed on GitHub's delivery GUID, so a redelivery within 2 minutes leaves one message. A run is stored after its `notifications.github` envelopes, which are as they are with the switch unset, so a failure of the CI lane holds back none of them, and GitHub's redelivery republishes them as duplicates the notification stream drops. A delivery whose body holds no `workflow_job` or `workflow_run` object, as its `X-GitHub-Event` names, is answered `422` and not stored, since the signature does not cover that header. The webhook listener alone publishes there: every other listener's NATS user is denied the lane, and Dispatch's user, whose grant still holds it, publishes nothing there. At start the listener creates `ENVOY_CI_EVENTS` and ClickHouse's durable `clickhouse-ci` exactly as their topology row declares them when the hub lacks them; a hub that holds either keeps it as it is, and the listener logs each way it differs from the row. The durable has no replica count of its own and keeps as many copies as the stream, so a held stream of fewer copies still takes it. With `ENVOY_STREAMS_OPERATOR_MADE=1` the listener creates no stream: a hub that lacks `ENVOY_CI_EVENTS` ends the start, naming the topology Job (`envoy-infra topology apply`), which makes it from its table; on the stream that Job made, the listener still creates `clickhouse-ci` when the hub lacks it. No other failure of that read or create ends the start: every pod of the machine connects as one NATS user and would fail alike, so the listener stays up and not ready, serves no webhook, and tries again, logging at each try a grant that refuses the call (`CI events stream refused by the NATS grant; retrying`, naming the refused subject), an answer from the hub's cluster state, as while the stream has no leader or a hub server restarts (`start refused by the NATS cluster's state; retrying`), and any other failure (`CI events stream read or create failed; retrying`). The row has three replicas, so use it only on a hub of three or more servers. A delivery whose publish the stream does not confirm is answered `503` so GitHub can redeliver it. An envelope past the hub's maximum payload is stored as a marker whose payload holds `body_omitted` and names the event, delivery, repository, job or run, its run's attempt and head commit without the body; a reader skips a marker or reads that job or run from GitHub. `envoy_webhook_ci_lane_total` counts each delivery by `event`, `action` and `result`. Unset or blank, the listener stores no `workflow_job`, publishes `workflow_run` on GitHub's lane alone and makes no call on the stream or its durable. Any other value refuses startup. |
| `ENVOY_GITHUB_MERGE_STATE_FORM` | Read with `github`: `on` stores each copy of a pull request's merge state on `notifications.github._._.merge_state.<session_id>.<owner>.<repo>.<n>`, which only that session receives. Unset, the default, stores it on the session's inbox, `notifications.agent.<session_id>`. The message id is the same on both, so a change of the setting tells no session twice of one head. Set it only when the webhook listener's NATS user may publish under `notifications.github.`. Any other value refuses startup. |
| `ENVOY_SLACK_SIGNING_SECRET` | Required with `slack`: the Slack app's signing secret. |
| `ENVOY_WEBHOOK_BODY_BUDGET` | The bytes of webhook body the listener holds at once across every webhook route, though one read at a time may go over; default 64 MiB. Each listener pod holds a budget of its own. A delivery that finds no room within its route's short wait is answered `503` with `Retry-After: 1`. |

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
without case. The listener reads Google's discovery document in the background from boot, as it
reads the OIDC issuer's: until it answers, a Google identity token is answered `503` with
`Retry-After`, and everything else is served.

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

Each pod counts the requests it handles and logs its own warnings.
Scrape every pod's `/metrics` to count admissions or refusals across the deployment.

A listener that takes broker tokens also exports `envoy_listener_broker_token_live_peak`, the
most distinct tokens whose introspection answers were live at once since it started, counted
whether or not its answer cache had room for them, and `envoy_listener_broker_token_cache_capacity`,
the answers that cache holds at most (44,000). The capacity must stay at least twice the peak.
Neither has a sample before the listener's NATS connection opens the spent-proof bucket. A
listener answer is kept until the moment the listener sent its introspection, on its own clock,
plus `min(valid_for, 6 seconds)`.

A listener that raises a bucket to `ENVOY_NATS_REPLICAS` copies needs
`$JS.API.STREAM.UPDATE.KV_<bucket>` for that bucket; the `envoy-infra` grant for a listener includes it.
If the grant refuses the raise at start, the listener stays up and not ready, logs the bucket and
the refused subject, and retries. A running listener that is refused stays ready and logs it
([Keeping the stream](#keeping-the-stream)). Two buckets hold up no readiness: the listener opens the agent registry (`legion_agents`) and
the merge-state store (`envoy_merge_state`) in the background and tries again there. While the
registry is not open, its routes answer `503`.

### Keeping the stream

Listeners alone create and reconcile `ENVOY_NOTIFICATIONS` in a deployment.
One with `ENVOY_STREAMS_OPERATOR_MADE=1` does neither and runs no keeper.
Set `ENVOY_NATS_REPLICAS` and `ENVOY_STREAM_MAX_BYTES` alike on every listener.
A start never writes fewer copies or a smaller limit than it found.
A start, a keeper pass and the switch to interest retention each read the stream again right before they write it.
But JetStream's stream update has no compare-and-swap: a start can still write back old subjects, copies, limit, retention or metadata when another start's update comes between that read and its write.

Any other listener runs a keeper that reads the stream every 30 seconds and puts back copies below its `ENVOY_NATS_REPLICAS`, a limit below its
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
the buckets named under [`ENVOY_NATS_REPLICAS`](#running-the-listener) back to that many copies (`envoy nats keeper raised a bucket`,
with `replicas="1 -> 3"`). A pass that fails logs `envoy nats keeper could not restore the stream`
or `envoy nats keeper could not raise a bucket` and is tried again 30 seconds later; it never
stops the program. A bucket the program's NATS user may not read or update under its grant is the exception: the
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

The listener's keeper also holds the stream's retention durable, `keep-to-max-age-g<stream
generation>` ([`ENVOY_NOTIFICATIONS_RETENTION`](#running-the-listener)): each pass first reads it
and creates it when it is missing, before it writes the stream, and with `interest` set switches
the stream to interest retention once it exists (`envoy nats stream retention switched; the
retention durable keeps the notifications to the stream's age`, once). When the listener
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
durable leaves an interest stream that a lower generation
stamped as it is (`envoy nats stream runs interest retention at a lower generation and this client
has not created its generation's retention durable, so it leaves the stream as it is`), so no
subject arrives before a durable covers it.

Dispatch does not reconcile the notification stream.

The listener keeps the JetStream fast-batch setting (`allow_batched`) of `ENVOY_NOTIFICATIONS` as
it reads it right before each write, and keeps atomic batches (`allow_atomic`) off. A start, a
keeper pass and the switch to interest retention set no value of their own, so a setting that is
turned on while a start waits for the stream's leader stays on; one that changes between that read
and the write can still be undone. A listener of a lower stream generation, whose writes would drop
the setting, leaves the stream as it is. A server that knows no fast batch reports no such setting,
and the listener's writes carry none.

The consumer cap is the one of these the binary carries rather than reads from a setting: 24000,
the most consumers the stream holds at once. What a stream whose cap reads
`-1` or `0` means is the NATS
server's: from nats-server 2.15 the server caps such a stream at its own default of 1000, and
every server before that leaves it with no limit at all. So a start and the keeper raise a `-1`
or `0` to 24000 only on 2.15 or later, where that 1000 is the limit that programs run into, and leave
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
older than v2.12.5 upgrades the NATS server first, keeping its store,
and the next listener start sets a positive cap below 24000; a
stream that carries no cap takes it at the first start or pass after its server reaches 2.15.

During a rollout with mixed settings the stream can therefore sit below the setting for up to 30
seconds after the last start. To lower the copies, or to lower or remove the limit, change the
setting in every program first, then run `nats stream edit <stream> --replicas=<n>` or
`nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>` (`-1` for none); otherwise the next pass
puts it back. Lowering the cap
(`nats stream edit ENVOY_NOTIFICATIONS --max-consumers=<n>`, which also needs nats-server v2.12.5
or later) needs every program's binary carrying the lower cap first, for the same reason.

nats-server v2.15.1 keeps no id of a message the full stream refused, so a retry under that id is
refused the same way while the stream is full and stored once it has room, with no operator step.

A send or a topic publish that the stream answers as a duplicate of another
request's copy, a repeat under the same idempotency key, is answered `200`, with
`duplicate: true` and an answer read from that stored copy. When the listener cannot read that copy back, the
answer is `503` with `Retry-After: 1`, the code `stored_copy_unread` and the body `envoy: the stream already knows this message's
id, and no stored copy of it was read: …`, and the same request again gets the copy once it can
be read. The stored copy is answered whole, its `event_id` included, to its own request and to
its own sender: the same `source` and the `source_session` the copy names and, where the request
presents a secrets-broker token, the session the token proves. That sender must be allowed to see
the session and to read the topic the copy names. If it may not see the session, as when the
session has left no list and no presence, a repeat of the same message to the same topic gets the
envelope of the request with the copy's `event_id`, its times and the reply it asks for. A copy
that names no session is whole only to its own request, since no caller can prove it owns it, with
one exception. A Legion daemon, proven by its
token, repeats the same message under a daemon's key, and the copy names no other daemon as its
sender.
A copy that names the daemon's own session is whole to it only for the same message too, so other words under one key are never taken for a repeat.
Everyone else who repeats the key gets nothing the sender wrote. A request that sends the header
`Envoy-Reads: key-taken` learns only that the key is taken: the copy's `event_id`, its times, its
dedupe key and the reply it asks for, with the topic of the request. Any other request gets the
envelope the listener built for it, with `duplicate: true`, so a client that does not send the header
still reads it. The TypeScript clients (`envoy-client`, and the `pi-envoy` and
`claude-envoy` tools through it) send the header on a send or a publish that names its session,
and report the shorter answer as not delivered, naming the copy's `event_id`. Dispatch sends it
and records the answer as a duplicate. The Legion daemon reads only the status.

### The sender limit

`ENVOY_SENDER_MESSAGES_PER_MINUTE` and `ENVOY_SENDER_MESSAGE_BURST` limit how many messages one
agent session sends through a listener, on `/v1/messages/send` and `/v1/messages/publish`
together. The listener keeps one count for each sending session. The count starts at the burst and
gains one message every 60 seconds divided by the rate, up to the burst. The listener reads the
count after the request's own checks and before it stores the message. At 0 it refuses the message.
The message is then not stored and reaches no session.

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
The transport does not retry this response automatically. The request log records the
outcome `sender_rate_limited` and names the session in `sender`. The line
of each message that cost its sender one has that field too, and no other line has it.

The sender is the session that a secrets-broker token proves, else the request's `source_session`,
or for a task subagent's address its parent session. The listener does not count a message on a
Legion daemon's own broker token.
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

A counted message costs one when the listener stored it or may have stored it, whatever the answer
is. A `503` after the listener sent the
message to the stream, such as a write whose acknowledgement did not arrive in time, costs one
too, since the stream may hold it. When the connection's loss takes a publish's acknowledgement, the
bus sends the publish again under the same `Nats-Msg-Id` once the connection is back, within the
request's budget, so the stream keeps one copy. `/v1/messages/send` and `/v1/messages/publish` answer that `503` with
`code: "maybe_stored"` and `Retry-After: 1`. A retry under the same event-naming key is answered
from the stored copy if the first send landed, with `duplicate: true`, and costs nothing. If the
first send stored nothing, the retry stores the first copy and costs one.
A message of which nothing is stored costs nothing, such as a `400`, a `403`, a `404`, a `413`, a
`503` before the listener sent anything, and a message to a role that the role service did not take.
A send or a topic publish that the stream answers as a `duplicate` costs nothing either, but for a
`duplicate` that answers the listener's own second send: that one costs one, since the first may
have stored the message. A repeat that finds the count at 0 is refused as a new message is, because
the listener reads the count first.

The limit is each listener pod's own: N pods let a session send up to N times the limit, one pod
can refuse what another takes, and a restarted or new pod counts from full.
The start log states the limit in one line, `listener sender limit: <rate> messages a minute,
<burst> at once, for each agent session in this process`, or `listener sender limit: none`. Where
the rate is 1, the line reads `1 message a minute`. The `envoy-infra` components take the two
values as the inputs `senderMessagesPerMinute` and `senderMessageBurst`
([With Pulumi](#with-pulumi)).

### With Pulumi

The `envoy-infra` Pulumi plugin runs the listener on a Docker host from a Pulumi program in any
language, as the component `envoy-infra:host:Listener`, and a NATS server for it on Google Cloud,
as `envoy-infra:gcp:NatsHub` on one VM or as `envoy-infra:gcp:ClusteredNatsHub`, three NATS
servers on a GKE cluster that also runs a listener as a workload of its own, which the
component's optional tailnet hosts forward to. It also deploys Dispatch on Google Cloud as
`envoy-infra:gcp:Dispatch`, which runs the Dispatch workloads, served over a tailnet, at a public
origin or inside the cluster alone. That component makes its own Autopilot cluster and private
Cloud SQL instance, or uses a cluster, an instance, or both, that another program makes. A hub
user with `dispatchMachineId` renders the NATS user `envoy-dispatch` shares with its listener. Its
[README](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md) says how to
install it, what each component deploys and which settings it sets.

### Health and readiness

Any number of listeners may run with one `ENVOY_MACHINE_ID`, in Kubernetes as the pods of one
Deployment. Each does the same work, and none leads.

`GET /healthz` needs no credential, and answers within 5 seconds:

| Answer | Meaning |
| --- | --- |
| `503` `starting` | The listener is connecting to NATS or opening its routes. It waits out an unreachable NATS server. An identity token issuer it has not read yet does not keep it here. |
| `503` `waiting` | A listener with the GitHub route found `envoy_ci_state` missing at its start and waits for it: every `/v1` route and webhook answers `503` until the operator creates the bucket as the [`envoy-infra buckets` runbook](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/buckets.md) describes. The body names the bucket under `missing_buckets` and the repair in `error`, and the listener logs the ERROR `listener KV bucket is missing`. A probe or health check that reads `/healthz`'s status takes the listener out of service, and `docker compose up --wait` fails; a liveness or startup probe on `/livez` restarts nothing. |
| `200` `healthy` | Everything answers. |
| `200` `degraded` | The listener serves, and `error` names what fails: a read of `envoy_ci_state` (`CI KV unavailable`), a copy of it whose reads do not complete (`CI KV read unavailable`), or a repair of that copy after a NATS reconnect that has not succeeded for a while (`KV watch rebuild unavailable`). Also a running listener that found the bucket missing, which it names under `missing_buckets`. The answer stays a `200` because a refusal would take this listener out of traffic for the routes that do not need the bucket. |
| `503` `unhealthy` | NATS does not answer (`nats unavailable`), or the watcher of `envoy_ci_state` has stopped (`CI KV watcher unavailable: …`). Also `nats credential refused: …`, naming the refusal, while the listener's start waits for NATS to admit its credential (below). |

Every answer's `oidc` and `google` fields say which token issuers the listener has read, and never decide the status.
The listener answers a token of an issuer that it has not read `503` with `Retry-After`.

A self-health monitor looks at the listener's copy of `envoy_ci_state` every 30 seconds and starts its watcher again when it has stopped.
At the third failure in a row while NATS is connected, it ends the process, and the pod starts anew.
A lost NATS connection or a missing bucket alone never ends it.

Until their gates open, the `/v1` routes and the webhooks answer `503` `service starting` with code `service_starting`.
With `ENVOY_CI_LANE=on` the webhooks also wait for the CI events stream.
With `ENVOY_GITHUB_CI_COPIES=on` they also wait for a read of the CI copies stream's identity.
Once open, a webhook route answers a delivery it could not take `503` as JSON with the same `error` words (`service unavailable`, `webhook body budget full`) and a `code`: `body_budget_full` when the body found no room, otherwise the bus's answer as a `/v1` route names it (`maybe_stored`, `stream_full`, `not_sent`, `store_conflict` or `bus_unanswered`).
`/readyz` and `/healthz` are probes, not refusals, so their `503` names no code.
A liveness check should restart only a listener that does not answer at all, not one that answers `503`.

`GET /livez` needs no credential either. It answers `204` and reads nothing. A liveness or startup probe reads it, so a bus
outage or a start that waits for its credential restarts no listener.

A NATS server that refuses the listener's credential as it starts does not end the start at once:
a hub refuses a new nkey until each of its servers has reloaded the configuration that names it,
about a minute later. The listener tries again after 1 second, doubling each wait up to 10
seconds, for up to 180 seconds from its first try. Meanwhile `/healthz` answers `503` `unhealthy`, naming
the last refusal, and `/livez` answers `204`. Once a server admits it, the start goes on as usual.
When the last try begun within the 180 seconds is refused, the listener exits `1`, its last line naming its credential (an nkey user by its
public key) and the last refusal.

After most other failures of its start the listener stays up, not ready, and tries again. Its README
has the whole rule:
[what ends the start and what it waits out](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out).

`GET /readyz` needs no credential.
It answers `503` until `/v1` is open and, with the GitHub webhook, until the listener has a usable copy of `envoy_ci_state`.
After that it answers `200` while NATS answers and `503` while it does not.
Use `/readyz` for a probe that decides whether to send traffic.
For a load balancer that uses a GKE standalone network endpoint group, configure its health check to use `/readyz`: the group can keep an endpoint whose pod readiness probe fails.
The ECS health check reads `/livez` once its task has been ready.

`GET /v1/sessions` answers `503` with
`Retry-After: 5` and the code `refilling` while the listener's copy of what the sessions follow is behind the stream, as at its start and through a NATS
outage. That answer is "try again", never an empty list: a session missing
from it is not a session that ended, and neither is one whose row reads `unresponsive`.

Give the listener about 30 seconds to stop after `SIGTERM`.
It stops taking requests, answers those that it has, lets the webhooks in hand finish, then exits with a non-zero code so a restart policy brings it back.
The listener's [README](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/listener/README.md) has the details: the stop order, the probe settings and what the pods share.

## Running Envoy on one machine

`packages/envoy/deploy/compose/single-node.compose.yml` runs a NATS server with JetStream of its
own and the listener in front of it, both on `127.0.0.1` only. It serves to try the listener's API
on one machine. It runs none of the services that give sessions their messages, so no session gets a
message through it, and the listener answers a publish to a role `503`.
Nothing on another machine reaches it, and no GitHub or Slack webhook arrives. NATS takes no
credential, so every user on the
machine can read and send messages through it: run it on a machine whose users you trust.

You need Linux with Docker Engine and the Compose plugin (`docker compose version` answers), and a
checkout of this repository. The services listen on `4222` (NATS),
`8222` (NATS monitoring) and `9020` (the listener). When something else on the machine uses one,
move it in `.env` (`NATS_PORT`, `NATS_MONITOR_PORT`, `ENVOY_LISTENER_PORT`) and use that port
wherever a command below names the default.

The file pins nats-server 2.15.4 by digest, the version that Envoy's go.mod requires.

1. Write the machine's settings:

   ```sh
   cd packages/envoy/deploy/compose
   cp -n single-node.env.example .env
   ```

   Set `ENVOY_MACHINE_ID` in `.env` to what `hostname -s` prints; the file says
   what its other settings do. The other compose files here read the same `.env`, so `cp -n` leaves
   one that already exists alone (it may print `not replacing`): add to it the template's settings
   it lacks.

2. Start it:

   ```sh
   docker compose -f single-node.compose.yml up -d --wait
   curl http://127.0.0.1:9020/healthz
   ```

   `--wait` returns once NATS and the listener pass their health checks, so `/healthz` answers `200`
   ([Health and readiness](#health-and-readiness)). NATS and the listener restart with
   Docker unless you stop them. `up` refuses an empty `ENVOY_MACHINE_ID` and an `ENVOY_IMAGE_TAG`
   that was never published; when a container stays unhealthy instead (a port
   already in use, say), `docker compose -f single-node.compose.yml logs --tail 50` says why.

When `.env` sets `ENVOY_API_TOKEN`, each `/v1` request needs it as its bearer.

NATS keeps its streams and buckets in the `envoy-single-node_nats-data`
volume, so a restart keeps the last 72 hours of events.

| Task | Command, from `packages/envoy/deploy/compose` |
| --- | --- |
| Upgrade to the newest published image | `docker compose -f single-node.compose.yml pull && docker compose -f single-node.compose.yml up -d --wait` |
| Read the logs | `docker compose -f single-node.compose.yml logs -f` |
| Stop it, keeping its data | `docker compose -f single-node.compose.yml down` |
| Stop it and delete its data | `docker compose -f single-node.compose.yml down -v` |
