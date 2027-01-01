import { afterEach, expect, mock, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { discardPendingEdits, readKeptRows } from "@legion/proof-editor/pending-store";
import { savedChangesBy, serverWith, typeInto } from "@legion/proof-editor/testing";
import { focusManager, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../__tests__/document-runtime";
import { onFakeClock, tick } from "../__tests__/fake-clock";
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
import { readWholeTree } from "../features/conversation-tree/useConversationTree";
import { liveTextQueryOptions, readLiveTextAnew } from "../features/doc/live-text";
import { DocumentRuntime } from "../features/doc/runtime";
import { GitHubLink } from "../features/issue/GitHubLink";
import { KeptEditsLine, KeptEditsPanel } from "../features/kept-edits/KeptEdits";
import { type ListingRead, useIssueTableItems } from "../features/project/issues-table-data";
import { pushDeviceQuery } from "../features/push/browser-push";
import { type StepsCatchUpStart, useStepsCatchUp } from "../features/steps/steps-catch-up";
import { api, createApiClient } from "./client";
import { liveSocketFor } from "./live-socket";
import { inboxQuery, issueStepsQuery } from "./queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./query-client";
import { refreshQueries } from "./query-refresh";
import { backgroundRead, readingAs } from "./read-purpose";
import type { IssueSummary, LiveServerFrame } from "./types";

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

test("every page of a gap that a person loads by its line is the person's read", async () => {
  const sockets = installFakeLiveSockets();
  const client = page();
  undo.push(() => {
    liveSocketFor(client).close();
    sockets.restore();
  });
  let refuses = true;
  answerWith((url) => {
    const before = url.searchParams.get("before");
    if (before === "before t9" && refuses) return Response.json({}, { status: 500 });
    if (before === "before t9") return historyPage([turn("t8", 8, 1)], "before t8");
    if (before === "before t8") return historyPage([turn("t7", 7, 1)], "before t7");
    return historyPage([turn("t1", 1, 1), turn("t6", 6, 1)]);
  });
  const receive = (frame: object) => {
    const socket = sockets.latest();
    const { sub } = socket.subscribed("agent");
    act(() => socket.receive({ ...frame, sub, type: "agent" } as LiveServerFrame));
  };
  const replay = (frames: AgentStreamFrame[], earlier: string | null) =>
    receive({ data: { earlier, frames, session_id: SESSION, v: 1 }, event: "replay" });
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

test("kept edits whose document refuses the connection read its text again in the background", async () => {
  const id = "kept-edits-refused-connection";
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
    act(document.refuse);
    await waitFor(() => expect(words("/text").length).toBeGreaterThan(1));
    expect(words("/text")).toEqual(["initial", "background"]);
  } finally {
    view.unmount();
    await discardPendingEdits((await readKeptRows(id, "alice")).map(({ key }) => key));
  }
});
