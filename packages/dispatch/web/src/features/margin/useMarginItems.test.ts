import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { AcceptSuggestionResponse } from "@legion/contracts";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { realClock } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { artifactBlocksQuery, liveTextQueryOptions } from "../../api/queries";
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
import type { DecisionsRead } from "../issue/decision-entries";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { DOCUMENT_STILL_READ } from "./useCommentActionQueue";
import {
  anchoredThreadComments,
  fetchPinnedEvents,
  type MarginOwner,
  type MarkPlacement,
  marginItemId,
  useMarginItems,
} from "./useMarginItems";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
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

test("pinned lookup chunks 51 ids and combines results by sequence", async () => {
  const ids = Array.from({ length: 51 }, (_, index) => String(index + 1));
  const requests: string[][] = [];

  const events = await fetchPinnedEvents(
    async (_issueKey, options) => {
      // The route takes the ids as one comma-joined value, which the batching splits back.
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

/** The artifact's asks, which every document margin reads and none of these tests places: the
 *  document test below answers the same route with asks of its own. */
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

/** A standalone document's margin over `comments`, none of them placed. */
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

// The server writes RFC 3339 and drops trailing fractional zeros, so two times in one second are
// strings of different widths: as text `…01.12Z` sorts after `…01.123456Z`, the later time.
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

/**
 * The margin's open asks, by id in the order its "Needs you" cards are drawn, for `owner` whose own
 * ask list answers `asks` and whose comment list answers `comments`. The Inbox read is spied
 * through, so a call to it reaches the network, which fails the row, and is counted besides.
 */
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
      ? spyOn(api, "listComments").mockResolvedValue(comments)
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

// The Inbox's order within one issue, whose resolved priority all three share: the person's turn
// first, then the newest activity, the thread's newest reply or else the asking. The issue's own
// list is in the order they were asked, which is not it.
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

// A document's own ask list carries no newest reply, but its comment list holds the replies to its
// asks, from which the margin takes each ask's newest reply, as the Inbox's order reads it.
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
  const { mutateItem, pendingActionIds, actionFailure } = useMarginItems(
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
  queryClient.setQueryData(["comments", "CORE-1"], []);
  queryClient.setQueryData(["user-state"], {});
  // Each write refetches the issue's comments, which the seeded cache holds none of: the
  // refetch answers the same empty set, so no optimistic update is dropped.
  const listComments = spyOn(api, "listComments").mockResolvedValue([]);
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/spec"] },
      createElement(QueryClientProvider, { client: queryClient }, createElement(ActionButtons))
    )
  );
  return { listComments, queryClient, unmount: view.unmount };
}

/** One held `acceptComment` call: the test settles it when it chooses. The accept route answers
 *  the comment and whether the suggestion it carried was lost (`AcceptSuggestionResponse`). */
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
    // A second press of the same button before its answer is one request, not two.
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

    // The queue is gone, not stuck: the next click goes straight out.
    await user.click(screen.getByRole("button", { name: "Accept C" }));
    await waitFor(() => expect(acceptComment).toHaveBeenCalledTimes(2));
    expect(acceptComment).toHaveBeenLastCalledWith("C", keyedAttempt);
  } finally {
    unmount();
    acceptComment.mockRestore();
    listComments.mockRestore();
  }
});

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
      ([filters]) => JSON.stringify(filters?.queryKey) === JSON.stringify(["comments", "CORE-1"])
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
    // A's success asked for a refetch; B's optimistic update cancelled it.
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

// A failed action says what failed. A refusal of what an accept would write carries the API's own
// reason and offers no Retry, since the same request is refused every time; any other answer from
// the API shows its reason and can be retried; a failure with no answer keeps the generic line. A
// 5xx is no answer at all: the action is tried again under its key, and nothing shows as failed.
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

/** The issue's margin with a Reject on each of three pending suggestions of the spec: S and Q,
 *  whose anchors name the block `block-1`, and F, whose anchor names no block (a suggestion
 *  across blocks); and on M, a comment the comments read holds no row of. `placements` is where
 *  the editor drew their marks (`markPlacements`). */
function RejectButtons({ placements }: { placements: ReadonlyMap<string, MarkPlacement> }) {
  const { actionFailure, mutateItem } = useMarginItems(
    { key: "CORE-1", kind: "issue" },
    "comments",
    artifact,
    placements,
    new Map(),
    undefined
  );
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

/** A pending suggestion of the spec whose anchor names `blockId`. */
function pendingSuggestion(id: string, blockId: string | null): Comment {
  const row = comment(id, `mark-${id}`, "2026-09-09T00:00:00Z");
  return {
    ...row,
    anchor: row.anchor === null ? null : { ...row.anchor, block_id: blockId },
    suggestion: { accepted: null, replace_with: "red" },
  };
}

/** A block of the spec as its blocks read answers it, at `token`. */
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

/** The spec's blocks as the document's own view read them, each at the token it showed:
 *  `block-2` is an empty paragraph between `block-1` and `block-3`. */
const shownBlocks = [
  specBlock("block-1", "sha256:shown"),
  specBlock("block-2", "sha256:second"),
  specBlock("block-3", "sha256:third"),
];

/** The whole spec's token, as the document's own view read it when it drew the margin. */
const shownDocument = "sha256:document";

/** The editor's placements where it draws F's mark from `block-1` to `block-3`, across the empty
 *  paragraph between them. */
const acrossThreeBlocks: ReadonlyMap<string, MarkPlacement> = new Map([
  ["mark-F", { blocks: ["block-1", "block-2", "block-3"], pos: 1, top: 0 }],
]);

/** The editor's placements where it draws S's and Q's marks, both in `block-1`. */
const bothInBlockOne: ReadonlyMap<string, MarkPlacement> = new Map([
  ["mark-S", { blocks: ["block-1"], pos: 1, top: 0 }],
  ["mark-Q", { blocks: ["block-1"], pos: 3, top: 0 }],
]);

/** The editor's placements where it draws F's mark across `block-1` and `block-2` alone, as an
 *  editor whose tree is behind a split would. */
const acrossTwoBlocks: ReadonlyMap<string, MarkPlacement> = new Map([
  ["mark-F", { blocks: ["block-1", "block-2"], pos: 1, top: 0 }],
]);

/** The margin over the spec's reads as its document view keeps them; with `documentRead` false,
 *  before the view's text read has answered. */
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
  queryClient.setQueryData(["comments", "CORE-1"], comments);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(artifactBlocksQuery(artifact.id).queryKey, shownBlocks);
  if (documentRead) {
    queryClient.setQueryData(liveTextQueryOptions(artifact.id).queryKey, {
      token: shownDocument,
    } as never);
  }
  const listComments = spyOn(api, "listComments").mockResolvedValue(comments);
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

// A suggestion across blocks, whose anchor names none, is held to every block the editor names
// from its mark (`MarkPlacement.blocks`), the empty paragraph between its runs among them, each at
// its cached blocks-read token. Control: useMarginItems passing the anchor without the
// placement's blocks leaves the queue no block to name, so it holds the reject to the document's
// token, and the row fails at its toEqual.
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

// A suggestion whose mark the editor has not drawn is held to the whole document's token, from
// the text read the view made when it drew the margin, and never to its anchor's block: that id
// is fixed when the comment is made, and after a split it names a block the suggestion no longer
// stands in. Control: heldPrecondition falling back to `[anchor.block_id]` holds Q, the one
// suggestion no other row rejects without its mark drawn, to `block-1`, and the row fails at its
// toEqual.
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

// A press before the view's text read has answered sends nothing: the press never reads, since a
// read made then would take in a change made after the reader saw the suggestion. It says the
// document is still being read, with a Retry, which holds the reject to the read once it has
// answered. Control: the press fetching the text read where none is cached sends the reject at
// once, and the row fails at its wait for the still-being-read failure.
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

// A reject Dispatch refused because the document it was held to changed after the view read it
// shows Dispatch's reason as every refused action does, with no Retry, since a Retry sends the
// token just refused. Control: PRECONDITION_FAILED left out of the queue's `permanentRefusals`
// fails at the `retryable: false` expectation.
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

// A reject Dispatch refused because the blocks it was held to no longer cover the suggestion - its
// editor named two blocks where the suggestion spans three - shows the reason with no Retry, which
// would send the same blocks again. Control:
// INVALID_PRECONDITION left out of the queue's `permanentRefusals` fails at the `retryable: false`
// expectation.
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

// After a reject Dispatch refused because the document it was held to changed, the queue fetches
// the text read again though no view here watches it, so the view shows, and the reader's next
// press holds, the document as it stands now and not the token just refused. Control: the
// queue's onError without its `readHeldAgain` fails at the wait for the text to be read again,
// since nothing reads it and the next press would send the refused token.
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

/** What S's held reject answers of its write: `block-1` from `before` to `sha256:after-first`,
 *  and the document from the view's token to `sha256:document-after`. */
function answerOfS(before: string) {
  return {
    ...pendingSuggestion("S", "block-1"),
    tokens: {
      blocks: [{ after: "sha256:after-first", before, id: "block-1" }],
      document: { after: "sha256:document-after", before: shownDocument },
    },
  };
}

/** Presses Reject on S and then on Q, both drawn in `block-1`, while S's reject is still out, and
 *  lets S's land with `answer`: Q's, held at its press to `block-1` at `sha256:shown`, waits
 *  behind it. `second` is how Dispatch answers Q's. */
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

// Two of the reader's own rejects in one block both land: S's write moves `block-1` from the token
// Q was held to at its press to `sha256:after-first`, and Q, which waited behind it, is rebased on
// S's answer and sent held to that. Control: the queue starting Q with its press-time precondition
// unrebased sends `sha256:shown`, which Dispatch would refuse, and the row fails at its toEqual.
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

// Another person changed `block-1` while Q waited behind S, before S's write: S's answer names a
// `before` that is not Q's press token, so Q keeps that token, is sent held to it, and Dispatch
// refuses it 409, shown with no Retry; Q never undoes the other person's change. Control: the
// queue rebasing Q's every token whatever S's `before` sends `sha256:after-first`, and the row
// fails at its precondition expectation.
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

// A Dispatch older than `tokens` answers S with none: Q goes held to its press token and is never
// read again, so it is refused, which is safe, rather than rebased on a read that could take in
// another person's change. Control: the queue reading Q's blocks again at staleTime 0 before it
// starts sends `sha256:read-again`, and the row fails at its precondition expectation.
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

// A press made right after the reader's own reject lands, not queued behind it, holds the tokens
// that reject left: the queue rebases the view's cached blocks read on S's answer, so Q is not
// refused for the reader's own action. Control: the queue leaving the cached reads unrebased
// (`rebaseCachedReads` not called) sends `sha256:shown`, and the row fails at its toEqual.
test("a press right after the reader's own reject lands holds the tokens that reject left", async () => {
  const user = userEvent.setup();
  const rejectCommentHeld = spyOn(api, "rejectCommentHeld")
    .mockResolvedValueOnce(answerOfS("sha256:shown") as never)
    .mockResolvedValueOnce({} as never);
  const { listComments, unmount } = renderRejectButtons(bothInBlockOne);
  try {
    await user.click(screen.getByRole("button", { name: "Reject S" }));
    await waitFor(() => expect(rejectCommentHeld).toHaveBeenCalledTimes(1));
    // S has settled once its success has read the comments again, which the margin asks then.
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

// A press made right after the reader's own reject lands, where the view holds the suggestion to
// the whole document, holds the document token that reject left: the queue rebases the view's
// cached text read on S's answer as it does the blocks read, so F is not refused for the reader's
// own action. Control: the queue leaving the cached text read unrebased sends the token S was held
// to, and the row fails at its toEqual.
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
    // S has settled once its success has read the comments again, which the margin asks then.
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

// A reject pressed while the comments read holds no row of its comment sends nothing: the view
// cannot tell whether the suggestion is tied to text, so it neither holds it nor sends it unheld.
// It says the document is still being read, with a Retry. Control: useMarginItems taking a
// missing row as an unanchored suggestion (`anchor ?? null`) sends the reject unheld to
// `rejectComment`, and the row fails at its expectation that nothing was sent.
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

/** The issue's margin as it lists its threads, open and resolved, with a Resolve on thread A. */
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

// A refresh of the issue's comments asked while a resolve was out could reach Dispatch before the
// resolve did, and its answer put the thread back among the open ones under the reader's press.
// The read waits for the resolve's answer and is asked once it is in, so the margin shows what
// Dispatch holds after the resolve.
test("a read of the comments asked while a resolve is out waits for its answer, and the margin shows what it reads then", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const commentsKey = ["comments", "CORE-1"];
  const open = comment("A", "m-a", "2026-09-09T00:00:00Z");
  queryClient.setQueryData(["issue", "CORE-1"], {
    artifacts: [artifact],
    primary_artifact_id: artifact.id,
  });
  queryClient.setQueryData(["asks", "CORE-1"], []);
  queryClient.setQueryData(commentsKey, [open]);
  queryClient.setQueryData(["user-state"], {});
  // Each read of the comments, listed as it calls its function: a read the resolve holds is
  // listed before it waits, and one that is not held has asked by then.
  const asked: string[] = [];
  const stopListening = queryClient.onAttempt((queryHash) => {
    if (queryHash === hashKey(commentsKey)) asked.push(queryHash);
  });
  const reads: ReturnType<typeof Promise.withResolvers<Comment[]>>[] = [];
  const listComments = spyOn(api, "listComments").mockImplementation(() => {
    const read = Promise.withResolvers<Comment[]>();
    reads.push(read);
    return read.promise;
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
  // What Dispatch holds once it took the resolve.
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
    // The refresh is asked, and waits: the comments are not read while the resolve is out.
    await waitFor(() => expect(asked).toHaveLength(1));
    expect(listComments).not.toHaveBeenCalled();
    expect(threadLists()).toEqual({ open: [], resolved: ["A"] });

    await act(async () => {
      save.resolve(resolved);
    });
    await waitFor(() => expect(listComments).toHaveBeenCalledTimes(1));
    listComments.mockResolvedValue([resolved]);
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

/** A comment event of `type` on CORE-1 the live feed delivers, written by `actor`. */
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

// Dispatch publishes a resolve's `comment.resolved` once it has taken it, so a read of the
// comments asked after it answers the resolve. The hold ends on that event though the resolve's
// answer is still out, and a comment somebody else wrote meanwhile shows then rather than wait for
// an answer that may be late. Another comment's resolve, and that other person's own comment
// event, are not this resolve's and leave the hold.
test("a comment somebody else writes while a resolve is out shows once the resolve's own event has come", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const commentsKey = ["comments", "CORE-1"];
  const open = comment("A", "m-a", "2026-09-09T00:00:00Z");
  queryClient.setQueryData(["issue", "CORE-1"], {
    artifacts: [artifact],
    primary_artifact_id: artifact.id,
  });
  queryClient.setQueryData(["asks", "CORE-1"], []);
  queryClient.setQueryData(commentsKey, [open]);
  queryClient.setQueryData(["user-state"], {});
  // Each read of the comments, listed as it calls its function: a read the resolve holds is
  // listed before it waits, and one that is not held has asked by then.
  const asked: string[] = [];
  const stopListening = queryClient.onAttempt((queryHash) => {
    if (queryHash === hashKey(commentsKey)) asked.push(queryHash);
  });
  // Each read's answer, given as the row says.
  const answers: ((comments: Comment[]) => void)[] = [];
  const listComments = spyOn(api, "listComments").mockImplementation(() => {
    const read = Promise.withResolvers<Comment[]>();
    answers.push(read.resolve);
    return read.promise;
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
  // What Dispatch holds once it took the resolve: A resolved, and bob's new thread B beside it.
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
    // Neither event is the resolve's: the refresh is asked, and waits.
    await waitFor(() => expect(asked).toHaveLength(1));
    expect(listComments).not.toHaveBeenCalled();
    expect(threadLists()).toEqual({ open: [], resolved: ["A"] });

    await act(async () => {
      hearLiveEvent(queryClient, commentEvent("comment.resolved", resolved, "alice"), "alice");
      void queryClient.invalidateQueries({ queryKey: commentsKey });
    });
    // The resolve's answer is still out, and the refresh reads what Dispatch holds.
    await waitFor(() => expect(listComments).toHaveBeenCalledTimes(1));
    listComments.mockResolvedValue([resolved, bobs]);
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

// An action the reader stopped may have been saved, so the card does not say it failed: its Retry
// makes that action again under its key (`retryItem`), and the card says what that does.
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

/** An agent's decision of `document` under block `blockId`, an entry of the Decisions read. */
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
    // One decision that shaped two spec blocks, and a block of another document beside the spec.
    decisionOf("d-1", [
      decisionLink("d-1", "p-a"),
      decisionLink("d-1", "p-b"),
      decisionLink("d-1", "n-1", "CORE-1/notes-md"),
    ]),
    decisionOf("d-2", [decisionLink("d-2", "p-b")], { unsure: true }),
    // A decision of another document under the same block id: an item of its own.
    decisionOf("d-2", [decisionLink("d-2", "p-b")], { document: "notes-md" }),
    // A replaced decision shaped nothing the spec says now.
    decisionOf("d-3", [decisionLink("d-3", "p-a")], { replaced: true }),
    // A spec block the document has not placed yet: after every placed one.
    decisionOf("d-4", [decisionLink("d-4", "p-c")]),
  ],
  open_questions: [],
};

/** An ask of the spec in answer state `state` that shaped the spec block `to`: an entry of the
 *  Decisions read held by the ask's own node, declined where `declined` says so. */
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
  queryClient.setQueryData(["comments", "CORE-1"], []);
  queryClient.setQueryData(["asks", "CORE-1"], []);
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
    expect(getIssueDecisions).toHaveBeenCalledWith("CORE-1");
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

// A server of the release before answers the Decisions read with no `entries`: its decisions are
// the sections of the issue's decisions document, an agent's or, where a section cites an ask, a
// person's, each with the links it shaped. During a roll a page of this build can reach one, and
// the margin still draws each beside the spec blocks it links, as it draws an entry. Such an entry
// names no document, so its card's text resolves against the issue's document its address names,
// found among the documents the issue read lists, as every other view finds it.
test("a Decisions read of the release before, with no entries, still draws its decisions beside the spec", async () => {
  const section = (
    block: string,
    to: string,
    kind: string,
    { replaced = false, unsure = false } = {}
  ) => ({
    asks: kind === "person" ? ["ask-1"] : [],
    block_id: block,
    changed_at: "2026-10-02T00:00:00Z",
    changed_version: 2,
    heading: `Decision ${block}`,
    kept: null,
    kind,
    links: [decisionLink(block, to)],
    ref: `dispatch://CORE-1/artifact/decisions-md#b-${block}`,
    replaced,
    text: `## Decision ${block}\n\nWe decided.`,
    text_sha256: `sum-${block}`,
    unsure,
    waiting_review: kind === "agent" && !replaced,
  });
  const before: DecisionsRead = {
    decisions: [
      section("h-agent", "p-a", "agent"),
      section("h-person", "p-b", "person", { unsure: true }),
      section("h-replaced", "p-a", "agent", { replaced: true }),
    ],
    document: "dispatch://CORE-1/artifact/decisions-md",
    open_questions: [],
  };
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue(
    before as IssueDecisions
  );
  const view = renderDecisionItems(artifact, {
    artifacts: [artifact, { id: "decisions-md-id", slug: "decisions-md" }],
    key: "CORE-1",
    primary_artifact_id: artifact.id,
  });
  try {
    const agent = "dispatch://CORE-1/artifact/decisions-md#b-h-agent";
    const person = "dispatch://CORE-1/artifact/decisions-md#b-h-person";
    await waitFor(() =>
      expect(JSON.parse(screen.getByLabelText("Margin decisions").textContent ?? "")).toEqual({
        decisions: [
          ["p-b", person, true, "decisions-md-id"],
          ["p-a", agent, false, "decisions-md-id"],
        ],
        items: [`decision:${person}:CORE-1/spec#p-b`, `decision:${agent}:CORE-1/spec#p-a`],
      })
    );
  } finally {
    view.unmount();
    getIssueDecisions.mockRestore();
  }
});
