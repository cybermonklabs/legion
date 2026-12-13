import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import {
  focusManager,
  QueryClient,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
  type QueryObserverOptions,
} from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { correction, correctionFeed, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { displayTree } from "../../__tests__/display-trees";
import { graphNode, graphNodeFields } from "../../__tests__/graph-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { seedChunk, stateRow } from "../../__tests__/registry-states";
import { plannerAgent } from "../../__tests__/search-fixture";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { artifactAtAddress } from "../../api/issue-cache";
import { issueBriefQuery, issueQuery, whoAmIQuery } from "../../api/queries";
import { queryRetry } from "../../api/query-client";
import type {
  Agent,
  AgentStateRow,
  GraphReferences,
  IssueDetails,
  IssueReferenceSummary,
} from "../../api/types";
import { MarginSlotProvider } from "../issue-page/margin-slot";
import { briefIssue } from "../issue-page/view-reads-fixtures";
import { refocus } from "../issue-page/window-focus-fixture";
import {
  comment as commentFixture,
  issue as marginIssue,
  specArtifact,
} from "../margin/margin-fixture";
import { agentsQuery, namesValues } from "./agent-registry";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  blockQuery,
  documentSummaryQuery,
  issueSummaryQuery,
  messageQuery,
  prefetchReference,
  questionsQuery,
  useReferenceLabel,
  useReferenceTarget,
  watchPicturePath,
} from "./reference-target";
import { RecordIssue } from "./role-holders";
import type { DispatchReferenceRoute } from "./routes";
import { useTextReferences } from "./useTextReferences";

// A block reference's title is the plain words of the tree its graph read carries, which the
// fixtures below build with the shared engine.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};

afterEach(() => {
  restore();
  focusManager.setFocused(undefined);
});

/** Every api read a reference can make, spied so a test sees which ran and none reaches the
 *  network. */
function spyReads() {
  const summary: IssueReferenceSummary = {
    documents: [
      {
        id: "doc-1",
        kind: "doc",
        latest_version: 2,
        name: "design.md",
        primary: true,
        slug: "design",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Design decision",
  };
  const spies = {
    getArtifactText: spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "Live",
      token: "sha256:live",
      version: null,
      unsettled: true,
    }),
    getArtifactVersion: spyOn(api, "getArtifactVersion").mockResolvedValue({} as never),
    getAsk: spyOn(api, "getAsk").mockResolvedValue({} as never),
    getComment: spyOn(api, "getComment").mockResolvedValue({} as never),
    // Only what the hover warm-up reads: the primary spec among the issue's artifacts.
    getIssue: spyOn(api, "getIssue").mockResolvedValue({
      artifacts: [{ id: "spec-1", kind: "doc" }],
      key: "CORE-1",
      primary_artifact_id: "spec-1",
    } as never),
    getIssueSummary: spyOn(api, "getIssueSummary").mockResolvedValue(summary),
    getMessage: spyOn(api, "getMessage").mockResolvedValue({} as never),
    getProjectArtifact: spyOn(api, "getProjectArtifact").mockResolvedValue({} as never),
    getProjectDocumentSummary: spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
      id: "doc-9",
      kind: "doc",
      latest_version: 4,
      name: "Runbook.md",
      project: "CORE",
      slug: "runbook-md",
    }),
    getReferences: spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: { id: "CORE-1/spec#intro", kind: "block" },
    } as never),
    // The names read of a document the issue's summary leaves out, which asks whether a delete
    // marked it: nothing answers to any address here, so each is gone.
    getReferenceTargets: spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
      targets: refs.map((ref) => ({ gone: true, kind: "artifact", name: "", ref })),
    })),
  };
  restore = () => {
    for (const spy of Object.values(spies)) {
      spy.mockRestore();
    }
  };
  return spies;
}

/** Waits until the client holds exactly `expected`, the keys of every prefetch started, loaded. */
async function expectKeys(queryClient: QueryClient, expected: unknown[][]): Promise<void> {
  await waitFor(() =>
    expect(
      queryClient
        .getQueryCache()
        .getAll()
        .filter((query) => query.state.status === "success")
        .map((query) => [...query.queryKey])
    ).toEqual(expected)
  );
}

test("summary reads are fetched again by events, never by age", () => {
  for (const options of [issueSummaryQuery("CORE-1"), documentSummaryQuery("CORE", "runbook")]) {
    expect(options.staleTime).toBe(Number.POSITIVE_INFINITY);
  }
  expect([...issueSummaryQuery("CORE-1").queryKey]).toEqual(["issue-summary", "CORE-1"]);
  expect([...documentSummaryQuery("CORE", "runbook").queryKey]).toEqual([
    "doc-summary",
    "CORE",
    "runbook",
  ]);
});

/**
 * Observes `options` as a mounted reference does, with `read` failing its first call: the failed
 * read is fetched again on focus, a healthy one is not, and a refresh that fails over the data it
 * held (an event's, which fetches the query directly) is fetched again on the next focus.
 */
async function expectFocusRecoversFailedRead<TData, TKey extends QueryKey>(
  options: QueryObserverOptions<TData, Error, TData, TData, TKey>,
  read: { mock: { calls: unknown[] }; mockRejectedValueOnce: (error: Error) => unknown }
): Promise<void> {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.mount();
  read.mockRejectedValueOnce(new Error("503 Service Unavailable"));
  const observer = new QueryObserver(queryClient, options);
  const unsubscribe = observer.subscribe(() => {});
  try {
    await waitFor(() => expect(observer.getCurrentResult().status).toBe("error"));
    expect(read.mock.calls).toHaveLength(1);

    await refocus(queryClient);
    await waitFor(() => expect(observer.getCurrentResult().status).toBe("success"));
    expect(read.mock.calls).toHaveLength(2);

    await refocus(queryClient);
    expect(read.mock.calls).toHaveLength(2);

    read.mockRejectedValueOnce(new Error("503 Service Unavailable"));
    await queryClient
      .getQueryCache()
      .find({ exact: true, queryKey: options.queryKey })
      ?.fetch()
      .catch(() => undefined);
    await waitFor(() => expect(observer.getCurrentResult().status).toBe("error"));
    expect(read.mock.calls).toHaveLength(3);
    await refocus(queryClient);
    await waitFor(() => expect(observer.getCurrentResult().status).toBe("success"));
    expect(read.mock.calls).toHaveLength(4);
  } finally {
    unsubscribe();
    queryClient.unmount();
  }
}

test("a summary or block read that failed is fetched again when the window regains focus, and a healthy one is not", async () => {
  const reads = spyReads();
  await expectFocusRecoversFailedRead(issueSummaryQuery("CORE-1"), reads.getIssueSummary);
  await expectFocusRecoversFailedRead(
    documentSummaryQuery("CORE", "runbook-md"),
    reads.getProjectDocumentSummary
  );
  await expectFocusRecoversFailedRead(
    blockQuery("dispatch://CORE-1/spec#intro"),
    reads.getReferences
  );
});

// A target Dispatch answers does not exist is an answer, drawn as the words its writer wrote, so
// its 404 is asked once a page: the first reference that mounts asks it, with the tries the
// dashboard's retry rule allows, and a second and a third reference to it - another mention,
// the same body drawn again - read the answer that is there rather than ask again
// (`REFERENCE_READ`). An event that invalidates the read still asks once more.
test("a target Dispatch answers does not exist is asked once, however many references to it mount", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no issue CORE-404" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const route = { key: "CORE-404", kind: "issue" } as const;
  const { queryKey } = issueSummaryQuery("CORE-404");
  // The tries of one read: the request and the two retries `queryRetry` allows a 404.
  const oneRun = 3;
  const first = renderTarget(queryClient, route);
  const mounted = [first];
  try {
    await waitFor(() => expect(first.result.current.missing).toBe(true));
    expect(getIssueSummary).toHaveBeenCalledTimes(oneRun);

    // A mount that asks starts its read as it subscribes, inside the render's own `act`, so the
    // read stands idle after one that asks nothing.
    for (const _ of [2, 3]) {
      const later = renderTarget(queryClient, route);
      mounted.push(later);
      expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
      expect(later.result.current.missing).toBe(true);
      expect(getIssueSummary).toHaveBeenCalledTimes(oneRun);
    }

    await act(() => queryClient.invalidateQueries({ queryKey }));
    expect(getIssueSummary).toHaveBeenCalledTimes(2 * oneRun);
  } finally {
    for (const hook of mounted) hook.unmount();
    getIssueSummary.mockRestore();
  }
});

// A target that was read and has since gone - an event invalidated its read while nothing drew
// it, and Dispatch then answered it does not exist - is held to the same answer: the failed
// fetch leaves the old data marked stale, which TanStack asks again on every mount
// (`refetchOnMount`), and `REFERENCE_READ` asks it once.
test("a target that has gone since it was read is asked once, however many references to it mount", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Fix the thing",
  });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const route = { key: "CORE-1", kind: "issue" } as const;
  const { queryKey } = issueSummaryQuery("CORE-1");
  // The tries of one read that answers 404: the request and the two retries `queryRetry` allows.
  const oneRun = 3;
  const first = renderTarget(queryClient, route);
  const mounted = [first];
  try {
    await waitFor(() => expect(first.result.current.title).toBe("Fix the thing"));
    // Nothing draws the target when the event arrives.
    mounted.pop()?.unmount();
    await act(() => queryClient.invalidateQueries({ queryKey }));
    expect(getIssueSummary).toHaveBeenCalledTimes(1);

    getIssueSummary.mockRejectedValue(
      new ApiError(404, { code: "NOT_FOUND", error: "no issue CORE-1" })
    );
    const second = renderTarget(queryClient, route);
    mounted.push(second);
    await waitFor(() => expect(second.result.current.missing).toBe(true));
    expect(getIssueSummary).toHaveBeenCalledTimes(1 + oneRun);

    // A mount that asks starts its read as it subscribes, inside the render's own `act`, so the
    // read stands idle after one that asks nothing.
    const third = renderTarget(queryClient, route);
    mounted.push(third);
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
    expect(third.result.current.missing).toBe(true);
    expect(getIssueSummary).toHaveBeenCalledTimes(1 + oneRun);
  } finally {
    for (const hook of mounted) hook.unmount();
    getIssueSummary.mockRestore();
  }
});

// A failure that can pass - a 503, a dropped connection - is no answer: the next reference to
// that target that mounts asks it again, within the retry rule, and names the target once
// Dispatch can answer.
test("a read that failed in a way that can pass is asked again when a reference to it next mounts", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "try again" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const route = { key: "CORE-1", kind: "issue" } as const;
  // The tries of one read: the request and the two retries `queryRetry` allows a 503.
  const oneRun = 3;
  const first = renderTarget(queryClient, route);
  const mounted = [first];
  try {
    await waitFor(() =>
      expect(queryClient.getQueryState(issueSummaryQuery("CORE-1").queryKey)?.status).toBe("error")
    );
    expect(getIssueSummary).toHaveBeenCalledTimes(oneRun);
    expect(first.result.current.missing).toBe(false);

    getIssueSummary.mockResolvedValue({
      documents: [],
      key: "CORE-1",
      project: "CORE",
      status: "in_progress",
      title: "Fix the thing",
    });
    const later = renderTarget(queryClient, route);
    mounted.push(later);
    await waitFor(() => expect(later.result.current.title).toBe("Fix the thing"));
    expect(getIssueSummary).toHaveBeenCalledTimes(oneRun + 1);
  } finally {
    for (const hook of mounted) hook.unmount();
    getIssueSummary.mockRestore();
  }
});

// A read a reference makes after it mounted - here the question map of a text once a `#id` is
// typed into it - is held to the same rule as one made at mount: over a read that failed, it
// asks nothing again (`useReferenceQuery`). TanStack's observer that is enabled late asks a failed
// read again whatever `retryOnMount` says.
test("a reference read made after mount, over a read that failed, is not asked again", async () => {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no document for comment c-1" })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const source = { id: "c-1", issue: "CORE-1", kind: "comment" } as const;
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client: queryClient }, children);
  const first = renderHook(() => useTextReferences("Decide #q2.", source), { wrapper });
  const later = renderHook(({ text }) => useTextReferences(text, source), {
    initialProps: { text: "Nothing to decide yet." },
    wrapper,
  });
  const { queryKey } = questionsQuery(source);
  try {
    await waitFor(() => expect(queryClient.getQueryState(queryKey)?.status).toBe("error"));
    expect(getReferenceQuestions).toHaveBeenCalledTimes(1);

    // A read that asks starts as its observer subscribes, inside the render's own `act`, so the
    // read stands idle after one that asks nothing.
    later.rerender({ text: "Decide #q2 now." });
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
    expect(getReferenceQuestions).toHaveBeenCalledTimes(1);
  } finally {
    first.unmount();
    later.unmount();
    getReferenceQuestions.mockRestore();
  }
});

test("a message reference's read sits outside the issue details' key", () => {
  expect([...messageQuery("CORE-1", "m-1").queryKey]).toEqual(["issue-message", "CORE-1", "m-1"]);
});

test("hovering an issue warms the full issue and its spec text, which the hover card shows", async () => {
  const reads = spyReads();
  const queryClient = new QueryClient();
  prefetchReference(queryClient, { key: "CORE-1", kind: "issue" });
  await expectKeys(queryClient, [
    ["issue", "CORE-1"],
    ["artifact", "spec-1", "text"],
  ]);
  expect(reads.getIssueSummary).not.toHaveBeenCalled();
});

test("hovering an issue's document warms its issue summary and its text, not the full issue", async () => {
  const reads = spyReads();
  const queryClient = new QueryClient();
  prefetchReference(queryClient, { key: "CORE-1", kind: "artifact", slug: "design" });
  await expectKeys(queryClient, [
    ["issue-summary", "CORE-1"],
    ["artifact", "doc-1", "text"],
  ]);
  expect(reads.getIssue).not.toHaveBeenCalled();
});

test("hovering a project document warms its summary and the version it pins", async () => {
  const reads = spyReads();
  const queryClient = new QueryClient();
  prefetchReference(queryClient, {
    kind: "document",
    project: "CORE",
    slug: "runbook-md",
    version: 3,
  });
  await expectKeys(queryClient, [
    ["doc-summary", "CORE", "runbook-md"],
    ["artifact", "doc-9", 3],
  ]);
  expect(reads.getProjectArtifact).not.toHaveBeenCalled();
});

test("hovering an ask, a comment or a message warms its own read and nothing of its issue or document", async () => {
  const reads = spyReads();
  const queryClient = new QueryClient();
  prefetchReference(queryClient, { id: "ask-1", key: "CORE-1", kind: "ask" });
  prefetchReference(queryClient, { id: "comment-1", key: "CORE-1", kind: "comment" });
  prefetchReference(queryClient, { id: "m-1", key: "CORE-1", kind: "message" });
  prefetchReference(queryClient, {
    item: { id: "ask-2", kind: "ask" },
    kind: "document",
    project: "CORE",
    slug: "runbook-md",
  });
  await expectKeys(queryClient, [
    ["ask", "ask-1"],
    ["comment", "comment-1"],
    ["issue-message", "CORE-1", "m-1"],
    ["ask", "ask-2"],
  ]);
  expect(reads.getIssue).not.toHaveBeenCalled();
  expect(reads.getIssueSummary).not.toHaveBeenCalled();
  expect(reads.getProjectDocumentSummary).not.toHaveBeenCalled();
});

test("hovering a block of a comment or message warms its graph read alone, no summary of a document", async () => {
  const reads = spyReads();
  const queryClient = new QueryClient();
  prefetchReference(queryClient, {
    block: { id: "b2" },
    id: "c-1",
    key: "CORE-1",
    kind: "comment",
  });
  prefetchReference(queryClient, {
    block: { id: "b1" },
    id: "m-1",
    key: "CORE-1",
    kind: "message",
  });
  prefetchReference(queryClient, {
    block: { id: "b3" },
    item: { id: "c-2", kind: "comment" },
    kind: "document",
    project: "CORE",
    slug: "runbook-md",
  });
  await expectKeys(queryClient, [
    ["references", "to", "dispatch://CORE-1/comment/c-1#b-b2"],
    ["references", "to", "dispatch://CORE-1/message/m-1#b-b1"],
    ["references", "to", "dispatch://CORE/artifact/runbook-md/comment/c-2#b-b3"],
  ]);
  expect(reads.getIssue).not.toHaveBeenCalled();
  expect(reads.getIssueSummary).not.toHaveBeenCalled();
  expect(reads.getProjectDocumentSummary).not.toHaveBeenCalled();
  expect(reads.getComment).not.toHaveBeenCalled();
  expect(reads.getMessage).not.toHaveBeenCalled();
});

/** A block's graph read: its current text with the reading the server made of it, and the pin
 *  a pinned reference's read carries, with its own. A reference's title is the tree's plain
 *  words now, so a read with no tree has none. */
function blockRead(text: string | undefined, pin?: NonNullable<GraphReferences["node"]["pin"]>) {
  return {
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: "b2",
      id: "CORE-1/spec#b2",
      kind: "block",
      pin,
      text,
      text_tree: text === undefined ? undefined : displayTree(text),
    },
  } satisfies GraphReferences;
}

// A link to a block is titled by the block's text, from its graph read, which an event that can
// change the block fetches again. An edit that deletes the block makes the read answer 404: the
// link drops its title and falls back to its short form. A document delete makes a block read
// answer 410 ARTIFACT_DELETED, pinned or not: the link drops its title and reads the delete mark.
// A gone block of a comment or message reads the post to check its deletion. A pinned reference
// to a removed block keeps the pinned text; any other failure keeps the title it last read.
const blockDocumentDeletion = {
  code: "ARTIFACT_DELETED",
  deleted_at: "2026-09-09T02:00:00Z",
  deleted_by: { id: "alice", kind: "user" },
  error: "document deleted",
} as const;

test.each([
  [
    "a comment block deleted by its author",
    { block: { id: "b2" }, id: "c-1", key: "CORE-1", kind: "comment" } as const,
    new ApiError(404, { code: "NOT_FOUND", error: "no block" }),
    undefined,
  ],
  [
    "a message block that is gone",
    { block: { id: "b2" }, id: "m-1", key: "CORE-1", kind: "message" } as const,
    new ApiError(404, { code: "NOT_FOUND", error: "no block" }),
    undefined,
  ],
  [
    "a spec block deleted by a document edit",
    { block: { id: "b2" }, key: "CORE-1", kind: "spec" } as const,
    new ApiError(404, { code: "NOT_FOUND", error: "no block" }),
    undefined,
  ],
  [
    "a spec block whose document a delete marked",
    { block: { id: "b2" }, key: "CORE-1", kind: "spec" } as const,
    new ApiError(410, blockDocumentDeletion),
    undefined,
  ],
  [
    "a spec block whose refresh failed with a 500",
    { block: { id: "b2" }, key: "CORE-1", kind: "spec" } as const,
    new ApiError(500, { code: "INTERNAL", error: "boom" }),
    "Beta as written.",
  ],
  [
    "a pinned comment block whose refresh answers it removed",
    { block: { id: "b2", pin: "1" }, id: "c-1", key: "CORE-1", kind: "comment" } as const,
    // Built when the row runs, not when this table is: the tree a read carries needs the
    // engine, which `beforeAll` warms.
    () =>
      blockRead(undefined, {
        ref: "dispatch://CORE-1/comment/c-1#b-b2@v1",
        removed_version: 2,
        state: "removed",
        text: "Beta as written.",
        text_tree: displayTree("Beta as written."),
        version: 1,
      }),
    "Beta as written.",
  ],
] as const)(
  "the link to %s is titled as the refresh leaves it",
  async (_case, route, refresh, kept) => {
    const pin =
      "pin" in route.block
        ? {
            ref: "dispatch://CORE-1/comment/c-1#b-b2@v1",
            state: "unchanged" as const,
            text: "Beta as written.",
            text_tree: displayTree("Beta as written."),
            version: 1,
          }
        : undefined;
    const answer = typeof refresh === "function" ? refresh() : refresh;
    const getReferences = spyOn(api, "getReferences")
      .mockResolvedValueOnce(blockRead("Beta as written.", pin))
      .mockImplementationOnce(() =>
        answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer)
      );
    const standing = { body: "Beta as written.", deleted_at: null, deleted_by: null };
    const getComment = spyOn(api, "getComment").mockResolvedValue({ comment: standing } as never);
    const getMessage = spyOn(api, "getMessage").mockResolvedValue({ message: standing } as never);
    restore = () => {
      getReferences.mockRestore();
      getComment.mockRestore();
      getMessage.mockRestore();
    };
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const hook = renderHook(() => useReferenceTarget(route, { text: false }), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client: queryClient }, children),
    });
    try {
      await waitFor(() => expect(hook.result.current.title).toBe("Beta as written."));

      await act(() => queryClient.refetchQueries({ queryKey: ["references", "to"] }));
      expect(getReferences).toHaveBeenCalledTimes(2);
      await waitFor(() => expect(hook.result.current.title).toBe(kept));
      if (answer instanceof ApiError && answer.code === "ARTIFACT_DELETED") {
        expect(hook.result.current.deleted).toEqual({
          at: blockDocumentDeletion.deleted_at,
          by: blockDocumentDeletion.deleted_by,
        });
        expect(hook.result.current.missing).toBe(false);
      }
    } finally {
      hook.unmount();
    }
  }
);

// A fresh read of a document block answers 410 ARTIFACT_DELETED instead of giving its text.
// The link reads that mark for current and pinned document blocks. A comment block's 410
// still leaves it missing and does not fetch the comment, as only its 404 would.
test.each([
  [
    "a block of a project document",
    { block: { id: "b2" }, kind: "document", project: "CORE", slug: "runbook-md" } as const,
  ],
  [
    "a pinned block of an issue's spec",
    { block: { id: "b2", pin: "1" }, key: "CORE-1", kind: "spec" } as const,
  ],
  [
    "a block of a comment on a project document",
    {
      block: { id: "b3" },
      item: { id: "c-2", kind: "comment" },
      kind: "document",
      project: "CORE",
      slug: "runbook-md",
    } as const,
  ],
] as const)("a link to %s whose read answers 410 gives no block text", async (_case, route) => {
  const reads = spyReads();
  reads.getReferences.mockRejectedValue(new ApiError(410, blockDocumentDeletion));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderHook(() => useReferenceTarget(route, { text: false }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
  try {
    const documentBlock = !("item" in route);
    await waitFor(() =>
      expect(hook.result.current.deleted).toEqual(
        documentBlock
          ? { at: blockDocumentDeletion.deleted_at, by: blockDocumentDeletion.deleted_by }
          : null
      )
    );
    await waitFor(() => expect(hook.result.current.missing).toBe(!documentBlock));
    expect(hook.result.current.title).toBeUndefined();
    expect(reads.getComment).not.toHaveBeenCalled();
    expect(reads.getMessage).not.toHaveBeenCalled();
  } finally {
    hook.unmount();
  }
});

// A reference to a post, or to a block of one, answers the post's marks beside its text: the
// time its author edited it, and its deletion. A block of a post that stands reads its node
// alone and carries the marks the node carries. A block of a deleted post is gone with the
// post's text, and its read answers 404 `NOT_FOUND` as any gone block's does, in words nothing
// reads: the post's own read then decides by its mark, so a gone block of a deleted message
// carries the deletion and one of a message that stands carries none.
test("a reference answers the edit and the deletion of the post it names, or whose block it names", async () => {
  const reads = spyReads();
  const deletion = {
    deleted_at: "2026-09-09T03:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
  };
  reads.getMessage.mockImplementation((_key, id) =>
    Promise.resolve(
      (id === "m-1"
        ? { message: { body: "", edited_at: "2026-09-09T02:30:00Z", ...deletion } }
        : { message: { body: "Still here.", deleted_at: null, deleted_by: null } }) as never
    )
  );
  // A read of any comment answers a deleted one, so a hook that read the comment behind a block
  // whose read answers would carry its deletion.
  reads.getComment.mockResolvedValue({ comment: { body: "", ...deletion }, replies: [] } as never);
  const standing = blockRead("Beta as written.");
  // The edited message `m-1` stands when its block is first read, and the block's node carries
  // the edit. The delete then takes the block, and the next read of it answers 404. TanStack
  // keeps the data of the last read that answered through that failure, so only the hook's rule
  // that a gone block reads as no block keeps that edit off the deleted message's block.
  let m1Deleted = false;
  // The words of the refusal decide nothing, either way: the block of the deleted post `m-1` is
  // refused in words that say nothing of a delete, and the block of the standing post `m-2` is
  // refused in the very words the server writes for a deleted post. The post's own mark is
  // what each reading follows.
  reads.getReferences.mockImplementation((reference) =>
    reference.includes("/message/m-2#")
      ? Promise.reject(
          new ApiError(404, {
            code: "NOT_FOUND",
            error: 'no block "b1" in message m-2: this message is deleted',
          })
        )
      : reference.includes("/message/m-1#")
        ? m1Deleted
          ? Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "block gone" }))
          : Promise.resolve({
              ...standing,
              node: { ...standing.node, edited_at: "2026-09-09T02:30:00Z" },
            })
        : Promise.resolve({
            ...standing,
            node: { ...standing.node, edited_at: "2026-09-09T02:00:00Z" },
          })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client: queryClient }, children);
  const edited = renderHook(
    () =>
      useReferenceTarget(
        { block: { id: "b2" }, id: "c-1", key: "CORE-1", kind: "comment" },
        { text: false }
      ),
    { wrapper }
  );
  const deleted = renderHook(
    () =>
      useReferenceTarget(
        { block: { id: "b1" }, id: "m-1", key: "CORE-1", kind: "message" },
        { text: false }
      ),
    { wrapper }
  );
  const gone = renderHook(
    () =>
      useReferenceTarget(
        { block: { id: "b1" }, id: "m-2", key: "CORE-1", kind: "message" },
        { text: false }
      ),
    { wrapper }
  );
  try {
    await waitFor(() => expect(edited.result.current.title).toBe("Beta as written."));
    expect(edited.result.current.edited).toBe("2026-09-09T02:00:00Z");
    expect(edited.result.current.deleted).toBeNull();

    await waitFor(() => expect(deleted.result.current.edited).toBe("2026-09-09T02:30:00Z"));
    m1Deleted = true;
    await act(() =>
      queryClient.refetchQueries({
        queryKey: blockQuery("dispatch://CORE-1/message/m-1#b-b1").queryKey,
      })
    );
    await waitFor(() =>
      expect(deleted.result.current.deleted).toEqual({
        at: "2026-09-09T03:00:00Z",
        by: { id: "alice", kind: "user" },
      })
    );
    expect(deleted.result.current.edited).toBeNull();
    expect(reads.getMessage).toHaveBeenCalledWith("CORE-1", "m-1");
    expect(reads.getComment).not.toHaveBeenCalled();

    await waitFor(() =>
      expect(queryClient.getQueryState(messageQuery("CORE-1", "m-2").queryKey)?.status).toBe(
        "success"
      )
    );
    expect(gone.result.current.deleted).toBeNull();
    expect(reads.getMessage).toHaveBeenCalledTimes(2);
  } finally {
    gone.unmount();
    deleted.unmount();
    edited.unmount();
  }
});

// R2 and R3 of dispatch://INFRA-1523, and the architect's ruling of 2026-11-20 00:23Z. A hover
// card, a link's label and an unfurl card read a post's own read, or a block's graph read, and
// keep what it answered through any failure, so a post's correction writes its own facts into
// each read the cache holds (`markCorrectedPost`). After refetches that all fail, a comment, a
// message and a block of the comment read as edited, then as deleted, and none gives a word of
// what it said. A link that writes its address names each by its citation, never by its words,
// which stay the title its cards draw.
const CITED_COMMENT = "0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d";
const CITED_MESSAGE = "1b2c3d4e-5f6a-4b7c-9d8e-9f0a1b2c3d4e";
const CITATIONS = {
  block: { block: { id: "b2" }, id: CITED_COMMENT, key: "CORE-1", kind: "comment" },
  comment: { id: CITED_COMMENT, key: "CORE-1", kind: "comment" },
  message: { id: CITED_MESSAGE, key: "CORE-1", kind: "message" },
} satisfies Record<string, DispatchReferenceRoute>;

/** What a link that writes the address `route` and its cards read: the target's marks, the
 *  words the link writes and the title it is drawn with. */
function useCitation(route: DispatchReferenceRoute) {
  const target = useReferenceTarget(route, { text: false });
  const { deleted, edited, title } = target;
  return { deleted, edited, label: useReferenceLabel(route, target, true).text, title };
}

test("a post's reference whose refetch fails after its edit and delete reads as edited, then deleted", async () => {
  let failing = false;
  const refuse = () => Promise.reject(new Error("the read failed"));
  const getComment = spyOn(api, "getComment").mockImplementation(() =>
    failing
      ? refuse()
      : Promise.resolve({
          comment: { ...commentFixture, body: "Hold the deploy.", id: CITED_COMMENT },
          replies: [],
        })
  );
  const getMessage = spyOn(api, "getMessage").mockImplementation(() =>
    failing
      ? refuse()
      : Promise.resolve({
          message: {
            author: { id: "alice", kind: "user" },
            body: "Ship on Friday.",
            broadcast_id: null,
            created_at: "2026-11-19T00:00:00Z",
            deliveries: [],
            id: CITED_MESSAGE,
            in_reply_to: null,
            issue_key: "CORE-1",
            reply_block: null,
            target: null,
            ...messageCorrectionFields(),
          },
          replies: [],
        })
  );
  const getReferences = spyOn(api, "getReferences").mockImplementation(() =>
    failing
      ? refuse()
      : Promise.resolve({
          edges: [],
          node: graphNode({
            block_id: "b2",
            id: `comment/${CITED_COMMENT}#b2`,
            kind: "block",
            parent: { id: CITED_COMMENT, kind: "comment" },
            text: "Beta as written.",
            text_tree: displayTree("Beta as written."),
          }),
        })
  );
  restore = () => {
    getComment.mockRestore();
    getMessage.mockRestore();
    getReferences.mockRestore();
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const feed = correctionFeed(queryClient);
  const hook = renderHook(
    () => {
      useEventFeed();
      return {
        block: useCitation(CITATIONS.block),
        comment: useCitation(CITATIONS.comment),
        message: useCitation(CITATIONS.message),
      };
    },
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client: queryClient }, children),
    }
  );
  const commentReads = [["comment"], ["references", "to"]];
  const edited = (words: string, citation: string) => ({
    deleted: null,
    edited: EDITED_AT,
    label: `${citation} · edited`,
    title: words,
  });
  const deleted = (label: string | undefined) => ({
    deleted: { at: DELETION.deleted_at, by: DELETION.deleted_by },
    edited: EDITED_AT,
    label,
    title: "",
  });

  try {
    // Each read has answered: the comment and the message name their author, and the block,
    // whose node names none, holds its words.
    await waitFor(() =>
      expect([
        hook.result.current.comment.label,
        hook.result.current.message.label,
        hook.result.current.block.label,
        hook.result.current.block.title,
      ]).toEqual([
        "CORE-1 · comment by alice",
        "CORE-1 · message by alice",
        "CORE-1 · block of a comment",
        "Beta as written.",
      ])
    );
    feed.start();
    failing = true;

    await feed.deliver(correction("comment", CITED_COMMENT, true), commentReads);
    await feed.deliver(correction("message", CITED_MESSAGE, true), [["issue-message"]]);
    expect(hook.result.current).toEqual({
      block: edited("Beta as written.", "CORE-1 · block of a comment"),
      comment: edited("Hold the deploy.", "CORE-1 · comment by alice"),
      message: edited("Ship on Friday.", "CORE-1 · message by alice"),
    });

    await feed.deliver(correction("comment", CITED_COMMENT, false), commentReads);
    await feed.deliver(correction("message", CITED_MESSAGE, false), [["issue-message"]]);
    // A link to a block of a deleted post keeps the words its author wrote (`useReferenceLabel`).
    await waitFor(() =>
      expect(hook.result.current).toEqual({
        block: deleted(undefined),
        comment: deleted("CORE-1 · comment by alice · Deleted by alice"),
        message: deleted("CORE-1 · message by alice · Deleted by alice"),
      })
    );
  } finally {
    hook.unmount();
    feed.restore();
    queryClient.clear();
  }
});

test("watchPicturePath reports an image's latest version and follows its summary as it changes", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const summary = (kind: "image" | "doc", latest: number): IssueReferenceSummary => ({
    documents: [
      {
        id: "shot",
        kind,
        latest_version: latest,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  queryClient.setQueryData(issueSummaryQuery("CORE-1").queryKey, summary("image", 2));
  const reported: (string | undefined)[] = [];
  const stop = watchPicturePath(
    queryClient,
    { key: "CORE-1", kind: "artifact", slug: "shot-png" },
    (path) => reported.push(path)
  );

  // A summary already read answers at once, so the picture draws with no link before it.
  expect(reported).toEqual(["/api/v1/issues/CORE-1/artifacts/shot-png/versions/2"]);
  // An event's refresh of the summary - a new version uploaded - reaches the watcher.
  queryClient.setQueryData(issueSummaryQuery("CORE-1").queryKey, summary("image", 3));
  await waitFor(() =>
    expect(reported.at(-1)).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3")
  );
  // A document is no picture.
  queryClient.setQueryData(issueSummaryQuery("CORE-1").queryKey, summary("doc", 4));
  await waitFor(() => expect(reported.at(-1)).toBeUndefined());

  // Stopping unsubscribes: the summary query has no observer left to notify.
  const query = queryClient
    .getQueryCache()
    .find({ queryKey: issueSummaryQuery("CORE-1").queryKey });
  expect(query?.getObserversCount()).toBe(1);
  stop();
  expect(query?.getObserversCount()).toBe(0);
});

test("watchPicturePath answers undefined at once for a reference to no artifact", () => {
  const reported: (string | undefined)[] = [];
  watchPicturePath(new QueryClient(), { id: "ask-1", key: "CORE-1", kind: "ask" }, (path) =>
    reported.push(path)
  );
  expect(reported).toEqual([undefined]);
});

/** Renders `useReferenceTarget` for `route` over `queryClient`, which the test has seeded. */
function renderTarget(queryClient: QueryClient, route: Parameters<typeof useReferenceTarget>[0]) {
  return renderHook(({ route }) => useReferenceTarget(route, { text: false }), {
    initialProps: { route },
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
}

// The read route finds an artifact by its slug, else a document by its name
// (`resolveDocumentReference`), and a document renamed to a slug-shaped name keeps its first
// slug: a reference written with either names the document, and a name finds no file or image.
test("an artifact reference finds its document by slug or by its current name, and a file by its slug alone", () => {
  spyReads();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(issueSummaryQuery("CORE-1").queryKey, {
    documents: [
      {
        id: "notes",
        kind: "doc",
        latest_version: 1,
        name: "launch-notes",
        primary: false,
        slug: "notes-md",
      },
      {
        id: "shot",
        kind: "image",
        latest_version: 1,
        name: "shot",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  } satisfies IssueReferenceSummary);
  const read = (slug: string) => {
    const hook = renderTarget(queryClient, { key: "CORE-1", kind: "artifact", slug });
    const { missing, title } = hook.result.current;
    hook.unmount();
    return { missing, title };
  };
  expect(read("notes-md")).toEqual({ missing: false, title: "launch-notes" });
  expect(read("launch-notes")).toEqual({ missing: false, title: "launch-notes" });
  expect(read("shot-png")).toEqual({ missing: false, title: "shot" });
  expect(read("shot")).toEqual({ missing: true, title: undefined });
});

// The one lookup the reference and the page it opens share, over any list of artifacts. A slug
// wins over another document whose name it is - a pair the server never lets a rename make
// (`renameArtifact`), and which its read route would answer the same way; a name finds a
// document alone; an address naming neither finds nothing.
test("artifactAtAddress finds an artifact by slug first, then a document by its name, and nothing else", () => {
  const artifacts = [
    { id: "notes", kind: "doc", name: "launch-notes", slug: "notes-md" },
    { id: "shot", kind: "image", name: "shot", slug: "shot-png" },
    { id: "plan", kind: "doc", name: "notes-md", slug: "plan" },
  ];
  expect(artifactAtAddress(artifacts, "notes-md")?.id).toBe("notes");
  expect(artifactAtAddress(artifacts, "launch-notes")?.id).toBe("notes");
  expect(artifactAtAddress(artifacts, "shot-png")?.id).toBe("shot");
  expect(artifactAtAddress(artifacts, "shot")).toBeUndefined();
  expect(artifactAtAddress(artifacts, "missing")).toBeUndefined();
  expect(artifactAtAddress(undefined, "notes-md")).toBeUndefined();
  expect(artifactAtAddress(null, "notes-md")).toBeUndefined();
});

// Seed data older than staleTime so a refetch on an individual reference's mount cannot hide.
test("a session the registry lists reads as its title trimmed, one it lists untitled links in its words, and neither reads the registry", () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockResolvedValue([]);
  restore = () => listAgentStates.mockRestore();
  const listed = (session_id: string, title: string): Agent => ({
    capabilities: ["aside"],
    dir: "/workspaces/legion",
    host: "build-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "build-host",
    open_asks: 0,
    roles: [],
    session_id,
    state: "running",
    title,
  });
  const planner = listed("11111111-1111-4111-8111-111111111111", "  Planner  ");
  const untitled = listed("22222222-2222-4222-8222-222222222222", "   ");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const updatedAt = Date.now() - 60_000;
  const first = planner.session_id;
  const second = untitled.session_id;
  seedChunk(queryClient, namesValues({ sessions: [first] }), [planner, untitled], { updatedAt });
  seedChunk(queryClient, namesValues({ sessions: [first, second] }), [planner, untitled], {
    updatedAt,
  });
  const read = (session: string) => {
    const hook = renderTarget(queryClient, { kind: "agent-session", session });
    const { known, missing, title } = hook.result.current;
    hook.unmount();
    return { known, missing, title };
  };
  expect(read("11111111-1111-4111-8111-111111111111")).toEqual({
    known: false,
    missing: false,
    title: "Planner",
  });
  expect(read("22222222-2222-4222-8222-222222222222")).toEqual({
    known: true,
    missing: false,
    title: undefined,
  });
  expect(listAgentStates).not.toHaveBeenCalled();
});

// The new page names its own documents from its brief issue read. Today's page retains the
// summary request even when a whole issue is cached.
test.each(["doc", "image", "file"] as const)(
  "a %s of an issue the new page holds is named from its minimal held fields, with no summary read",
  async (kind) => {
    const reads = spyReads();
    const route: DispatchReferenceRoute = { key: "CORE-1", kind: "artifact", slug: "design" };
    const whole: IssueDetails = {
      ...marginIssue,
      artifacts: [
        {
          ...specArtifact,
          id: "doc-1",
          kind,
          name: "design.md",
          primary: kind === "doc",
          slug: "design",
          versions: [1, 3].map((number) => ({
            authors: null,
            created_at: "2026-09-09T00:00:00Z",
            named: false,
            number,
            summary: null,
          })),
        },
      ],
      status: "in_progress",
      title: "Design decision",
    };
    // What the brief read answers of it: a document's newest version alone, a file's or a
    // picture's newest version number alone.
    const held = briefIssue(whole);
    const drawer = {
      closedByReader: () => false,
      open: false,
      page: undefined,
      setOpen: () => {},
      setPage: () => {},
    };
    const briefClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    briefClient.setQueryData(issueBriefQuery("CORE-1").queryKey, held);
    const onNewPage = ({ children }: { children: ReactNode }) =>
      createElement(
        MemoryRouter,
        { initialEntries: ["/issues/CORE-1/plan"] },
        createElement(
          QueryClientProvider,
          { client: briefClient },
          createElement(MarginSlotProvider, { children, drawer, drawsSlot: true })
        )
      );
    const newPage = renderHook(() => useReferenceTarget(route, { text: false }), {
      wrapper: onNewPage,
    });
    await waitFor(() => expect(newPage.result.current.title).toBe("design.md"));
    expect(newPage.result.current.missing).toBe(false);
    // The held read's kind and newest version say what the reference draws: a picture's bytes
    // route at version 3, and no picture for a document or another file.
    expect(newPage.result.current.picture).toBe(
      kind === "image" ? "/api/v1/issues/CORE-1/artifacts/design/versions/3" : undefined
    );
    newPage.unmount();
    expect(
      reads.getIssueSummary,
      "the new page read the summary of its own document"
    ).not.toHaveBeenCalled();
    // Off the new page the same reference reads the summary, the issue read held or not.
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(issueQuery("CORE-1").queryKey, whole);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children);
    const view = renderHook(() => useReferenceTarget(route, { text: false }), { wrapper });
    await waitFor(() => expect(view.result.current.title).toBe("design.md"));
    expect(reads.getIssueSummary).toHaveBeenCalledTimes(1);
    view.unmount();
  }
);

test.each([false, true])(
  "an absent document of the held brief issue is missing unless its names read answers a deletion (%s)",
  async (deleted) => {
    const reads = spyReads();
    reads.getReferenceTargets.mockImplementation(async (refs) => ({
      targets: refs.map((ref) => ({
        gone: !deleted,
        kind: "artifact",
        name: deleted ? "Design notes" : "",
        ref,
        ...(deleted
          ? {
              deleted_at: blockDocumentDeletion.deleted_at,
              deleted_by: blockDocumentDeletion.deleted_by,
            }
          : {}),
      })),
    }));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(
      issueBriefQuery("CORE-1").queryKey,
      briefIssue({ ...marginIssue, artifacts: [] })
    );
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(
        MemoryRouter,
        { initialEntries: ["/issues/CORE-1/plan"] },
        createElement(
          QueryClientProvider,
          { client },
          createElement(MarginSlotProvider, {
            children,
            drawer: {
              closedByReader: () => false,
              open: false,
              setOpen: () => {},
              setPage: () => {},
            },
          })
        )
      );
    const view = renderHook(
      () =>
        useReferenceTarget({ key: "CORE-1", kind: "artifact", slug: "design" }, { text: false }),
      { wrapper }
    );
    try {
      await waitFor(() => expect(reads.getReferenceTargets).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(view.result.current.missing).toBe(!deleted);
      expect(view.result.current.deleted).toEqual(
        deleted
          ? { at: blockDocumentDeletion.deleted_at, by: blockDocumentDeletion.deleted_by }
          : null
      );
      expect(reads.getIssueSummary).not.toHaveBeenCalled();
      expect(reads.getArtifactText).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      client.clear();
    }
  }
);

// A role's holder comes from the same states chunk as the session names drawn beside it.
test("on the new issue page a role reference reads its holder from the page's read by role", async () => {
  const reviewer: Agent = {
    capabilities: ["aside"],
    dir: "/workspaces/legion",
    host: "build-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "build-host",
    open_asks: 0,
    roles: ["reviewer"],
    session_id: "33333333-3333-4333-8333-333333333333",
    state: "running",
    title: "Reviewer",
  };
  const states = spyOn(api, "listAgentStates").mockResolvedValue([stateRow(reviewer)]);
  restore = () => states.mockRestore();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const drawer = {
    closedByReader: () => false,
    open: false,
    page: undefined,
    setOpen: () => {},
    setPage: () => {},
  };
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      QueryClientProvider,
      { client: queryClient },
      createElement(MarginSlotProvider, { children, drawer, drawsSlot: true })
    );
  const view = renderHook(
    () => useReferenceTarget({ kind: "role", role: "reviewer" }, { text: false }),
    { wrapper }
  );
  await waitFor(() => expect(view.result.current.title).toBe("reviewer"));
  expect(view.result.current.missing).toBe(false);
  expect(states.mock.calls).toEqual([[[], ["reviewer"]]]);
  view.unmount();
});

test.each(["session", "role"] as const)(
  "a later named %s waits for its own scope rather than an older batch's answer",
  async (kind) => {
    const first = plannerAgent({ session_id: "11111111-1111-4111-8111-111111111111" });
    const second = plannerAgent({
      roles: ["reviewer"],
      session_id: "22222222-2222-4222-8222-222222222222",
      title: "Reviewer",
    });
    const answer = Promise.withResolvers<AgentStateRow[]>();
    const states = spyOn(api, "listAgentStates")
      .mockResolvedValueOnce([stateRow(first)])
      .mockReturnValue(answer.promise);
    const known = spyOn(api, "getKnownSessions").mockResolvedValue({ sessions: [] });
    const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: "CORE-1",
      legion_registry: "ok",
      people: [],
    } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const drawer = {
      closedByReader: () => false,
      open: false,
      setOpen: () => {},
      setPage: () => {},
    };
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(
        QueryClientProvider,
        { client },
        createElement(MarginSlotProvider, {
          drawer,
          children: createElement(RecordIssue.Provider, { value: "CORE-1" }, children),
        })
      );
    const pending: boolean[] = [];
    const route: DispatchReferenceRoute =
      kind === "session"
        ? { kind: "agent-session", session: second.session_id }
        : { kind: "role", role: "reviewer" };
    const view = renderHook(
      ({ later }) => {
        const old = useReferenceTarget(
          { kind: "agent-session", session: first.session_id },
          { text: false }
        );
        const added = useReferenceTarget(later ? route : undefined, { text: false });
        if (later) pending.push(added.missing);
        return { added, old };
      },
      { initialProps: { later: false }, wrapper }
    );
    try {
      await waitFor(() => expect(view.result.current.old.title).toBe(first.title));
      view.rerender({ later: true });
      await waitFor(() => expect(states).toHaveBeenCalledTimes(2));
      expect(
        known,
        "a listed session was sent to the known-session fallback"
      ).not.toHaveBeenCalled();
      expect(
        collaborators,
        "a held role was sent to the stopped-role fallback"
      ).not.toHaveBeenCalled();
      expect(pending).not.toContain(true);
      await act(async () => answer.resolve([stateRow(first), stateRow(second)]));
      await waitFor(() =>
        expect(view.result.current.added.title).toBe(kind === "role" ? "reviewer" : "Reviewer")
      );
      expect(view.result.current.added.missing).toBe(false);
      expect(known).not.toHaveBeenCalled();
      expect(collaborators).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      client.clear();
      states.mockRestore();
      known.mockRestore();
      collaborators.mockRestore();
    }
  }
);

test("the current new page's refreshed brief facts outrank an inactive whole issue, while another issue still reads its summary", async () => {
  const reads = spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const old = {
    artifacts: [
      {
        id: "doc-1",
        kind: "doc",
        name: "Old design",
        primary: true,
        slug: "design",
        versions: [{ number: 1 }],
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "todo",
    title: "Old issue",
  };
  client.setQueryData(issueQuery("CORE-1").queryKey, old as never);
  client.setQueryData(issueBriefQuery("CORE-1").queryKey, {
    ...old,
    status: "done",
    title: "New issue",
    artifacts: [{ ...old.artifacts[0], name: "New design", versions: [{ number: 3 }] }],
  } as never);
  client.setQueryData(issueBriefQuery("CORE-2").queryKey, {
    ...old,
    key: "CORE-2",
    title: "Old other issue",
  } as never);
  reads.getIssueSummary.mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: "Fresh other issue",
  }));
  const drawer = {
    closedByReader: () => false,
    open: false,
    setOpen: () => {},
    setPage: () => {},
  };
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-1/plan"] },
      createElement(
        QueryClientProvider,
        { client },
        createElement(MarginSlotProvider, { drawer, children })
      )
    );
  const view = renderHook(
    () => ({
      issue: useReferenceTarget({ key: "CORE-1", kind: "issue" }, { text: false }),
      document: useReferenceTarget(
        { key: "CORE-1", kind: "artifact", slug: "design" },
        { text: false }
      ),
      other: useReferenceTarget({ key: "CORE-2", kind: "issue" }, { text: false }),
    }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(view.result.current.other.title).toBe("Fresh other issue"), {
      timeout: 2_000,
    });
    expect(view.result.current.issue).toMatchObject({ title: "New issue", status: "done" });
    expect(view.result.current.document.title).toBe("New design");
    expect(reads.getIssueSummary.mock.calls).toEqual([["CORE-2"]]);
    await act(async () =>
      client.setQueryData(issueBriefQuery("CORE-1").queryKey, {
        ...old,
        status: "in_progress",
        title: "Remote rename",
        artifacts: [],
      } as never)
    );
    await waitFor(() => expect(view.result.current.issue.title).toBe("Remote rename"));
    expect(view.result.current.document.missing).toBe(true);
    expect(reads.getIssueSummary.mock.calls).toEqual([["CORE-2"]]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("a successful role-only omission removes an old whole-list holder instead of keeping the role running", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(agentsQuery().queryKey, [plannerAgent({ roles: ["reviewer"] })]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    agents: [],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  } as never);
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      QueryClientProvider,
      { client },
      createElement(MarginSlotProvider, {
        drawer: {
          closedByReader: () => false,
          open: false,
          setOpen: () => {},
          setPage: () => {},
        },
        children: createElement(RecordIssue.Provider, { value: "CORE-1" }, children),
      })
    );
  const view = renderHook(
    () => useReferenceTarget({ kind: "role", role: "reviewer" }, { text: false }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(view.result.current.missing).toBe(true));
    expect(view.result.current.title).toBeUndefined();
    expect(states.mock.calls).toEqual([[[], ["reviewer"]]]);
    expect(collaborators).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    client.clear();
    states.mockRestore();
    collaborators.mockRestore();
  }
});
