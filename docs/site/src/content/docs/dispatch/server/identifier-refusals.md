---
title: Identifier refusals
---
## Identifier refusals

Write routes that take one of the identifier fields below refuse a lone carriage return (a CR that no line feed follows) with 400 before storing any row, event, attachment or request effect, using the field's existing invalid-input code or `400 ACT_SESSION_INPUT` for an acting session (`?session=` or body `actor.id` on a person-scoped write).
The covered fields are the body's `actor.id`, an acting session in `?session=` or the body, follower path `session_id`, artifact names, labels, external link URLs, `fix_check`, session-group names and members, broadcast `session_ids`, delivery-setting paths, job names, authors and excluded repositories, deploy `url` and `config_fingerprint`, dismissed and pinned items, interrupt `turn_id`, design-gate `artifact_id`, project-controller `session` and `status_session`, and result `screenshots`.
The check runs on the raw value as sent, before any trim could remove a carriage return, and the refusal names the field and tells the caller to remove the lone CR without printing the value or an escaped spelling.
A form that existing field validation, credential binding or daemon/role-holder checks already refuse keeps its existing refusal, unless something that refusal stores would hold the lone CR.
A keyed write's `request_keys` row holds the request's path as sent ([Keyed writes](/legion/dispatch/server/keyed-writes/)).
So a follower path `session_id` that is blank but for a lone CR is refused as a lone CR before the key is claimed when the write carries an `Idempotency-Key`, and as a blank id when it carries none.
A CR LF or a line feed causes no lone-CR identifier refusal, and free-text and markdown fields keep the first stage's line-feed normalization and stored-text reader repairs ([`pmdoc.LineFeeds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/pmdoc/parse.go), [`lonecr.LoneCRLineFeeds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/lonecr/lone_cr.go)).

Stored historical identities are never rewritten, normalized or aliased, and reads (including the `label` filter and `GET`/`HEAD` `?session=`) keep exact lookup behavior.
Removals of legacy lone-CR values are refused too, including an unfollow or a session-group `remove` that names a legacy value, and any whole-set write (such as `labels`, `external_links`, `dismissed`, `pinned_items`, `design_gates` or delivery settings) that repeats one.
A refused write leaves stored state unchanged; the remedy for a whole-set write is to send the set again without the legacy value.
A new write takes an identifier with no lone CR, which is a distinct identifier and keeps no ownership of the old one: a post written under the old spelling can no longer be edited under it, and a follower row stored with an interior CR stays because no route can name it without its CR.

A refusal, a log line or a recorded diagnostic that prints an identifier shows one that holds a lone carriage return as the words `a value that holds a lone carriage return` ([`lonecr.Diagnostic`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/lonecr/lone_cr.go)), and a request path or a workflow path that holds one as `a path that holds a lone carriage return`; the access log names the route's pattern in such a path's place ([Access log](/legion/dispatch/server/access-log/), `path`).
An `APPROVAL_WAITS_ON_HUMAN` refusal whose question holds a lone carriage return shows the whole question as `a question that holds a lone carriage return`.
A `SPEC_FORM` finding's `document`, `node`, `where` and `detail` show a lone-CR document name as the same words, and its excerpt and other free text stay as they are.
A refusal that an `Idempotency-Key` stored under an earlier build, which printed such an identifier raw, is delivered again with the same substitution where its route, code and text are one of the refusal templates that print an identifier ([`replayedRefusal`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/lone_cr_replay.go)): its status, code, headers and every other member stay as stored, and the stored answer is not rewritten.
The members that return a record the caller can read (`claim`, `state`, `changed[].issue`, and a `deleted_by` the caller can read) stay exactly as stored.
Delivery reconciliation shows a failed request on a workflow path that holds a lone carriage return as `GET` and the path words with only its status or response limit, and GitHub's text in its other failures, the jobs-unfetchable reason included, with each lone carriage return shown as a line feed; every other caller of the GitHub client keeps the client's own error text.

New GitHub read causes and reconciliation failures convert lone CR to LF after their existing length bound and marker.
`RecordReconcileError` preserves a legacy byte cut when it is storable; otherwise it repairs the original source and cuts at a whole character before the final conversion.
Architecture import failures and component titles, CI refusal reasons, broadcast exclusion titles, the four fresh-roster display fields (`title`, `dir`, `tmux_place.window_name`, `tmux_place.layout`) and newly formatted claim-holder titles are prepared before their new stored or returned copies.
Old rows, snapshots, successful keyed answers and broadcast recovery points are not rewritten.
The SQL and live hub's transient 1,000-character freshness cuts stay unchanged, even when a cut leaves the CR of a CR LF pair at its end.

Recovery from the enforcement release uses the input-pinned and actually exercised signed release `R`, one that predates enforcement and holds every migration of the enforcement release's main, or a migration-preserving forward build at `T`, never an unconditional downgrade to an earlier build whose schema misses later migrations.
The bounded [`auth.CallerLog`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/auth/caller_log.go) (at most `callerLogBound` callers, clearing those whose window has passed once a window, and logging an unremembered caller on each request while full) still serves the previous-shared-token warning line unchanged.
