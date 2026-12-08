import { expect, test } from "bun:test";
import type {
  ArtifactBriefRow,
  AskThreadHeadsPage,
  CommentThreadHeadsPage,
  EventFeedMark,
  IssueBriefDetail,
  MessageRead,
  MessageThreadHeadsPage,
} from "@legion/contracts";
import { type InfiniteData, QueryClient, type QueryKey } from "@tanstack/react-query";

import { correction, DELETION, EDITED_AT } from "../__tests__/correction-feed";
import { FIRST_LOAD_ISSUE, firstLoadRecord } from "../__tests__/first-load-fixtures";
import {
  askThreadHeadsQuery,
  commentThreadHeadsQuery,
  messageThreadHeadsQuery,
  threadEventMarksQuery,
} from "../features/issue-page/threads/thread-reads";
import { issueMessagesOutlineQuery } from "../features/issue-page/useIssueTree";
import { markCorrectedPost } from "./corrected-post";
import { issueBriefQuery, issueHeadMarkQuery } from "./queries";
import type { DispatchEvent } from "./types";

// A correction writes its facts into every narrowed read of the issue page's first load that holds
// a copy of the post (dispatch://INFRA-6679), as into the whole reads (`markCorrectedPost`): each
// answer below is the real server's (`first-load-fixtures.ts`). A reply that a `replies=heads`
// page holds as its head carries no words, no quote and no edit's time, so a delete writes its
// `deleted_at` alone and an edit writes nothing; the feed's marks carry no post at all.

/** The post of the seeded issue whose id ends in `n`, as the recorder writes ids. */
const id = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;

/** `page` as an infinite read holds it: its first page. */
const pagesOf = <P>(page: P): InfiniteData<P> => ({ pageParams: [null], pages: [page] });

/** A client holding `answer` under `key`. */
function holding(key: QueryKey, answer: unknown): QueryClient {
  const client = new QueryClient();
  client.setQueryData(key, answer);
  return client;
}

const commentHeads = firstLoadRecord<CommentThreadHeadsPage>("comments-threads.replies-heads").body;
const messageHeads = firstLoadRecord<MessageThreadHeadsPage>("messages-threads.replies-heads").body;
const askHeads = firstLoadRecord<AskThreadHeadsPage>("asks-threads.replies-heads").body;

/** The first page Threads' comment pages under `replies=heads` hold once `event` arrives. */
function commentHeadsAfter(event: DispatchEvent): CommentThreadHeadsPage {
  const key = commentThreadHeadsQuery(FIRST_LOAD_ISSUE).queryKey;
  const client = holding(key, pagesOf(commentHeads));
  markCorrectedPost(client, event);
  const page = client.getQueryData<InfiniteData<CommentThreadHeadsPage>>(key)?.pages[0];
  if (page === undefined) throw new Error("the page was dropped");
  return page;
}

test("a delete of a reply a comment page holds as its head writes its deleted_at alone", () => {
  const page = commentHeadsAfter(correction("comment", id(4), false));
  const [first, ...rest] = commentHeads.threads ?? [];
  const [head, other] = first?.replies ?? [];
  expect(head).toMatchObject({ id: id(4), words_omitted: true });
  expect<unknown>(page.threads?.[0]).toEqual({
    ...first,
    replies: [{ ...head, deleted_at: DELETION.deleted_at }, other],
  });
  expect<unknown>(page.threads?.slice(1)).toEqual(rest);
});

test("a delete of a comment page's root takes its words and the quote a whole reply holds of it, and leaves a head as it was", () => {
  const page = commentHeadsAfter(correction("comment", id(6), false));
  const thread = page.threads?.[1];
  const [head, quoting] = thread?.replies ?? [];
  expect(thread?.comment).toMatchObject({ body: "", deleted_at: DELETION.deleted_at, id: id(6) });
  expect(thread?.comment).not.toHaveProperty("body_tree");
  expect<unknown>(head).toEqual(commentHeads.threads?.[1]?.replies?.[0]);
  expect(quoting).toMatchObject({ id: id(8), reply_block: { removed: true, text: "" } });
});

test("an edit writes nothing into a reply a comment page holds as its head, and its time into the root", () => {
  expect(commentHeadsAfter(correction("comment", id(4), true))).toEqual(commentHeads);
  const page = commentHeadsAfter(correction("comment", id(6), true));
  expect(page.threads?.[1]?.comment).toMatchObject({ edited_at: EDITED_AT, id: id(6) });
  expect(page.threads?.[1]?.replies?.[1]).toMatchObject({ reply_block: { edited_at: EDITED_AT } });
  expect<unknown>(page.threads?.[1]?.replies?.[0]).toEqual(commentHeads.threads?.[1]?.replies?.[0]);
});

/** The first page Threads' message pages under `replies=heads` hold once `event` arrives. */
function messageHeadsAfter(event: DispatchEvent): MessageThreadHeadsPage {
  const key = messageThreadHeadsQuery(FIRST_LOAD_ISSUE, "in").queryKey;
  const client = holding(key, pagesOf(messageHeads));
  markCorrectedPost(client, event);
  const page = client.getQueryData<InfiniteData<MessageThreadHeadsPage>>(key)?.pages[0];
  if (page === undefined) throw new Error("the page was dropped");
  return page;
}

test("a delete of a reply a message page holds as its head writes its deleted_at alone", () => {
  const page = messageHeadsAfter(correction("message", id(4), false));
  const thread = messageHeads.threads?.[1];
  const head = thread?.replies?.[0];
  expect(head).toMatchObject({ id: id(4), words_omitted: true });
  expect<unknown>(page.threads?.[1]).toEqual({
    ...thread,
    replies: [{ ...head, deleted_at: DELETION.deleted_at }],
  });
  expect<unknown>([page.threads?.[0], page.threads?.[2]]).toEqual([
    messageHeads.threads?.[0],
    messageHeads.threads?.[2],
  ]);
});

test("a delete of a message page's root takes its words and the quote a whole reply holds of it, and leaves the heads as they were", () => {
  const page = messageHeadsAfter(correction("message", id(5), false));
  const thread = page.threads?.[2];
  const [head, quoting, later] = thread?.replies ?? [];
  expect(thread?.message).toMatchObject({ body: "", deleted_at: DELETION.deleted_at, id: id(5) });
  expect<unknown>([head, later]).toEqual([
    messageHeads.threads?.[2]?.replies?.[0],
    messageHeads.threads?.[2]?.replies?.[2],
  ]);
  expect(quoting).toMatchObject({ id: id(7), reply_block: { removed: true, text: "" } });
});

test("an edit writes nothing into a reply a message page holds as its head", () => {
  expect(messageHeadsAfter(correction("message", id(2), true))).toEqual(messageHeads);
});

/** The first page Threads' ask pages under `replies=heads` hold once `event` arrives. */
function askHeadsAfter(event: DispatchEvent): AskThreadHeadsPage {
  const key = askThreadHeadsQuery(FIRST_LOAD_ISSUE).queryKey;
  const client = holding(key, pagesOf(askHeads));
  markCorrectedPost(client, event);
  const page = client.getQueryData<InfiniteData<AskThreadHeadsPage>>(key)?.pages[0];
  if (page === undefined) throw new Error("the page was dropped");
  return page;
}

test("a delete of an ask thread's reply writes a head's deleted_at alone, and takes a whole reply's words", () => {
  const headDeleted = askHeadsAfter(correction("comment", id(5), false));
  const head = askHeads.threads?.[1]?.thread?.replies?.[0];
  expect(head).toMatchObject({ id: id(5), words_omitted: true });
  expect<unknown>(headDeleted.threads?.[1]?.thread?.replies).toEqual([
    { ...head, deleted_at: DELETION.deleted_at },
  ]);
  expect<unknown>(headDeleted.threads?.[2]).toEqual(askHeads.threads?.[2]);

  const wholeDeleted = askHeadsAfter(correction("comment", id(7), false));
  const [whole, later] = wholeDeleted.threads?.[2]?.thread?.replies ?? [];
  expect(whole).toMatchObject({ body: "", deleted_at: DELETION.deleted_at, id: id(7) });
  expect<unknown>(later).toEqual(askHeads.threads?.[2]?.thread?.replies?.[1]);
  expect<unknown>(wholeDeleted.threads?.[1]).toEqual(askHeads.threads?.[1]);
});

test("a correction writes into the outline's messages as into the whole list", () => {
  const outline = firstLoadRecord<MessageRead[]>("messages.outline").body;
  const key = issueMessagesOutlineQuery(FIRST_LOAD_ISSUE).queryKey;
  const deleted = holding(key, outline);
  markCorrectedPost(deleted, correction("message", id(3), false));
  expect(deleted.getQueryData<MessageRead[]>(key)?.[0]?.replies?.[1]).toMatchObject({
    body: "",
    deleted_at: DELETION.deleted_at,
    id: id(3),
  });
  const edited = holding(key, outline);
  markCorrectedPost(edited, correction("message", id(1), true));
  expect(edited.getQueryData<MessageRead[]>(key)?.[0]?.message).toMatchObject({
    edited_at: EDITED_AT,
    id: id(1),
  });
});

test("a correction writes nothing into the feed's marks, which carry no post", () => {
  const marks = firstLoadRecord<EventFeedMark[]>("events.fields-marks").body;
  const head = firstLoadRecord<EventFeedMark[]>("events-head.fields-marks").body;
  const created = marks.find((mark) => mark.type === "comment.created" && mark.payload);
  const post = created?.payload?.id;
  if (post === undefined) throw new Error("the marks hold no comment's create");
  const logKey = threadEventMarksQuery(FIRST_LOAD_ISSUE).queryKey;
  const headKey = issueHeadMarkQuery(FIRST_LOAD_ISSUE).queryKey;
  for (const edited of [false, true]) {
    const client = holding(logKey, pagesOf(marks));
    client.setQueryData(headKey, head);
    const log: unknown = client.getQueryData(logKey);
    const held: unknown = client.getQueryData(headKey);
    markCorrectedPost(client, correction("comment", post, edited));
    expect<unknown>(client.getQueryData(logKey)).toBe(log);
    expect<unknown>(client.getQueryData(headKey)).toBe(held);
  }
});

test("a delete that renames a document's newest version renames it in the brief issue read, and one that renames an older version leaves the read as it was", () => {
  const brief = firstLoadRecord<IssueBriefDetail>("issue.artifacts-brief").body;
  const key = issueBriefQuery(FIRST_LOAD_ISSUE).queryKey;
  const renamed = (number: number) =>
    correction("comment", id(40), false, {
      renamed_version: { artifact_id: id(6), number, summary: 'Accepted suggestion: "a" → "b"' },
    });
  const newest = holding(key, brief);
  markCorrectedPost(newest, renamed(13));
  const artifacts = newest.getQueryData<IssueBriefDetail>(key)?.artifacts ?? [];
  // A document's newest version carries its name; a file's or a picture's carries its number alone.
  const names = (artifact: ArtifactBriefRow) =>
    artifact.kind === "doc" ? artifact.versions?.map((version) => version.summary) : undefined;
  expect<unknown>(artifacts.map(names)).toEqual(
    (brief.artifacts ?? []).map((artifact) =>
      artifact.id === id(6) ? ['Accepted suggestion: "a" → "b"'] : names(artifact)
    )
  );
  const older = holding(key, brief);
  const held: unknown = older.getQueryData(key);
  markCorrectedPost(older, renamed(12));
  expect<unknown>(older.getQueryData(key)).toBe(held);
});
