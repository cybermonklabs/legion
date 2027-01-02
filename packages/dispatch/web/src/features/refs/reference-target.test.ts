import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import type {
  Agent,
  DispatchEvent,
  GraphReferences,
  IssueDetails,
  IssueReferenceSummary,
  MessageRead,
} from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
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
import { correction, correctionFeed, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { displayTree } from "../../__tests__/display-trees";
import {
  documentRow,
  issueSummary,
  namedRow,
  pictureDocument,
} from "../../__tests__/document-rows";
import { graphNode, graphNodeFields } from "../../__tests__/graph-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { seedChunk } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { eventRefreshTargets } from "../../api/event-refresh";
import { artifactAtAddress } from "../../api/issue-cache";
import { whoAmIQuery } from "../../api/queries";
import { queryRetry } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import { artifact as artifactFixture } from "../issue-page/decisions-filter/decisions-fixtures";
import { appClient, refocus } from "../issue-page/window-focus-fixture";
import { anchoredAsk, comment as commentFixture } from "../margin/margin-fixture";
import { namesValues } from "./agent-registry";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  agentArtifactQuery,
  blockQuery,
  documentSummaryQuery,
  issueSummaryQuery,
  questionsQuery,
} from "./reference-queries";
import {
  askQuery,
  commentQuery,
  messageQuery,
  prefetchReference,
  useReferenceHref,
  useReferenceLabel,
  useReferenceTarget,
  watchPicturePath,
} from "./reference-target";
import type { DispatchReferenceRoute } from "./routes";
import { useTextReferences } from "./useTextReferences";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};

afterEach(() => {
  restore();
  focusManager.setFocused(undefined);
});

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
    getIssue: spyOn(api, "getIssue").mockResolvedValue({
      artifacts: [{ id: "spec-1", kind: "doc" }],
      key: "CORE-1",
      primary_artifact_id: "spec-1",
    } as never),
    getIssueSummary: spyOn(api, "getIssueSummary").mockResolvedValue(summary),
    getMessage: spyOn(api, "getMessage").mockResolvedValue({} as never),
    getProjectArtifact: spyOn(api, "getProjectArtifact").mockResolvedValue(
      namedRow({
        id: "doc-9",
        kind: "doc",
        latest_version: 4,
        name: "Runbook.md",
        project: "CORE",
        slug: "runbook-md",
      })
    ),
    getReferences: spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: { id: "CORE-1/spec#intro", kind: "block" },
    } as never),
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
    reads.getProjectArtifact
  );
  await expectFocusRecoversFailedRead(
    blockQuery("dispatch://CORE-1/spec#intro"),
    reads.getReferences
  );
});

test("a card's documents are read once each, and no more than four of them at once", async () => {
  const reads = spyReads();
  let out = 0;
  let most = 0;
  reads.getProjectArtifact.mockImplementation(async (_project, slug) => {
    out += 1;
    most = Math.max(most, out);
    await new Promise((resolve) => setTimeout(resolve, 0));
    out -= 1;
    return namedRow({ id: `id-${slug}`, name: slug, slug });
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const slugs = Array.from({ length: 10 }, (_, index) => `notes-${index}`);

  const names = await Promise.all(
    [...slugs, ...slugs].map(
      async (slug) => (await queryClient.fetchQuery(documentSummaryQuery("CORE", slug))).name
    )
  );

  expect(names).toEqual([...slugs, ...slugs]);
  expect(reads.getProjectArtifact).toHaveBeenCalledTimes(slugs.length);
  expect(most).toBe(4);
});

const POST_LINKS: readonly DispatchReferenceRoute[] = [
  { id: "ask-1", key: "CORE-1", kind: "ask" },
  { id: "comment-1", key: "CORE-1", kind: "comment" },
  { id: "m-1", key: "CORE-1", kind: "message" },
];

function answerPosts(
  reads: ReturnType<typeof spyReads>,
  [ask, comment, message]: readonly [string, string, string]
): void {
  reads.getAsk.mockResolvedValue({ ask: { ...anchoredAsk, question: ask } } as never);
  reads.getComment.mockResolvedValue({
    comment: { ...commentFixture, body: comment },
    replies: [],
  } as never);
  reads.getMessage.mockResolvedValue({
    message: { body: message, ...messageCorrectionFields() },
    replies: [],
  } as never);
}

test("a link to an ask, a comment or a message whose read failed is fetched again when the window regains focus", async () => {
  const reads = spyReads();
  const titles = ["Should this ship?", "why?", "Ship on Friday."] as const;
  answerPosts(reads, titles);
  const posts = [reads.getAsk, reads.getComment, reads.getMessage];
  const failNext = () => {
    for (const read of posts) read.mockRejectedValueOnce(new Error("503 Service Unavailable"));
  };
  const calls = () => posts.map((read) => read.mock.calls.length);
  const keys = [
    askQuery("ask-1").queryKey,
    commentQuery("comment-1").queryKey,
    messageQuery("CORE-1", "m-1").queryKey,
  ];
  const client = appClient();
  const statuses = () => keys.map((queryKey) => client.getQueryState(queryKey)?.status);
  failNext();
  const links = POST_LINKS.map((route) => renderTarget(client, route));
  const shown = () => links.map((link) => link.result.current.title);
  try {
    await waitFor(() => expect(statuses()).toEqual(["error", "error", "error"]));
    expect(calls()).toEqual([1, 1, 1]);
    await act(() => refocus(client));
    await waitFor(() => expect(shown()).toEqual([...titles]));
    expect(calls()).toEqual([2, 2, 2]);

    failNext();
    await act(() =>
      Promise.all(
        keys.map((queryKey) =>
          client
            .getQueryCache()
            .find({ exact: true, queryKey })
            ?.fetch()
            .catch(() => undefined)
        )
      )
    );
    await waitFor(() => expect(statuses()).toEqual(["error", "error", "error"]));
    expect(shown()).toEqual([...titles]);
    expect(calls()).toEqual([3, 3, 3]);
    await act(() => refocus(client));
    await waitFor(() => expect(statuses()).toEqual(["success", "success", "success"]));
    expect(calls()).toEqual([4, 4, 4]);
  } finally {
    for (const link of links) link.unmount();
  }
});

test("an event that names an ask, a comment or a message fetches the link to it again", async () => {
  const reads = spyReads();
  answerPosts(reads, ["Should this ship?", "why?", "Ship on Friday."]);
  const client = appClient();
  const links = POST_LINKS.map((route) => renderTarget(client, route));
  const shown = () => links.map((link) => link.result.current.title);
  try {
    await waitFor(() => expect(shown()).toEqual(["Should this ship?", "why?", "Ship on Friday."]));
    const edited = ["Should this ship on Monday?", "why not?", "Ship on Monday."] as const;
    answerPosts(reads, edited);
    const askEdited = {
      actor: { id: "bob", kind: "user" },
      created_at: "2026-11-30T00:00:00Z",
      id: 7,
      issue_key: "CORE-1",
      notify: true,
      payload: { anchor: null, id: "ask-1", issue_key: "CORE-1" },
      project: "CORE",
      seq: 7,
      type: "ask.edited",
    } as unknown as DispatchEvent;
    setSystemTime(new Date(Date.now() + MIN_REFETCH_INTERVAL_MS));
    act(() => {
      for (const event of [
        askEdited,
        correction("comment", "comment-1", true),
        correction("message", "m-1", true),
      ]) {
        refreshQueries(client, eventRefreshTargets(event, "alice"));
      }
    });
    await waitFor(() => expect(shown()).toEqual([...edited]));
  } finally {
    for (const link of links) link.unmount();
    setSystemTime();
  }
});

test("a target Dispatch answers does not exist is asked once, however many references to it mount", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no issue CORE-404" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const route = { key: "CORE-404", kind: "issue" } as const;
  const { queryKey } = issueSummaryQuery("CORE-404");
  const oneRun = 1;
  const first = renderTarget(queryClient, route);
  const mounted = [first];
  try {
    await waitFor(() => expect(first.result.current.missing).toBe(true));
    expect(getIssueSummary).toHaveBeenCalledTimes(oneRun);

    for (const _ of [2, 3]) {
      const later = renderTarget(queryClient, route);
      mounted.push(later);
      expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
      expect(later.result.current.missing).toBe(true);
      expect(getIssueSummary).toHaveBeenCalledTimes(oneRun);
    }

    await act(() => refocus(queryClient));
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
    expect(getIssueSummary).toHaveBeenCalledTimes(oneRun);

    await act(() => queryClient.invalidateQueries({ queryKey }));
    expect(getIssueSummary).toHaveBeenCalledTimes(2 * oneRun);
  } finally {
    for (const hook of mounted) hook.unmount();
    getIssueSummary.mockRestore();
  }
});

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
  const oneRun = 1;
  const first = renderTarget(queryClient, route);
  const mounted = [first];
  try {
    await waitFor(() => expect(first.result.current.title).toBe("Fix the thing"));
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

    const third = renderTarget(queryClient, route);
    mounted.push(third);
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
    expect(third.result.current.missing).toBe(true);
    expect(getIssueSummary).toHaveBeenCalledTimes(1 + oneRun);

    await act(() => refocus(queryClient));
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
    expect(getIssueSummary).toHaveBeenCalledTimes(1 + oneRun);
  } finally {
    for (const hook of mounted) hook.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a read that failed in a way that can pass is asked again when a reference to it next mounts", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "try again" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const route = { key: "CORE-1", kind: "issue" } as const;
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

test("a reference read made after mount, over a read that failed, is not asked again", async () => {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no document for comment c-1" })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const source = { document: undefined, id: "c-1", issue: "CORE-1", kind: "comment" } as const;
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

    later.rerender({ text: "Decide #q2 now." });
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle");
    expect(getReferenceQuestions).toHaveBeenCalledTimes(1);
  } finally {
    first.unmount();
    later.unmount();
    getReferenceQuestions.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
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

test("hovering an issue a page holds whole warms its spec from that read and refreshes that shape", async () => {
  const reads = spyReads();
  const refreshed = Promise.withResolvers<IssueDetails>();
  reads.getIssue.mockReturnValue(refreshed.promise as never);
  const queryClient = new QueryClient();
  const held = {
    artifacts: [{ id: "spec-1", kind: "doc" }],
    key: "CORE-1",
    primary_artifact_id: "spec-1",
  };
  const whole = ["issue", "CORE-1", "full"];
  queryClient.setQueryData(whole, held);
  prefetchReference(queryClient, { key: "CORE-1", kind: "issue" });
  await waitFor(() =>
    expect(reads.getArtifactText, "the warm waited for the refresh").toHaveBeenCalledWith("spec-1")
  );
  expect(reads.getIssue).toHaveBeenCalledTimes(1);
  expect(queryClient.getQueryState(whole)?.fetchStatus).toBe("fetching");
  refreshed.resolve({ ...held, title: "Revised issue" } as never);
  await waitFor(() =>
    expect(queryClient.getQueryData(whole)).toMatchObject({ title: "Revised issue" })
  );
  await expectKeys(queryClient, [
    ["issue", "CORE-1", "full"],
    ["artifact", "spec-1", "text"],
  ]);
});

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
});

// If this test fails because it is brittle, delete it.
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
  expect(reads.getProjectArtifact).not.toHaveBeenCalled();
});

// If this test fails because it is brittle, delete it.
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
    ["references", "to", "dispatch://CORE-1/comment/c-1#b-b2", "node"],
    ["references", "to", "dispatch://CORE-1/message/m-1#b-b1", "node"],
    ["references", "to", "dispatch://CORE/artifact/runbook-md/comment/c-2#b-b3", "node"],
  ]);
  expect(reads.getIssue).not.toHaveBeenCalled();
  expect(reads.getIssueSummary).not.toHaveBeenCalled();
  expect(reads.getProjectArtifact).not.toHaveBeenCalled();
  expect(reads.getComment).not.toHaveBeenCalled();
  expect(reads.getMessage).not.toHaveBeenCalled();
});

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
  reads.getComment.mockResolvedValue({ comment: { body: "", ...deletion }, replies: [] } as never);
  const standing = blockRead("Beta as written.");
  let m1Deleted = false;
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

const CITED_COMMENT = "0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d";
const CITED_MESSAGE = "1b2c3d4e-5f6a-4b7c-9d8e-9f0a1b2c3d4e";
const CITATIONS = {
  block: { block: { id: "b2" }, id: CITED_COMMENT, key: "CORE-1", kind: "comment" },
  comment: { id: CITED_COMMENT, key: "CORE-1", kind: "comment" },
  message: { id: CITED_MESSAGE, key: "CORE-1", kind: "message" },
} satisfies Record<string, DispatchReferenceRoute>;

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

  expect(reported).toEqual(["/api/v2/artifacts/shot/versions/2"]);
  queryClient.setQueryData(issueSummaryQuery("CORE-1").queryKey, summary("image", 3));
  await waitFor(() => expect(reported.at(-1)).toBe("/api/v2/artifacts/shot/versions/3"));
  queryClient.setQueryData(issueSummaryQuery("CORE-1").queryKey, summary("doc", 4));
  await waitFor(() => expect(reported.at(-1)).toBeUndefined());

  const query = queryClient
    .getQueryCache()
    .find({ queryKey: issueSummaryQuery("CORE-1").queryKey });
  expect(query?.getObserversCount()).toBe(1);
  stop();
  expect(query?.getObserversCount()).toBe(0);
});

test.each(["image", "file", "doc"] as const)(
  "a picture keeps the version that it names where the file is now a %s, and a link has a thumbnail of an image alone",
  async (kind) => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const reported: (string | undefined)[] = [];
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([{ ...pictureDocument("shot-png"), kind, latest_version: 3 }])
    );
    const route = { key: "CORE-1", kind: "artifact", slug: "shot-png", version: 1 } as const;
    const address = "/api/v2/artifacts/artifact-shot-png/versions/1";
    const stop = watchPicturePath(queryClient, route, (path) => reported.push(path));
    const link = renderTarget(queryClient, route);
    try {
      expect(reported).toEqual([undefined]);
      await waitFor(() => expect(link.result.current.title).toBe("shot-png"));
      expect(reported.at(-1)).toBe(address);
      expect(link.result.current.picture).toBe(kind === "image" ? address : undefined);
    } finally {
      link.unmount();
      stop();
      getIssueSummary.mockRestore();
    }
  }
);

test("watchPicturePath answers undefined at once for a reference to no artifact", () => {
  const reported: (string | undefined)[] = [];
  watchPicturePath(new QueryClient(), { id: "ask-1", key: "CORE-1", kind: "ask" }, (path) =>
    reported.push(path)
  );
  expect(reported).toEqual([undefined]);
});

function renderTarget(queryClient: QueryClient, route: Parameters<typeof useReferenceTarget>[0]) {
  return renderHook(() => useReferenceTarget(route, { text: false }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
}

test("a mounted target follows issue, document, agent artifact and message routes without accepting old answers", async () => {
  const reads = spyReads();
  const oldIssue = Promise.withResolvers<IssueReferenceSummary>();
  const oldDocument = Promise.withResolvers<ArtifactV2>();
  const oldArtifact = Promise.withResolvers<ArtifactV2>();
  const oldMessage = Promise.withResolvers<MessageRead>();
  const summary: IssueReferenceSummary = {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Ship the repair",
  };
  reads.getIssueSummary.mockImplementation((key) =>
    key === "CORE-2"
      ? oldIssue.promise
      : Promise.resolve(
          key === "CORE-3"
            ? { ...summary, key, status: "done", title: "Confirm the release" }
            : summary
        )
  );
  reads.getProjectArtifact.mockImplementation((_project, slug) =>
    slug === "old-md"
      ? oldDocument.promise
      : Promise.resolve(namedRow({ id: "doc-9", name: "Runbook.md", slug: "runbook-md" }))
  );
  const picture = documentRow({
    ...artifactFixture("picture-1", "face-png"),
    issue_key: null,
    kind: "image",
    name: "face.png",
    project: "",
    ref_key: "agent/ses-1/face-png",
    session_id: "ses-1",
    versions: [
      { authors: [], created_at: "2026-12-01T00:00:00Z", named: false, number: 2, summary: null },
      { authors: [], created_at: "2026-12-02T00:00:00Z", named: false, number: 7, summary: null },
    ],
  });
  const getAgentArtifact = spyOn(api, "getAgentArtifact").mockImplementation((_session, slug) =>
    slug === "old-png" ? oldArtifact.promise : Promise.resolve(picture)
  );
  const message: MessageRead = {
    message: {
      author: { id: "alice", kind: "user" },
      body: "Ship on Friday.",
      broadcast_id: null,
      created_at: "2026-12-01T00:00:00Z",
      deliveries: [],
      id: "m-1",
      in_reply_to: null,
      issue_key: "CORE-1",
      reply_block: null,
      target: null,
      ...messageCorrectionFields(),
    },
    replies: [],
  };
  reads.getMessage.mockImplementation((_key, id) =>
    id === "m-2" ? oldMessage.promise : Promise.resolve(message)
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const initialProps: { route: DispatchReferenceRoute | undefined } = { route: undefined };
  const hook = renderHook(
    ({ route }: { route: DispatchReferenceRoute | undefined }) => ({
      href: useReferenceHref(route),
      target: useReferenceTarget(route, { text: false }),
    }),
    {
      initialProps,
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  const shown = () => {
    const { href, target } = hook.result.current;
    return {
      href,
      missing: target.missing,
      picture: target.picture,
      refused: target.refused,
      status: target.status,
      title: target.title,
    };
  };
  try {
    const absent = shown();
    expect(absent).toEqual({
      href: undefined,
      missing: false,
      picture: undefined,
      refused: false,
      status: undefined,
      title: undefined,
    });
    hook.rerender({ route: { key: "CORE-1", kind: "issue" } });
    await waitFor(() =>
      expect(shown()).toEqual({
        href: "/issues/CORE-1",
        missing: false,
        picture: undefined,
        refused: false,
        status: "in_progress",
        title: "Ship the repair",
      })
    );
    hook.rerender({ route: { key: "CORE-2", kind: "issue" } });
    expect(hook.result.current.target.title).toBeUndefined();
    expect(reads.getIssueSummary).toHaveBeenCalledWith("CORE-2");
    hook.rerender({ route: { key: "CORE-3", kind: "issue" } });
    await waitFor(() => expect(hook.result.current.target.title).toBe("Confirm the release"));
    expect(hook.result.current.target.status).toBe("done");
    await act(async () => oldIssue.resolve({ ...summary, key: "CORE-2", title: "Old issue" }));
    await waitFor(() =>
      expect(client.getQueryData(issueSummaryQuery("CORE-2").queryKey)).toHaveProperty(
        "title",
        "Old issue"
      )
    );
    expect(hook.result.current.target.title).toBe("Confirm the release");
    expect(hook.result.current.target.status).toBe("done");
    hook.rerender({ route: { kind: "document", project: "CORE", slug: "runbook-md" } });
    await waitFor(() =>
      expect(shown()).toEqual({
        href: "/projects/CORE/documents/runbook-md",
        missing: false,
        picture: undefined,
        refused: false,
        status: undefined,
        title: "Runbook.md",
      })
    );

    hook.rerender({ route: { kind: "document", project: "CORE", slug: "old-md" } });
    expect(hook.result.current.target.title).toBeUndefined();
    expect(reads.getProjectArtifact).toHaveBeenCalledWith("CORE", "old-md");
    hook.rerender({ route: { kind: "agent-artifact", session: "ses-1", slug: "face-png" } });
    await waitFor(() =>
      expect(shown()).toEqual({
        href: "/agents/ses-1/artifacts/face-png",
        missing: false,
        picture: "/api/v2/artifacts/picture-1/versions/7",
        refused: false,
        status: undefined,
        title: "face.png",
      })
    );
    await act(async () =>
      oldDocument.resolve(namedRow({ id: "old-doc", name: "Old document.md", slug: "old-md" }))
    );
    await waitFor(() =>
      expect(client.getQueryData(documentSummaryQuery("CORE", "old-md").queryKey)).toHaveProperty(
        "name",
        "Old document.md"
      )
    );
    expect(hook.result.current.target.title).toBe("face.png");
    expect(hook.result.current.target.picture).toBe("/api/v2/artifacts/picture-1/versions/7");

    hook.rerender({ route: { kind: "agent-artifact", session: "ses-1", slug: "old-png" } });
    expect(hook.result.current.target.picture).toBeUndefined();
    expect(getAgentArtifact).toHaveBeenCalledWith("ses-1", "old-png");
    hook.rerender({ route: { id: "m-1", key: "CORE-1", kind: "message" } });
    await waitFor(() =>
      expect(shown()).toEqual({
        href: "/issues/CORE-1/messages/m-1",
        missing: false,
        picture: undefined,
        refused: false,
        status: undefined,
        title: "Ship on Friday.",
      })
    );
    await act(async () =>
      oldArtifact.resolve({
        ...picture,
        id: "old-picture",
        name: "Old picture.png",
        ref_key: "agent/ses-1/old-png",
        slug: "old-png",
      })
    );
    await waitFor(() =>
      expect(client.getQueryData(agentArtifactQuery("ses-1", "old-png").queryKey)).toHaveProperty(
        "name",
        "Old picture.png"
      )
    );
    expect(hook.result.current.target.title).toBe("Ship on Friday.");
    expect(hook.result.current.target.picture).toBeUndefined();

    hook.rerender({ route: { id: "m-2", key: "CORE-1", kind: "message" } });
    expect(hook.result.current.target.title).toBeUndefined();
    expect(reads.getMessage).toHaveBeenCalledWith("CORE-1", "m-2");
    hook.rerender({ route: undefined });
    expect(shown()).toEqual(absent);
    await act(async () =>
      oldMessage.resolve({
        ...message,
        message: { ...message.message, body: "Old message", id: "m-2" },
      })
    );
    await waitFor(() =>
      expect(client.getQueryData(messageQuery("CORE-1", "m-2").queryKey)).toHaveProperty(
        "message.body",
        "Old message"
      )
    );
    expect(shown()).toEqual(absent);
  } finally {
    hook.unmount();
    client.clear();
    getAgentArtifact.mockRestore();
  }
});

test("a mounted target clears missing and refused answers when its route changes", async () => {
  const reads = spyReads();
  reads.getProjectArtifact.mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no document" })
  );
  reads.getMessage.mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "message refused" })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderHook(
    ({ route }: { route: DispatchReferenceRoute | undefined }) =>
      useReferenceTarget(route, { text: false }),
    {
      initialProps: { route: { kind: "document", project: "CORE", slug: "missing-md" } },
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  try {
    await waitFor(() => expect(hook.result.current.missing).toBe(true));
    expect(hook.result.current.refused).toBe(false);
    expect(hook.result.current.title).toBeUndefined();
    hook.rerender({ route: { key: "CORE-1", kind: "issue" } });
    await waitFor(() => expect(hook.result.current.title).toBe("Design decision"));
    expect(hook.result.current.missing).toBe(false);
    expect(hook.result.current.refused).toBe(false);
    hook.rerender({ route: { id: "m-1", key: "CORE-1", kind: "message" } });
    await waitFor(() => expect(hook.result.current.refused).toBe(true));
    expect(hook.result.current.missing).toBe(false);
    expect(hook.result.current.title).toBeUndefined();
    hook.rerender({ route: undefined });
    expect(hook.result.current.missing).toBe(false);
    expect(hook.result.current.refused).toBe(false);
    expect(hook.result.current.title).toBeUndefined();
  } finally {
    hook.unmount();
    client.clear();
  }
});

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

test("artifactAtAddress finds an artifact by slug first, then a document by a name that it alone has, and nothing else", () => {
  const artifacts = [
    { id: "notes", kind: "doc", name: "launch-notes", slug: "notes-md" },
    { id: "shot", kind: "image", name: "shot", slug: "shot-png" },
    { id: "plan", kind: "doc", name: "notes-md", slug: "plan" },
    { id: "log-1", kind: "doc", name: "log.md", slug: "log-md" },
    { id: "log-2", kind: "doc", name: "log.md", slug: "log-md-2" },
  ];
  expect(artifactAtAddress(artifacts, "log.md")).toBeUndefined();
  expect(artifactAtAddress(artifacts, "log-md-2")?.id).toBe("log-2");
  expect(artifactAtAddress(artifacts, "notes-md")?.id).toBe("notes");
  expect(artifactAtAddress(artifacts, "launch-notes")?.id).toBe("notes");
  expect(artifactAtAddress(artifacts, "shot-png")?.id).toBe("shot");
  expect(artifactAtAddress(artifacts, "shot")).toBeUndefined();
  expect(artifactAtAddress(artifacts, "missing")).toBeUndefined();
  expect(artifactAtAddress(undefined, "notes-md")).toBeUndefined();
  expect(artifactAtAddress(null, "notes-md")).toBeUndefined();
});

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

test("hovering an issue whose held answer is old still reads it in the hover's delay", async () => {
  const reads = spyReads();
  const queryClient = new QueryClient();
  queryClient.setQueryData(
    ["issue", "CORE-1"],
    { artifacts: [{ id: "spec-1", kind: "doc" }], key: "CORE-1", primary_artifact_id: "spec-1" },
    { updatedAt: Date.now() - 600_000 }
  );
  prefetchReference(queryClient, { key: "CORE-1", kind: "issue" });
  await expectKeys(queryClient, [
    ["issue", "CORE-1"],
    ["artifact", "spec-1", "text"],
  ]);
  expect(reads.getIssue, "the hover left its held answer unrefreshed").toHaveBeenCalledTimes(1);
});
