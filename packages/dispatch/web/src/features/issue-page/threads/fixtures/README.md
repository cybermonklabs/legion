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

| File | Path | Shape |
| --- | --- | --- |
| `comments-in.json` | `/api/v1/issues/$KEY/comments?order=activity&person=in&limit=20` | `CommentThreadPage`: 20 threads, `before` set, `remaining` 2. Holds the comment thread on the spec's text with the reviewer's reply that quotes the planner's reply (`reply_block.quote`), which joins that record on text. |
| `comments-in-before.json` | the same, with `&before=<comments-in.json's before>` | `CommentThreadPage`: the last 2 threads, `before` null, `remaining` 0. Holds the post with the planner's reply that quotes its second block (`reply_block.quote`) and the comment that answers that reply, and the reader's deleted reply. |
| `comments-in-author.json` | `/api/v1/issues/$KEY/comments?order=activity&person=in&limit=20&author=alice` | `CommentThreadPage`: the 17 comment threads the reader wrote in. |
| `messages-in.json` | `/api/v1/issues/$KEY/messages?order=activity&person=in&limit=20` | `MessageThreadPage`: 16 threads. Holds the tester's reply that answers block `b2` of the reader's message with a quote (`in_reply_to_block`, `reply_block.quote`), the agent's note (a root with no target), and no thread the Legion daemon began. |
| `messages-in-author.json` | the same, with `&author=alice` | `MessageThreadPage`: the 14 threads the reader wrote in. |
| `messages-none.json` | `/api/v1/issues/$KEY/messages?order=activity&person=none&limit=20` | `MessageThreadPage`: the thread between agents alone. |
| `messages-none-author.json` | the same, with `&author=alice` | `MessageThreadPage`: no thread. |
| `asks-thread.json` | `/api/v1/issues/$KEY/asks?order=activity&thread=1&limit=20` | `AskThreadPage` whose rows carry `thread`: 12 asks, the open ask that waits on the reader among them. |
| `asks-thread-author.json` | the same, with `&author=alice` | `AskThreadPage`: the 12 asks the reader answered or replied in. |
| `comments-bare.json` | `/api/v1/issues/$KEY/comments` | The bare list an older build answers: an array of 37 comments. |
| `messages-bare.json` | `/api/v1/issues/$KEY/messages` | The bare list: an array of 18 `MessageRead`. |
| `asks-bare.json` | `/api/v1/issues/$KEY/asks` | The bare list: an array of 12 `IssueAskRow`. |
| `events.json` | `/api/v1/issues/$KEY/events?order=desc&limit=200` | An array of the seeded issue's 112 events, newest first. |
| `events-past-200.json` | `/api/v1/issues/$SECOND_KEY/events?order=desc&limit=200` | An array of 200 events of the second issue, newest first, every one past the reader's `last_read_seq` of that issue (2, in `me-state.json`): one `message.answered` in the note's thread, which the reader did not write in, and 199 `comment.created`. |
| `replies-unread.json` | `/api/v1/me/replies?issue=$KEY&state=unread` | `MyRepliesResponse`: 6 rows, `total` 6. One row's `root_author` is the Legion daemon's session (`legion-daemon:<PROJECT>`), and two rows are threads of two records (the post, and the reader's message the tester quoted). |
| `replies-limit-200.json` | `/api/v1/me/replies?issue=$KEY&limit=200` | `MyRepliesResponse`: the same 6 rows, as the read mark's read sends it. |
| `me-state.json` | `/api/v1/me/state` | `UserState` holding both issues' state, `last_read_seq` among it. |
| `me-state-fresh.json` | `/api/v1/me/state`, as a fresh person | `UserState` holding no issue: `{}`. |
| `ask.json` | `/api/v1/asks/$ASK_ID` | `AskRead` of the open ask, with its replies. |
| `comment-head.json` | `/api/v1/comments/$HEAD_ID` | `CommentRead` of a thread's head: the reader's remark with its replies. |
| `comment-quote-reply.json` | `/api/v1/comments/$QUOTE_REPLY_ID` | `CommentRead` of the reply with a quote. This reply has no replies below it. |
| `comment-reply-to.json` | `/api/v1/comments/$REPLY_TO_ID` | `CommentRead` of that reply's `reply_to`: the post with every reply of its thread. |
| `message-root.json` | `/api/v1/messages/$ROOT_ID` | `MessageRead` of the first message thread, read by its root. |
| `message-reply.json` | `/api/v1/messages/$MESSAGE_REPLY_ID` | `MessageRead` of the same thread, read by a reply: the whole conversation. |
| `ask-404.json` | `/api/v1/asks/$NOBODY` | `404`: `ErrorBody` (`code`, `error`). |
| `comment-404.json` | `/api/v1/comments/$NOBODY` | `404`: `ErrorBody`. |
| `message-404.json` | `/api/v1/messages/$NOBODY` | `404`: `ErrorBody`. |
| `message-created.json` | `POST /api/v1/issues/$KEY/messages` | The `201`: the stored root message with `target` `role:planner` and its first delivery attempt `aside`, and `advice`. |

The write of `message-created.json` was sent last, after every read above:

```sh
curl -sS -b "$COOKIE" -H "Origin: http://127.0.0.1:$DISPATCH_E2E_PORT" -H "Content-Type: application/json" \
  -X POST --data '{"body":"A new thread to the planner.","delivery":"aside","target":"role:planner"}' \
  -o message-created.json "http://127.0.0.1:$DISPATCH_E2E_PORT/api/v1/issues/$KEY/messages"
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

## The production fixtures of the redesign

Eight answers of the production Dispatch, each a shape that the redesigned Threads newly reads
(dispatch://INFRA-6935, the fixture table of its plan, dispatch://INFRA-6935/artifact/plan-md).
They differ from the files above in two ways: production answered them, not a seeded stack, and
each was made neutral by the rule below before it was written here, because this repository is
public. Do not edit one by hand: read it again with its command, then apply the rule.

- **Time**: 2026-12-05T11:15:57Z, as `date -u +%FT%TZ` printed it before the first read.
- **Credential**: the reading session's own Dispatch credential. Each read is
  `dispatch api --path '<path>'`, which prints the answer's JSON, as
  `curl … "$DISPATCH_URL<path>"` with that credential does.
- **Format**: the rule's output, formatted by `bunx biome format --write` (white space only).

### How they were captured

Each file is one `dispatch api` read held to a `jq` filter in a scratch directory under
`$TMPDIR`. The rule is applied there, and only its output is written here.
This file names no production key, so two issues are variables here, and the plan's fixture
table names both: `$DECISIONS_ISSUE`, the issue whose asks and comment threads hold the decisions
in blocks, the orphaned anchors and the resolved thread, and `$AGENTS_ISSUE`, the issue whose
messages hold threads between agents.

To read the files again, set both variables and define `capture_production` (below) in bash.
Then make a new scratch directory and run the function on it:

```bash
raw=$(mktemp -d "$TMPDIR/threads-production.XXXXXX")
capture_production "$raw"
```

The function reads each answer into a stage directory inside `$raw`, and `jq -e` holds the
answer to its filter.
A filter stops with an error, and `jq -e` exits non-zero, when the answer lacks the shape that
the table below names or that the unit tests read from the file.
`set -o pipefail` makes a failed `dispatch api` fail its read, whatever `jq` did with what it
printed.
No read writes straight to an accepted file, because a redirection empties its file before the
command runs.
The function moves the eight files from the stage into `$raw` (one `mv` each, a rename in one
file system) only after every read and every filter succeeded.
After a failure, `$raw` stays as it was, with a good capture made earlier unchanged.
The function then deletes the stage and exits non-zero.

```bash
# capture_production <dir>: the eight reads, each held to its filter in a stage directory inside
# <dir>, and moved into <dir> only when every read and every filter succeeded.
capture_production() (
  set -o pipefail
  raw=$1
  stage=$(mktemp -d "$raw/stage.XXXXXX") || exit
  trap 'rm -rf "$stage"' EXIT

  dispatch api --path '/api/v1/agents' | jq -e '
    if type == "array" and length >= 40 then
      [.[0:40][] | {session_id, title, roles, state, last_seen, capabilities}]
    else error("fewer than 40 sessions") end
    | if all(.[]; (.session_id | type) == "string")
        and any(.[]; ((.title // "") | startswith("Legion "))
          and any((.roles // [])[]; startswith("legion-")))
        and any(.[]; (.roles // []) == [] and (.title // "") != "")
      then . else error("no Legion session that holds its role, or no titled session with no role") end
  ' > "$stage/agents-registry.json" || exit

  dispatch api --path "/api/v1/issues/$DECISIONS_ISSUE/asks?thread=1&order=activity&limit=100" | jq -e '
    [.threads[] | select(.block_id != null and .block_artifact != null and .kind != "approval"
      and .state == "answered" and (.thread.replies | length) > 0)][0:2]
    | if length == 2 and any(.[]; .block_artifact.slug == "spec")
        and any(.[]; .block_artifact.slug != "spec")
      then . else error("not two answered decisions with replies, in the spec and in another document") end
  ' > "$stage/asks-decision-block.json" || exit

  dispatch api --path '/api/v1/asks/783e0fd1-a8c4-438e-b751-accfab60004b' | jq -e '
    if .ask.kind == "approval" and .ask.state == "answered"
      and any(.ask.answer.selected[]?; . == "Request changes")
      and (.ask.approval.documents | length) >= 2
      and (.replies | length) >= 2 and any(.replies[]; .author.kind == "user")
    then . else error("not an approval of two documents, answered Request changes, with a reply by a person") end
  ' > "$stage/asks-approval.json" || exit

  dispatch api --path "/api/v1/issues/$DECISIONS_ISSUE/comments?person=in&order=activity&limit=100" \
    > "$stage/comments-page.json" || exit
  orphaned='
    [.threads[] | select(.comment.id == $id)]
    | if length == 1 and (.[0] | .comment.anchor.orphaned == true
          and .comment.anchor.artifact_id == $artifact and .comment.anchor.block_id == $block
          and (.comment.anchor.quote // "") != ""
          and (.replies | length) > 0 and all(.replies[]; .reply_to == $id))
      then {block_status: $status, thread: .[0]}
      else error("comment \($id): no thread with replies on its orphaned block") end'
  jq -e --arg id 81f708c9-7e83-4fbe-a56d-3261f06ed805 --argjson status 404 \
    --arg artifact 428cac13-82f8-4f8f-ba40-f3e816a33dd5 --arg block 58c17e2a-fd8b-4875-a271-5e67200fbde8 \
    "$orphaned" "$stage/comments-page.json" > "$stage/comments-orphaned-deleted.json" || exit
  jq -e --arg id dd54e478-d7bd-452c-851f-07fe87235d6b --argjson status 200 \
    --arg artifact 1efbd9f6-477c-4412-a019-ff674539e6ae --arg block 04695ef5-5e55-4b6f-954d-cf5d277482c5 \
    "$orphaned" "$stage/comments-page.json" > "$stage/comments-orphaned-changed.json" || exit
  jq -e '
    [.threads[] | select(.comment.resolved == true and .comment.anchor != null
      and .comment.resolved_by.kind == "session" and (.replies | length) > 0)][0:1]
    | if length == 1 and (.[0] | .comment.id as $head | all(.replies[]; .reply_to == $head))
      then . else error("no resolved thread on text, resolved by an agent, with replies to its head") end
  ' "$stage/comments-page.json" > "$stage/comments-resolved.json" || exit

  dispatch api --path '/api/v1/messages/3dd1d2eb-c975-43d1-ac37-cfa77bca1e42' | jq -e '
    .message.id as $root
    | if .message.target == null and .message.author.kind == "session" and .message.in_reply_to == null
        and (.replies | length) >= 5 and all(.replies[0:5][]; .in_reply_to == $root)
        and any(.replies[]; .author.kind == "user")
      then .replies = .replies[0:5]
      else error("not an untargeted note of an agent, with 5 direct replies and a reply by a person") end
  ' > "$stage/messages-note.json" || exit

  dispatch api --path "/api/v1/issues/$AGENTS_ISSUE/messages?person=none&order=activity&limit=2" | jq -e '
    if (.threads | length) == 2 and .before != null
      and all(.threads[]; .message.id as $root
        | .message.author.kind == "session" and .message.in_reply_to == null
        and ((.message.target // "") | startswith("role:legion-"))
        and (.replies | length) > 0 and all(.replies[]; .in_reply_to == $root)
        and all(.message, .replies[]; .author.kind != "user"))
    then . else error("not 2 threads between agents, each a root to a Legion role with replies") end
  ' > "$stage/messages-between-agents.json" || exit

  for file in agents-registry asks-decision-block asks-approval comments-orphaned-deleted \
    comments-orphaned-changed comments-resolved messages-note messages-between-agents; do
    mv -f "$stage/$file.json" "$raw/$file.json" || exit
  done
)
```

The rule (below) reads the eight files in `$raw` and writes its output here.
No other file of `$raw` enters this repository. Delete `$raw` once the rule's output is written.

`block_status` is the status of each orphaned anchor's block, read once before the files were
written. The filter of each orphaned thread checks that its anchor names the block read here.
`dispatch api` prints no status: it exits 0 and prints the block for a `200`, and exits
1 with the code `TARGET_NOT_FOUND`, which Dispatch sends with `404`
(`packages/envoy/internal/dispatch/api/apicode/codes.go`), for a block that is gone:

```sh
dispatch api --path '/api/v1/artifacts/428cac13-82f8-4f8f-ba40-f3e816a33dd5/blocks/58c17e2a-fd8b-4875-a271-5e67200fbde8'
# exit 1, TARGET_NOT_FOUND: 404 (deleted text)
dispatch api --path '/api/v1/artifacts/1efbd9f6-477c-4412-a019-ff674539e6ae/blocks/04695ef5-5e55-4b6f-954d-cf5d277482c5'
# exit 0, the block: 200 (changed text)
```

The counts in the table are what the reads of 2026-12-05 held, and a new read may hold others.
A filter checks the number of entries its file keeps (40 sessions, 2 asks, 1 resolved thread,
5 replies of the note, 2 threads between agents), at least 2 documents and 2 replies of the
approval, and the kinds, states, anchors and replies that its row names or its tests read.

| File | Shape |
| --- | --- |
| `agents-registry.json` | `GET /api/v1/agents`: the first 40 sessions, each with `session_id`, `title`, `roles`, `state`, `last_seen` and `capabilities` (content NEW-7). 30 are Legion sessions, titled `Legion <role> · <KEY>` with the role `legion-<project>-<key>-<role>`; 8 have a title of their own and 2 have none; 4 hold no role. |
| `asks-decision-block.json` | Two rows of `$DECISIONS_ISSUE`'s `AskThreadPage` with `block_id` and `block_artifact` set (the Decision kind, content ASK-13), each answered and carrying its `thread`: one in the spec with 17 replies, one in another document with 4. |
| `asks-approval.json` | `AskRead` of an approval request (content ASK-12): `kind` `approval` on two documents, answered with "Request changes", with 12 replies. |
| `comments-orphaned-deleted.json` | `{"block_status": 404, "thread": …}`: a `CommentThread` on deleted text (content GONE-1), `anchor.orphaned` true and its block gone, with 4 replies. |
| `comments-orphaned-changed.json` | The same form: a `CommentThread` on changed text (content TEXT-4), `anchor.orphaned` true and its block present (`200`), with 1 reply. |
| `comments-resolved.json` | An array of one resolved `CommentThread` (content POST-5), on text, resolved by an agent, with 1 reply. |
| `messages-note.json` | `MessageRead` of an agent's untargeted note (`target` null) that a person replied in, with the first 5 of its 857 replies. |
| `messages-between-agents.json` | `MessageThreadPage` of `$AGENTS_ISSUE`'s threads with no person in them: 2 threads whose roots, written by a session, target a Legion role, each with 1 reply; `before` set, `remaining` 130. |

### The neutral rule

One script under `$TMPDIR`, not kept, applied the rule to the eight files in one pass, in the
order of the table above, with one set of maps for every file:

- Every issue key becomes `ACME-<n>`, numbered in the order the pass first meets it, so a key has
  one number in every file and field: an `issue_key`, a reference, a Legion title or role. A
  project key alone becomes `ACME`.
- A person's email address becomes `person-<n>@example.com`, and a login `person-<n>`.
- A Legion session's title keeps its form with the neutral key (`Legion architect · ACME-3`), and
  so does its role (`legion-acme-acme-3-architect`, `legion-acme-controller`). Every other title
  becomes `agent-<n>` and every other role `role-<n>`; an empty title stays empty.
  `legion-daemon:<PROJECT>` becomes `legion-daemon:ACME`.
- `host` becomes `host-<n>`, `machine` `machine-<n>`, `cwd` `/work/dir-<n>`, `tmux`
  `work:<n>.1` and `pane` `%<n>`. A document's slug or name other than Dispatch's own (`spec`,
  `spec.md`, `verification.md`, `plan.md`, `decisions.md`) becomes `document-<n>-md` or
  `document-<n>.md`.
- Every free text (`body`, `question`, an option's `label` and `description`, an answer's `text`
  and `selected`, an anchor's `quote`) keeps every character but its letters: each run of letters
  becomes a neutral English word of the same length, the same word for the same run, with its
  capitals in the same places (a run of more than 11 letters is joined from shorter words). So a
  text keeps its length, its lines, paragraphs, quotes, lists, headings, bold, code spans,
  numbers and long unbroken words. These keep their form with neutral parts: a `dispatch://`
  reference (its key and document slug neutral, its ids kept), an issue key (with its
  possessive), an email address, a mention, a GitHub address or `owner/repo#N`
  (`example-org/repo-<n>`, its path and number kept), any other address
  (`https://example.com/l/<n>`) and a picture (`![alt](https://example.com/p/<n>.png)`, its alt
  text by this rule). A UUID, a commit hash and a time such as `22:52Z` stay as written, and so do
  the server's own words: an approval's two options and their descriptions
  (`packages/envoy/internal/dispatch/api/reviews.go`).
- Everything else stays as production answered it: every id, field, count, state, kind and
  timestamp, and every relation (`reply_to`, `in_reply_to`, `answers`, an anchor's `artifact_id`
  and `block_id`, a delivery's ids). A string field that the rule does not name stops the pass.

After the pass, a check found no replaced value left in any file, every field the rule keeps
equal to production's, and each text with the same count of lines, paragraphs, code spans,
quotes, list items, references, links and words of 16 characters or more as production's.

## Derived row checks

`thread-rows.test.ts` derives the `replies=row` shape from these captures. Its compact author list
keeps first-write order. An entry that the row holds supplies its author's stored origin when
the compact list omits it, so the agent keeps the same name.

The changed-text capture is not deleted text. By content `ROW-2`, its open comment row and head
draw no state word. The record draws **Text changed** once beside the quote, with the
**View original text** link (`TEXT-4`). The deleted-text capture draws **On deleted text** on its
row and in its head (`GONE-1`).
