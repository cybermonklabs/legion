---
title: Answering a question
---
## Answering a question

Where the server generates text is one setting, `DISPATCH_ANSWERER` (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), and `GET /api/v1/going/capability` answers `{"model_configured": <bool>}` and nothing else, so any caller Dispatch admits learns whether a deployment can answer without learning its endpoint, its deployment name or its credential.

`POST /api/v1/going/requests` takes a question and the project to ask it of, records the run and answers `201` with it;
the answer itself arrives on `GET /api/v1/going/requests/{id}/stream` as server-sent events, each frame carrying `id:` its sequence, `event:` its name (`text`, `item`, `cut`, `changed`, `none`, `end`, `error`) and `data:` that frame's own JSON (`packages/contracts/src/going.ts` declares the vocabulary once, for this server and for the page that reads it).
The two are separate requests because the server wraps every `POST` in its [idempotency layer](/legion/dispatch/server/keyed-writes/) and that layer holds a whole answer rather than streaming it, and because a deployment of more than one pod spreads two requests across pods:
the run's frames are rows of `going_events`, so any pod serves any reader, and a reader that drops resumes with `Last-Event-ID` after the last sequence it saw.
A repeat of the `POST` under one `Idempotency-Key` answers the first run's id, and its stream replays the same stored frames.
A run belongs to the credential that asked it, which the stream compares its reader with, so the `POST` refuses a credential that names nobody
— the deployment's shared token, which resolves as `{}` — with `403 GOING_ASKER_NAMES_NOBODY` and records nothing:
no reader of such a run could ever be served it.

What the model is given is what the caller may already read:
the hits of the server's own search of that project, and each hit's own stored text, at most 2,000 runes a hit and 30,000 in one run, after which a hit is still named to the model with no body and stays something the answer may cite.
The model may search twice more through one tool, the server supplying the project, the limit and the offset so it cannot widen the search, and a fourth search is refused back to the model.
The citation rule is the server's and not the model's:
a text frame carries plain text alone, every ASCII punctuation byte of it escaped, which closes markdown's own constructs, and every word a renderer would link on its own
— a `www.` host, a scheme's `://`, a `mailto:` or `xmpp:`, an address
— dropped from the answer whole, since a renderer decodes an escape before it looks for such a link;
so an answer's links are its `item` frames and nothing else
— a link to something the model was given raises `item` once for that thing, every other link and every image is counted in `changed`, and either way no byte of the target reaches the reader, who is written the link's own visible text unless that text joins a word a renderer would link on its own, which is dropped whole as every such word is.
An answer is cut at 120 words with `cut`, one the model wrote no text for at all ends `none`, and either way `end` closes the stream.

A run has 30 seconds, and that window belongs to the record:
`going_requests.ends_at` is written by the `POST`, never held as a timer in the process running the answer.
A pod that dies mid-run therefore stores no terminal frame, and the next reader on any pod ends the stream itself with `error` `ANSWER_DID_NOT_ARRIVE`, as the [maintenance sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/maintenance.go) does for a run nobody reads.
The sweep also deletes runs an hour old.
At that moment the running answer, a reader and the sweep may each try to end one run, so the table settles which of them does rather than whichever is first:
`going_events` carries a partial unique index over the run for a terminal frame name, every terminal write is an insert that does nothing on a conflict, and the writer that loses reads the stored frame and reports that one.
So a reader sees exactly one ending, never two and never none.

The delete of a comment or an issue message whose text a run gave its model ends that run's stream for every reader after it, as the stream route's description in `GET /api/v1` says (`goingWithdrawal`, `internal/dispatch/api/going.go`).

