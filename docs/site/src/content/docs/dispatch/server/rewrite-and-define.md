---
title: Rewrite and Define
---
## Rewrite and Define

A person's Rewrite of an open question and Define of words they selected (`internal/dispatch/api/ask_rewrite.go` and `definitions.go`) call the component's Rewrite and Define (`internal/dispatch/reviewer`) with the model group `DISPATCH_REWRITE_DEFINE_MODEL_*` and the rule sets of `DISPATCH_REVIEWER_RULES`.
`writing_settings.go` reads their settings at boot and refuses a value it cannot use, naming the setting; it calls nothing and reads no file.
Both are on whenever the model group is set, because a person chooses to use them; with it unset their routes answer `503` (`REWRITE_NO_MODEL`, `DEFINE_NO_MODEL`).
The Rewrite and Define routes need the `person` scope; the reader's words route does not, since an agent's token reads it.

The [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) lists the Rewrite, Define and reader's words routes.
`internal/dispatch/api/ask_rewrite.go` and `definitions.go` describe their writes and side questions.
`internal/dispatch/reviewer/preserve.go` holds the rules for what a rewrite keeps, and `internal/dispatch/api/text_rewrites.go` describes a stopped run's state.

Every read of an ask carries `rewrite {state, by, at, original, reason?}` where a rewrite touched it: `rewriting`, `rewritten` or `failed`, and `original` the wording before it.
It comes from the ask's newest `ask.edited` that is a rewrite, or from a person's Rewrite that runs or failed after the wording was last written (`text_rewrites.go`).
No event payload carries it, and a read at a past time leaves it out.

Today's Rewrite runs, with why the failed ones failed:

```sql
select ask_id, state, reason, asked_by->>'id' as person, started_at, finished_at
from ask_rewrites
where started_at >= current_date and started_at < current_date + interval '1 day'
order by started_at;
```

### Define completion and recovery

Define shows the meaning in the popover as the model writes it.
The popover shows the saved definition or the reason for failure when the model finishes.
The page waits up to 145 s and sends no further requests for the Define after it ends.
A second press of the same words in the same place and document version joins the Define still pending instead of sending another write.

A `5xx` carrying Dispatch's `INTERNAL` or `DEFINE_NO_MODEL` code ends the Define with that refusal, so the page does not repeat its model call.
An unknown or uncoded proxy `5xx` does not establish that Dispatch refused the Define: its process may have committed the definition before its answer was lost.
After such an answer, a send that got no answer, a `408`, a `429` or a `409 KEY_IN_FLIGHT`, the page sends the Define again under the same `Idempotency-Key`, within the original page bound.

The server allows 150 s from the start of the request.
This includes the initial reads and transaction and any model attempts.
A test process can shorten the bound with `DISPATCH_TEST_DEFINE_BOUND`.
If the first transaction exceeds the time left, PostgreSQL stops its statement and the transaction rolls back.
The model does not run unless this transaction commits.

`POST /definitions` answers `201` with the saved request in state `defining`.
Its transaction stores the definition, its use, and the idempotency key's recovery point together.
`GET /definitions/{id}/stream` sends the draft as it changes.
Only the requester can read it, and only while they can still read the subject.
Dispatch stops sending drafts if access ends or the document that holds the words is deleted.
The same check applies to the result and the list of definitions.
The page clears the old draft and reconnects if the stream drops.
After an end or five quiet seconds, it also checks `GET /definitions/{id}` for `defined` or `failed`.
It retries temporary errors without closing the live stream.
A read from an older server without a state cannot finish a request that was already pending.

A keyed repeat reads the same definition.
It does not create a second row or use.
A repeat, the stream, or the delivery sweep can claim a stopped run and start a new attempt.
A worker's claim expires after 15 s without a heartbeat.
The worker can no longer change the definition once a new worker claims it.
The write that takes the run goes on when its request ends, so an attempt that is counted is also run when the page closes or drops its stream at that moment.
That write ends with the server's own stop, or after 5 s without the database's answer, so the new run's first heartbeat comes before its claim expires.
If the write fails, a keyed repeat still answers the pending definition, and the stream or the sweep tries again.
Before it sends another model call, the worker checks that the person can still read the subject and that it is in the same project.
The model worker and the delivery sweep use the same claim before sending a side question.
Only its owner settles the send.
If the process stops, the claim expires and a later worker can retry with the same delivery key.
After three stopped attempts, or when less than 30 s remains at recovery, the result is `the definition did not finish`.

A model call that ends with a provider error status gives the failure `the model gave no definition: the model's provider answered <status> <words>`, such as `429 Too Many Requests` or `500 Internal Server Error`: the final status's number and its HTTP words, and never the provider's own text, which can hold its address or a credential.
Any other failed call gives `the model gave no definition: ` and the reason a failed rewrite gives (`modelFailure`), such as `provider_error` for a provider failure that came with no error status: a transport error, or a stream that broke after the provider answered.
A reply with any definition whose words or meaning is empty or holds only white space defines nothing, not even its other definitions.
Define saves it as the failure `the model gave no definition: malformed`, with no definitions and its call's `malformed` fault, and does not call the model again for it.

### One pacer per deployment

Every caller of a model deployment in one process charges one token limiter (`internal/dispatch/modelpace`), keyed by the caller's kind, the endpoint's host and the deployment's name or model id.
The limiter's rate is the deployment's quota in `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` (`name=tokens_per_minute,…`), else the largest ceiling any caller sets for it.
Each caller's own tokens-per-minute setting is a ceiling on its share inside that limiter, and each limiter holds a minute's tokens as its burst.
So a caller whose ceiling is under the deployment's rate leaves the rest to the others, and where no quota is set, the caller with the largest ceiling can take the whole rate; a quota above each caller's ceiling leaves each of them a part.
The command bar's card joins the process's pacer at boot; a call the limiters cannot serve inside the run's time left ends the run as its deadline does.

Each call is charged before it is sent: its prompt's estimated tokens, the system prompt and the user message at four characters a token, and its whole reply bound (`modelpace.Charge`; the card's request names no reply bound, so it is charged its request alone).
Once a call of Rewrite and Define ends, its charge is corrected to the tokens the provider reported it used, its prompt, its cache writes and reads and its reply (`modelpace.Reservation.Settle`): what it did not use goes back to the limiters at once, and a call waiting on them starts as soon as they serve it, not when they refill.
The card reserves each HTTP attempt of a model call before it is sent, a resend included, and once the call ends settles the reservation of its last attempt, the one that answered, to the tokens the provider reported the call used, so usage past the estimate is debt the calls after it wait out and usage under it goes back at once; an attempt before it, which got no reply, keeps its charge (`Answerer.paced` and `answerRun.settle`, `going/answerer.go`).
A call whose wait for the refill alone would pass the time it has left is refused when it asks, as before settlement existed, though refunds still to come might serve it sooner: at a ceiling of 200,000 tokens a minute and the 120 s bound, about the 16th to 18th of a burst of the group's calls sent at once is refused at once.
A call the provider reported no usage for, such as one whose stream broke, keeps its whole charge; a try of Rewrite and Define that the limiters served after its call's time ran out is never sent, and gives its whole charge back, and so does an attempt of the card whose credential could not be read (`Answerer.paced`).
A waiting call takes none of the tokens a call that waits before it on the same limiter needs, and each limiter gives a call its tokens as soon as it serves it, so a call held back by its group's ceiling no longer holds the deployment's other callers back by its place in the deployment's line; the charge it took there still counts against them until it settles.
The pacer refuses for good a call that costs more than a minute's whole quota.
The reply bound of Rewrite and Define's calls is `reviewer.DefaultOutputTokens`, 32768 tokens, and no call's prompt is shorter than the shortest system prompt of a rewrite or a definition under `DISPATCH_REVIEWER_RULES` (`reviewer.LeastSystemPromptRunes`).
So a minute's quota not more than that prompt and the reply bound could serve no call, and each Rewrite and each Define would fail.
The boot is refused, naming the setting, its value and that least charge (`refuseQuotaNoCallFits`), when the group's `_TOKENS_PER_MINUTE` is not more than it, and when the quota `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names for the group's deployment is not more than it.
The card's calls have a least charge too: every call of a run sends the card's rules and its seed's frame (`going.LeastCallChars`), with no reply bound, so the boot is refused the same way when `DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE`, or the quota `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names for the card's deployment, is not more than that charge.
A quota for a deployment that no set group and no test model names is not held to one.
Set well more, since each call also carries its text: a full ceiling starts about ceiling / (bound + prompt) of the group's calls at once, and later calls start as it refills and as calls that end give back what they did not use.

### The stand-in model

`DISPATCH_TEST_MODEL_URL`, taken only by a test process and never by a real deployment, is the base URL of a stand-in model that serves Anthropic Messages and OpenAI Chat Completions over plain HTTP.
The group's calls go to it with no credential, each still naming the group's deployment as the model, so a test tells the callers apart by the model each request names.
A group beside it takes only its `_KIND`, `_DEPLOYMENT`, `_TOKENS_PER_MINUTE` and, for `azure`, `_API_VERSION`; its `_ENDPOINT`, `_KEY_FILE` and `_SCOPE` refuse the boot, and it reads no sign-in.
The browser suite starts `packages/dispatch/e2e/fake-model.ts` and hands its URL to the server (`FAKE_MODEL_PORT`, `packages/dispatch/e2e/run-server.sh`); a Go test starts `internal/dispatch/modeltest`.

### The test models

`DISPATCH_TEST_MODELS`, taken only by a test process and never by a real deployment, lists the models a test request may name in its `Dispatch-Test-Model` header: `name=kind,…`, kind `azure` or `anthropic`.
A person's Rewrite of an ask and a person's Define that name one call it in place of Rewrite and Define's group, with that group's bounds.
The models of a kind are read as one model group of that kind, `DISPATCH_TEST_MODELS_AZURE_*` (`_ENDPOINT`, `_API_VERSION`, `_SCOPE`, `_TOKENS_PER_MINUTE`, with the shared Azure sign-in) or `DISPATCH_TEST_MODELS_ANTHROPIC_*` (`_ENDPOINT`, `_KEY_FILE`, `_TOKENS_PER_MINUTE`), each model's name, or its id where the name holds an effort, being the deployment its requests name.
Beside `DISPATCH_TEST_MODEL_URL` they call the stand-in and take only `_TOKENS_PER_MINUTE` and, for `azure`, `_API_VERSION`.
A name may also be `<id>:<effort>`: that test model calls deployment `<id>` and asks it for that reasoning effort, one of the words `testModelEfforts` lists in `writing_settings.go`, such as `off`, `low` or `high`; any other effort refuses the boot, naming it.
A name of the id alone asks for its kind's own effort, as the model group does: `off` on `anthropic`, thinking disabled at effort low, and no reasoning effort at all on `azure`.
Where a model's effort is `off`, a Rewrite asks it instead for `thinking-off` (`agentloop.EffortThinkingOff`, through `rewriteEffort` in `internal/dispatch/reviewer/rewrite.go`) and Define keeps `off`: on `anthropic` that is thinking disabled at the provider's default effort, with no effort low, and on `azure` it is sent as `off` is.
So one list can hold a model at its own effort and at another, each under its own name, and the header picks one by its whole name.
The model group takes no effort setting.
The test models serve Rewrite and Define's calls, so each kind's `_TOKENS_PER_MINUTE`, and the quota that paces a test model's deployment, is held to the least charge of those calls as the group's is.
A request that names a model the list does not hold is refused `400 TEST_MODEL_REFUSED`, and so is any request with the header on a server without the test hooks, so a deployment's own model never answers a request that asked for another.

