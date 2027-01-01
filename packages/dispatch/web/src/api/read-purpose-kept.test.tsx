import { afterEach, expect, mock, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { discardPendingEdits, readKeptRows } from "@legion/proof-editor/pending-store";
import { savedChangesBy, serverWith, typeInto } from "@legion/proof-editor/testing";
import {
  focusManager,
  InfiniteQueryObserver,
  type InfiniteQueryObserverOptions,
  QueryClientProvider,
  type QueryKey,
  useQuery,
} from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../__tests__/document-runtime";
import { onFakeClock, tick } from "../__tests__/fake-clock";
import { afterFrameAndTasks } from "../__tests__/frames";
import { installIntersectionObserver } from "../__tests__/intersection-observer";
import { installFakeLiveSockets } from "../__tests__/live-socket-harness";
import { answerRequests } from "../__tests__/network";
import {
  artifact,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../__tests__/proof-document";
import { AgentImages } from "../features/agent-view/agent-images";
import { useAgentStream } from "../features/agent-view/useAgentStream";
import { useSubagentTranscript } from "../features/agent-view/useSubagentTranscript";
import { useVersionPages } from "../features/artifacts/useVersionPages";
import { readWholeTree } from "../features/conversation-tree/useConversationTree";
import { liveTextQueryOptions, readLiveTextAnew } from "../features/doc/live-text";
import { DocumentRuntime } from "../features/doc/runtime";
import { GitHubLink } from "../features/issue/GitHubLink";
import { useHandoffFold } from "../features/issue-page/HistoryHandoff";
import { historyLogKey } from "../features/issue-page/history-log";
import { IssueHistory } from "../features/issue-page/IssueHistory";
import { useThreadLists } from "../features/issue-page/threads/ThreadList";
import { commentThreadsQuery, THREADS_PAGE } from "../features/issue-page/threads/thread-reads";
import { KeptEditsLine, KeptEditsPanel } from "../features/kept-edits/KeptEdits";
import { PersonPage } from "../features/people/PersonPage";
import { useBoardCellRead } from "../features/project/board-cell-read";
import { type ListingRead, useIssueTableItems } from "../features/project/issues-table-data";
import { pushDeviceQuery } from "../features/push/browser-push";
import { PushBrowser } from "../features/push/PushBrowser";
import { type StepsCatchUpStart, useStepsCatchUp } from "../features/steps/steps-catch-up";
import { BOARD_PAGE_ROWS, type BoardFilters, boardPageQuery } from "./board-reads";
import { api, createApiClient } from "./client";
import { githubAccountQuery, useGitHubAccountSharing } from "./github-account";
import { liveSocketFor } from "./live-socket";
import {
  dismissedThreadsQuery,
  inboxQuery,
  issueStepsQuery,
  myAnswersQuery,
  myInboxCountQuery,
  whoAmIQuery,
} from "./queries";
import { APP_QUERY_DEFAULTS, askSignInAgain, DispatchQueryClient } from "./query-client";
import { refreshQueries } from "./query-refresh";
import { backgroundRead, readingAs } from "./read-purpose";
import { issueReferencesPageQuery } from "./reference-reads";
import type { IssueDetails, IssueSummary, LiveServerFrame } from "./types";

interface Sent {
  readonly path: string;
  readonly query: URLSearchParams;
  readonly read: string | null;
}

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
const sent: Sent[] = [];
const undo: (() => void)[] = [];

afterEach(() => {
  for (const step of undo.splice(0).reverse()) step();
  sent.splice(0);
});

function note(address: string, headers: HeadersInit | undefined): URL {
  const url = new URL(address, "http://localhost");
  sent.push({
    path: url.pathname,
    query: url.searchParams,
    read: new Headers(headers).get("Dispatch-Web-Read"),
  });
  return url;
}

function answerWith(answer: (url: URL, request: number) => Response | Promise<Response>): void {
  const network = spyOn(globalThis, "fetch").mockImplementation((async (
    input: string,
    init?: RequestInit
  ) => answer(note(input, init?.headers), sent.length)) as typeof fetch);
  undo.push(() => network.mockRestore());
}

function page(): DispatchQueryClient {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { ...APP_QUERY_DEFAULTS, retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.mount();
  undo.push(() => {
    client.unmount();
    client.clear();
  });
  return client;
}

const around =
  (client: DispatchQueryClient) =>
  ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    </MemoryRouter>
  );

const inBackground = <T,>(run: () => T): T => readingAs(backgroundRead(), run);

const words = (path = "") =>
  sent.filter((request) => request.path.includes(path)).map(({ read }) => read);

const times = (count: number, word: string) => Array.from({ length: count }, () => word);

test("each page of a conversation's tree keeps the purpose of its read, also from a restart", async () => {
  answerWith((url, request) => {
    if (request === 2) return Response.json({ code: "INVALID_QUERY" }, { status: 400 });
    const at = url.searchParams.get("cursor");
    const cursor = at === null ? "second" : at === "second" ? "third" : null;
    return Response.json({ cursor, nodes: [] });
  });

  await inBackground(() => readWholeTree("CORE-1", new AbortController().signal));

  expect(sent.map(({ query }) => query.get("cursor"))).toEqual([
    null,
    "second",
    null,
    "second",
    "third",
  ]);
  expect(words()).toEqual(times(5, "background"));
});

test("each list of a pull request's checks keeps the purpose of its read", async () => {
  const passing = (id: number) => ({
    conclusion: "success",
    id,
    name: `check ${id}`,
    status: "completed",
  });
  answerWith((url) => {
    if (url.pathname.endsWith("/pulls/7")) {
      return Response.json({ head: { sha: "abc123" }, state: "open", title: "Ship it" });
    }
    if (url.pathname.endsWith("/actions/runs")) {
      return Response.json({ workflow_runs: [] }, { headers: { "X-Dispatch-Source": "github" } });
    }
    const first = url.searchParams.get("page") === "1";
    return Response.json(
      { check_runs: first ? Array.from({ length: 100 }, (_, id) => passing(id)) : [passing(100)] },
      { headers: { "X-Dispatch-Source": "stored" } }
    );
  });
  const client = page();
  const view = render(
    <GitHubLink link={{ kind: "github_pr", url: "https://github.com/owner/repository/pull/7" }} />,
    { wrapper: around(client) }
  );
  await within(view.container).findByText("checks: success");
  sent.splice(0);

  await act(() => inBackground(() => client.refetchQueries({ queryKey: ["github-link-checks"] })));

  expect(words("/check-runs")).toEqual(times(4, "background"));
  expect(words("/actions/runs")).toEqual(times(2, "background"));
  view.unmount();
});

test("the text and the name of a document with kept edits keep the purpose of their read", async () => {
  const id = "kept-edits-keep-their-purpose";
  await savedChangesBy(
    0,
    { document: undefined, login: "alice" },
    id,
    serverWith("shared", 100),
    (browser) => typeInto(browser, " unsent")
  );
  answerWith((url) =>
    Response.json(
      url.pathname.endsWith("/text")
        ? { delete_count: 1, markdown: "shared", token: "sha256:a", unsettled: false, version: 1 }
        : { ...artifact, id }
    )
  );
  const client = page();
  const view = render(<KeptEditsLine />, { wrapper: around(client) });
  try {
    await within(view.container).findByTestId("kept-edits-line");
    sent.splice(0);

    await act(() =>
      inBackground(() => client.refetchQueries({ queryKey: ["kept-edits", "documents"] }))
    );

    expect(sent.map(({ path, read }) => [path, read])).toEqual([
      [`/api/v1/artifacts/${id}/text`, "background"],
      [`/api/v1/artifacts/${id}`, "background"],
    ]);
  } finally {
    view.unmount();
    await discardPendingEdits((await readKeptRows(id, "alice")).map(({ key }) => key));
  }
});

test("each parent above a table's issues keeps the purpose of its read", async () => {
  answerWith((url) => {
    const key = url.pathname.split("/").at(-1);
    return Response.json({ key, parent: key === "CORE-2" ? "CORE-3" : null });
  });
  const openRead: ListingRead = {
    allIn: true,
    data: [{ claim: null, key: "CORE-1", parent: "CORE-2", title: "Row" } as IssueSummary],
    isError: false,
    isPending: false,
    refetch: async () => undefined,
    total: 1,
  };
  const listing = { project: "CORE" };
  const client = page();

  const view = inBackground(() =>
    renderHook(
      () =>
        useIssueTableItems(listing, { openRead, readsRegistry: false, wantsDone: false }).ancestry,
      { wrapper: around(client) }
    )
  );

  await waitFor(() => expect(view.result.current.data?.ancestors).toHaveLength(2));
  expect(words("/issues/CORE-")).toEqual(times(2, "background"));
  view.unmount();
});

test.each([
  ["the signed-in name", "bob", "whoami"],
  ["the push key", "alice", "push"],
])("a device's push state keeps the purpose of its read for %s", async (_name, login, path) => {
  mock.module("/push-label.js", () => ({}));
  const globals: [object, string, unknown][] = [
    [navigator, "serviceWorker", { getRegistration: async () => undefined }],
    [navigator, "locks", { request: (_name: string, work: () => unknown) => work() }],
    [globalThis, "PushManager", class {}],
    [globalThis, "Notification", { permission: "granted" }],
    [globalThis, "dispatchPushLabel", { read: async () => ({ label: "Desk", login }) }],
  ];
  for (const [owner, name, value] of globals) {
    const before = Object.getOwnPropertyDescriptor(owner, name);
    Object.defineProperty(owner, name, { configurable: true, value });
    undo.push(() => {
      if (before === undefined) Reflect.deleteProperty(owner, name);
      else Object.defineProperty(owner, name, before);
    });
  }
  answerWith(() => Response.json({ kind: "user", login: "carol", public_key: null }));

  const device = await inBackground(() => page().fetchQuery(pushDeviceQuery("alice")));

  expect(device.error).toBeUndefined();
  expect(sent).toHaveLength(1);
  expect(sent[0]?.path).toContain(path);
  expect(words()).toEqual(["background"]);
});

test("a document's text that is read anew keeps the purpose of its read", async () => {
  answerWith(() => Response.json({ markdown: "Text", token: "sha256:a" }));
  await inBackground(() => readLiveTextAnew(page(), "spec"));
  expect(words()).toEqual(["background"]);
});

function StepsReader({ shown, start }: { shown: boolean; start: StepsCatchUpStart }): ReactNode {
  useQuery({ ...issueStepsQuery("CORE-1"), enabled: false });
  useStepsCatchUp("CORE-1", shown, start);
  return null;
}

const stepsStarts: readonly [string, StepsCatchUpStart, number][] = [
  ["the history in Details", "catch-up", 6],
  ["the Plan view", "once-if-unread", 0],
];

test.each(stepsStarts)(
  "a person's opening of %s is the person's read, and its timers, events and return to the page are not",
  async (_name, start, timers) => {
    answerWith(() => Response.json({ issue: "CORE-1", tasks: [] }));
    const client = page();
    undo.push(() => focusManager.setFocused(undefined));
    const steps = { exact: true, queryKey: issueStepsQuery("CORE-1").queryKey };
    await onFakeClock(async () => {
      const reader = (shown: boolean) => <StepsReader shown={shown} start={start} />;
      const view = render(reader(true), { wrapper: around(client) });
      await tick(310_000, 1_000);
      expect(words()).toEqual(["initial", ...times(timers, "background")]);

      sent.splice(0);
      act(() => refreshQueries(client, [steps]));
      await tick(310_000, 1_000);
      expect(words()).toEqual(times(7, "background"));

      sent.splice(0);
      act(() => focusManager.setFocused(false));
      await act(() => client.invalidateQueries({ ...steps, refetchType: "none" }));
      act(() => focusManager.setFocused(true));
      await tick(310_000, 1_000);
      expect(words()).toEqual(times(timers + 1, "background"));

      sent.splice(0);
      view.rerender(reader(false));
      await act(() => client.invalidateQueries({ ...steps, refetchType: "none" }));
      view.rerender(reader(true));
      await tick(310_000, 1_000);
      expect(words()).toEqual(["interactive", ...times(timers, "background")]);
      view.unmount();
    });
  }
);

const turn = (id: string, at: number, seq: number): AgentStreamFrame => ({
  kind: "message",
  message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
  seq,
  v: 1,
});

const historyPage = (frames: AgentStreamFrame[], earlier?: string) =>
  Response.json({ frames, kind: "history", session_id: SESSION, v: 1, earlier });

test("a subagent's transcript that a person brings to the front after its entry changed is the person's read", async () => {
  answerWith(() => historyPage([turn("t1", 1, 1)]));
  await onFakeClock(async () => {
    const view = renderHook(
      ({ entry, front }) => useSubagentTranscript(SESSION, "child.cursor", entry, front),
      { initialProps: { entry: "0", front: true } }
    );
    await tick(3_000);
    for (const [entry, front] of [
      ["1", true],
      ["2", false],
      ["2", true],
      ["3", true],
    ] as const) {
      view.rerender({ entry, front });
      await tick(500);
    }
    expect(words()).toEqual(["initial", "background", "interactive", "background"]);
    view.unmount();
  });
});

function agentSocketOf(client: DispatchQueryClient) {
  const sockets = installFakeLiveSockets();
  undo.push(() => {
    liveSocketFor(client).close();
    sockets.restore();
  });
  const receive = (frame: object) => {
    const socket = sockets.latest();
    const { sub } = socket.subscribed("agent");
    act(() => socket.receive({ ...frame, sub, type: "agent" } as LiveServerFrame));
  };
  const replay = (frames: AgentStreamFrame[], earlier?: string | null) =>
    receive({ data: { earlier, frames, session_id: SESSION, v: 1 }, event: "replay" });
  return { receive, replay, sockets };
}

test("the probe for an agent's older history is the person's read on the opening replay, and a background read on a later one", async () => {
  const client = page();
  const { replay, sockets } = agentSocketOf(client);
  answerWith(() =>
    Response.json({ frames: [], kind: "history", session_id: SESSION, supported: false, v: 1 })
  );
  const view = renderHook(() => useAgentStream(SESSION), { wrapper: around(client) });
  act(() => sockets.latest().open());
  await act(async () => replay([turn("t1", 1, 1)]));
  await waitFor(() => expect(view.result.current.history.control).toEqual({ kind: "unavailable" }));
  expect(words()).toEqual(["initial"]);

  await act(async () => replay([turn("t1", 1, 1)]));

  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent.map(({ query }) => query.get("before"))).toEqual(["probe", "probe"]);
  expect(words()).toEqual(["initial", "background"]);
  view.unmount();
});

test("every page of a gap that a person loads by its line is the person's read", async () => {
  const client = page();
  const { receive, replay, sockets } = agentSocketOf(client);
  let refuses = true;
  answerWith((url) => {
    const before = url.searchParams.get("before");
    if (before === "before t9" && refuses) return Response.json({}, { status: 500 });
    if (before === "before t9") return historyPage([turn("t8", 8, 1)], "before t8");
    if (before === "before t8") return historyPage([turn("t7", 7, 1)], "before t7");
    return historyPage([turn("t1", 1, 1), turn("t6", 6, 1)]);
  });
  const pages = () => sent.map(({ query, read }) => [query.get("before"), read]);

  await onFakeClock(async () => {
    const view = renderHook(() => useAgentStream(SESSION), { wrapper: around(client) });
    act(() => sockets.latest().open());
    replay([turn("t1", 1, 12)], null);
    act(() => sockets.latest().drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    act(() => sockets.latest().open());
    receive({ data: { responding: true, v: 1 }, event: "responder" });
    replay([turn("t9", 9, 102)], "before t9");
    await tick(3_000);
    expect(pages()).toEqual([["before t9", "background"]]);
    const gap = view.result.current.history.gaps[0];
    if (gap?.kind !== "gap" || !gap.error) throw new Error("the gap has no line to press");

    sent.splice(0);
    refuses = false;
    await act(() => gap.load());
    await tick(1_000);

    expect(pages()).toEqual([
      ["before t9", "interactive"],
      ["before t8", "interactive"],
      ["before t7", "interactive"],
    ]);
    expect(view.result.current.history.gaps).toEqual([]);
    view.unmount();
  });
});

test("each person's Inbox in one batch takes the purpose of the callers of that person, also for the list read in place of an unknown person's", async () => {
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    createApiClient().getMyInbox(query)
  );
  undo.push(() => getMyInbox.mockRestore());
  answerWith((url) =>
    url.searchParams.get("waiting_on") === "bob"
      ? Response.json({ code: "ASSIGNEE_NOT_ALLOWED" }, { status: 400 })
      : Response.json(
          { counts: {}, items: [], total: 0 },
          { headers: { [DISPATCH_AS_OF_HEADER]: "2026-12-01T00:00:00Z" } }
        )
  );
  const client = page();

  await Promise.all([
    inBackground(() => client.fetchQuery(inboxQuery("bob"))),
    client.fetchQuery(inboxQuery("carol")),
  ]);

  expect(sent.map(({ query, read }) => [query.get("waiting_on"), read])).toEqual([
    ["bob", "background"],
    ["carol", "initial"],
    [null, "background"],
  ]);
});

test("a background read after a person's read was cancelled is a background read", async () => {
  answerWith((_url, request) =>
    request === 1 ? new Promise<Response>(() => undefined) : Response.json({ tasks: [] })
  );
  const client = page();
  const options = issueStepsQuery("CORE-1");
  void client.fetchQuery(options).catch(() => undefined);
  await client.cancelQueries({ queryKey: options.queryKey });

  await inBackground(() => client.fetchQuery(options));

  expect(words()).toEqual(["initial", "background"]);
});

const refusal = (code: string) => Response.json({ code, error: code }, { status: 409 });

function answerDocumentWith(text: (request: number) => Response): void {
  answerRequests(
    ...documentSurfaceHandlers(),
    http.get("/api/v1/artifacts/:id/text", ({ request }) => {
      note(request.url, request.headers);
      return text(sent.length);
    })
  );
}

const liveText = () =>
  Response.json({
    delete_count: 0,
    markdown: "The live document",
    token: "sha256:live",
    unsettled: false,
    version: 1,
  });

test("a document that reads its text again by itself reads it in the background", async () => {
  answerDocumentWith((request) => (request === 1 ? refusal("DOC_NEWER_CONTENT") : liveText()));
  const { connections, refuse, view } = renderProofDocument({ queryClient: page() });
  await waitFor(() => expect(connections).toHaveLength(1));
  expect(words(), "after content this build cannot show").toEqual(["initial", "background"]);

  act(refuse);
  await waitFor(() => expect(connections).toHaveLength(2));
  expect(words(), "after the connection's refusal").toEqual([
    "initial",
    "background",
    "background",
  ]);
  view.unmount();
});

test("a blocked document that an event opens again reads its text in the background", async () => {
  answerDocumentWith((request) => (request === 1 ? refusal("DOC_SCHEMA") : liveText()));
  const client = page();
  const { connections, view } = renderProofDocument({ queryClient: client });
  await screen.findByText("DOC_SCHEMA");

  await act(() =>
    inBackground(() =>
      client.refetchQueries({ queryKey: liveTextQueryOptions(artifact.id).queryKey })
    )
  );

  await waitFor(() => expect(connections).toHaveLength(1));
  expect(words()).toEqual(["initial", "background", "background"]);
  view.unmount();
});

test("a refused picture that a replay asks for again is read in the background", async () => {
  answerWith((_url, request) =>
    request === 1
      ? refusal("AGENT_HISTORY_NO_ANSWER")
      : Response.json({
          frames: [],
          image: { data: PNG },
          kind: "history",
          session_id: SESSION,
          v: 1,
        })
  );
  const picture = (replays: number) => (
    <AgentImages
      images={[{ bytes: 68, cursor: "picture", mimeType: "image/png" }]}
      row="t1"
      session={{ replays, sessionId: SESSION }}
    />
  );
  const view = render(picture(0), { wrapper: around(page()) });
  await within(view.container).findByText("This image cannot be shown.");

  view.rerender(picture(1));

  await waitFor(() => expect(sent).toHaveLength(2));
  expect(words()).toEqual(["initial", "background"]);
  view.unmount();
});

const keptEditsSocket: readonly [string, string, (document: FakeDocumentRuntime) => void][] = [
  ["refuses the connection", "refused", (document) => document.refuse()],
  ["was deleted", "deleted", (document) => document.callbacks.at(-1)?.onDeletedSinceOpened()],
];

test.each(keptEditsSocket)(
  "kept edits whose document %s read its text again in the background",
  async (_name, what, tell) => {
    const id = `kept-edits-${what}-connection`;
    await savedChangesBy(
      0,
      { document: undefined, login: "alice" },
      id,
      serverWith("shared", 100),
      (browser) => typeInto(browser, " unsent")
    );
    answerWith((url) =>
      url.pathname.endsWith("/text")
        ? Response.json({
            delete_count: 1,
            markdown: "shared",
            token: "sha256:a",
            unsettled: false,
            version: 1,
          })
        : Response.json({ ...artifact, id })
    );
    const document = fakeDocumentRuntime({ text: "shared" });
    const view = render(
      <DocumentRuntime.Provider value={document.runtime}>
        <KeptEditsPanel artifactId={id} />
      </DocumentRuntime.Provider>,
      { wrapper: around(page()) }
    );
    try {
      await waitFor(() => expect(document.connections).toHaveLength(1));
      act(() => tell(document));
      await waitFor(() => expect(words("/text").length).toBeGreaterThan(1));
      expect(words("/text")).toEqual(["initial", "background"]);
    } finally {
      view.unmount();
      await discardPendingEdits((await readKeptRows(id, "alice")).map(({ key }) => key));
    }
  }
);

function endlessPage(url: URL): Response {
  if (url.pathname.endsWith("/events")) {
    const before = Number(url.searchParams.get("before") ?? 1_001);
    return Response.json(
      Array.from({ length: 200 }, (_, at) => ({ id: before - 1 - at, seq: before - 1 - at }))
    );
  }
  const offset = Number(url.searchParams.get("offset"));
  const rows = [{ id: `row ${offset}` }];
  return Response.json({ items: rows, limit: 1, next_cursor: "more", offset, rows, total: 1_000 });
}

function Versions(): null {
  useVersionPages("spec", 2, [], true);
  return null;
}

function History(): ReactNode {
  return (
    <IssueHistory
      activityFollowing={undefined}
      addressed={undefined}
      fold={useHandoffFold("CORE-1")}
      issue={{ artifacts: [], key: "CORE-1" } as unknown as IssueDetails}
      item={undefined}
      open
      state={undefined}
      visitMark={0}
    />
  );
}

const drawn = (list: ReactNode) => (client: DispatchQueryClient) =>
  render(list, { wrapper: around(client) }).unmount();

const pagedLists: readonly [string, QueryKey, (client: DispatchQueryClient) => void][] = [
  ["a person's page", ["people", "", "nodes"], drawn(<PersonPage />)],
  ["a document's versions", ["artifact", "spec", "versions"], drawn(<Versions />)],
  ["an issue's history", historyLogKey("CORE-1"), drawn(<History />)],
  [
    "the dismissed threads",
    dismissedThreadsQuery().queryKey,
    (client) => void client.prefetchInfiniteQuery(dismissedThreadsQuery()),
  ],
  [
    "the answers a person gave",
    myAnswersQuery().queryKey,
    (client) => void client.prefetchInfiniteQuery(myAnswersQuery()),
  ],
  [
    "an issue's references",
    issueReferencesPageQuery("CORE-1", "out").queryKey,
    (client) => void client.prefetchInfiniteQuery(issueReferencesPageQuery("CORE-1", "out")),
  ],
];

test.each(pagedLists)(
  "a next page that a person asks of %s ends the refresh that runs",
  async (_name, queryKey, open) => {
    let answers = new Promise<void>(() => undefined);
    answerWith(async (url) => {
      await answers;
      return endlessPage(url);
    });
    const client = page();
    open(client);
    await client.cancelQueries();
    const options = client.getQueryCache().find({ exact: true, queryKey })?.options;
    if (options === undefined) throw new Error("the list was never read");
    answers = Promise.resolve();
    const observer = new InfiniteQueryObserver(
      client,
      options as unknown as InfiniteQueryObserverOptions
    );
    undo.push(observer.subscribe(() => undefined));
    await observer.refetch({ cancelRefetch: false });
    await observer.fetchNextPage();
    await observer.fetchNextPage();
    expect(observer.getCurrentResult().data?.pages).toHaveLength(3);
    sent.splice(0);
    const held = Promise.withResolvers<void>();
    answers = held.promise;

    const refresh = inBackground(() => client.refetchQueries({ exact: true, queryKey }));
    await waitFor(() => expect(sent).toHaveLength(1));
    const next = observer.fetchNextPage();
    held.resolve();
    await Promise.all([refresh, next]);
    await afterFrameAndTasks();

    expect(words()).toEqual(["background", "interactive"]);
  }
);

const NO_FILTERS: BoardFilters = {};

test("the next page of a board cell whose end stays in view keeps the purpose of the cell's last read, and the page of a scroll to the end is the person's", async () => {
  const end = { current: document.createElement("button") };
  let visible = 100;
  const sight = installIntersectionObserver(() => ({ visible }));
  undo.push(sight.restore);
  let total = BOARD_PAGE_ROWS;
  answerWith((url) =>
    Response.json({
      items: [],
      limit: BOARD_PAGE_ROWS,
      offset: Number(url.searchParams.get("offset")),
      total,
    })
  );
  const client = page();
  const cell = { status: "in_progress" } as const;
  const { queryKey } = boardPageQuery("CORE", NO_FILTERS, cell);
  const refresh = () =>
    act(() => inBackground(() => client.refetchQueries({ exact: true, queryKey })));
  const pages = () => sent.map(({ query, read }) => [Number(query.get("offset")), read]);
  const view = renderHook(() => useBoardCellRead(end, "CORE", NO_FILTERS, cell), {
    wrapper: around(client),
  });
  await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("success"));
  sent.splice(0);

  total = 2 * BOARD_PAGE_ROWS;
  await refresh();
  await waitFor(() => expect(client.getQueryData(queryKey)?.pages).toHaveLength(2));
  expect(pages()).toEqual([
    [0, "background"],
    [BOARD_PAGE_ROWS, "background"],
  ]);

  sent.splice(0);
  visible = 0;
  total = 3 * BOARD_PAGE_ROWS;
  await refresh();
  await waitFor(() => expect(sight.observed()).toContain(end.current));
  await afterFrameAndTasks();
  act(() => sight.show(end.current));
  await waitFor(() => expect(client.getQueryData(queryKey)?.pages).toHaveLength(3));
  expect(pages()).toEqual([
    [0, "background"],
    [BOARD_PAGE_ROWS, "background"],
    [2 * BOARD_PAGE_ROWS, "interactive"],
  ]);
  view.unmount();
});

test("the page that fills an issue's thread list after a refresh is read in the background, and the page of Show the next 20 is the person's", async () => {
  const threads = (newest: number, count: number) =>
    Array.from({ length: count }, (_, at) => {
      const written = new Date(Date.UTC(2026, 10, 1) + (newest - at) * 60_000).toISOString();
      return {
        comment: {
          anchor: null,
          answers: null,
          ask_id: null,
          author: { id: "alice", kind: "user" },
          body: "",
          created_at: written,
          id: `comment-${newest - at}`,
          reply_block: null,
          reply_to: null,
        },
        last_activity_at: written,
        replies: [],
      };
    });
  let firstPage = THREADS_PAGE;
  answerWith((url) => {
    if (url.pathname.endsWith("/events")) return Response.json([]);
    if (url.pathname.endsWith("/me/state")) return Response.json({});
    if (url.pathname.endsWith("/me/replies")) return Response.json({ rows: [] });
    if (!url.pathname.endsWith("/comments")) {
      return Response.json({ before: null, remaining: 0, threads: [] });
    }
    const before = url.searchParams.get("before");
    if (before === null) {
      return Response.json({ before: "second", remaining: 40, threads: threads(100, firstPage) });
    }
    return before === "second"
      ? Response.json({ before: "third", remaining: 20, threads: threads(80, THREADS_PAGE) })
      : Response.json({ before: null, remaining: 0, threads: threads(60, THREADS_PAGE) });
  });
  const issue = { closed_at: null, key: "CORE-1", project: "CORE" } as IssueDetails;
  const client = page();
  const { queryKey } = commentThreadsQuery("CORE-1");
  const pages = () =>
    sent
      .filter(({ path }) => path.endsWith("/comments"))
      .map(({ query, read }) => [query.get("before"), read]);
  const view = renderHook(() => useThreadLists(issue), { wrapper: around(client) });
  await waitFor(() => expect(view.result.current.view.rows).toHaveLength(THREADS_PAGE));
  sent.splice(0);

  act(() => view.result.current.showNext());
  await waitFor(() => expect(view.result.current.view.rows).toHaveLength(2 * THREADS_PAGE));
  expect(pages()).toEqual([["second", "interactive"]]);

  sent.splice(0);
  firstPage = THREADS_PAGE / 2;
  await act(() => inBackground(() => client.refetchQueries({ exact: true, queryKey })));
  await waitFor(() => expect(client.getQueryData(queryKey)?.pages).toHaveLength(3));
  expect(pages()).toEqual([
    [null, "background"],
    ["second", "background"],
    ["third", "background"],
  ]);
  view.unmount();
});

test("the Inbox that closes old notifications after a new count is read in the background", async () => {
  answerWith(() => Response.json([]));
  const client = page();
  const notification = { close: () => undefined, tag: "ask-first" };
  client.setQueryData(pushDeviceQuery("alice").queryKey, {
    on: false,
    registration: {
      getNotifications: async () => [notification],
    } as unknown as ServiceWorkerRegistration,
    subscription: null,
  });
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 1,
    by_type: {},
    needs_you: 1,
    threads_unread: 0,
  });
  const view = render(<PushBrowser login="alice" />, { wrapper: around(client) });

  await waitFor(() => expect(words("/inbox")).toEqual(["background"]));
  view.unmount();
});

test("the first sign-in read that a message from another tab starts again keeps its purpose", async () => {
  answerWith((_url, request) =>
    request === 1
      ? new Promise<Response>(() => undefined)
      : Response.json({ event_head: "0", kind: "user", login: "alice" })
  );
  const client = page();
  client.removeQueries({ queryKey: whoAmIQuery().queryKey });
  const view = renderHook(() => useQuery(whoAmIQuery()), { wrapper: around(client) });
  await waitFor(() => expect(sent).toHaveLength(1));

  await act(() => inBackground(() => askSignInAgain(client)));

  expect(view.result.current.data?.login).toBe("alice");
  expect(words()).toEqual(["initial", "initial"]);
  view.unmount();
});

function AccountSharing(): null {
  useGitHubAccountSharing("alice", useQuery(githubAccountQuery("alice")).data);
  return null;
}

test("a GitHub account that another tab changed is read again in the background", async () => {
  answerWith(() =>
    Response.json({ connection_generation: 1, github_user_id: 7, state: "connected" })
  );
  const client = page();
  const view = render(<AccountSharing />, { wrapper: around(client) });
  const { queryKey } = githubAccountQuery("alice");
  await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("success"));
  const otherTab = new BroadcastChannel("dispatch-github-account");
  undo.push(() => otherTab.close());

  await act(async () => otherTab.postMessage({ partition: "another", principalKey: "alice" }));

  await waitFor(() => expect(words("/github-account")).toEqual(["initial", "background"]));
  view.unmount();
});
