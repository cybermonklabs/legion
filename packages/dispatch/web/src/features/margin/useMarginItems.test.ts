import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { AcceptSuggestionResponse } from "@legion/contracts";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { realClock } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { artifactBlocksQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type {
  Artifact,
  ArtifactBlock,
  AskWithTrees,
  Comment,
  CommentWithTrees,
  DecisionEntry,
  DecisionLink,
  DispatchEvent,
  IssueAskRow,
  IssueDecisions,
} from "../../api/types";
import type { DecisionDocuments } from "../decision-card/change-anchor";
import { liveTextQueryOptions } from "../doc/live-text";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { DOCUMENT_STILL_READ } from "./useCommentActionQueue";
import {
  anchoredThreadComments,
  fetchPinnedEvents,
  issueMarginCommentsKey,
  type MarginOwner,
  type MarkPlacement,
  marginItemId,
  useMarginItems,
} from "./useMarginItems";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function event(id: string): DispatchEvent {
  const seq = Number(id);
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-09T00:00:00Z",
    id: seq,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      author: { id: "alice", kind: "user" },
      body: "Update",
      broadcast_id: null,
      created_at: "2026-09-09T00:00:00Z",
      deliveries: [],
      id: `message-${id}`,
      in_reply_to: null,
      issue_key: "CORE-1",
      reply_block: null,
      target: null,
    },
    seq,
    type: "message.created",
  };
}

const artifact: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "doc",
  name: "spec.md",
  primary: true,
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

function anchorOn(artifactId: string, quote = "anchored", orphaned = false) {
  return {
    artifact_id: artifactId,
    block_id: null,
    mark_id: `mark-${artifactId}`,
    orphaned,
    quote,
    version: 1,
  };
}

function comment(id: string, markId: string | null, createdAt: string, orphaned = false): Comment {
  return {
    anchor:
      markId === null
        ? null
        : {
            artifact_id: artifact.id,
            block_id: null,
            mark_id: markId,
            orphaned,
            quote: "selected",
            version: 1,
          },
    ask_id: null,
    turn: null,
    author: { id: "alice", kind: "user" },
    body: id,
    created_at: createdAt,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    suggestion: null,
    ...commentDeliveryFields(),
  };
}

function renderIssueMargin(
  visibleArtifact: Artifact | undefined,
  placements = new Map<string, { pos: number; top: number }>()
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["asks", "CORE-1"], []);
  client.setQueryData(["user-state"], {});
  return renderHook(
    () =>
      useMarginItems(ISSUE_OWNER, "comments", visibleArtifact, placements, placements, undefined),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(MemoryRouter, null, createElement(QueryClientProvider, { client }, children)),
    }
  );
}

test("the issue margin keeps descendants of scoped comment replies", async () => {
  const at = "2026-09-09T00:00:00Z";
  const root = comment("root", "mark", at);
  const reply = { ...comment("reply", null, "2026-09-09T00:01:00Z"), reply_to: root.id };
  const nested = { ...comment("nested", null, "2026-09-09T00:02:00Z"), reply_to: reply.id };
  const reads = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [{ comment: root, last_activity_at: at, replies: [reply, nested] }],
  });
  const margin = renderIssueMargin(artifact);
  try {
    await waitFor(() => expect(margin.result.current.threads[0]?.replies).toEqual([reply, nested]));
  } finally {
    margin.unmount();
    reads.mockRestore();
  }
});

test("an issue margin with no artifact does not read comments", async () => {
  const flat = spyOn(api, "listComments").mockResolvedValue([]);
  const paged = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [],
  });
  const margin = renderIssueMargin(undefined);
  try {
    await waitFor(() => expect(margin.result.current.commentsPending).toBe(false));
    expect(flat).not.toHaveBeenCalled();
    expect(paged).not.toHaveBeenCalled();
    expect(margin.result.current.threads).toEqual([]);
  } finally {
    margin.unmount();
    paged.mockRestore();
    flat.mockRestore();
  }
});

test("the issue margin follows only the displayed artifact's comment pages", async () => {
  const at = "2026-09-09T00:00:00Z";
  const first = comment("first", "mark-first", at);
  const second = comment("second", "mark-second", at);
  const reply = { ...comment("reply", null, at), reply_to: first.id };
  const flat = spyOn(api, "listComments").mockResolvedValue([first, second, reply]);
  const paged = spyOn(api, "listCommentThreads")
    .mockResolvedValueOnce({
      before: "older",
      remaining: 1,
      threads: [{ comment: first, last_activity_at: at, replies: [reply] }],
    })
    .mockResolvedValueOnce({
      before: null,
      remaining: 0,
      threads: [{ comment: second, last_activity_at: at, replies: [] }],
    });
  const margin = renderIssueMargin(artifact);
  try {
    await waitFor(() => expect(margin.result.current.threads).toHaveLength(2));
    expect(paged.mock.calls.map(([, options]) => [options?.artifact, options?.before])).toEqual([
      [artifact.id, undefined],
      [artifact.id, "older"],
    ]);
    expect(flat).not.toHaveBeenCalled();
    expect(
      margin.result.current.threads.find((thread) => thread.key === first.id)?.replies
    ).toEqual([reply]);
  } finally {
    margin.unmount();
    paged.mockRestore();
    flat.mockRestore();
  }
});

test("a reply does not change the chronological order of threads on one mark", async () => {
  const earlier = comment("earlier", "same-mark", "2026-09-09T00:00:00Z");
  const later = comment("later", "same-mark", "2026-09-09T00:01:00Z");
  const reply = {
    ...comment("reply", null, "2026-09-09T00:02:00Z"),
    reply_to: earlier.id,
  };
  const reads = spyOn(api, "listCommentThreads").mockResolvedValue({
    before: null,
    remaining: 0,
    threads: [
      { comment: later, last_activity_at: later.created_at, replies: [] },
      { comment: earlier, last_activity_at: reply.created_at, replies: [reply] },
    ],
  });
  const margin = renderIssueMargin(artifact, new Map([["same-mark", { pos: 12, top: 72 }]]));
  try {
    await waitFor(() =>
      expect(margin.result.current.threads.map(({ key }) => key)).toEqual([earlier.id, later.id])
    );
  } finally {
    margin.unmount();
    reads.mockRestore();
  }
});

test("pinned lookup chunks 51 ids and combines results by sequence", async () => {
  const ids = Array.from({ length: 51 }, (_, index) => String(index + 1));
  const requests: string[][] = [];

  const events = await fetchPinnedEvents(
    async (_issueKey, options) => {
      const requestedIds = (options.ids ?? "").split(",");
      requests.push(requestedIds);
      return requestedIds.map(event);
    },
    "CORE-1",
    ids
  );

  expect(requests).toEqual([ids.slice(0, 50), ids.slice(50)]);
  expect(events.map(({ seq }) => seq)).toEqual(ids.map(Number));
});

test("a pin of an event its reader may no longer see finds no event", async () => {
  const events = await fetchPinnedEvents(
    async () =>
      [event("1"), { ...event("2"), payload: {}, type: "event.withheld" }] as DispatchEvent[],
    "CORE-1",
    ["1", "2"]
  );
  expect(events.map(({ seq }) => seq)).toEqual([1]);
});

test("unanchored comments and their replies leave the margin; replies to anchored roots stay", () => {
  const root = { ...comment("r", "root", "2026-09-09T00:00:00Z"), anchor: anchorOn("a1") };
  const replyToRoot = {
    ...comment("r1", null, "2026-09-09T00:01:00Z"),
    reply_to: root.id,
  };
  const loose = comment("u", null, "2026-09-09T00:02:00Z");
  const replyToLoose = {
    ...comment("u1", null, "2026-09-09T00:03:00Z"),
    reply_to: loose.id,
  };
  const other = { ...comment("o", "other", "2026-09-09T00:04:00Z"), anchor: anchorOn("a2") };

  expect(
    anchoredThreadComments([root, replyToRoot, loose, replyToLoose, other], "a1").map(
      (comment) => comment.id
    )
  ).toEqual(["r", "r1"]);
});

test("does not present unanchored comments while the issue artifact is loading", () => {
  const loose = comment("unanchored", null, "2026-09-09T00:00:00Z");

  expect(anchoredThreadComments([loose], undefined)).toEqual([]);
});

function answerNoArtifactAsks() {
  return spyOn(api, "listArtifactAsks").mockResolvedValue([]);
}

function OrderedItems() {
  const { items } = useMarginItems(
    { artifactId: artifact.id, kind: "document", project: "CORE", slug: "design-notes" },
    "comments",
    { ...artifact, issue_key: null, primary: false, slug: "design-notes" },
    new Map([
      ["m-b", { pos: 4, top: 40 }],
      ["m-a", { pos: 12, top: 72 }],
    ]),
    new Map(),
    undefined
  );
  return createElement(
    "output",
    { "aria-label": "Margin item order" },
    items.map(marginItemId).join(",")
  );
}

test("useMarginItems orders found and missing document anchors", () => {
  const listArtifactAsks = answerNoArtifactAsks();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(
    ["artifact", artifact.id, "comments"],
    [
      comment("A", "m-a", "2026-09-09T00:00:00Z"),
      comment("B", "m-b", "2026-09-09T00:01:00Z"),
      comment("C", "m-c", "2026-09-09T00:02:00Z", true),
    ]
  );
  queryClient.setQueryData(["user-state"], {});

  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(QueryClientProvider, { client: queryClient }, createElement(OrderedItems))
    )
  );

  try {
    expect(screen.getByLabelText("Margin item order").textContent).toBe("B,A,C");
  } finally {
    view.unmount();
    listArtifactAsks.mockRestore();
  }
});

function ThreadItems() {
  const { resolvedThreads, threads } = useMarginItems(
    { artifactId: artifact.id, kind: "document", project: "CORE", slug: "design-notes" },
    "comments",
    { ...artifact, issue_key: null, primary: false, slug: "design-notes" },
    new Map(),
    new Map(),
    undefined
  );
  return createElement(
    "output",
    { "aria-label": "Margin thread groups" },
    [...threads, ...resolvedThreads]
      .map((thread) => `${thread.key}:${thread.replies.map((reply) => reply.id).join(",")}`)
      .join("|")
  );
}

test("useMarginItems groups replies flat under their root and separates resolved roots", () => {
  const listArtifactAsks = answerNoArtifactAsks();
  const root = comment("root", "mark-root", "2026-09-09T00:00:00Z");
  const reply = {
    ...comment("reply", null, "2026-09-09T00:01:00Z"),
    reply_to: root.id,
  };
  const deeperReply = {
    ...comment("deeper", null, "2026-09-09T00:02:00Z"),
    reply_to: reply.id,
  };
  const resolved = {
    ...comment("resolved", "mark-resolved", "2026-09-09T00:03:00Z"),
    resolved: true,
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(
    ["artifact", artifact.id, "comments"],
    [root, reply, deeperReply, resolved]
  );

  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(QueryClientProvider, { client: queryClient }, createElement(ThreadItems))
    )
  );

  try {
    expect(screen.getByLabelText("Margin thread groups").textContent).toBe(
      "root:reply,deeper|resolved:"
    );
  } finally {
    view.unmount();
    listArtifactAsks.mockRestore();
  }
});

function renderDocumentMargin(comments: Comment[]) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["artifact", artifact.id, "comments"], comments);
  queryClient.setQueryData(["user-state"], {});
  return renderHook(
    () =>
      useMarginItems(
        { artifactId: artifact.id, kind: "document", project: "CORE", slug: "design-notes" },
        "comments",
        { ...artifact, issue_key: null, primary: false, slug: "design-notes" },
        new Map(),
        new Map(),
        undefined
      ),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(
          MemoryRouter,
          { initialEntries: ["/projects/CORE/documents/design-notes"] },
          createElement(QueryClientProvider, { client: queryClient }, children)
        ),
    }
  );
}

const sameSecondEarlier = "2026-10-02T00:00:01.12Z";
const sameSecondLater = "2026-10-02T00:00:01.123456Z";

test("replies written in the same second follow their times, not their timestamp strings", () => {
  const listArtifactAsks = answerNoArtifactAsks();
  const root = comment("root", "mark-root", "2026-10-02T00:00:00Z");
  const early = { ...comment("early", null, sameSecondEarlier), reply_to: root.id };
  const late = { ...comment("late", null, sameSecondLater), reply_to: root.id };
  const margin = renderDocumentMargin([root, late, early]);

  try {
    expect(
      margin.result.current.threads.map((thread) => [
        thread.key,
        thread.replies.map((reply) => reply.id),
        thread.lastReplyAt,
      ])
    ).toEqual([["root", ["early", "late"], sameSecondLater]]);
  } finally {
    margin.unmount();
    listArtifactAsks.mockRestore();
  }
});

test("unplaced threads written in the same second list newest first by time", () => {
  const listArtifactAsks = answerNoArtifactAsks();
  const margin = renderDocumentMargin([
    comment("older", "m-older", sameSecondEarlier),
    comment("newer", "m-newer", sameSecondLater),
  ]);

  try {
    expect(margin.result.current.items.map(marginItemId)).toEqual(["newer", "older"]);
    expect(margin.result.current.threads.map((thread) => thread.key)).toEqual(["newer", "older"]);
  } finally {
    margin.unmount();
    listArtifactAsks.mockRestore();
  }
});

test("comments written at the same instant are ordered by id", () => {
  const listArtifactAsks = answerNoArtifactAsks();
  const at = "2026-10-02T00:00:00.5Z";
  const rootA = comment("a", "m-a", at);
  const margin = renderDocumentMargin([
    comment("b", "m-b", at),
    rootA,
    { ...comment("y", null, at), reply_to: rootA.id },
    { ...comment("x", null, at), reply_to: rootA.id },
  ]);

  try {
    expect(margin.result.current.items.map(marginItemId)).toEqual(["a", "b"]);
    expect(
      margin.result.current.threads.map((thread) => [
        thread.key,
        thread.replies.map((reply) => reply.id),
      ])
    ).toEqual([
      ["a", ["x", "y"]],
      ["b", []],
    ]);
  } finally {
    margin.unmount();
    listArtifactAsks.mockRestore();
  }
});

function DocumentItems() {
  const items = useMarginItems(
    {
      artifactId: "artifact-1",
      kind: "document",
      project: "CORE",
      slug: "design-notes",
    },
    "comments",
    { ...artifact, issue_key: null, primary: false, slug: "design-notes" },
    new Map(),
    new Map(),
    undefined
  );
  return createElement(
    "output",
    { "aria-label": "Document margin state" },
    JSON.stringify({
      closed: items.isClosed,
      itemIds: items.items.map(marginItemId),
      pinned: items.pinnedIds,
    })
  );
}

// If this test fails because it is brittle, delete it.
test("a document owner loads asks and comments from the artifact routes, hides pinned, and is never closed", async () => {
  const documentComment = {
    ...comment("comment-1", "m-1", "2026-09-09T00:00:00Z"),
    issue_key: null,
  };
  const listArtifactAsks = spyOn(api, "listArtifactAsks").mockResolvedValue([
    {
      anchor: {
        artifact_id: "artifact-1",
        block_id: null,
        mark_id: "ask-mark",
        orphaned: false,
        quote: "Design",
        version: 1,
      },
      answer: null,
      artifact_id: "artifact-1",
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      author: { id: "session-1", kind: "session" as const },
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
      id: "ask-1",
      issue_key: null,
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question: "Should this ship?",
      state: "open" as const,
      urgency: "med" as const,
    },
  ]);
  const listArtifactComments = spyOn(api, "listArtifactComments").mockResolvedValue([
    documentComment,
  ]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/projects/CORE/documents/design-notes"] },
      createElement(QueryClientProvider, { client: queryClient }, createElement(DocumentItems))
    )
  );

  try {
    await waitFor(() => expect(listArtifactAsks).toHaveBeenCalledWith("artifact-1", "all"));
    await waitFor(() => expect(listArtifactComments).toHaveBeenCalledWith("artifact-1"));
    await waitFor(() =>
      expect(screen.getByLabelText("Document margin state").textContent).toContain("comment-1")
    );
    expect(screen.getByLabelText("Document margin state").textContent).toContain('"closed":false');
    expect(screen.getByLabelText("Document margin state").textContent).toContain('"pinned":[]');
    expect(getMyState).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listArtifactAsks.mockRestore();
    listArtifactComments.mockRestore();
  }
});

function documentAsk(id: string, fields: Partial<AskWithTrees> = {}): AskWithTrees {
  return {
    anchor: null,
    answer: null,
    artifact_id: "artifact-1",
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-09-09T09:00:00Z",
    edited_at: null,
    id,
    issue_key: null,
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: `Question ${id}?`,
    state: "open",
    urgency: "med",
    waiting_on: "human",
    ...fields,
  };
}

function issueAskRow(id: string, fields: Partial<IssueAskRow> = {}): IssueAskRow {
  return {
    ...documentAsk(id),
    artifact_id: null,
    issue_key: "CORE-1",
    last_reply: null,
    ...fields,
  };
}

const ISSUE_OWNER: MarginOwner = { key: "CORE-1", kind: "issue" };
const DOCUMENT_OWNER: MarginOwner = {
  artifactId: "artifact-1",
  kind: "document",
  project: "CORE",
  slug: "design-notes",
};

function OpenAsks({ closed, owner }: { closed?: boolean; owner: MarginOwner }): ReactNode {
  const { answeredAsksPending, needsYou } = useMarginItems(
    owner,
    "comments",
    owner.kind === "issue" ? artifact : { ...artifact, issue_key: null, slug: "design-notes" },
    new Map(),
    new Map(),
    undefined,
    { issueClosed: closed }
  );
  return createElement(
    "output",
    { "aria-label": "Open asks" },
    answeredAsksPending ? "pending" : needsYou.map((ask) => ask.id).join(" ")
  );
}

async function openAsksOf(
  owner: MarginOwner,
  asks: readonly (AskWithTrees | IssueAskRow)[],
  { closed, comments = [] }: { closed?: boolean; comments?: Comment[] } = {}
): Promise<string> {
  const getInbox = spyOn(api, "getInbox");
  const spies = [
    getInbox,
    spyOn(api, "getMyState").mockResolvedValue({}),
    owner.kind === "issue"
      ? spyOn(api, "listIssueAsks").mockResolvedValue(asks as IssueAskRow[])
      : spyOn(api, "listArtifactAsks").mockResolvedValue([...asks]),
    owner.kind === "issue"
      ? spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage(comments))
      : spyOn(api, "listArtifactComments").mockResolvedValue(comments),
  ];
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    createElement(
      MemoryRouter,
      null,
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(OpenAsks, { closed, owner })
      )
    )
  );
  try {
    const output = () => screen.getByLabelText("Open asks").textContent ?? "";
    await waitFor(() => expect(output()).not.toBe("pending"));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(getInbox).not.toHaveBeenCalled();
    return output();
  } finally {
    view.unmount();
    for (const spy of spies) spy.mockRestore();
  }
}

test("an open issue's margin lists its unanchored open ask and one anchored to another document, from its own list", async () => {
  const asks = [
    issueAskRow("ask-unanchored", { created_at: "2026-09-09T09:00:00Z" }),
    issueAskRow("ask-elsewhere", {
      anchor: anchorOn("artifact-2"),
      created_at: "2026-09-09T08:00:00Z",
    }),
    issueAskRow("ask-answered", { anchor: anchorOn(artifact.id), state: "answered" }),
  ];
  expect(await openAsksOf(ISSUE_OWNER, asks, { closed: false })).toBe(
    "ask-unanchored ask-elsewhere"
  );
});

test("a closed issue's margin lists only the open ask anchored to the visible document", async () => {
  const asks = [
    issueAskRow("ask-unanchored"),
    issueAskRow("ask-elsewhere", { anchor: anchorOn("artifact-2") }),
    issueAskRow("ask-here", { anchor: anchorOn(artifact.id) }),
  ];
  expect(await openAsksOf(ISSUE_OWNER, asks, { closed: true })).toBe("ask-here");
});

test("a document's margin lists its open asks from the document's own list", async () => {
  const asks = [
    documentAsk("ask-open", { anchor: anchorOn("artifact-1"), created_at: "2026-09-09T10:00:00Z" }),
    documentAsk("ask-whole-document", { created_at: "2026-09-09T09:00:00Z" }),
    documentAsk("ask-answered", { state: "answered" }),
  ];
  expect(await openAsksOf(DOCUMENT_OWNER, asks)).toBe("ask-open ask-whole-document");
});

test("three open asks of one issue keep the Inbox's order, not the order they were asked in", async () => {
  const asks = [
    issueAskRow("ask-oldest", { created_at: "2026-09-09T07:00:00Z" }),
    issueAskRow("ask-replied", {
      created_at: "2026-09-09T08:00:00Z",
      last_reply: {
        author: { id: "session-1", kind: "session" },
        created_at: "2026-09-09T10:30:00Z",
      },
    }),
    issueAskRow("ask-agent-turn", {
      created_at: "2026-09-09T10:00:00Z",
      last_reply: { author: { id: "alice", kind: "user" }, created_at: "2026-09-09T11:00:00Z" },
      waiting_on: "agent",
    }),
  ];
  expect(await openAsksOf(ISSUE_OWNER, asks, { closed: false })).toBe(
    "ask-replied ask-oldest ask-agent-turn"
  );
});

test("a document's older open ask with a reply newer than a later ask's asking stays first", async () => {
  const asks = [
    documentAsk("ask-older", { created_at: "2026-09-09T08:00:00Z" }),
    documentAsk("ask-later", { created_at: "2026-09-09T09:00:00Z" }),
  ];
  const reply = {
    ...comment("reply-1", null, "2026-09-09T10:00:00Z"),
    ask_id: "ask-older",
    issue_key: null,
  };
  expect(await openAsksOf(DOCUMENT_OWNER, asks, { comments: [reply] })).toBe("ask-older ask-later");
  expect(await openAsksOf(DOCUMENT_OWNER, asks)).toBe("ask-later ask-older");
});

function ActionButtons() {
  const { mutateItem, pendingActionIds, actionFailures } = useMarginItems(
    { key: "CORE-1", kind: "issue" },
    "comments",
    artifact,
    new Map(),
    new Map(),
    undefined
  );
  const [actionFailure] = actionFailures.values();
  return createElement(
    "div",
    null,
    createElement(
      "output",
      { "aria-label": "Action state" },
      JSON.stringify({ error: actionFailure?.id ?? null, pending: [...pendingActionIds] })
    ),
    createElement(
      "output",
      { "aria-label": "Action failure" },
      JSON.stringify(
        actionFailure === undefined
          ? null
          : { message: actionFailure.message, retryable: actionFailure.retryable }
      )
    ),
    ...["A", "B", "C"].map((id) =>
      createElement(
        "button",
        { key: id, onClick: () => mutateItem({ id, kind: "accept" }), type: "button" },
        `Accept ${id}`
      )
    )
  );
}

function renderActionButtons() {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", "CORE-1"], {
    artifacts: [artifact],
    primary_artifact_id: artifact.id,
  });
  queryClient.setQueryData(["asks", "CORE-1"], []);
  queryClient.setQueryData(issueMarginCommentsKey("CORE-1", artifact.id), []);
  queryClient.setQueryData(["user-state"], {});
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(QueryClientProvider, { client: queryClient }, createElement(ActionButtons))
    )
  );
  return { listComments, queryClient, unmount: view.unmount };
}

interface PendingSave {
  promise: Promise<AcceptSuggestionResponse>;
  reject: (reason: unknown) => void;
  resolve: (value: AcceptSuggestionResponse) => void;
}

function actionState(): { error: string | null; pending: string[] } {
  return JSON.parse(screen.getByLabelText("Action state").textContent ?? "");
}

test("two accepts in one tick reach the server one after the other, in click order", async () => {
  const user = userEvent.setup();
  const saves: PendingSave[] = [];
  const acceptComment = spyOn(api, "acceptComment").mockImplementation(() => {
    const save = Promise.withResolvers<AcceptSuggestionResponse>();
    saves.push(save);
    return save.promise;
  });
  const { listComments, unmount } = renderActionButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Accept A" }));
    await user.click(screen.getByRole("button", { name: "Accept B" }));
    await user.click(screen.getByRole("button", { name: "Accept A" }));
    await waitFor(() => expect(acceptComment).toHaveBeenCalledTimes(1));
    expect(acceptComment).toHaveBeenLastCalledWith("A", keyedAttempt);
    await waitFor(() => expect(actionState().pending).toEqual(["A", "B"]));

    await act(async () => {
      saves[0]?.resolve({ ...comment("A", "m-a", "2026-09-09T00:00:00Z"), lost: false });
      await saves[0]?.promise;
    });
    await waitFor(() => expect(acceptComment).toHaveBeenCalledTimes(2));
    expect(acceptComment).toHaveBeenLastCalledWith("B", keyedAttempt);
    await waitFor(() => expect(actionState().pending).toEqual(["B"]));

    await act(async () => {
      saves[1]?.resolve({ ...comment("B", "m-b", "2026-09-09T00:01:00Z"), lost: false });
      await saves[1]?.promise;
    });
    await waitFor(() => expect(actionState()).toEqual({ error: null, pending: [] }));
    expect(acceptComment).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    acceptComment.mockRestore();
    listComments.mockRestore();
  }
});

test("a failed action drops the clicks queued behind it and shows its error", async () => {
  const user = userEvent.setup();
  const saves: PendingSave[] = [];
  const acceptComment = spyOn(api, "acceptComment").mockImplementation(() => {
    const save = Promise.withResolvers<AcceptSuggestionResponse>();
    saves.push(save);
    return save.promise;
  });
  const { listComments, unmount } = renderActionButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Accept A" }));
    await user.click(screen.getByRole("button", { name: "Accept B" }));
    await user.click(screen.getByRole("button", { name: "Accept C" }));
    await waitFor(() => expect(actionState().pending).toEqual(["A", "B", "C"]));

    await act(async () => {
      saves[0]?.reject(new Error("offline"));
      await saves[0]?.promise.catch(() => undefined);
    });
    await waitFor(() => expect(actionState()).toEqual({ error: "A", pending: [] }));
    expect(acceptComment).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: "Accept C" }));
    await waitFor(() => expect(acceptComment).toHaveBeenCalledTimes(2));
    expect(acceptComment).toHaveBeenLastCalledWith("C", keyedAttempt);
  } finally {
    unmount();
    acceptComment.mockRestore();
    listComments.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("a chained action that fails refetches the comments its predecessor's success could not", async () => {
  const user = userEvent.setup();
  const saves: PendingSave[] = [];
  const acceptComment = spyOn(api, "acceptComment").mockImplementation(() => {
    const save = Promise.withResolvers<AcceptSuggestionResponse>();
    saves.push(save);
    return save.promise;
  });
  const { listComments, queryClient, unmount } = renderActionButtons();
  const invalidate = spyOn(queryClient, "invalidateQueries");
  const commentRefetches = () =>
    invalidate.mock.calls.filter(
      ([filters]) =>
        hashKey(filters?.queryKey ?? []) === hashKey(issueMarginCommentsKey("CORE-1", artifact.id))
    ).length;
  try {
    await user.click(screen.getByRole("button", { name: "Accept A" }));
    await user.click(screen.getByRole("button", { name: "Accept B" }));
    await waitFor(() => expect(actionState().pending).toEqual(["A", "B"]));
    await act(async () => {
      saves[0]?.resolve({ ...comment("A", "m-a", "2026-09-09T00:00:00Z"), lost: false });
      await saves[0]?.promise;
    });
    await waitFor(() => expect(acceptComment).toHaveBeenCalledTimes(2));
    const before = commentRefetches();
    expect(before).toBeGreaterThanOrEqual(1);

    await act(async () => {
      saves[1]?.reject(new Error("offline"));
      await saves[1]?.promise.catch(() => undefined);
    });
    await waitFor(() => expect(actionState()).toEqual({ error: "B", pending: [] }));
    expect(commentRefetches()).toBe(before + 1);
  } finally {
    unmount();
    invalidate.mockRestore();
    acceptComment.mockRestore();
    listComments.mockRestore();
  }
});

function actionFailureShown(): { message: string; retryable: boolean } | null {
  return JSON.parse(screen.getByLabelText("Action failure").textContent ?? "");
}

test("a failed action carries the API's reason, and a refusal of what it writes offers no retry", async () => {
  const user = userEvent.setup();
  for (const { error, want } of [
    {
      error: new ApiError(400, {
        code: "INVALID_ASK_BLOCK",
        error: 'ask block "a1" has unsupported body node "code_block"',
      }),
      want: { message: 'ask block "a1" has unsupported body node "code_block"', retryable: false },
    },
    {
      error: new ApiError(400, {
        code: "INVALID_OP",
        error: 'invalid document operation field "replace_with"',
      }),
      want: { message: 'invalid document operation field "replace_with"', retryable: false },
    },
    {
      error: new ApiError(400, {
        code: "INVALID_MARKDOWN",
        error: 'block id "a1" would name two blocks',
      }),
      want: { message: 'block id "a1" would name two blocks', retryable: false },
    },
    {
      error: new ApiError(413, {
        code: "CAP_EXCEEDED",
        error: "document too large to store: shorten the change, or split the document",
      }),
      want: {
        message: "document too large to store: shorten the change, or split the document",
        retryable: false,
      },
    },
    {
      error: new ApiError(409, {
        code: "ANCHOR_MISSING",
        error: "the suggestion's text is still loading",
      }),
      want: { message: "the suggestion's text is still loading", retryable: true },
    },
    {
      error: new Error("offline"),
      want: { message: "Could not save this action.", retryable: true },
    },
  ]) {
    const acceptComment = spyOn(api, "acceptComment").mockRejectedValue(error);
    const { listComments, unmount } = renderActionButtons();
    try {
      await user.click(screen.getByRole("button", { name: "Accept A" }));
      await waitFor(() => expect(actionFailureShown()).toEqual(want));
    } finally {
      unmount();
      acceptComment.mockRestore();
      listComments.mockRestore();
    }
  }

  const acceptComment = spyOn(api, "acceptComment")
    .mockRejectedValueOnce(
      new ApiError(503, { code: "DOC_SERVICE_UNAVAILABLE", error: "document service unavailable" })
    )
    .mockResolvedValueOnce({} as never);
  const { listComments, unmount } = renderActionButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Accept A" }));
    await waitFor(() => expect(acceptComment).toHaveBeenCalledTimes(2));
    expect(actionFailureShown()).toBeNull();
    const [first, again] = acceptComment.mock.calls.map(([, bounds]) => bounds.key);
    expect(again).toBe(first);
  } finally {
    unmount();
    acceptComment.mockRestore();
    listComments.mockRestore();
  }
});

function RejectButtons({ placements }: { placements: ReadonlyMap<string, MarkPlacement> }) {
  const { actionFailures, mutateItem } = useMarginItems(
    { key: "CORE-1", kind: "issue" },
    "comments",
    artifact,
    placements,
    new Map(),
    undefined
  );
  const [actionFailure] = actionFailures.values();
  return createElement(
    "div",
    null,
    createElement(
      "output",
      { "aria-label": "Action failure" },
      JSON.stringify(
        actionFailure === undefined
          ? null
          : { message: actionFailure.message, retryable: actionFailure.retryable }
      )
    ),
    ...["S", "Q", "F", "M"].map((id) =>
      createElement(
        "button",
        { key: id, onClick: () => mutateItem({ id, kind: "reject" }), type: "button" },
        `Reject ${id}`
      )
    )
  );
}

function pendingSuggestion(id: string, blockId: string | null): Comment {
  const row = comment(id, `mark-${id}`, "2026-09-09T00:00:00Z");
  return {
    ...row,
    anchor: row.anchor === null ? null : { ...row.anchor, block_id: blockId },
    suggestion: { accepted: null, replace_with: "red" },
  };
}

function specBlock(id: string, token: string): ArtifactBlock {
  return {
    from: 0,
    id,
    references: { asks: 0, comments: 1 },
    to: 20,
    token,
    type: "paragraph",
  };
}

const shownBlocks = [
  specBlock("block-1", "sha256:shown"),
  specBlock("block-2", "sha256:second"),
  specBlock("block-3", "sha256:third"),
];

const shownDocument = "sha256:document";

const acrossThreeBlocks: ReadonlyMap<string, MarkPlacement> = new Map([
  ["mark-F", { blocks: ["block-1", "block-2", "block-3"], pos: 1, top: 0 }],
]);

const bothInBlockOne: ReadonlyMap<string, MarkPlacement> = new Map([
  ["mark-S", { blocks: ["block-1"], pos: 1, top: 0 }],
  ["mark-Q", { blocks: ["block-1"], pos: 3, top: 0 }],
]);

const acrossTwoBlocks: ReadonlyMap<string, MarkPlacement> = new Map([
  ["mark-F", { blocks: ["block-1", "block-2"], pos: 1, top: 0 }],
]);

function renderRejectButtons(
  placements: ReadonlyMap<string, MarkPlacement> = new Map(),
  documentRead = true
) {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const comments = [
    pendingSuggestion("S", "block-1"),
    pendingSuggestion("Q", "block-1"),
    pendingSuggestion("F", null),
  ];
  queryClient.setQueryData(["issue", "CORE-1"], {
    artifacts: [artifact],
    primary_artifact_id: artifact.id,
  });
  queryClient.setQueryData(["asks", "CORE-1"], []);
  queryClient.setQueryData(issueMarginCommentsKey("CORE-1", artifact.id), comments);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(artifactBlocksQuery(artifact.id).queryKey, shownBlocks);
  if (documentRead) {
    queryClient.setQueryData(liveTextQueryOptions(artifact.id).queryKey, {
      token: shownDocument,
    } as never);
  }
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(
    commentThreadPage(comments)
  );
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(RejectButtons, { placements })
      )
    )
  );
  return { listComments, queryClient, unmount: view.unmount };
}

test("a reject from the margin of a suggestion the editor draws across three blocks carries every block's token", async () => {
  const user = userEvent.setup();
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld").mockResolvedValue({} as never);
  const { listComments, unmount } = renderRejectButtons(acrossThreeBlocks);
  try {
    await user.click(screen.getByRole("button", { name: "Reject F" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(1));
    expect(rejectCommentHeld.mock.calls[0]).toEqual([
      "F",
      {
        blocks: [
          { id: "block-1", token: "sha256:shown" },
          { id: "block-2", token: "sha256:second" },
          { id: "block-3", token: "sha256:third" },
        ],
      },
      keyedAttempt,
    ]);
  } finally {
    unmount();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

test("a reject from the margin of a suggestion whose mark is not drawn carries the document's token", async () => {
  const user = userEvent.setup();
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld").mockResolvedValue({} as never);
  const { listComments, unmount } = renderRejectButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Reject Q" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(1));
    expect(rejectCommentHeld.mock.calls[0]?.[1]).toEqual({ document: shownDocument });
  } finally {
    unmount();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

test("a reject pressed before the view's read has answered sends nothing, and its Retry holds it to that read", async () => {
  const user = userEvent.setup();
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld").mockResolvedValue({} as never);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    token: "sha256:fetched-at-press",
  } as never);
  const { listComments, queryClient, unmount } = renderRejectButtons(new Map(), false);
  try {
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() =>
      expect(actionFailureShown()).toEqual({ message: DOCUMENT_STILL_READ, retryable: true })
    );
    expect(rejectCommentHeld).not.toHaveBeenCalled();
    act(() => {
      queryClient.setQueryData(liveTextQueryOptions(artifact.id).queryKey, {
        token: shownDocument,
      } as never);
    });
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(1));
    expect(rejectCommentHeld.mock.calls[0]?.[1]).toEqual({ document: shownDocument });
  } finally {
    unmount();
    getArtifactText.mockRestore();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

test("a reject refused for a document that changed since shows its reason with no Retry", async () => {
  const user = userEvent.setup();
  const refusal = "document edit precondition failed: document changed";
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld").mockRejectedValue(
    new ApiError(409, { code: "PRECONDITION_FAILED", error: refusal })
  );
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    token: shownDocument,
  } as never);
  const { listComments, unmount } = renderRejectButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() =>
      expect(actionFailureShown()).toEqual({ message: refusal, retryable: false })
    );
  } finally {
    unmount();
    getArtifactText.mockRestore();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

test("a reject refused for blocks that no longer cover its suggestion shows its reason with no Retry", async () => {
  const user = userEvent.setup();
  const refusal = "invalid precondition: blocks must include tokens for resolved blocks: block-4";
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld").mockRejectedValue(
    new ApiError(400, { code: "INVALID_PRECONDITION", error: refusal })
  );
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue(shownBlocks);
  const { listComments, unmount } = renderRejectButtons(acrossTwoBlocks);
  try {
    await user.click(screen.getByRole("button", { name: "Reject F" }));
    await waitFor(() =>
      expect(actionFailureShown()).toEqual({ message: refusal, retryable: false })
    );
  } finally {
    unmount();
    getArtifactBlocks.mockRestore();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

test("after a reject refused for a document that changed, the next press is held to the document as it stands now", async () => {
  const user = userEvent.setup();
  const refusal = "document edit precondition failed: document changed";
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld")
    .mockRejectedValueOnce(new ApiError(409, { code: "PRECONDITION_FAILED", error: refusal }))
    .mockResolvedValueOnce({} as never);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    token: "sha256:now",
  } as never);
  const { listComments, unmount } = renderRejectButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() => expect(actionFailureShown()?.message).toBe(refusal));
    await waitFor(() => expect(getArtifactText).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(2));
    expect(rejectCommentHeld.mock.calls[1]?.[1]).toEqual({ document: "sha256:now" });
  } finally {
    unmount();
    getArtifactText.mockRestore();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

function answerOfS(before: string) {
  return {
    ...pendingSuggestion("S", "block-1"),
    tokens: {
      blocks: [{ after: "sha256:after-first", before, id: "block-1" }],
      document: { after: "sha256:document-after", before: shownDocument },
    },
  };
}

async function twoRejectsInOneBlock(answer: object, second: () => Promise<never>) {
  const user = userEvent.setup();
  const first = Promise.withResolvers<never>();
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld")
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(second);
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([
    specBlock("block-1", "sha256:read-again"),
  ]);
  const rendered = renderRejectButtons(bothInBlockOne);
  await user.click(screen.getByRole("button", { name: "Reject S" }));
  await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(1));
  await user.click(screen.getByRole("button", { name: "Reject Q" }));
  await act(async () => {
    first.resolve(answer as never);
    await first.promise;
  });
  return {
    rejectCommentHeld,
    restore: () => {
      rendered.unmount();
      getArtifactBlocks.mockRestore();
      rejectCommentHeld.mockRestore();
      rendered.listComments.mockRestore();
    },
  };
}

test("two of the reader's own rejects in one block both land, the second rebased on the first's tokens", async () => {
  const rejects = await twoRejectsInOneBlock(answerOfS("sha256:shown"), async () => ({}) as never);
  try {
    await waitFor(() => expect(rejects.rejectCommentHeld).toHaveBeenCalledTimes(2));
    expect(rejects.rejectCommentHeld.mock.calls[1]?.[0]).toBe("Q");
    expect(rejects.rejectCommentHeld.mock.calls[1]?.[1]).toEqual({
      blocks: [{ id: "block-1", token: "sha256:after-first" }],
    });
    expect(actionFailureShown()).toBeNull();
  } finally {
    rejects.restore();
  }
});

test("a queued reject keeps its press token where another person changed its block first, and is refused", async () => {
  const refusal = 'document edit precondition failed: block "block-1" changed';
  const rejects = await twoRejectsInOneBlock(answerOfS("sha256:moved"), async () => {
    throw new ApiError(409, { code: "PRECONDITION_FAILED", error: refusal });
  });
  try {
    await waitFor(() => expect(rejects.rejectCommentHeld).toHaveBeenCalledTimes(2));
    expect(rejects.rejectCommentHeld.mock.calls[1]?.[1]).toEqual({
      blocks: [{ id: "block-1", token: "sha256:shown" }],
    });
    await waitFor(() =>
      expect(actionFailureShown()).toEqual({ message: refusal, retryable: false })
    );
  } finally {
    rejects.restore();
  }
});

test("a queued reject behind an answer with no tokens goes held to its press token", async () => {
  const refusal = 'document edit precondition failed: block "block-1" changed';
  const rejects = await twoRejectsInOneBlock(pendingSuggestion("S", "block-1"), async () => {
    throw new ApiError(409, { code: "PRECONDITION_FAILED", error: refusal });
  });
  try {
    await waitFor(() => expect(rejects.rejectCommentHeld).toHaveBeenCalledTimes(2));
    expect(rejects.rejectCommentHeld.mock.calls[1]?.[1]).toEqual({
      blocks: [{ id: "block-1", token: "sha256:shown" }],
    });
  } finally {
    rejects.restore();
  }
});

test("a press right after the reader's own reject lands holds the tokens that reject left", async () => {
  const user = userEvent.setup();
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld")
    .mockResolvedValueOnce(answerOfS("sha256:shown") as never)
    .mockResolvedValueOnce({} as never);
  const { listComments, unmount } = renderRejectButtons(bothInBlockOne);
  try {
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(listComments).toHaveBeenCalled());
    await user.click(screen.getByRole("button", { name: "Reject Q" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(2));
    expect(rejectCommentHeld.mock.calls[1]?.[1]).toEqual({
      blocks: [{ id: "block-1", token: "sha256:after-first" }],
    });
  } finally {
    unmount();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

test("a press right after the reader's own reject lands holds the document token that reject left", async () => {
  const user = userEvent.setup();
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld")
    .mockResolvedValueOnce(answerOfS("sha256:shown") as never)
    .mockResolvedValueOnce({} as never);
  const { listComments, unmount } = renderRejectButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(1));
    expect(rejectCommentHeld.mock.calls[0]?.[1]).toEqual({ document: shownDocument });
    await waitFor(() => expect(listComments).toHaveBeenCalled());
    await user.click(screen.getByRole("button", { name: "Reject F" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(2));
    expect(rejectCommentHeld.mock.calls[1]?.[1]).toEqual({ document: "sha256:document-after" });
  } finally {
    unmount();
    rejectCommentHeld.mockRestore();
    listComments.mockRestore();
  }
});

test("a reject pressed while its comment's row is missing sends nothing and says the document is still being read", async () => {
  const user = userEvent.setup();
  const rejectComment = spyOn(api, "rejectComment").mockResolvedValue({} as never);
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld").mockResolvedValue({} as never);
  const { listComments, unmount } = renderRejectButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Reject M" }));
    await waitFor(() =>
      expect(actionFailureShown()).toEqual({ message: DOCUMENT_STILL_READ, retryable: true })
    );
    expect(rejectComment).not.toHaveBeenCalled();
    expect(rejectCommentHeld).not.toHaveBeenCalled();
  } finally {
    unmount();
    rejectCommentHeld.mockRestore();
    rejectComment.mockRestore();
    listComments.mockRestore();
  }
});
function ResolvableThreads() {
  const { mutateItem, resolvedThreads, threads } = useMarginItems(
    { key: "CORE-1", kind: "issue" },
    "comments",
    artifact,
    new Map(),
    new Map(),
    undefined
  );
  return createElement(
    "div",
    null,
    createElement(
      "output",
      { "aria-label": "Threads" },
      JSON.stringify({
        open: threads.map((thread) => thread.key),
        resolved: resolvedThreads.map((thread) => thread.key),
      })
    ),
    createElement(
      "button",
      { onClick: () => mutateItem({ id: "A", kind: "resolve" }), type: "button" },
      "Resolve A"
    )
  );
}

function threadLists(): { open: string[]; resolved: string[] } {
  return JSON.parse(screen.getByLabelText("Threads").textContent ?? "");
}

test("a read of the comments asked while a resolve is out waits for its answer, and the margin shows what it reads then", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const commentsKey = issueMarginCommentsKey("CORE-1", artifact.id);
  const open = comment("A", "m-a", "2026-09-09T00:00:00Z");
  queryClient.setQueryData(["issue", "CORE-1"], {
    artifacts: [artifact],
    primary_artifact_id: artifact.id,
  });
  queryClient.setQueryData(["asks", "CORE-1"], []);
  queryClient.setQueryData(commentsKey, [open]);
  queryClient.setQueryData(["user-state"], {});
  const asked: string[] = [];
  const stopListening = queryClient.onAttempt((queryHash) => {
    if (queryHash === hashKey(commentsKey)) asked.push(queryHash);
  });
  const reads: ReturnType<typeof Promise.withResolvers<Comment[]>>[] = [];
  const listComments = spyOn(api, "listCommentThreads").mockImplementation(async () => {
    const read = Promise.withResolvers<Comment[]>();
    reads.push(read);
    return commentThreadPage(await read.promise);
  });
  const save = Promise.withResolvers<CommentWithTrees>();
  const resolveComment = spyOn(api, "resolveComment").mockReturnValue(save.promise);
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(QueryClientProvider, { client: queryClient }, createElement(ResolvableThreads))
    )
  );
  const resolved: CommentWithTrees = {
    ...open,
    resolved: true,
    resolved_at: "2026-09-09T00:01:00Z",
    resolved_by: { id: "alice", kind: "user" },
  };
  try {
    expect(threadLists()).toEqual({ open: ["A"], resolved: [] });
    await user.click(screen.getByRole("button", { name: "Resolve A" }));
    await waitFor(() => expect(resolveComment).toHaveBeenCalledWith("A", keyedAttempt));
    await waitFor(() => expect(threadLists()).toEqual({ open: [], resolved: ["A"] }));

    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: commentsKey });
    });
    await waitFor(() => expect(asked).toHaveLength(1));
    expect(listComments).not.toHaveBeenCalled();
    expect(threadLists()).toEqual({ open: [], resolved: ["A"] });

    await act(async () => {
      save.resolve(resolved);
    });
    await waitFor(() => expect(listComments).toHaveBeenCalledTimes(1));
    listComments.mockResolvedValue(commentThreadPage([resolved]));
    await act(async () => {
      reads[0]?.resolve([resolved]);
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<Comment[]>(commentsKey)).toEqual([resolved])
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(threadLists()).toEqual({ open: [], resolved: ["A"] });
  } finally {
    view.unmount();
    stopListening();
    listComments.mockRestore();
    resolveComment.mockRestore();
  }
});

function commentEvent(
  type: "comment.created" | "comment.resolved",
  payload: Comment,
  actor: string
): DispatchEvent {
  return {
    actor: { id: actor, kind: "user" },
    created_at: "2026-09-09T00:01:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload,
    seq: 1,
    type,
  } as DispatchEvent;
}

test("a comment somebody else writes while a resolve is out shows once the resolve's own event has come", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const commentsKey = issueMarginCommentsKey("CORE-1", artifact.id);
  const open = comment("A", "m-a", "2026-09-09T00:00:00Z");
  queryClient.setQueryData(["issue", "CORE-1"], {
    artifacts: [artifact],
    primary_artifact_id: artifact.id,
  });
  queryClient.setQueryData(["asks", "CORE-1"], []);
  queryClient.setQueryData(commentsKey, [open]);
  queryClient.setQueryData(["user-state"], {});
  const asked: string[] = [];
  const stopListening = queryClient.onAttempt((queryHash) => {
    if (queryHash === hashKey(commentsKey)) asked.push(queryHash);
  });
  const answers: ((comments: Comment[]) => void)[] = [];
  const listComments = spyOn(api, "listCommentThreads").mockImplementation(async () => {
    const read = Promise.withResolvers<Comment[]>();
    answers.push(read.resolve);
    return commentThreadPage(await read.promise);
  });
  const save = Promise.withResolvers<CommentWithTrees>();
  const resolveComment = spyOn(api, "resolveComment").mockReturnValue(save.promise);
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(QueryClientProvider, { client: queryClient }, createElement(ResolvableThreads))
    )
  );
  const resolved: CommentWithTrees = {
    ...open,
    resolved: true,
    resolved_at: "2026-09-09T00:01:00Z",
    resolved_by: { id: "alice", kind: "user" },
  };
  const bobs: Comment = {
    ...comment("B", "m-b", "2026-09-09T00:00:30Z"),
    author: { id: "bob", kind: "user" },
  };
  const elsewhere: Comment = { ...comment("C", "m-c", "2026-09-09T00:00:10Z"), resolved: true };
  try {
    expect(threadLists()).toEqual({ open: ["A"], resolved: [] });
    await user.click(screen.getByRole("button", { name: "Resolve A" }));
    await waitFor(() => expect(resolveComment).toHaveBeenCalledWith("A", keyedAttempt));
    await waitFor(() => expect(threadLists()).toEqual({ open: [], resolved: ["A"] }));

    await act(async () => {
      hearLiveEvent(queryClient, commentEvent("comment.created", bobs, "bob"), "alice");
      hearLiveEvent(queryClient, commentEvent("comment.resolved", elsewhere, "bob"), "alice");
      void queryClient.invalidateQueries({ queryKey: commentsKey });
    });
    await waitFor(() => expect(asked).toHaveLength(1));
    expect(listComments).not.toHaveBeenCalled();
    expect(threadLists()).toEqual({ open: [], resolved: ["A"] });

    await act(async () => {
      hearLiveEvent(queryClient, commentEvent("comment.resolved", resolved, "alice"), "alice");
      void queryClient.invalidateQueries({ queryKey: commentsKey });
    });
    await waitFor(() => expect(listComments).toHaveBeenCalledTimes(1));
    listComments.mockResolvedValue(commentThreadPage([resolved, bobs]));
    await act(async () => {
      answers[0]?.([resolved, bobs]);
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(queryClient.getQueryData<Comment[]>(commentsKey)).toEqual([resolved, bobs]);
    expect(threadLists()).toEqual({ open: ["B"], resolved: ["A"] });
    expect(queryClient.isMutating()).toBe(1);

    await act(async () => {
      save.resolve(resolved);
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  } finally {
    view.unmount();
    stopListening();
    listComments.mockRestore();
    resolveComment.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("an action the reader stopped says Retry makes it again, not that it failed", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const acceptComment = spyOn(api, "acceptComment").mockRejectedValue(
    new NetworkError("/api/v1/comments/A/accept", new TypeError("Failed to fetch"))
  );
  const { listComments, queryClient, unmount } = renderActionButtons();
  try {
    await user.click(screen.getByRole("button", { name: "Accept A" }));
    await stopTheLateWrite(queryClient);

    expect(actionFailureShown()).toEqual({
      message: stoppedWriteNote("this action", "saved", {
        method: "POST",
        stopped: new SendStoppedError(),
      }),
      retryable: true,
    });
  } finally {
    unmount();
    acceptComment.mockRestore();
    listComments.mockRestore();
    realClock();
  }
});

test("an action the reader stopped says nothing more once a new read shows the suggestion decided", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const acceptComment = spyOn(api, "acceptComment").mockRejectedValue(
    new NetworkError("/api/v1/comments/A/accept", new TypeError("Failed to fetch"))
  );
  const { listComments, queryClient, unmount } = renderActionButtons();
  const open: Comment = {
    ...comment("A", "m-a", "2026-09-09T00:00:00Z"),
    suggestion: { accepted: null, replace_with: "new words" },
  };
  const commentsKey = issueMarginCommentsKey("CORE-1", artifact.id);
  try {
    act(() => queryClient.setQueryData(commentsKey, [open]));
    listComments.mockResolvedValue(commentThreadPage([open]));
    await user.click(screen.getByRole("button", { name: "Accept A" }));
    await stopTheLateWrite(queryClient);
    expect(actionFailureShown()?.retryable).toBe(true);

    act(() =>
      queryClient.setQueryData(commentsKey, [
        { ...open, resolved: true, suggestion: { accepted: false, replace_with: "new words" } },
      ])
    );
    expect(actionFailureShown()).toBeNull();
  } finally {
    unmount();
    acceptComment.mockRestore();
    listComments.mockRestore();
    realClock();
  }
});

function decisionLink(fromBlock: string, to: string, document = "CORE-1/spec"): DecisionLink {
  return {
    changed_since_tie: false,
    created_at: "2026-10-01T00:00:00Z",
    created_version: 1,
    from_block: fromBlock,
    stale: false,
    to: graphNode({ block_id: to, id: `${document}#${to}`, kind: "block" }),
  };
}

function decisionOf(
  blockId: string,
  shaped: DecisionLink[],
  {
    document = "choices-md",
    replaced = false,
    unsure = false,
  }: { document?: string; replaced?: boolean; unsure?: boolean } = {}
): DecisionEntry {
  return {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: "2026-10-02T00:00:00Z",
    changed_version: 2,
    decided_by: { id: "session-1", kind: "session" },
    declined: false,
    declined_note: null,
    document: {
      artifact_id: `${document}-id`,
      block: `CORE-1/${document}#${blockId}`,
      block_id: blockId,
      ref: `dispatch://CORE-1/artifact/${document}`,
    },
    from_ask: [],
    kept: null,
    kept_by: null,
    kept_text_sum: null,
    kind: "agent",
    multiple: null,
    node: { id: `CORE-1/${document}#${blockId}`, kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: `dispatch://CORE-1/artifact/${document}#b-${blockId}`,
    replaced,
    resolution: null,
    selected: null,
    shaped,
    text: `:::decision{#${blockId}}\nWe decided.\n:::\n`,
    text_sha256: `sum-${blockId}`,
    uncertainty: unsure ? "high" : null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: true,
  };
}

const issueDecisions: IssueDecisions = {
  decisions: [],
  document: null,
  entries: [
    decisionOf("d-1", [
      decisionLink("d-1", "p-a"),
      decisionLink("d-1", "p-b"),
      decisionLink("d-1", "n-1", "CORE-1/notes-md"),
    ]),
    decisionOf("d-2", [decisionLink("d-2", "p-b")], { unsure: true }),
    decisionOf("d-2", [decisionLink("d-2", "p-b")], { document: "notes-md" }),
    decisionOf("d-3", [decisionLink("d-3", "p-a")], { replaced: true }),
    decisionOf("d-4", [decisionLink("d-4", "p-c")]),
  ],
  open_questions: [],
};

function askOf(id: string, state: string, to: string, declined = false): DecisionEntry {
  const answered = state === "answered";
  return {
    ...decisionOf(id, [decisionLink(id, to)]),
    answer: answered ? "Yes." : null,
    answer_state: state,
    answered_at: answered ? "2026-10-02T00:00:00Z" : null,
    answered_by: answered ? "bob" : null,
    declined,
    declined_note: declined ? "Not mine to choose." : null,
    kind: declined ? "declined" : "person",
    node: { id, kind: "ask" },
    question: `Question ${id}?`,
    ref: `dispatch://CORE-1/ask/${id}`,
    selected: answered ? [] : null,
    waiting_review: false,
  };
}

test("an open and a declined ask are no decision beside the spec, and an answered one is", async () => {
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
    ...issueDecisions,
    entries: [
      askOf("open-ask", "open", "p-a"),
      askOf("declined-ask", "resolved", "p-b", true),
      askOf("answered-ask", "answered", "p-a"),
    ],
  });
  const view = renderDecisionItems(artifact);
  try {
    await waitFor(() =>
      expect(JSON.parse(screen.getByLabelText("Margin decisions").textContent ?? "")).toEqual({
        decisions: [["p-a", "answered-ask", false, "choices-md-id"]],
        items: ["decision:answered-ask:CORE-1/spec#p-a"],
      })
    );
  } finally {
    view.unmount();
    getIssueDecisions.mockRestore();
  }
});

function DecisionItems({ document, issue }: { document: Artifact; issue?: DecisionDocuments }) {
  const { decisions, items } = useMarginItems(
    { key: "CORE-1", kind: "issue" },
    "comments",
    document,
    new Map(),
    new Map([
      ["p-b", { pos: 4, top: 40 }],
      ["p-a", { pos: 12, top: 72 }],
    ]),
    undefined,
    { documentShown: true, issue }
  );
  return createElement(
    "output",
    { "aria-label": "Margin decisions" },
    JSON.stringify({
      decisions: decisions.map((item) => [
        item.blockId,
        item.decision.node.id,
        item.decision.uncertainty === "high",
        item.documentId ?? null,
      ]),
      items: items.map(marginItemId),
    })
  );
}

function renderDecisionItems(document: Artifact, issue?: DecisionDocuments) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(issueMarginCommentsKey("CORE-1", document.id), []);
  queryClient.setQueryData(["asks", "CORE-1"], []);
  queryClient.setQueryData(["asks", "CORE-1", "document", document.id, "include-open"], []);
  queryClient.setQueryData(["user-state"], {});
  return render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(DecisionItems, { document, issue })
      )
    )
  );
}

test("each decision is a margin item beside every spec block it links, in the spec's order", async () => {
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue(issueDecisions);
  const view = renderDecisionItems(artifact);
  try {
    await waitFor(() =>
      expect(JSON.parse(screen.getByLabelText("Margin decisions").textContent ?? "")).toEqual({
        decisions: [
          ["p-b", "CORE-1/choices-md#d-1", false, "choices-md-id"],
          ["p-b", "CORE-1/choices-md#d-2", true, "choices-md-id"],
          ["p-b", "CORE-1/notes-md#d-2", false, "notes-md-id"],
          ["p-a", "CORE-1/choices-md#d-1", false, "choices-md-id"],
          ["p-c", "CORE-1/choices-md#d-4", false, "choices-md-id"],
        ],
        items: [
          "decision:CORE-1/choices-md#d-1:CORE-1/spec#p-b",
          "decision:CORE-1/choices-md#d-2:CORE-1/spec#p-b",
          "decision:CORE-1/notes-md#d-2:CORE-1/spec#p-b",
          "decision:CORE-1/choices-md#d-1:CORE-1/spec#p-a",
          "decision:CORE-1/choices-md#d-4:CORE-1/spec#p-c",
        ],
      })
    );
    expect(getIssueDecisions).toHaveBeenCalledWith("CORE-1", "spec-marks");
  } finally {
    view.unmount();
    getIssueDecisions.mockRestore();
  }
});

test("an issue document that is not its spec reads no decisions and shows none", async () => {
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue(issueDecisions);
  const view = renderDecisionItems({ ...artifact, id: "notes", primary: false, slug: "notes" });
  try {
    await waitFor(() =>
      expect(JSON.parse(screen.getByLabelText("Margin decisions").textContent ?? "")).toEqual({
        decisions: [],
        items: [],
      })
    );
    expect(getIssueDecisions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssueDecisions.mockRestore();
  }
});
