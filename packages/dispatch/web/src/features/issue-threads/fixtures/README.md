# Threads fixtures

Answers of the real Dispatch server, captured whole for the unit tests of Threads
(dispatch://INFRA-5704). The unit tests read server shapes only
from these files. Do not edit a file by hand: capture it again with its command below.

- **Commit**: `d8c74fdb236d8b9080defc9eadd4dcdab3db80ac` (the stack base B), with the seed
  `seedThreads({ second: true })` of `packages/dispatch/e2e/issue-page-threads.ts` added in the
  working copy.
- **Time**: 2026-11-26T11:39:07Z, as `date -u +%FT%TZ` printed it before the first read.
- **Format**: each answer as the server sent it, formatted by `bunx biome format --write` (white
  space only).

## How they were captured

From `packages/dispatch`, one stack, as `e2e/harness-up.ts`'s header says, with its exports file
under `$TMPDIR`, made 0600 and deleted after:

```sh
rm -f "$TMPDIR/threads-exports.sh"
(umask 077 && exec bun e2e/harness-up.ts > "$TMPDIR/threads-exports.sh") &
# …once the file ends with `export DISPATCH_E2E_REUSE_SERVERS=1`:
. "$TMPDIR/threads-exports.sh"
```

A script under `$TMPDIR` then ran `resetDatabase()` (`e2e/reset.ts`) and `seedThreads({ second:
true })`, and took these variables from the seed's answer (`ThreadsSeed`):

| Variable | The seed's field |
| --- | --- |
| `KEY` | `key` |
| `SECOND_KEY` | `second.key` |
| `ASK_ID` | `asks.open` |
| `HEAD_ID` | `comments.remark` |
| `QUOTE_REPLY_ID` | `comments.postQuote` |
| `REPLY_TO_ID` | `comments.post` (the `reply_to` of `comments.postQuote`) |
| `ROOT_ID` | `messages.first` |
| `MESSAGE_REPLY_ID` | `messages.firstAgentReply` |
| `NOBODY` | `00000000-0000-4000-8000-000000000000`, an id that names nothing |

The reader signed in as `e2e/users.ts` signs in, at the dev sign-in route, with the cookie kept
under the same scratch directory:

```sh
curl -sS -c "$COOKIE" -o /dev/null "http://127.0.0.1:$DISPATCH_E2E_PORT/auth/_dev/signin?login=alice"
```

Each read below is `curl -sS -b "$COOKIE" -o "<file>" "http://127.0.0.1:$DISPATCH_E2E_PORT<path>"`,
so the table gives the path. The stack was stopped by its process id once the last answer was read, and the scratch directory deleted.

## The files

| File | Path | Shape |
| --- | --- | --- |
| `comments-in.json` | `/api/v1/issues/$KEY/comments?order=activity&person=in&limit=20` | `CommentThreadPage`: 20 threads, `before` set, `remaining` 2. Holds the comment thread on the spec's text with the reviewer's reply that quotes the planner's reply (`reply_block.quote`), which joins that record on text. |
| `comments-in-before.json` | the same, with `&before=<comments-in.json's before>` | `CommentThreadPage`: the last 2 threads, `before` null, `remaining` 0. Holds the post with the planner's reply that quotes its second block (`reply_block.quote`) and the comment that answers that reply, and the reader's deleted reply. |
| `messages-in.json` | `/api/v1/issues/$KEY/messages?order=activity&person=in&limit=20` | `MessageThreadPage`: 16 threads. Holds the tester's reply that answers block `b2` of the reader's message with a quote (`in_reply_to_block`, `reply_block.quote`), the agent's note (a root with no target), and no thread the Legion daemon began. |
| `messages-none.json` | `/api/v1/issues/$KEY/messages?order=activity&person=none&limit=20` | `MessageThreadPage`: the thread between agents alone. |
| `asks-thread.json` | `/api/v1/issues/$KEY/asks?order=activity&thread=1&limit=20` | `AskThreadPage` whose rows carry `thread`: 12 asks, the open ask that waits on the reader among them. |
| `messages-bare.json` | `/api/v1/issues/$KEY/messages` | The bare list: an array of 18 `MessageRead`. |
| `ask.json` | `/api/v1/asks/$ASK_ID` | `AskRead` of the open ask, with its replies. |
| `comment-head.json` | `/api/v1/comments/$HEAD_ID` | `CommentRead` of a thread's head: the reader's remark with its replies. |
| `message-root.json` | `/api/v1/messages/$ROOT_ID` | `MessageRead` of the first message thread, read by its root. |
| `ask-404.json` | `/api/v1/asks/$NOBODY` | `404`: `ErrorBody` (`code`, `error`). |
| `comment-404.json` | `/api/v1/comments/$NOBODY` | `404`: `ErrorBody`. |
| `message-created.json` | `POST /api/v1/issues/$KEY/messages` | The `201`: the stored root message with `target` `role:planner` and its first delivery attempt `aside`, and `advice`. |

The write of `message-created.json` was sent last, after every read above:

```sh
curl -sS -b "$COOKIE" -H "Origin: http://127.0.0.1:$DISPATCH_E2E_PORT" -H "Content-Type: application/json" \
  -X POST --data '{"body":"A new thread to the planner.","delivery":"aside","target":"role:planner"}' \
  -o message-created.json "http://127.0.0.1:$DISPATCH_E2E_PORT/api/v1/issues/$KEY/messages"
```
