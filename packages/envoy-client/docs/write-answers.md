# What an answer of Dispatch becomes

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts packages/envoy-client/docs/write-answers.md` checks the layout, and `--write` fixes it.

`DispatchClient` (`dispatch-http.ts`) reads each answer of Dispatch as one of the outcomes below, and the `dispatch` command prints each outcome as the last section says.
The package's [README](../README.md) ("Dispatch") says how a write carries its `Idempotency-Key` and when the client asks again under it.
[`ci-results.md`](ci-results.md) says what `dispatch result --project`, a CI job's write, prints for each outcome.

## A refusal

A non-2xx answer is a `DispatchServiceError`, unless it leaves a write's outcome unknown, as [A write whose outcome is unknown](#a-write-whose-outcome-is-unknown) and [An answer to a copy Bun sent again](#an-answer-to-a-copy-bun-sent-again) say.
Dispatch's own refusal is JSON with a string `error`.
The error's message is that text, under its `code`, or under `HTTP_<status>` when Dispatch set no code, and `fromDispatch` is true.

The client reports a gateway's HTML page, an empty error body, or JSON of another shape as a `DispatchGatewayError`, whose `fromDispatch` is false.
A write that receives a 429 with an uncoded JSON `error` also takes this path. That body gives no proof that a gateway kept the request from Dispatch.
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
Raw `dispatch api` passes through other successful bodies, including an HTML page returned with HTTP 200.

For a read, a gateway's 408, 429 or 5xx can clear on a retry.
For a write, a gateway's status alone tells you nothing about whether it forwarded the request.
A gateway can return a plain-text or uncoded JSON 429 after Dispatch accepted the write.
Check whether the write took effect before retrying unless the proxy reports that it did not forward the write and Bun could not have sent an earlier copy.
For a PUT or DELETE, `Cipher-Proxy-Forwarded: false` describes only the copy it answered ([An answer to a copy Bun sent again](#an-answer-to-a-copy-bun-sent-again)).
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
The client makes one attempt of an unkeyed write, so the write ends at the first refusal, whatever the status; inside that one attempt, Bun can still send a PUT or a DELETE twice.
A PUT or a DELETE may have reached Dispatch before the refusal: Bun 1.4.4 keeps tunnels open for reuse, and when a reused one resets before the answer, it sends such a request again through a new tunnel; after an orderly close of a reused tunnel, it sends nothing again.
So an unkeyed PUT or DELETE that meets a refused tunnel ends as `DispatchWriteUnsettledError`, which says to check whether the write took effect, and a keyed one counts the refusal as `proxy-unsettled`: it is asked again under its key, and at the end it is unsettled.
The unsettled error's message names the refusal as `the airlock proxy refused the connection for it (<status> <reason>)`, without the tunnel error's "nothing was sent to Dispatch", which its `last` and `cause` still carry.

An answer that the proxy gives itself inside an open connection, before any byte of the request left it, carries `Cipher-Proxy-Forwarded: false` and a `Cipher-Proxy-Code`.
It is an `AirlockRefusedError`, with the status, that code, or `HTTP_<status>` where it names none, and the proxy's words as `body`, quoted through the client's bounded excerpt, as every answer that the proxy gives itself is: one line, cut at the excerpt's length, read from the body's first 64 KiB, each piece of a token the client presented redacted.
A word of the proxy's that the placeholder spells, such as "placeholder", is redacted with it.
For a keyed write, an outage such as `503 GRANT_UNREADABLE` or `502 UPSTREAM_UNREACHABLE` triggers another attempt under the same key.
Other statuses end the write on that attempt.

Neither error is a `DispatchServiceError`, and `writeOutcomeUnknown` is false for both.
Where an earlier attempt of the same write may have reached Dispatch, the write ends as a `DispatchWriteUnsettledError`, as for any answer that proves nothing of that attempt.
For a PUT or a DELETE, the proxy's own answer proves nothing of an earlier copy, even with `Cipher-Proxy-Forwarded: false`: Bun may have sent such a copy through a tunnel that then reset, and the proxy may have forwarded it (`sentAgainByBun`).
A non-outage response ends a keyed PUT or DELETE on that attempt as a `DispatchWriteUnsettledError` with `AirlockOutcomeUnknownError` as its last error.
An outage still triggers another attempt under the same key.
An unkeyed PUT or DELETE ends as `DispatchWriteUnsettledError`.

An answer that the proxy gives itself after the request may have reached Dispatch carries `Cipher-Proxy-Forwarded: unknown` and a `Cipher-Proxy-Code`: the proxy's connection to Dispatch broke after the write was sent (`502 UPSTREAM_UNREACHABLE`), or the write's grant ended while Dispatch held the call (`407 GRANT_NOT_LIVE`).
The write loop reads it as an answer after the write went out (`proxy-unsettled`, `AirlockOutcomeUnknownError`, with the status, the code and the redacted words): the write may have landed, so it asks again under its key, and ends as a `DispatchWriteUnsettledError` when no answer settles it.

A review through the proxy reads the same answers by the same rule, and ends with a `DispatchProxyRefusalError` in place of the two airlock errors: a refusal with the proxy's status and code that names the proxy by its origin, says whether anything may have reached Dispatch, and quotes the proxy's words through the client's bounded excerpt.
It is thrown only while no attempt may have reached Dispatch, so `writeOutcomeUnknown` is false for it; once one may have, it is the `last` of a `DispatchWriteUnsettledError`.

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

## A write whose outcome is unknown

Once an attempt may have reached a handler, a call without a definitive keyed answer throws `DispatchWriteUnsettledError`, not the last attempt's raw error.
It carries the write's key as `key` and the last safe error as `last` and `cause`.
It is deliberately not a `DispatchServiceError`, which a caller reads as a refusal Dispatch decided.
Without `running`, the message gives the last answer, attempt count and possible effect.
It says to read the write back before a new command sends a new key.
When a deadline ends the wait for a write that Dispatch is, or may be, still running, the error carries `running`.
Its `running.told` is true when Dispatch answered `409 KEY_IN_FLIGHT`, and false when the run is inferred from silence.
The message then says to collect the outcome with the same request under the same `Idempotency-Key`, not a new-key command.

A write that ends with no answer at all is a `DispatchWriteUnsettledError` too, and its message names the request.
The client cut off its last attempt for silence ("made no progress for 20 s, so it was cut off").
Or the call's deadline ended it, while an attempt was out or after one that may have reached Dispatch.
Without `running`, the message says that the write "had no definitive answer when its deadline ended it".
With `running`, it says that the deadline ended the wait, and that the write "is" or "may still be running" on Dispatch.
Its `last` is the cut or the timeout.
The client does not send an attempt that the deadline ends before it goes out.
Neither that attempt nor a credential that could not present counts as an attempt that may have reached Dispatch.
When the deadline ends a pause that followed answers that reached no handler, the write ends with the last of those answers.

What the attempts showed is a fact of the whole call (`WriteCall`), not of one series of attempts.
A write carries one key across its no-route retries and its re-send after a dead token.
The keyed layer wraps each route's handler, so it stores nothing under the key for those answers.
Once an attempt may have reached a handler, the call ends as a `DispatchWriteUnsettledError`, unless its last answer is the keyed layer's verdict.
That verdict is a definitive answer that names the key back and that the layer keeps as the key's outcome.
It is the stored result, a replay, a landed answer, the handler's refusal, or `422 KEY_REUSED`.
`KEY_REUSED` settles the call because every attempt of it sends the same bytes under its one key, and Dispatch's digest covers the method, the route, its path values, the query, the content type less its boundary and the body, so a key held for another request was claimed by no attempt of this call.
An echoed 401 is no verdict, because it can come after the handler committed.
A no-route answer, Dispatch's check of the token, a dead token or a credential that could not present proves nothing of the earlier attempt.
Before any attempt may have reached a handler, the caller's cancellation remains its own error.
After a possible landing it is the unsettled error's `last` and `cause`.

`writeOutcomeUnknown(error)` says whether a write's error leaves its outcome unknown.
It does for a `DispatchWriteUnsettledError`, for a gateway's answer with `mayHaveReachedDispatch`, and for Dispatch's own 5xx except `503 BROKER_UNAVAILABLE`, `503 PROOF_STORE_UNAVAILABLE`, `503 CHECK_STATES_UNSETTLED` and `503 TRANSACTION_TIMEOUT`.
A transport failure after an attempt that may have reached Dispatch is wrapped in `DispatchWriteUnsettledError` as well.
A connection that never opened reached nothing: the host refused it, its name did not resolve, no route reached the host, or the box had no address to connect from (`EADDRNOTAVAIL`).
So did a tunnel that a proxy refused to open, which Bun reports as `ERR_PROXY_TUNNEL`.
So did a TLS handshake that refused the server's certificate, such as `UNABLE_TO_GET_ISSUER_CERT_LOCALLY`, since a request goes out only after its handshake.
`EPROTO` is not one of them: Bun 1.4 also reports it for a TLS session that failed after its request went out.
With connection reuse enabled, a GET, HEAD, PUT or DELETE can fail on a retry after an earlier copy reached Dispatch.
Bun 1.4 sends those methods again when a kept-alive connection closes before the answer.
POST and PATCH have no such resend.
Dispatch's read retry uses fresh connections, so it reports a failure to establish one immediately and retries a read whose connection breaks after it opens.
A request that Dispatch's check of its broker token turned away before any handler ran reached nothing too.
Those answers are `429 BROKER_TOKEN_RATE_LIMITED`, `503 BROKER_UNAVAILABLE` and `503 PROOF_STORE_UNAVAILABLE` (`tokenNotChecked`).
Dispatch's own `503 CHECK_STATES_UNSETTLED` is no unknown outcome either: it is a test handoff's definite refusal, which recorded nothing, and Dispatch's keyed layer stores it as the key's answer (`isStoredKeyAnswer`).
So `writeOutcomeUnknown` answers false for it, on a keyed write and on `sendRoute`'s unkeyed one alike.
Dispatch's own `503 TRANSACTION_TIMEOUT` is no unknown outcome either: the bound of one server transaction stopped the write before its commit, so it wrote nothing (`storedNothing`).
`writeOutcomeUnknown` answers false for it; the keyed layer keeps it under no key, so a keyed write asks again under its key after it.
For an unkeyed `POST` or `PATCH`, `#send` throws either 503 as the `DispatchServiceError` it is, not as a `DispatchWriteUnsettledError`.
For an unkeyed `PUT` or `DELETE`, it throws either as the `last` of a `DispatchWriteUnsettledError`, since an earlier copy of the request may have reached Dispatch, as the next section says.
A write that ends unsettled on either, or on `503 TRANSACTION_OUTCOME_UNKNOWN`, whose bound ended while its commit ran, says so, and that sending it again is safe, under its key where it carried one (`boundEnding`).
An unkeyed `PUT` or `DELETE` gets no such words, since they speak of one copy only.
A refusal carries its `Retry-After` as `retryAfterMs`.

## An answer to a copy Bun sent again

Bun 1.4 sends a `PUT` or a `DELETE` again on a new connection when a kept-alive one closes before the answer, and Bun 1.4.4 sends one again through a new tunnel when a reused proxy tunnel resets before the answer (`sentAgainByBun`).
So the answer that the client reads may be Dispatch's answer to a second copy, after an earlier copy reached Dispatch and took effect.
The client cannot see whether Bun sent a second copy.
An answer settles an unkeyed `PUT` or `DELETE` only where Dispatch gives it to every copy of the request alike, whatever an earlier copy did (`sameForEveryCopy`).

These answers settle it:

- A 2xx that is Dispatch's answer, as for any write.

- Dispatch's refusal with status 400, 405, 413, 415 or 422 (`SAME_FOR_EVERY_COPY`).
  On `PUT /api/v2/comments/{id}/body`, the client treats only `400 PRECONDITION_REQUIRED` as definitive.
  An earlier edit can remove a carried block and leave a later copy naming it, which can return `400 INVALID_COMMENT` even when `If-Match` names the new body.

- Dispatch's refusal with one of these codes, at the status shown (`SAME_CODE_FOR_EVERY_COPY`).
  `SOURCE_ACCESS` (409): the GitHub App cannot read the source's repository or its branch.
  `ASK_THREAD` (409): the comment is in an ask's thread, which following it does not change.
  `NOT_AN_ISSUE_MESSAGE` (409): the message is in a conversation with no issue, which a delete does not change.
  `ARTIFACT_NOT_UNTOUCHED` (409): the document holds, or is named by, what a removal never adds.
  `COMMENT_NOT_FOUND` and `MESSAGE_NOT_FOUND` (404) are the post lookup refusals for a missing row or a row the caller cannot see.
  A comment or message write that can return either code keeps the row and its visibility.
  A delete marks the row as deleted, so the next copy finds the row and can get `POST_DELETED`.

- Dispatch's `404 PROJECT_NOT_FOUND` on a project settings route in `PROJECT_SETTING_ROUTE`.
  Those routes use `sightProjectSettings` to check project visibility before writing, and their writes neither remove the project nor change who can see it.

- Dispatch's `404 NOT_FOUND` to a `DELETE` of `/api/v1/comments/{id}` or `/api/v1/messages/{id}`.
  Those routes give it for a post with no row, or one the caller does not see.
  A delete keeps the post's row and marks it deleted, and no server statement deletes a comment's or a message's row.
  A second copy handled by the delete route can return `409 POST_DELETED`, which leaves the write unsettled.

Every other answer leaves the write unsettled.
A 401 or 403 leaves the write unsettled because the first copy may have used the authentication proof, revoked the credential, or changed the caller's access.
A project access change can remove the caller's visibility, so `404 PROJECT_NOT_FOUND` on that route leaves the write unsettled too.
A no-route response leaves a possible resend unsettled because a newer replica could apply the first copy during a rolling release and an older replica could refuse the next one.
That holds for a 404, a 409, a 410 or a 412 with any other code, since an earlier copy's change can cause each.
A `404 ARTIFACT_NOT_FOUND` or `404 NOT_FOUND` to an artifact's removal is one: a removal leaves no row, so the second copy of a removal that landed finds none.
It holds for a 429 too, the end of the waits after `429 OVERLOADED` or `429 EDIT_QUEUE_FULL` among them, and for every 5xx, `503 CHECK_STATES_UNSETTLED` and `503 TRANSACTION_TIMEOUT` among them.
It holds for a non-2xx answer that did not come from Dispatch: a page in Dispatch's place, a redirect, or an answer of the airlock proxy.
The write ends as a `DispatchWriteUnsettledError` with that answer as `last`.
Its message says that Bun may have sent an earlier copy on a kept-alive connection that then closed, that the copy may have reached Dispatch, and to check whether the write took effect before you send it again.
Typed calls that receive a 2xx gateway page raise `DispatchGatewayError` with `mayHaveReachedDispatch` set and give the same advice.
Raw `dispatch api` returns the successful response body.
A code that the list does not name leaves the write unsettled.

A keyed `PUT` or `DELETE` reads its answers by the write table, with one change (`#sendWrite`).
Every answer that the table does not settle on leaves the write in "may have landed".
A no-route answer still allows the same-key retry.
If no later answer settles the write, it ends as a `DispatchWriteUnsettledError`.
See the proxy responses above for when a keyed PUT or DELETE retries and when it ends with an uncertain outcome.
For a workflow report, `503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE` reaches the host as a typed refusal so it can retry the stored submission with its original key.

A `POST` or a `PATCH` is never sent again by Bun, so none of this applies to it.
The reservation of a session move, a `POST` to `/api/v2/session-moves`, is sent once, and its answer's body is never read.
When its connection reached nothing, or the airlock proxy refused its tunnel, its error says that the reservation was not made.
When it got no answer after its request may have gone out, its error says that it may have taken effect.

## A write that landed with its answer gone

Dispatch's keyed layer names the request's `Idempotency-Key` back on every answer that it gives a keyed write.
So an answer that names this call's key back is Dispatch's word about this write.
A landing needs that key.
The client takes a write as made, with its answer gone, only from an answer that names the call's key back.
The rule is the same for a 2xx and for a `409 KEY_COMMITTED` (`#missingWriteAnswer`).
A key that a caller gives is the call's key: `docEdit` and the upload of a project's document take one.
An empty key names no request, so no answer names it back, and an answer that names no key is no landing of it.

A write that Dispatch made and whose answer is gone is a `DispatchWriteLandedError`, with `code`, a `DispatchLandedCode`, and `status`.
On a route that stores what it is sent, these answers are a landing when they name the call's key back:

- `409 KEY_COMMITTED`: the write landed before its answer was lost, and Dispatch will not run it again.

- A replayed 2xx (`Idempotency-Replayed: ?1`) that reads `ANSWER_NOT_KEPT`: the first answer was larger than Dispatch keeps (`answerNotKept`, which the page shares).

- A 2xx that the write table settles on and whose body gives no row: the client's own `ANSWER_LOST` (`DISPATCH_ANSWER_LOST`), since Dispatch answers a write's 2xx only after the write committed.
  The table settles on a 2xx that names the call's key back and whose body, read whole, is JSON, or a 204 or a 205, which carries none (`answerEvent`).
  JSON that is not the row is such a landing, and so is a 204 or a 205 where the row needs a body.

A keyed write's row holds the members its callers read, in the forms that the route answers (`dispatch-write-rows.ts`).
A 2xx that names the key back and gives the row is the call's answer.

A landing is no refusal and no `DispatchServiceError`, and the client never asks it again.
Its message is the one line that a session reads.
It says that the method and URL were made, and why the answer is gone.
It then says to read back what it made with `dispatch read` or the matching list.

Keyed routes that store nothing include the round trip of a text, the related-item check and the dry run of a result.
An answer of any of them that is not its answer made nothing, so it is never a landing.
That holds for a 2xx with no row, a 2xx that names no key back, a 2xx whose body is empty or not JSON, a replay whose first answer Dispatch did not keep, and a `409 KEY_COMMITTED`.
Each is a `DispatchAnswerMissingError` (`ANSWER_LOST`), which says that nothing was made and that asking again is safe.
A 204 or a 205 that names the call's key back is the answer of such a route: an empty text, since no row was to be lost.

## A 2xx that names no key back

For a keyed write, a 2xx that names no key back, or another request's key, is never this call's answer, whatever it holds.
The client compares nothing of it with what the call sent, because an equal value does not tell this call's write from another call's.
A proxy's page, a server that is not Dispatch, a proxy or cache that answers one write with another's, and a proxy that drops the header give such an answer.
A Dispatch older than the keyed layer names no key back either, so each of its 2xx is such an answer.
A `409 KEY_COMMITTED` that names no key back, or another request's key, is no such answer either.
The write may have reached Dispatch behind what answered it, so its outcome is unknown, a `DispatchWriteUnsettledError`.
Check whether it took effect before you send it again.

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

- A landing: the command prints the landing's one line, exits 0, and records `landed_without_answer: <code>` in its ledger entry.

- A landing of a step before the command's own write: the command fails, exits 1, and prints the line with what it means.
  For a picture upload, the command wrote nothing else, and the call run again uploads the picture as its next version.
  For the closing reason of `issue-update --status done`, the command did not send the close.
  Read the issue's messages for the reason, then close with a reason that points at it.
  The close's own `PATCH` is the command's write, so its landing exits 0.

- A landing of the `PATCH` of `dispatch issue blocker add` or `dispatch issue blocker remove`: the command fails, exits 1, and prints the line with what it means.
  A Dispatch older than the command ignores the `PATCH`'s `needs_add` or `needs_remove` and changes no link, so only the answer's `needs_change` tells whether the links changed.
  The outcome is unknown, so read the issue's links with `dispatch read --issue <KEY>`.

- Dispatch's refusal: the command prints `<CODE>: <message>`, and exits 1.

- A gateway's answer or a redirect: the command prints `HTTP_<status>: ` and the message, and exits 1.

- An answer of the airlock proxy: the command prints the error's message, and exits 1.
  A CI job's `dispatch result --project` prints the code first, as [`ci-results.md`](ci-results.md) says.

- A missing answer or an unknown outcome: the command prints the error's message, and exits 1.

- A flag whose value names nothing: the command prints the refusal, and exits 2.
