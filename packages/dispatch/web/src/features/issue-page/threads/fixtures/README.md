# Threads fixtures

Answers of the real Dispatch server, captured whole for the unit tests of Threads
(dispatch://INFRA-5704, moved to `/api/v2` by dispatch://INFRA-4771). The unit tests read server
shapes only from these files, each through its route's schema (`capturedAnswer` of
`web/src/__tests__/captured-answers.ts`, whose table names each file's route). Do not edit a file
by hand: capture it again with its command below.

- **Commit**: `fac91489fc2a` (the head of `legion/INFRA-4771`), with the seed
  `seedThreads({ second: true })` of `packages/dispatch/e2e/issue-page-threads.ts` as the working
  copy held it.
- **Time**: 2026-12-01T02:34:20Z, as `date -u +%FT%TZ` printed it before the first read.
- **Format**: each answer as the server sent it, formatted by `bunx biome format --write` (white
  space only).
- Every read is `/api/v2`, as the web client sends it, and no `/api/v1` capture is kept. The whole
  set was captured again in one run, the three thread routes included.

## How they were captured

From `packages/dispatch`, one stack, as `e2e/harness-up.ts`'s header says, with its exports file
under `$TMPDIR`, made 0600 and deleted after:

```sh
rm -f "$TMPDIR/threads-exports.sh"
(umask 077 && exec bun e2e/harness-up.ts > "$TMPDIR/threads-exports.sh") &
# …once the file ends with `export DISPATCH_E2E_REUSE_SERVERS=1`:
. "$TMPDIR/threads-exports.sh"
```

A script under `$TMPDIR` then ran `resetDatabase()` (`e2e/seed.ts`) and `seedThreads({ second:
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
under the same scratch directory, and so did a fresh person for `me-state-fresh.json`:

```sh
curl -sS -c "$COOKIE" -o /dev/null "http://127.0.0.1:$DISPATCH_E2E_PORT/auth/_dev/signin?login=alice"
curl -sS -c "$FRESH" -o /dev/null "http://127.0.0.1:$DISPATCH_E2E_PORT/auth/_dev/signin?login=carol"
```

Each read below is `curl -sS -b "$COOKIE" -o "<file>" "http://127.0.0.1:$DISPATCH_E2E_PORT<path>"`
(`-b "$FRESH"` for `me-state-fresh.json`), so the table gives the path. The stack was stopped by
its process id once the last answer was read, and the scratch directory deleted.

## The files

A list route answers a page, `{items, total, limit, offset}`. A thread route's page is read from
its first thread: its `total` counts the threads that the filters and the page's own `before`
select, and its next page starts at `before=<last_activity_at>,<id>` of the page's last thread.

| File | Path | Shape |
| --- | --- | --- |
| `comments-in.json` | `/api/v2/issues/$KEY/comment-threads?with_person=true&limit=20` | `CommentThreadPage`: 20 threads of `total` 22. Holds the comment thread on the spec's text with the reviewer's reply that quotes the planner's reply (`reply_block.quote`), which joins that record on text. |
| `comments-in-before.json` | the same, with `&before=<last_activity_at>,<id>` of the last thread of `comments-in.json` | `CommentThreadPage`: the last 2 threads, `total` 2. Holds the post with the planner's reply that quotes its second block (`reply_block.quote`) and the comment that answers that reply, and the reader's deleted reply. |
| `comments-in-author.json` | `/api/v2/issues/$KEY/comment-threads?with_person=true&limit=20&author=alice` | `CommentThreadPage`: the 17 comment threads the reader wrote in. |
| `messages-in.json` | `/api/v2/issues/$KEY/message-threads?with_person=true&limit=20` | `MessageThreadPage`: 16 threads. Holds the tester's reply that answers block `b2` of the reader's message with a quote (`in_reply_to_block`, `reply_block.quote`), the agent's note (a root with no target), and no thread the Legion daemon began. |
| `messages-in-author.json` | the same, with `&author=alice` | `MessageThreadPage`: the 14 threads the reader wrote in. |
| `messages-none.json` | `/api/v2/issues/$KEY/message-threads?with_person=false&limit=20` | `MessageThreadPage`: the thread between agents alone. |
| `messages-none-author.json` | the same, with `&author=alice` | `MessageThreadPage`: no thread. |
| `asks-thread.json` | `/api/v2/issues/$KEY/ask-threads?include=thread&limit=20` | `AskThreadPage` whose items carry `thread`: 12 asks, the open ask that waits on the reader among them. |
| `asks-thread-author.json` | the same, with `&author=alice` | `AskThreadPage`: the 12 asks the reader answered or replied in. |
| `messages-list.json` | `/api/v2/issues/$KEY/messages` | The list page of the issue's root messages: 18, each with its replies. |
| `events.json` | `/api/v2/issues/$KEY/events?sort=-seq&limit=200` | The page of the seeded issue's 112 events, newest first. |
| `events-past-200.json` | `/api/v2/issues/$SECOND_KEY/events?sort=-seq&limit=200` | The page of 200 events of the second issue (`total` 208), newest first, every one past the reader's `last_read_seq` of that issue (2, in `me-state.json`): one `message.answered` in the note's thread, which the reader did not write in, and 199 `comment.created`. |
| `replies-unread.json` | `/api/v2/me/threads?issue=$KEY&state=unread` | `MyThreadsV2`: 6 rows, `total` 6. One row's `root_author` is the Legion daemon's session (`legion-daemon:<PROJECT>`), and two rows are threads of two records (the post, and the reader's message the tester quoted). |
| `replies-limit-200.json` | `/api/v2/me/threads?issue=$KEY&limit=200` | `MyThreadsV2`: the same 6 rows, as the read mark's read sends it. |
| `me-state.json` | `/api/v2/me/marks?kind=issue` | The page of the reader's issue marks, `last_read_seq` among them: both issues'. |
| `me-state-fresh.json` | `/api/v2/me/marks?kind=issue`, as a fresh person | The page of no mark. |
| `ask.json` | `/api/v2/asks/$ASK_ID?include=thread` | `AskWithThread` of the open ask, with its replies. |
| `comment-head.json` | `/api/v2/comments/$HEAD_ID` | `CommentReadV2` of a thread's head: the reader's remark with its replies. |
| `comment-quote-reply.json` | `/api/v2/comments/$QUOTE_REPLY_ID` | `CommentReadV2` of the reply with a quote: the reply alone, `replies` empty, since a reply stores its thread's head in `reply_to`. |
| `comment-reply-to.json` | `/api/v2/comments/$REPLY_TO_ID` | `CommentReadV2` of that reply's `reply_to`: the post with every reply of its thread. |
| `message-root.json` | `/api/v2/messages/$ROOT_ID` | `MessageReadV2` of the first message thread, read by its root. |
| `message-reply.json` | `/api/v2/messages/$MESSAGE_REPLY_ID` | `MessageReadV2` of the same thread, read by a reply: the whole conversation. |
| `ask-404.json` | `/api/v2/asks/$NOBODY?include=thread` | `404`: `ErrorBody` (`code`, `error`). |
| `comment-404.json` | `/api/v2/comments/$NOBODY` | `404`: `ErrorBody`. |
| `message-404.json` | `/api/v2/messages/$NOBODY` | `404`: `ErrorBody`. |
| `message-created.json` | `POST /api/v2/issues/$KEY/messages` | The `201`: the stored root message with `target` `role:planner` and its first delivery attempt `aside`, and `advice`. |

The write of `message-created.json` was sent last, after every read above:

```sh
curl -sS -b "$COOKIE" -H "Origin: http://127.0.0.1:$DISPATCH_E2E_PORT" -H "Content-Type: application/json" \
  -X POST --data '{"body":"A new thread to the planner.","delivery":"aside","target":"role:planner"}' \
  -o message-created.json "http://127.0.0.1:$DISPATCH_E2E_PORT/api/v2/issues/$KEY/messages"
```

## The event types the events answers hold

Which events are writes follows the server (R7): an agent's reply message is
`message.answered`, a delivered comment reply is `comment.answered`, and `ask.answered` fires on
each change of the answer. An edit, a delivery and `message.accepted` name the same ids and are no
writes. A write's entry is the one `payload.id` names: a comment's, a message's, or an ask's id.

| Event type | In | Count | A write | The entry it names |
| --- | --- | --- | --- | --- |
| `issue.created` | `events.json` | 1 | No | None: it names the issue. |
| `comment.created` | `events.json`, `events-past-200.json` | 37, 199 | Yes | The comment, `payload.id`; a reply carries `reply_to` (the thread's head), `answers` and `thread_root_id`, and an ask's comment `ask_id`. |
| `comment.deleted` | `events.json` | 1 | No | The comment withdrawn, `payload.id`: it adds no entry. |
| `message.created` | `events.json` | 18 | Yes | The root message, `payload.id`. |
| `message.answered` | `events.json`, `events-past-200.json` | 13, 1 | Yes | The reply, `payload.id`, with `in_reply_to` the message it answers, not the root. |
| `message.delivery` | `events.json` | 19 | No | None of its own: it names `payload.message_id`, and carries no `payload.id`. |
| `ask.opened` | `events.json` | 12 | Yes | The ask, `payload.id`. |
| `ask.answered` | `events.json` | 11 | Yes | The ask, `payload.id`: the answer it holds. |

The seed writes no `comment.answered`, `comment.edited`, `message.edited`, `message.accepted` or
`ask.resolved`, so no file holds one: the first and the last are writes, and the three between
are not.
