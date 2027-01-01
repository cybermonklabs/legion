import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock } from "../../__tests__/fake-clock";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { answerThreadReads } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { myRepliesOwnerQuery, whoAmIQuery } from "../../api/queries";
import type { MyRepliesResponse } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { replyRow } from "../threads/replies-fixture";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode } from "./conversation-wire";
import {
  AGENT,
  answered,
  askReadOf,
  conversationPage,
  KEY,
  READ_MARK_ANSWERS,
  READER,
  sampleAsks,
  treeNode,
} from "./tree-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const post = treeNode({
  author: [READER],
  id: "c-post",
  kind: "comment",
  made_at: "2026-12-21T10:00:00Z",
  text: "Should the log keep its order across a restart?",
});
const firstReply = treeNode(
  {
    author: [AGENT],
    id: "c-first-reply",
    kind: "comment",
    made_at: "2026-12-21T10:05:00Z",
    text: "It does today: each reader takes a lease.",
  },
  post
);
const question = answered(
  treeNode(
    {
      author: [AGENT],
      id: "a-lease",
      kind: "ask",
      made_at: "2026-12-21T10:06:00Z",
      text: "Should a lease outlive its reader?",
    },
    post
  ),
  { at: "2026-12-21T10:30:00Z", by: READER, selected: ["No"], text: "No." }
);
const afterAnswer = treeNode(
  {
    author: [AGENT],
    id: "c-after-answer",
    kind: "comment",
    made_at: "2026-12-21T10:40:00Z",
    text: "Then a lease ends with its reader.",
  },
  question
);
const readerReply = treeNode(
  {
    author: [READER],
    id: "c-reader-reply",
    kind: "comment",
    made_at: "2026-12-21T10:10:00Z",
    text: "And after the lease runs out?",
  },
  firstReply
);
const newestReply = treeNode(
  {
    author: [AGENT],
    id: "c-newest-reply",
    kind: "comment",
    made_at: "2026-12-21T10:20:00Z",
    text: "Then the reader reads nothing until it takes a new one.",
  },
  readerReply
);
const lonePost = treeNode({
  author: [AGENT],
  id: "c-lone",
  kind: "comment",
  made_at: "2026-12-21T10:50:00Z",
  text: "The store refuses a read without a lease.",
});

const NODES: readonly ConversationNode[] = [
  post,
  firstReply,
  readerReply,
  newestReply,
  question,
  afterAnswer,
  lonePost,
];

const UNREAD: MyRepliesResponse = {
  as_of: "2026-12-21T11:00:00Z",
  limit: 200,
  offset: 0,
  rows: [replyRow(post.id), replyRow(question.id)],
  total: 2,
};

interface DrawnTree {
  readonly words: (row: string) => Element;
  readonly viewport: IntersectionControl;
  readonly marks: () => readonly unknown[];
}

async function withTree(
  body: (tree: DrawnTree) => Promise<void>,
  nodes: readonly ConversationNode[] = NODES
): Promise<void> {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const asks = sampleAsks(nodes);
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json(asks)),
    http.get("/api/v1/asks/:id", ({ params }) => Response.json(askReadOf(asks, String(params.id)))),
    http.get("/api/v1/me/replies", () => Response.json(UNREAD))
  );
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER.id });
  client.setQueryData(myRepliesOwnerQuery({ issue: KEY }).queryKey, UNREAD);
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    return conversationPage(nodes);
  }) as never);
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const viewport = installIntersectionObserver();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ConversationTreeTab isClosed={false} issueKey={KEY} target={null} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const words = (row: string): Element => {
    const found = view.container.querySelector(`[data-tree-row="${row}"] [data-tree-words]`);
    if (found === null) throw new Error(`the tree draws no words of the row ${row}`);
    return found;
  };
  try {
    await waitFor(() => expect(words(`comment/${lonePost.id}`)).toBeTruthy());
    await body({ marks: () => mark.mock.calls, viewport, words });
  } finally {
    view.unmount();
    viewport.restore();
    get.mockRestore();
  }
}

test("the newest reply of a thread the reader wrote in, a reply to a reply, marks the post's thread read through it once its words dwell, and the post and its older replies mark nothing", async () => {
  await withTree(async ({ marks, viewport, words }) => {
    for (const older of [post, firstReply, readerReply]) {
      await onFakeClock(() => dwellOn(viewport, words(`comment/${older.id}`)));
    }
    expect(marks(), "a row older than the thread's newest reply sent a read mark").toEqual([]);
    await onFakeClock(() => dwellOn(viewport, words(`comment/${newestReply.id}`)));
    expect(marks()).toEqual([[post.id, { read_through: newestReply.made_at }, keyedAttempt]]);
  });
});

test("a question under a post is a thread of its own: its comment after the answer marks the question's thread read, its answer's row and a post nobody replied to mark nothing", async () => {
  await withTree(async ({ marks, viewport, words }) => {
    await onFakeClock(() => dwellOn(viewport, words(`ask/${question.id}/answer`)));
    await onFakeClock(() => dwellOn(viewport, words(`comment/${lonePost.id}`)));
    expect(marks(), "a row older than the question's newest write sent a read mark").toEqual([]);
    await onFakeClock(() => dwellOn(viewport, words(`comment/${afterAnswer.id}`)));
    expect(marks()).toEqual([[question.id, { read_through: afterAnswer.made_at }, keyedAttempt]]);
  });
});

test("a deleted reply that the tree keeps for the reply under it marks nothing, and the newest reply that still has words marks the thread", async () => {
  const removed = treeNode(
    {
      author: [AGENT],
      id: "c-removed",
      kind: "comment",
      made_at: "2026-12-21T10:25:00Z",
      state: "deleted",
      text: "",
    },
    readerReply
  );
  const under = treeNode(
    {
      author: [READER],
      id: "c-under-removed",
      kind: "comment",
      made_at: "2026-12-21T10:15:00Z",
      text: "I read that one.",
    },
    removed
  );
  await withTree(
    async ({ marks, viewport, words }) => {
      await onFakeClock(() => dwellOn(viewport, words(`comment/${removed.id}`)));
      expect(marks(), "the row of a deleted reply sent a read mark").toEqual([]);
      await onFakeClock(() => dwellOn(viewport, words(`comment/${newestReply.id}`)));
      expect(marks()).toEqual([[post.id, { read_through: newestReply.made_at }, keyedAttempt]]);
    },
    [...NODES, removed, under]
  );
});
