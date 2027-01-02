import { beforeAll, expect, jest, spyOn } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { createProofEditor, type ProofEditorHandle } from "@legion/proof-editor";
import { TextSelection, Y } from "@legion/proof-editor/testing";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { Link, MemoryRouter } from "react-router-dom";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { issueSummary } from "../../__tests__/issue-picks";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  NetworkError,
  REQUEST_DEADLINE_MS,
  RequestTimeoutError,
} from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { documentIssueQuery } from "../../api/issue-query";
import { liveSocketFor } from "../../api/live-socket";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS } from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useFocusAfterPress } from "../../components/press-focus";
import { classifyIssueQueryParagraph, DocumentParagraphs } from "../doc/document-paragraphs";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssueListReference } from "../refs/routes";
import { StandaloneParagraphClassifier } from "../refs/standalone-paragraphs";
import { WHOLE_TEXT } from "../refs/task-comments";
import { IssueQueryTable } from "./IssueQueryTable";

type Filters = NonNullable<Parameters<typeof api.get<"/api/v2/issues">>[2]>;

interface TestPage {
  readonly items: readonly (typeof issueSummary & { readonly last_event_id: number })[];
  readonly limit: number;
  readonly offset: number;
  readonly total: number;
}

function page(title?: string): TestPage {
  const items = title === undefined ? [] : [{ ...issueSummary, title, last_event_id: 1 }];
  return { items, limit: 250, offset: 0, total: items.length };
}

function answerIssues(
  answer: (filters: Filters, signal: AbortSignal | undefined) => TestPage | Promise<TestPage>
) {
  return spyOn(api, "get").mockImplementation(async (path, _, filters, options) => {
    if (path !== "/api/v2/issues") throw new Error(`Unexpected read ${path}`);
    return (await answer(filters as Filters, options?.signal)) as never;
  });
}

function queryOf(text: string) {
  const query = parseIssueListReference(`dispatch://issues?${text}`);
  if (query === undefined) throw new Error(`Invalid issue query fixture ${text}`);
  return query;
}

function tracksRows(): () => void {
  const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return /^list[123]-scroll$/.test(this.dataset.testid ?? "")
        ? 600
        : (height?.get?.call(this) ?? 0);
    },
  });
  return () => {
    if (height === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    else Object.defineProperty(HTMLElement.prototype, "clientHeight", height);
  };
}

interface MountedDocument {
  redraw(): void;
  stop(): void;
}

function mountDocument(client: QueryClient, draw: () => ReactNode): MountedDocument {
  client.setQueryDefaults(["user-state"], { staleTime: "static" });
  client.setQueryData(["user-state"], {});
  const view = () => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Link to="?list1.status=done">Show Done here</Link>
          {draw()}
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const mounted = render(view());
  return {
    redraw() {
      mounted.rerender(view());
    },
    stop() {
      mounted.unmount();
    },
  };
}

function drawTable(source: string) {
  return <IssueQueryTable query={queryOf(source)} stateKey="list1" />;
}

function showMarkdown(markdown: string): ReactNode {
  return (
    <StandaloneParagraphClassifier.Provider value={classifyIssueQueryParagraph}>
      <MarkdownBody
        markdown={markdown}
        resolveReferences={false}
        standaloneParagraphs
        taskComments={WHOLE_TEXT}
      />
    </StandaloneParagraphClassifier.Provider>
  );
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const original = "dispatch://issues?status=todo";
const invalid = "dispatch://issues?status=tod";
const untouched = "dispatch://issues?label=untouched";
const draft = "dispatch://issues?project=CORE&label=rea";
const edited = "dispatch://issues?project=CORE&project=OTHER&label=ready&status=todo&priority=P2";
const added = "dispatch://issues?priority=P0";

function replaceFirstLine(editor: ProofEditorHandle, source: string): void {
  const { view } = editor;
  const first = view.state.doc.firstChild;
  if (first === null) throw new Error("The editor has no first paragraph");
  view.dispatch(view.state.tr.replaceWith(1, first.nodeSize - 1, view.state.schema.text(source)));
}

function appendLine(editor: ProofEditorHandle, source: string): void {
  const { view } = editor;
  const { doc, schema, tr } = view.state;
  view.dispatch(tr.insert(doc.content.size, schema.node("paragraph", null, schema.text(source))));
}

test.each([
  { offers: false, status: 403 },
  { offers: true, status: 503 },
])(
  "issues of a query that Dispatch answers with $status offer Retry: $offers",
  async ({ offers, status }) => {
    const get = answerIssues(() => {
      throw new ApiError(status, { code: "TEST", error: "no" });
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const mounted = mountDocument(client, () => drawTable("status=todo"));
    try {
      expect(await screen.findByRole("alert")).toHaveTextContent("Could not load issues.");
      expect(screen.queryAllByRole("button", { name: "Retry loading issues" })).toHaveLength(
        offers ? 1 : 0
      );
    } finally {
      mounted.stop();
      get.mockRestore();
    }
  }
);

test("issues refused in the background while the focus stands on their Retry leave the focus in the table", async () => {
  let status = 503;
  const get = answerIssues(() => {
    throw new ApiError(status, { code: "TEST", error: "no" });
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const mounted = mountDocument(client, () => drawTable("status=todo"));
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const retry = await screen.findByRole("button", { name: "Retry loading issues" });
    act(() => retry.focus());
    status = 403;
    await act(() => client.refetchQueries({ type: "active" }));
    expect(retry).not.toBeInTheDocument();
    await waitFor(() => expect(document.activeElement).not.toBe(document.body));
    expect(screen.getByRole("region", { name: "Issues" })).toContainElement(
      document.activeElement as HTMLElement
    );
  } finally {
    stopFocusFixup();
    mounted.stop();
    get.mockRestore();
  }
});

for (const owner of ["editor", "Markdown reader"] as const) {
  test(`a document query waits for typing to settle and keeps the untouched table in the ${owner}`, async () => {
    const sent: Filters[] = [];
    const narrowed = Promise.withResolvers<TestPage>();
    const get = answerIssues((filters) => {
      sent.push(filters);
      if (filters.status?.includes("done")) return narrowed.promise;
      return page(filters.label?.includes("untouched") ? "Untouched issue" : undefined);
    });
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: 30_000 } } });
    const root = document.createElement("div");
    const ydoc = new Y.Doc();
    const restoreHeight = tracksRows();
    let editor: ProofEditorHandle | undefined;
    let mounted: MountedDocument | undefined;
    let fakeClock = false;
    let markdown = `${original}\n\n${untouched}`;
    try {
      if (owner === "editor") {
        document.body.append(root);
        editor = await createProofEditor(root, {
          heatMapMode: "hidden",
          onMarkClick: () => {},
          onMarkHover: () => {},
          user: { color: "#0369a1", name: "reader" },
          undo: "local",
          ydoc,
        });
        editor.setMarkdown(markdown);
        editor.reveal();
      }
      mounted = mountDocument(client, () =>
        editor === undefined ? (
          showMarkdown(markdown)
        ) : (
          <DocumentParagraphs classifier={classifyIssueQueryParagraph} editor={editor} />
        )
      );
      const table = await screen.findByRole("region", { name: "Issues: Label untouched" });
      const row = await within(table).findByRole("link", { name: "CORE-1 Untouched issue" });
      expect(sent).toHaveLength(2);
      expect(sent).toContainEqual(expect.objectContaining({ status: ["todo"], offset: 0 }));
      expect(sent).toContainEqual(expect.objectContaining({ label: ["untouched"], offset: 0 }));
      expect(within(table).getByTestId("list2-scroll")).toBeDefined();

      jest.useFakeTimers();
      fakeClock = true;
      const change = async (first: string, extra?: string) => {
        if (editor === undefined) {
          markdown = [first, untouched, extra].filter(Boolean).join("\n\n");
          mounted?.redraw();
        } else {
          const handle = editor;
          await act(async () => {
            replaceFirstLine(handle, first);
            if (extra !== undefined) appendLine(handle, extra);
          });
        }
        await tick(0);
      };

      await change(invalid);
      expect(screen.getByText(invalid)).toBeDefined();
      expect(screen.getByRole("region", { name: "Issues: Label untouched" })).toBe(table);
      expect(within(table).getByTestId("list1-scroll")).toBeDefined();
      expect(within(table).getByRole("link", { name: "CORE-1 Untouched issue" })).toBe(row);
      expect(sent).toHaveLength(2);

      await change(draft);
      await tick(600);
      await change(edited, added);
      await tick(900);
      expect(sent).toHaveLength(2);
      expect(within(table).getByTestId("list2-scroll")).toBeDefined();
      expect(within(table).getByRole("link", { name: "CORE-1 Untouched issue" })).toBe(row);

      await tick(150);
      expect(sent.slice(2)).toHaveLength(2);
      expect(sent.slice(2)).toContainEqual(expect.objectContaining({ priority: ["0"], offset: 0 }));
      expect(sent.slice(2)).toContainEqual(
        expect.objectContaining({
          project: ["CORE", "OTHER"],
          label: ["ready"],
          status: ["todo"],
          priority: ["2"],
          offset: 0,
        })
      );

      await userOnFakeClock().click(screen.getByRole("link", { name: "Show Done here" }));
      await tick(0);
      expect(sent).toHaveLength(5);
      expect(sent[4]).toEqual(
        expect.objectContaining({ label: ["ready"], status: ["done"], priority: ["2"], offset: 0 })
      );
      const changed = within(
        screen.getByRole("region", { name: "Issues: Project CORE, OTHER; Label ready" })
      );
      expect(changed.getByText("Loading issues…")).toBeDefined();
      await act(async () => narrowed.resolve(page()));
      expect(changed.getByText("No issues match these filters.")).toBeDefined();

      if (editor !== undefined) {
        const { view } = editor;
        const beforeSplit = view.state.doc;
        const start = beforeSplit.child(0).nodeSize + 1;
        const press = (key: string, ctrlKey = false) =>
          view.someProp("handleKeyDown", (handle) =>
            handle(view, new KeyboardEvent("keydown", { key, ctrlKey }))
          );
        await act(async () => {
          view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, start)));
          expect(press("Enter")).toBe(true);
        });
        await tick(0);
        expect(view.state.doc.childCount).toBe(beforeSplit.childCount + 1);
        expect(view.state.doc.child(1).textContent).toBe("");
        expect(view.state.doc.child(2).textContent).toBe(untouched);
        expect(screen.getByRole("link", { name: "CORE-1 Untouched issue" })).toBeDefined();
        expect(sent).toHaveLength(5);

        await act(async () => expect(press("z", true)).toBe(true));
        await tick(0);
        expect(view.state.doc.childCount).toBe(beforeSplit.childCount);
        expect(screen.getByRole("link", { name: "CORE-1 Untouched issue" })).toBeDefined();
        expect(sent).toHaveLength(5);
      }
    } finally {
      mounted?.stop();
      if (fakeClock) realClock();
      try {
        await editor?.destroy();
      } finally {
        ydoc.destroy();
        root.remove();
        client.clear();
        get.mockRestore();
        restoreHeight();
        narrowed.resolve(page());
      }
    }
  });
}

function LiveIssueTable(): ReactNode {
  useEventFeed();
  return drawTable("project=CORE");
}

const revoked: DispatchEvent = {
  actor: { id: "owner", kind: "user" },
  created_at: issueSummary.created_at,
  id: 11,
  issue_key: null,
  notify: false,
  seq: 11,
  type: "project.access_changed",
  project: "CORE",
  payload: { change: "person_removed", project: "CORE" },
};

for (const boundary of ["access revocation", "an incomplete replay"] as const) {
  test(`a document query clears visible rows and rejects an old read at ${boundary}`, async () => {
    const stale = Promise.withResolvers<TestPage>();
    const fresh = Promise.withResolvers<TestPage>();
    const signals: (AbortSignal | undefined)[] = [];
    const get = answerIssues((_, signal) => {
      signals.push(signal);
      if (signals.length === 1) return page("Private before the boundary");
      if (signals.length === 2) return stale.promise;
      return fresh.promise;
    });
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: 30_000 } } });
    client.setQueryData(["whoami"], { event_head: "10", kind: "user", login: "reader" });
    const sockets = installFakeLiveSockets();
    const restoreHeight = tracksRows();
    const { queryKey } = documentIssueQuery(queryOf("project=CORE"));
    let mounted: MountedDocument | undefined;
    let fakeClock = false;
    focusManager.setFocused(true);
    try {
      mounted = mountDocument(client, () => <LiveIssueTable />);
      await screen.findByRole("link", { name: "CORE-1 Private before the boundary" });
      expect(signals).toHaveLength(1);
      const socket = sockets.latest();
      await act(async () => socket.open());
      const { sub } = socket.subscribed("events");
      expect(socket.subscribed("events").resume).toEqual({ since: "10" });
      await act(async () =>
        socket.receive({ type: "events_start", sub, since: "10", replay_complete: true })
      );
      jest.useFakeTimers();
      fakeClock = true;

      const replay = async (replayComplete: boolean) => {
        await act(async () => {
          sockets.latest().drop(4001);
          const resumed = sockets.latest();
          resumed.open();
          expect(resumed.subscribed("events").resume).toEqual({ since: "10" });
          resumed.receive({
            type: "events_start",
            sub: resumed.subscribed("events").sub,
            since: replayComplete ? "10" : "20",
            replay_complete: replayComplete,
          });
        });
      };

      let read = Promise.resolve();
      await act(async () => {
        read = client.refetchQueries({ queryKey, exact: true });
      });
      expect(signals).toHaveLength(2);
      expect(signals[1]?.aborted).toBe(false);
      if (boundary === "an incomplete replay") {
        await replay(true);
        expect(
          screen.getByRole("link", { name: "CORE-1 Private before the boundary" })
        ).toBeDefined();
        expect(signals[1]?.aborted).toBe(false);
      }
      if (boundary === "access revocation") {
        await act(async () => socket.receive({ type: "event", sub, id: "11", event: revoked }));
      } else {
        await replay(false);
      }
      expect(screen.queryByRole("link", { name: "CORE-1 Private before the boundary" })).toBeNull();
      expect(client.getQueryData(queryKey)).toBeUndefined();
      expect(signals[1]?.aborted).toBe(true);
      expect(signals).toHaveLength(2);

      await act(async () => {
        stale.resolve(page("Late private answer"));
        await read;
      });
      expect(screen.queryByRole("link", { name: "CORE-1 Late private answer" })).toBeNull();
      expect(client.getQueryData(queryKey)).toBeUndefined();
      await tick(MIN_REFETCH_INTERVAL_MS);
      expect(signals).toHaveLength(3);
      expect(signals[2]?.aborted).toBe(false);

      await act(async () => fresh.resolve(page("Authorized after the boundary")));
      expect(
        screen.getByRole("link", { name: "CORE-1 Authorized after the boundary" })
      ).toBeDefined();
      await tick(100);
      expect(screen.queryByRole("link", { name: "CORE-1 Late private answer" })).toBeNull();
      expect(
        screen.getByRole("link", { name: "CORE-1 Authorized after the boundary" })
      ).toBeDefined();
    } finally {
      mounted?.stop();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
      get.mockRestore();
      restoreHeight();
      focusManager.setFocused(undefined);
      stale.resolve(page());
      fresh.resolve(page());
      if (fakeClock) realClock();
    }
  });
}

for (const [outage, title] of [
  ["failed", "a document query whose read failed in an outage is read again once the feed is back"],
  ["hung", "a document query whose read hung in an outage is read again once the feed is back"],
  [
    "refused",
    "a document query refused in an outage shows its error and is read again once the feed is back",
  ],
  ["answered", "a document query answered before the feed is back is not read again"],
] as const) {
  test(title, async () => {
    const hung = Promise.withResolvers<TestPage>();
    const signals: (AbortSignal | undefined)[] = [];
    let away = false;
    const get = answerIssues((_, signal) => {
      signals.push(signal);
      if (!away || outage === "answered") return page(`Read ${signals.length}`);
      if (outage === "hung") return hung.promise;
      if (outage === "refused") throw refusal();
      throw new NetworkError("/api/v2/issues", new TypeError("Failed to fetch"));
    });
    const client = new QueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
    client.setQueryData(["whoami"], { event_head: "10", kind: "user", login: "reader" });
    const sockets = installFakeLiveSockets();
    const restoreHeight = tracksRows();
    let mounted: MountedDocument | undefined;
    let fakeClock = false;
    const startFeed = () =>
      act(async () => {
        const socket = sockets.latest();
        socket.open();
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "10", replay_complete: true });
      });
    focusManager.setFocused(true);
    try {
      mounted = mountDocument(client, () => <LiveIssueTable />);
      await screen.findByRole("link", { name: "CORE-1 Read 1" });
      await startFeed();
      jest.useFakeTimers();
      fakeClock = true;
      await tick(MIN_REFETCH_INTERVAL_MS);

      away = true;
      await act(async () => sockets.latest().restart());
      await tick(2_000);
      const sent = { failed: 4, hung: 2, refused: 2, answered: 2 }[outage];
      expect(signals).toHaveLength(sent);
      const says = (text: string) => screen.queryByText(text) !== null;
      const kept = `CORE-1 Read ${outage === "answered" ? 2 : 1}`;
      expect({
        error: says("Could not load issues."),
        line: says("Could not refresh the issues. Showing what was last loaded."),
        row: screen.queryByRole("link", { name: kept }) !== null,
      }).toEqual({
        error: outage === "refused",
        line: outage === "failed",
        row: outage !== "refused",
      });

      away = false;
      await startFeed();
      for (let heartbeat = 0; heartbeat < 8; heartbeat += 1) {
        await tick(15_000, 5_000);
        if (outage === "hung" && heartbeat === 1) {
          hung.reject(new RequestTimeoutError("/api/v2/issues", REQUEST_DEADLINE_MS));
        }
        await act(async () => sockets.latest().receive({ type: "heartbeat" }));
      }
      const last = { failed: 5, hung: 4, refused: 3, answered: 2 }[outage];
      expect(signals).toHaveLength(last);
      expect(screen.getByRole("link", { name: `CORE-1 Read ${last}` })).toBeDefined();
      expect(screen.queryByText(/^Could not (load|refresh) /)).toBeNull();
    } finally {
      mounted?.stop();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
      get.mockRestore();
      restoreHeight();
      focusManager.setFocused(undefined);
      hung.resolve(page());
      if (fakeClock) realClock();
    }
  });
}

test("a document query displays simple labels and quotes a label containing commas, quotes or backslashes", () => {
  const get = answerIssues(() => page());
  const client = new QueryClient();
  let source = "label=dispatch-ux";
  let mounted: MountedDocument | undefined;
  try {
    mounted = mountDocument(client, () => drawTable(source));
    expect(screen.getByText("Label: dispatch-ux")).toBeDefined();
    source = "label=a&label=b";
    mounted.redraw();
    expect(screen.getByText("Label: a, b")).toBeDefined();
    source = "label=a%2C+b";
    mounted.redraw();
    expect(screen.getByText('Label: "a, b"')).toBeDefined();
    source = "label=a%22b&label=c%5Cd";
    mounted.redraw();
    expect(screen.getByText(String.raw`Label: "a\"b", "c\\d"`)).toBeDefined();
  } finally {
    mounted?.stop();
    client.clear();
    get.mockRestore();
  }
});

function PageWithTable(): ReactNode {
  const main = useRef<HTMLElement>(null);
  useFocusAfterPress(main);
  return (
    <main ref={main} tabIndex={-1}>
      <a href="#before">A link before the table</a>
      {drawTable("project=CORE")}
    </main>
  );
}

async function withTable(
  first: () => TestPage | Promise<TestPage>,
  body: (page: {
    readonly answer: (next: () => TestPage | Promise<TestPage>) => void;
    readonly readAgain: () => Promise<void>;
    readonly sent: () => number;
  }) => Promise<void>
): Promise<void> {
  let next = first;
  const get = answerIssues(() => next());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
  const restoreHeight = tracksRows();
  const stopFixup = emulateChromiumFocusFixup();
  const mounted = mountDocument(client, () => <PageWithTable />);
  const { queryKey } = documentIssueQuery(queryOf("project=CORE"));
  try {
    await body({
      answer: (given) => {
        get.mockClear();
        next = given;
      },
      readAgain: () => act(() => client.refetchQueries({ exact: true, queryKey })),
      sent: () => get.mock.calls.length,
    });
  } finally {
    mounted.stop();
    stopFixup();
    restoreHeight();
    client.clear();
    get.mockRestore();
  }
}

const unanswered = () => Promise.reject(noAnswer());
const drawnRow = () => screen.queryByRole("link", { name: "CORE-1 Kept issue" });

test.each(["that was loaded", "that never loaded"])(
  "Retry of an issue table in a document %s stays while its read is out, sends one read for two presses, and gives the focus to a control of the table",
  async (which) => {
    const loaded = which === "that was loaded";
    await withTable(loaded ? () => page("Kept issue") : unanswered, async (table) => {
      if (loaded) {
        await screen.findByRole("link", { name: "CORE-1 Kept issue" });
        table.answer(unanswered);
        await table.readAgain();
      }
      const retry = await screen.findByRole("button", { name: "Retry loading issues" });
      const read = Promise.withResolvers<TestPage>();
      table.answer(() => read.promise);
      await pressHeld(userEvent.setup(), retry, { name: "Retry", sent: table.sent });
      expect(retry).toHaveTextContent("Retrying…");

      await act(async () => read.resolve(page("Kept issue")));
      await afterFrameAndTasks();
      expect(drawnRow()).toBeInTheDocument();
      expect(retry).not.toBeInTheDocument();
      expect(document.activeElement).not.toHaveAttribute("href", "#before");
      expect(screen.getByRole("region", { name: "Issues: Project CORE" })).toContainElement(
        document.activeElement as HTMLElement
      );
    });
  }
);

test("the rows of an issue table in a document stay when a later read gets no answer, and go when Dispatch refuses it, until it loads again", async () => {
  await withTable(
    () => page("Kept issue"),
    async (table) => {
      const row = await screen.findByRole("link", { name: "CORE-1 Kept issue" });
      act(() => row.focus());
      table.answer(unanswered);
      await table.readAgain();
      expectKept("the issues", row, "CORE-1");

      table.answer(() => Promise.reject(refusal()));
      await table.readAgain();
      expect(drawnRow()).toBeNull();
      expect(screen.getByRole("alert")).toHaveTextContent("Could not load issues.");
      table.answer(unanswered);
      await table.readAgain();
      expect(drawnRow()).toBeNull();

      table.answer(() => page("Kept issue"));
      await userEvent.setup().click(screen.getByRole("button", { name: "Retry loading issues" }));
      expect(await screen.findByRole("link", { name: "CORE-1 Kept issue" })).toBeInTheDocument();
      expect(screen.queryByRole("alert")).toBeNull();
    }
  );
});
