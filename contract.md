# GET /api/v2/comments: the contract for the page's readers (CommentList, 2 January, 05:05Z)

The published form (dispatch://INFRA-10465/comment/19c6fa34-fc82-4a80-8b98-df2cd03cdfe2) wins over this file.

State: part 1 is written and its tests run now; nothing of this address is on main yet. Parts 2 and 3 are agreed shapes with no code on main. **Part 1 is not enough for the issue page**: it has no thread rows, no replies below a row, no last activity and no filter but `issue`.

## Part 1: one issue, oldest first

Query keys, and no other (any other key is `400 QUERY_KEY_UNKNOWN`):

| Key | |
|---|---|
| `issue` | required, the key of the issue |
| `include` | `deliveries`: each row then has the member `deliveries`. Another value: `400 INVALID_INPUT` |
| `as_of` | a past time, RFC 3339 with an offset: the list as it was then. See below |
| `limit` | 0 to 5000, default 50. 0 gives the count alone. Outside: `400 INVALID_INPUT` |
| `page_token` | never built by a client: follow `next` |

`issue=` gives EVERY comment of the issue, flat, each as a row of its own, by `created_at` and then `id`:
- comments on the issue itself;
- comments in the documents of the issue, those at a text among them (`anchor`);
- comments under the issue's questions (`ask_id` on the first; the replies below it have `reply_to`);
- all replies to these;
- deleted comments (`deleted_at`, `deleted_by`, empty `body`);
- once #11493 is on main, which this part now waits for: the messages on the issue, with the ids they have today.

Not in it: comments on a document of a project (that is `artifact=`), and texts sent straight to an agent.

```ts
type CommentList = {
  items: CommentItem[];     // [] and never null
  total: number;            // all rows of the list, on all pages
  next: string | null;      // a path with its query, such as "/api/v2/comments?issue=K&limit=5000&page_token=…": send it as it stands. null on the last page and with limit=0
};

type CommentItem = {
  id: string;
  issue_key: string | null;
  artifact_id: string | null;
  direct_session_id?: string;       // left out where there is none
  broadcast_id?: string;            // left out where there is none
  author: Actor;
  body: string;
  body_tree?: DisplayTree;          // only with the request header Dispatch-Trees: 1
  anchor: Anchor | null;            // beside it the members of AnchorPosition, as in today's comment, where they apply
  reply_to: string | null;
  answers: string | null;
  ask_id: string | null;
  turn: string | null;
  state: "open" | "resolved" | null; // in place of `resolved`. An accepted or rejected suggestion is "resolved". null on a reply and on a comment under a question
  resolved_by: Actor | null;
  resolved_at: string | null;
  created_at: string;
  edited_at: string | null;
  deleted_at: string | null;
  deleted_by: Actor | null;
  words_revision: string | null;    // for the words_revision of an edit
  suggestion: SuggestionRead | null;
  reply_block: ReplyBlockRead | null;
  mentions: { target: string; delivery: string; agent: string | null }[];
  deliveries?: {                    // only with include=deliveries, and then in every row; [] where it was sent to nobody
    id: string;                     // "<comment id>:<target>"
    target: string;
    attempts: {
      attempt: number; delivery: string; agent: string | null; envelope_id: string | null; duplicate: boolean; state: string;
      error: string | null; resolve_error: string | null; reply_id: string | null; created_at: string;
      requested_by?: Actor; accepted_at?: string; accepted_as?: string; withdrawn_at?: string; first_tried_at?: string; stopped_at?: string;
    }[];
  }[];
  question_document?: string | null; // as in today's comment
};
```
`Actor`, `Anchor`, `SuggestionRead`, `ReplyBlockRead`, `DisplayTree`: the types of today's comment, unchanged. #11493 can add members to a comment (`moved`, `note`, `addressed_to`, `mentions[].added_at`); whether they come into this type is not settled.

Refusals: `404 ISSUE_NOT_FOUND` for a missing, a hidden and a malformed key, all in the same words; `400 PAGE_TOKEN_INVALID`; `400 PAGE_TOKEN_FILTERS`. Each answer carries an `ETag`, and `If-None-Match` with it is answered `304` without a body, from part 1 on: the shared layer of the v2 reads makes the tag from the bytes of the answer. So a `304` saves the sending and not the reading. Part 3 can only make it cheaper for the server.

**At a past time** (`as_of`, or a token that carries its own time):
- The list has the comments that existed then, each with its `body`, `edited_at` and `state` of then. A comment written later is not in it, and `total` does not count it. An issue made later is `404 ISSUE_NOT_FOUND`.
- Who may read is judged by the rights of now.
- `next` carries the same `as_of`. With another one the token is `400 PAGE_TOKEN_FILTERS`.
- A member that no record gives for that time is LEFT OUT of the row, never written as null, and the header `Dispatch-As-Of-Absent` names it, for all rows together and with no row's number: `/items/*/words_revision`. So look at the row itself for which members it has. `words_revision` is always left out there. These can be: `body` (also of a comment deleted since), `reply_block.text`, `.removed` and `.text_tree`, `anchor.orphaned`, `anchor.block_id`, and of an attempt `state`, `reply_id`, `envelope_id`, `resolve_error`, `created_at`, `delivery`, `agent`. A reader of the present gets every member.

**Served by part 1:** `issue`, `as_of`, `include=deliveries`, `limit`, `page_token`. **Not served yet, each refused with `400 QUERY_KEY_UNKNOWN`:** `artifact`, `ask`, `ids`, `agent`, `author`, `participant`, `among`, `state`, `reply_to`, `sort`, `unread`. `include=replies` is `400 INVALID_INPUT` until part 2.

**The largest page** is 5000 comments (the architect's decision of 2 January, 04:14Z). It is one number in the operation, and the measurement of INFRA-10574 may lower it: a client reads the list to `next: null` and never takes one page for the whole list, also where it asked for 5000. The time and the size of such a page have not been measured.

## Later parts: agreed spellings, NOT SERVED YET

| Part | On main by | Keys |
|---|---|---|
| 2 | 3 January, 24:00Z | `artifact=<id>`, `ids=<id>,<id>` (at most 256; missing and hidden ones are left out), `as_of` with `artifact=`, `reply_to=none`, `include=replies`, `sort=-created_at` |
| 3 | 4 January, 16:00Z | `ETag`, `agent=<session id>`, `ask=none`, `sort=-last_activity_at`, `among=people` or `among=agents` |
| no date | | `ask=<id>`, `participant=<login or session id>`, `state=open` or `state=resolved`, `unread=true` (with `agent=`), `include=blocks`, `include=edits` |

- Exactly one owner: `issue`, `artifact`, `ask`, `agent` or `ids`. `issue` or `artifact` may stand beside `agent`; `ask=none` stands beside `issue`.
- `artifact=` on an issue's document: the threads that begin at its text, with their replies. On a project's document: all its comments. The comments of a deleted document are listed too, as today: there is no `410`.
- `participant`, `among`, `state` and `sort=-last_activity_at` need `reply_to=none`; `participant` and `among` also need `issue=`. `include=replies` needs `reply_to=none` or `ids=`.
- `agent=` (part 3, written, not tested yet): the threads that begin with a comment sent to the agent, naming it or delivered to it, as `GET /agents/{session_id}/comments` has them today. It needs the person scope: without it `403 OAUTH_SCOPE_REQUIRED`, as at today's address. An agent that does not exist or is hidden gives an empty list. With a past time it is `400 AS_OF_NOT_SERVED`. Without `reply_to=none` each comment of these threads is a row. A row has `unread` (with `reply_to=none`), and `send_request_key` on the row and on each reply, to the person alone who sent the text at a browser. `unread=true` needs `agent=` and `reply_to=none`.
- `ids=` opens only after a test on #11493's tables shows that it gives no text of an agent's conversation to a reader outside it.

**Activity threads**, what `GET /issues/{key}/comment-threads` and the thread order give today:
`?issue=K&ask=none&reply_to=none&among=people&include=replies&sort=-last_activity_at&limit=20`. The view "Agents" has `among=agents`.
A row is then the first comment of a thread, with two members more:
```ts
type ThreadRow = CommentItem & {
  last_activity_at: string;   // when the last comment of the thread was written, to the microsecond
  replies: CommentItem[];     // every comment below it, oldest first, all of them
};
```
**The largest page with `include=replies,deliveries`** (part 2, with its test): `limit` counts the rows of `items` alone, here the threads. It counts no reply and no try. Each row comes whole: every reply below it, and in the row and in each reply every delivery with all its tries. Nothing inside a row is cut, and there is no page inside a row, so one page of 5000 threads can hold many more than 5000 comments. Without `reply_to=none` or `ids=`, `include=replies` is `400 INVALID_INPUT`.

**The count of what is left:** there is no member `remaining`. `total` counts the threads that the filters keep, on all pages, so what is left is `total` less the rows that the page has read, and `next: null` says that nothing is left. In this order a thread moves to the front when somebody writes in it. One that moves so between two pages, before the reader came to it, is on none of the later pages: a reader that needs every thread reads again from the first page.

**In the place of the comments in `/reference-reads`:** `ids=`, with `include=replies` where the card shows the thread. Part 2, with the condition above.

## Open
- The largest page is 5000 until the page's reader has measured a whole list.
- With `limit=0` there is no page, so `next` is null there too, although the list can have rows. The published form says "null on the last page alone".
- A page with `include=deliveries` has no lower maximum of its own.
