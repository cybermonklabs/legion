# What an answer of Dispatch becomes

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts packages/envoy-client/docs/write-answers.md` checks the layout, and `--write` fixes it.

`DispatchClient` (`dispatch-http.ts`) reads each answer of Dispatch as one of the outcomes below, and the `dispatch` command prints each outcome as the last section says.
The package's [README](../README.md) ("Dispatch") says how a write carries its `Idempotency-Key` and when the client asks again under it.
[`ci-results.md`](ci-results.md) says what `dispatch result --project`, a CI job's write, prints for each outcome.

## A refusal

A read refusal can be a `DispatchServiceError` with a string `error` and an optional `code`.
For a write that remains unconfirmed, `DispatchWriteUnsettledError` keeps the observed status and safe code.
It uses `HTTP_<status>` when the response lacks a usable code, and `ANSWER_INVALID` for a rejected success body.
The first ordinary HTTP 429 takes precedence until a matching receipt confirms the write.
Its message names the method and the request's URL as built, its query included, where the configured URL is a plain http(s) URL, and that URL's fixed phrase otherwise (`requestForText`, `@legion/contracts/log-text`).
The bearer is a header, so no message names it.
The message then names the status and the reason phrase, a one-line plain-text excerpt of the body, and what asking again can do.
The excerpt drops scripts, styles and tags, and it reads at most the first 64 KiB of the body, in linear time.
In the excerpt and in the reason phrase, the client redacts the value after `Authorization:`, `Bearer` or `DPoP`, and every value shaped as a JWS (`eyJ…`, a proof or a JWT) wherever it stands.
It also redacts each run of 8 or more characters of each token it presented lately (its credential's now, and those it sent before a renewal: `SentTokens` in `excerpt.ts`), and a shorter token only whole.
So a copy of a token that is cut short, split by markup or overlapped by another copy leaves no such run behind.
The message names a body with no text in the part that the excerpt reads by its size in bytes.
Only a body with nothing in it is "an empty body".

Routes the typed client reads as JSON require JSON for a successful response, apart from an empty 204 or 205.
A gateway page on one of those routes raises a `DispatchGatewayError`.
`dispatch config` also validates the response for the setting and directs you to read it back if a write returns an unexpected success body.
Raw `dispatch api` passes through successful bodies on routes without a receipt requirement, including an HTML page returned with HTTP 200.

For a read, a gateway's 408, 429 or 5xx can clear on a retry.
For a write, a gateway's status alone tells you nothing about whether it forwarded the request.
A gateway can return a plain-text or JSON 429 after Dispatch accepted the write.
The client ignores forwarding claims on ordinary responses, including the default route used for raw and keyed writes.
Check whether such a write took effect before retrying.
A caller that knows more about its own request can give its own advice from the error's `answer`, `advice`, `transient` and `mayHaveReachedDispatch`.
The close path of `dispatch issue-update` does so.
The executor reads a status as Dispatch's meaning only when `fromDispatch` is true.
Such a 404 means no linked issue, no such document, or a server without the route.

## A redirect

The client follows no redirects.
When a gateway responds with a 3xx, the client treats it as a `DispatchGatewayError` regardless of its body.
The original request may already have reached Dispatch before the gateway redirected the client. For a write, check whether it took effect before sending it again.
Its message names the request as for any gateway's answer, then the status and the reason phrase, and the origin that the redirect points at.
That origin is the scheme and the host of the `Location`, with a port that is not the scheme's own (`redirectOrigin` in `excerpt.ts`).
The message holds nothing else of the `Location`: not its path, query, fragment or user.
The body is named as any gateway's body is: one redacted plain-text line, as the section above says (`bodyForText` in `excerpt.ts`).

The listener's client refuses a redirect the same way.
An `EnvoyApiError` of a 3xx names the method, the URL without its user and password, the status and the origin (`transport.ts`).
It names the body as one redacted line too.
The pool identity of `@legion/cipher-client` names a 3xx of the security token service as it names any other non-2xx: `HTTP <status>`, with the Google error code that its body names, if any.
The GitHub Actions identity of the Go broker client follows no redirect of the runner's OIDC token endpoint either, since that request carries the runner's bearer, and names a 3xx by its status alone.

## An answer of the secrets broker's airlock proxy

A CI job's result write goes out through the secrets broker's airlock proxy, Cipher's proxy, with the proxy placeholder of its run's result grant as its credential (`airlockCredential`) and the proxy named by the job's `HTTPS_PROXY`.
The client sends a person's review straight to Dispatch when the box sign-in's token holds `approve`.
For every other box sign-in, the client names Cipher's proxy itself (`reviewArtifact`, `via`) if the broker serves the approve capability.
Otherwise the broker refuses the placeholder trade, and the client sends no review.
The refusal names `agent-secrets login --approve` and confirmation in Dispatch.
How the client names Cipher's proxy for a review depends on the Bun that runs it (`reviewProxyFor`), since Bun reads `NO_PROXY` and `no_proxy` for a proxy the request names only from 1.3.9.
From Bun 1.4.3, it names the proxy as an object with `respectNoProxy: false`, so the review goes through the proxy whatever `NO_PROXY` or `no_proxy` holds.
From Bun 1.3.9 to 1.4.2, which have no such option and send a request straight to a host that `NO_PROXY` covers, it names the proxy as a string.
When `no_proxy`, or else `NO_PROXY`, holds anything there, a review that finds Dispatch unreachable says that this Bun may have sent it around Cipher's proxy, names the variable and its value, and names neither the proxy's route nor the broker as the cause (`unreachableThroughProxy`).
The client still sends that review: it cannot tell whether the value covers Dispatch's host as Bun reads it.
Before Bun 1.3.9, it names the proxy as a string, the one form Bun before 1.3.4 reads, and Bun sends the review through it whatever either variable holds.
The proxy can refuse a copy of the write before forwarding it.
For a keyed write, an outage reported before forwarding (408, 429 or 5xx) triggers another attempt under the same key.
Other statuses end the write on that attempt.

A tunnel that the proxy refuses at the `CONNECT` reaches the client as Bun's `ERR_PROXY_TUNNEL`, whose message carries the proxy's status line, with the answer's headers and no body.
The write loop reads it as an `AirlockTunnelRefusedError`, with code `AIRLOCK_TUNNEL_REFUSED`, the `status`, the `reason` phrase, and the proxy's `Cipher-Proxy-Code` as `proxyCode`.
Its message is `the airlock proxy refused the connection (<status> <reason>); nothing was sent to Dispatch`, whatever the method.
Only a keyed write asks again on its schedule.
For a keyed POST or PATCH, an outage, such as a 503, is a connection that never opened, so the write asks again, and ends with that error when the schedule runs out.
Every other status ends a keyed POST or PATCH at once, a 407 for a grant that ended among them.
A review, whose `via` names Cipher's proxy, ends with a `DispatchProxyRefusalError` in place of the tunnel error, whatever the status (`#proxyRefusal`): it names the proxy by its origin, with the status and the proxy's `Cipher-Proxy-Code`, or the client's own `AIRLOCK_TUNNEL_REFUSED` when the proxy sent none, or sent one not in the code form (`PROXY_CODE_FORM`), and once an attempt may have reached Dispatch, it is the `last` of a `DispatchWriteUnsettledError`.
When the broker answers `503 GRANT_UNREADABLE` and no attempt may have reached Dispatch, the error names the grant read failure and advises trying again when the broker can read grants. If an earlier attempt may have reached Dispatch, check whether the review took effect before retrying.
The client makes one attempt of an unkeyed write through the proxy, so the write ends at the first refusal, whatever the status.
The default transport disables connection reuse.
When a transport reuses a tunnel, Bun 1.4.4 can send a PUT or DELETE twice if that tunnel resets before the answer.
An orderly close of the reused tunnel sends no second copy.
So an unkeyed PUT or DELETE that meets a refused tunnel ends as `DispatchWriteUnsettledError`, which says to check whether the write took effect, and a keyed one counts the refusal as `proxy-unsettled`: it is asked again under its key, and at the end it is unsettled.
The unsettled error's message names the refusal as `the airlock proxy refused the connection for it (<status> <reason>)`, without the tunnel error's "nothing was sent to Dispatch", which its `last` and `cause` still carry.

The client uses forwarding headers on an approve review only when Bun is configured to send it through Cipher's bound proxy, with the broker's approved host and certificate authority, and no possibility of bypass.
Cipher replaces the upstream service's forwarding marker with `true` and removes the service's copy of the proxy code on this route.
A bound proxy refusal before any byte left carries `Cipher-Proxy-Forwarded: false` and its own response code.
A keyed review retries a proxy outage under the same key and stops on other definite refusals.
If the bound proxy answers after the review may have reached Dispatch, it marks the outcome `unknown`, so the review keeps its key and retries within the write's bound.
The diagnostic names the proxy by origin and includes the status, its code or `HTTP_<status>`, and a redacted excerpt of its response.
`DispatchProxyRefusalError` is definite only while no attempt may have reached Dispatch.
If an earlier attempt may have reached Dispatch, the refusal is the last error of a `DispatchWriteUnsettledError`.
Ordinary HTTP responses, including those on a route an older Bun can bypass, supply no forwarding proof.

## A path value that names nothing

The client refuses a call whose URL path would hold a value that names nothing, before any request, for every caller (`DispatchEmptyPathError`, thrown by `#url`).
Such a value is only Go's white space, or nothing at all, or only dots and slashes inside such white space, such as `.`, `..`, `./`, `../`, `.//` or `/` (`pathNamesNothingPattern` in `go-space.ts`).
Go's white space is the set Dispatch trims a value by (`strings.TrimSpace`); it holds U+0085, which JavaScript's `trim` keeps, and not U+FEFF, which `trim` takes.
Sent, `POST /api/v1/comments//resolve` names no comment, and Dispatch's router answers it with a redirect to another path.
The URL drops `.` and `..` as steps of the path, so `GET /api/v1/issues/..` asks `GET /api/v1/`, another route.
A script that writes `"./$X"` with an empty `X` sends `./`, which a server that reads the path decoded takes as no step.
The message names the route with `{empty}`, or the value in double quotes, in place of that value, and says that nothing was sent.
It adds that a variable that gives the value may be empty or unset.
A model's tool call reaches this refusal, since a tool's schema takes such a value.
The `dispatch` command refuses each such value first, naming the flag, for each flag whose value goes into a URL path (each `path` field of `IDENTIFIER_FIELDS` in `dispatch-command.ts`: `--issue`, `--project`, `--artifact`, `--retract`, `--comment` and `--session`).
So no argument of the command reaches this refusal: a program that ran every command in each of its forms (of an issue, of a project, and of a project's document) with 14 such values in each string flag that has no fixed set of values found no run that did.

## An unconfirmed write

`DispatchWriteUnsettledError` carries the key when there is one, the attempt count and the last safe diagnostic.
An HTTP refusal, redirect or incomplete body can follow a write that took effect.
A silent reset supplies no HTTP status.
Transport evidence can establish that a connection or tunnel failed before sending a request.
For an approve review, forwarding metadata comes only from the native transport through the bound Cipher proxy.

Protected resends use the same caller, method, route, target, request bytes and key.
They share the operation's deadline and stop when the credential changes or the caller cannot be established.
An exact `409 KEY_IN_FLIGHT` with the request key allows a bounded wait for the answer.
The marker can come from a released holder, so the wait reports uncertainty.
A full `KEY_COMMITTED` or replayed `ANSWER_NOT_KEPT` marker ends the wait and leaves the write unconfirmed.
The first ordinary HTTP 429 can still supply the public diagnostic.

Raw `dispatch api` makes one application send for a write.
This includes a document edit addressed by full UUID with a whole-document condition.
Concurrent edits can restore the original content token after a commit.
When connection reuse is enabled, Bun can resend a PUT or DELETE at the transport layer after a reset.
That possibility supplies no evidence of what happened to the first copy.

## Saved workflow reports
A saved report can use the protected retries for its original caller, key and bytes.
For a saved workflow report, the host settles the pending submission when a reply echoes its request key and returns a receipt for the same issue, run, launch and worker session.
The receipt must describe the submitted report facts and have a new ID when the report corrects an earlier receipt.
The `historical` disposition confirms storage without applying the task decision.
A single direct send without a saved row can accept a matching receipt without an echo when the client can establish that it sent one copy over a fresh connection.
A lost or unconfirmed reply leaves the report pending.
Repeat the same `handoff_complete` call to send the saved key and bytes again.
A gateway 400 leaves the submission pending even when the response echoes the key and claims to be a replay.
The host can refuse a lone pull request ID locally from the saved submission.
Supply both `repository_id` and `pull_id` or omit both.
A native direct `503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE` can pace a fresh client for the first sender of a new row when no earlier send is possible.
After credential presentation and immediately before each automatic resend, the host checks that the exact pending row still has one sender.
If another sender claimed or settled that row, the wait ends.
An earlier ordinary 429 keeps its status and safe code unless a later reply confirms the report.
The job result command also preserves the first ordinary 429 when a later attempt stops during token verification.

The session move reservation sends once and preserves response body omission.

## A confirmed write

A storing write needs the expected success body and the request key where its route uses one.
The result command also checks the status, submitted facts and run identity.
A full marker about the retained key ends the operation with an unknown result even when the key matches.
Non-storing routes keep their distinct missing-answer behavior.

Raw `POST /api/v1/issues` and the three v1 document edit mounts need a receipt from the producer.
The client sends a fresh request nonce once.
The producer binds the nonce, method, escaped path, query, resolved resource, status and exact request and response bytes.
The client checks the binding after the credential-echo guard and checks the expected response fields.
The edit confirms an empty loss list or a no-op with no changed version.
When a bound response reports lost operations, the diagnostic can use their indices and the resolved document UUID.
Use the emitted read-back before resubmitting an unconfirmed edit, issue creation or status change.
Deploy the raw receipt-producing mounts before client enforcement.

## A 2xx whose body is not JSON, or does not arrive whole

Every answer that Dispatch writes to a keyed write is JSON, or a 204 or a 205, which carries no body (`WriteJSON`).
So a 2xx whose body is empty, or whose `Content-Type` does not say JSON, is no answer of Dispatch's either, whatever key it names back (`foreign-2xx` in `write-outcome.ts`).
A captive portal's 200 page is such an answer.
The write ends there, and where an attempt may have reached Dispatch its outcome is unknown, a `DispatchWriteUnsettledError`.
Its message says that something in Dispatch's place answered.

For a keyed write, the client reads every answer's body inside its attempt.
So a 2xx settles the write only once its body is read whole.
A 2xx whose body breaks off before it is read whole (`body-broken`) is asked again under the key, and Dispatch replays what it stored.
So is a 2xx whose body, read whole, is not the JSON that its `Content-Type` says (`body-malformed`), an answer cut short on the way.
A 2xx whose body the call's deadline or its caller's stop ends is that stop, with an attempt in flight: the write ends, and its outcome is unknown.
When the asking runs out after such an answer, the write ends with it as `last`.

## Who a write reaches

A write's optional `write_recipients` member names receiving people, sessions and addressed roles.
It belongs to the write answer, not the row returned by a read, nor the answer of a computation that stores nothing: a markdown or file round trip, a related-item check, a result's dry run, a machine-login lookup or the delivery rank.
The existing `recipients` array of a broadcast still holds its delivery copies.
The OpenAPI components keep their existing response names and declare the optional member in place, even when reads share the schema.
Read answers omit it.
The `WriteRecipients` component states the recipient rule once; individual route descriptions do not repeat it.

`known: true` with an empty `items` list means nobody.
`known: false` means the audience could not be fully resolved, even when `items` is empty.
An absent member establishes no audience either.
A command that makes several writes reports an unknown audience if some write answers include the member and others do not.
The command prints no recipient line when the server sends no member.
Otherwise `withWriteRecipients` in `src/dispatch-commands/results.ts` prints the recipients, `Recipients: nobody.`, or `Recipients: unknown` with any known recipients.
Commands that print JSON keep the member in their JSON instead of appending prose.

Each item names a `person`, `session` or `role`, with its routing state.
A role can name its holder or say that Envoy will keep the copy for the next holder.
Recorded delivery attempts retain their item, target, session, attempt number, delivery mode, state and kept flag.
A session reached through a subscription and another route is counted once.
An owner's event topic is not itself a recipient.

The audience is a routing snapshot at the time of the answer, not proof of delivery.
Claims, routes and subscriptions can change before publication.
The published destinations and recorded mention deliveries remain the delivery record.
A keyed replay reads the stored event identities against the present routing state without recording the write again or replacing its original advice.
A replay of a stored answer changes only its `write_recipients` value, so it is the first answer byte for byte while the audience has not moved.
A status change answered from its recovery point names the audience from the event identities of its stored first answer, and calls the audience unknown when the key kept no answer.
An audience that a write's first answer called unknown stays unknown in every replay of that answer, whatever the present routing state reads.
A status change that finishes the steps of an earlier attempt calls its audience unknown, since that attempt's events are not its own.
A new deploy calls its audience unknown, since the `deploy.recorded` events it owes are appended after the answer.
A Rewrite that starts a run calls its audience unknown, since the run sends the asking session its side question after the answer.
A definition that sends the asking session a side question calls its audience unknown, since that question reaches the session with no event.
A stop of a session's turn calls its audience unknown, since the stop reaches the session through the agent stream with no event.

For an array or bodiless success, the client requests `Prefer: return=representation; include="dispatch-recipients"`.
The answer is then an object with the original answer under `value` and optional `write_recipients` beside it.
A bodiless 204 becomes 200 with `value: null`.
Without the preference, the server preserves the original array or 204, including on keyed replay.
The preference changes neither the write's idempotency identity nor its stored canonical answer.

## What the `dispatch` command prints

A session's `dispatch` command prints what the model reads, and the README ("The `dispatch` command") gives its exit codes.

- The call's answer: the command prints the result, and exits 0.

- A write with an unconfirmed outcome exits 1.
  Read the affected resource before submitting another write.
  For a close whose reason message already has a receipt, follow the sequence-checked status-only recovery.
  For an unconfirmed reply, the host can finish handling the relay frame and show a thread read-back.
  Local frame completion leaves the Dispatch write outcome unknown.

- Dispatch's refusal: the command prints `<CODE>: <message>`, and exits 1.

- A gateway's answer or a redirect: the command prints `HTTP_<status>: ` and the message, and exits 1.

- An answer of the airlock proxy: the command prints the error's message, and exits 1.
  A CI job's `dispatch result --project` prints the code first, as [`ci-results.md`](ci-results.md) says.

- A missing answer or an unknown outcome: the command prints the error's message, and exits 1.

- A flag whose value names nothing: the command prints the refusal, and exits 2.
