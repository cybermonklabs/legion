import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { focusManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../__tests__/shared-api";
import { ApiError, createApiClient, type ReadAdmission } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { issueCoverageQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import { READ_SCOPE_QUIET_MS, readInBackground } from "../../api/read-purpose";
import type {
  AskRead,
  DispatchEvent,
  EventType,
  IssueReferenceSummary,
  ReferenceQuestions,
} from "../../api/types";
import { DraftPills, useDraftPills } from "../conversation/draft-pills";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { appClient } from "../issue-page/window-focus-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";
import { SEARCH_DEBOUNCE_MS } from "./useRefPicker";

/**
 * What one event costs a page in question-map requests. The page draws 50 texts through
 * `MarkdownBody`: 40 comments of CORE-1 whose text the server binds to document D, each writing
 * `#q2` and `#6224`; 5 comments of CORE-2 bound to document E, whose `copy` block is a copy of D's
 * ask; and 5 comments of CORE-3 bound to document F, which declares no question. Each row
 * refreshes the page for one event as the feed does (`eventRefreshTargets`, then
 * `refreshQueries`), runs the scheduler's timers, and counts the page's calls of
 * `GET /api/v1/references/questions`.
 *
 * The page runs on the app's client (`appClient`: a 30 s `staleTime`, a fetch on window focus
 * once stale), on the fake clock, so the scheduler's one-second interval
 * (`MIN_REFETCH_INTERVAL_MS`) and the app's staleness are moved through and never waited for.
 * The page's question maps and the ask its links read are kept fresh by events rather than by
 * that staleness (`EVENT_FRESH`), so a focus or a mount reads one of them again only while it is
 * in error (`failTheAskRead`).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(realClock);

/** The ask D's `q2` block names, which E's `copy` block carries as a copy. */
const SOURCE_ASK = "ask-1";
const SOURCE_ASK_REFERENCE = `dispatch://CORE-1/ask/${SOURCE_ASK}`;

const BOUND_TO_D: readonly TextSource[] = Array.from({ length: 40 }, (_, n) => ({
  id: `c-${n}`,
  issue: "CORE-1",
  kind: "comment",
}));
const BOUND_TO_E: readonly TextSource[] = Array.from({ length: 5 }, (_, n) => ({
  id: `e-${n}`,
  issue: "CORE-2",
  kind: "comment",
}));
const BOUND_TO_F: readonly TextSource[] = Array.from({ length: 5 }, (_, n) => ({
  id: `f-${n}`,
  issue: "CORE-3",
  kind: "comment",
}));
const TEXTS = [...BOUND_TO_D, ...BOUND_TO_E, ...BOUND_TO_F];

/** The document the server binds each text's source to (`refs.ScopeOf`): its own id for a
 *  document, else the one its comment's issue gives it here. */
function documentOf(kind: string, id: string): string {
  if (kind === "artifact") {
    return id;
  }
  for (const [prefix, document] of [
    ["c-", "doc-d"],
    ["e-", "doc-e"],
    ["f-", "doc-f"],
  ] as const) {
    if (id.startsWith(prefix)) {
      return document;
    }
  }
  throw new Error(`no text of this page has the source ${kind} ${id}`);
}

/** The page on `client`: each text in a section of its own, the one named by `without` left
 *  out. */
function PageView({ client, without }: { client: QueryClient; without?: string }): ReactNode {
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
        {TEXTS.filter((source) => source.id !== without).map((source) => (
          <section data-source={source.id} key={source.id}>
            <MarkdownBody
              taskComments={WHOLE_TEXT}
              markdown={
                source.issue === "CORE-1" ? "Holding on #q2, see #6224." : "Copied as #copy."
              }
              source={source}
            />
          </section>
        ))}
      </MemoryRouter>
    </QueryClientProvider>
  );
}

interface Page {
  readonly client: QueryClient;
  readonly getAsk: Mock<typeof api.getAsk>;
  readonly getReferenceQuestions: Mock<typeof api.getReferenceQuestions>;
  /** The map the server answers for each document, which a row may change. */
  readonly maps: Record<string, ReferenceQuestions>;
  readonly view: RenderResult;
  close(): void;
}

/** The `#id` links each text draws, by its source's id: each link's `href`. */
function linksBySource(container: HTMLElement): Record<string, (string | null)[]> {
  const links: Record<string, (string | null)[]> = {};
  for (const section of container.querySelectorAll<HTMLElement>("section[data-source]")) {
    links[section.dataset.source ?? ""] = [...section.querySelectorAll("a[data-dispatch-ref]")].map(
      (anchor) => anchor.getAttribute("href")
    );
  }
  return links;
}

/** The order `[kind, id]` pairs are compared in, so a set of reads compares whatever order the
 *  scheduler sent them in. */
const byKindAndId = (one: readonly string[], other: readonly string[]): number =>
  `${one[0]} ${one[1]}`.localeCompare(`${other[0]} ${other[1]}`);

function expectCalls(page: Page, expected: readonly string[][]): void {
  const calls = page.getReferenceQuestions.mock.calls
    .map(([kind, id]): string[] => [kind, id])
    .sort(byKindAndId);
  expect(calls, `the page made ${calls.length} question-map calls`).toEqual(
    [...expected].sort(byKindAndId)
  );
}

/** Opens the page, waits until each text has drawn its links from its reads, and clears the
 *  spies, so a row counts only what its own event sends. */
async function openPage(): Promise<Page> {
  const maps: Record<string, ReferenceQuestions> = {
    "doc-d": {
      document: "doc-d",
      questions: [{ ask: SOURCE_ASK, block_id: "q2", reference: SOURCE_ASK_REFERENCE }],
    },
    "doc-e": {
      document: "doc-e",
      questions: [{ ask: SOURCE_ASK, block_id: "copy", reference: SOURCE_ASK_REFERENCE }],
    },
    "doc-f": { document: "doc-f", questions: [] },
  };
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockImplementation(
    async (kind, id) => {
      const map = maps[documentOf(kind, id)];
      if (map === undefined) {
        throw new Error(`no map for ${kind} ${id}`);
      }
      return structuredClone(map);
    }
  );
  // The ask an `#id` names, which its link reads to title itself.
  const getAsk = spyOn(api, "getAsk").mockImplementation(
    async (id): Promise<AskRead> => ({
      answers: [],
      ask: {
        anchor: null,
        answer: null,
        artifact_id: null,
        asked_of: null,
        asked_of_at: null,
        asked_of_by: null,
        author: { id: "planner", kind: "session" },
        block_id: "q2",
        created_at: "2026-11-29T00:00:00Z",
        edited_at: null,
        id,
        issue_key: "CORE-1",
        kind: "question",
        multiple: false,
        opened_event_id: 1,
        options: [],
        question: "Which way round?",
        state: "open",
        urgency: "med",
      },
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    })
  );
  const client = appClient();
  // The feed starts the scheduler's record of each fetch as it subscribes (`useEventFeed`).
  trackQueryFetches(client);
  const view = render(<PageView client={client} />);
  const page: Page = {
    client,
    close: () => {
      act(() => view.unmount());
      client.clear();
      getReferenceQuestions.mockRestore();
      getAsk.mockRestore();
    },
    getAsk,
    getReferenceQuestions,
    maps,
    view,
  };
  try {
    await tick(200, 10);
    // The control of every row: the page drew each text's link from a read of its own source,
    // so a row that counts no call counts it over 50 mounted reads. Each text of D and E links
    // its one `#id`, and no text of F anything.
    expect(linksBySource(view.container), "the page drew each text's #id").toEqual(
      Object.fromEntries(
        TEXTS.map((source) => [
          source.id,
          source.issue === "CORE-3" ? [] : [`/issues/CORE-1/asks/${SOURCE_ASK}`],
        ])
      )
    );
    const sources = getReferenceQuestions.mock.calls
      .map(([kind, id]): string[] => [kind, id])
      .filter(([kind]) => kind === "comment")
      .sort(byKindAndId);
    expect(sources, "the page read the question map of each text's source").toEqual(
      TEXTS.map((source): string[] => [source.kind, source.id]).sort(byKindAndId)
    );
  } catch (error) {
    page.close();
    throw error;
  }
  getReferenceQuestions.mockClear();
  getAsk.mockClear();
  return page;
}

let sequence = 0;

/** An event of the feed, owned by `issue` (null for a project's own event), with the payload its
 *  rules read; the feed's event union is wider than these rows need. */
function eventOf(
  type: EventType,
  owner: { readonly artifact?: string; readonly issue: string | null },
  payload: Record<string, unknown>
): DispatchEvent {
  sequence += 1;
  return {
    actor: { id: "bob", kind: "user" },
    artifact_id: owner.artifact ?? null,
    created_at: "2026-11-29T09:00:00Z",
    id: sequence,
    issue_key: owner.issue,
    notify: true,
    payload,
    project: "CORE",
    seq: sequence,
    type,
  } as unknown as DispatchEvent;
}

function versionOf(document: string, issue: string): DispatchEvent {
  return eventOf(
    "artifact.version",
    { artifact: document, issue },
    { artifact_id: document, name: "spec", version: { number: 2 } }
  );
}

/** Refreshes the page for `event` as the feed does, and runs the scheduler's timers past its
 *  interval, so every read the event asks for has been sent and has answered. */
async function deliver(page: Page, event: DispatchEvent): Promise<void> {
  act(() => refreshQueries(page.client, eventRefreshTargets(event, "alice")));
  await tick(MIN_REFETCH_INTERVAL_MS + 100, 100);
}

/** Leaves the ask every link reads in error, as a refresh of it that the server refused for a
 *  busy moment (a 503) does, and clears the ask's spy; a question map that refresh read stays
 *  counted. The links keep drawing what the ask answered before, and its next read answers
 *  again. A read in error is stale and read again on a window focus (`refetchFailedOnFocus`),
 *  and again when a reference to it mounts (`REFERENCE_READ`), which a healthy read the page
 *  holds is not, so a read of the ask after this one proves a focus or a mount reached the
 *  page's reads. */
async function failTheAskRead(page: Page): Promise<void> {
  page.getAsk.mockRejectedValueOnce(
    new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" })
  );
  act(() => {
    void page.client.invalidateQueries({ exact: true, queryKey: ["ask", SOURCE_ASK] });
  });
  await tick(100, 10);
  expect(page.getAsk, "the ask's refresh was sent").toHaveBeenCalledTimes(1);
  expect(page.client.getQueryState(["ask", SOURCE_ASK])?.status, "the ask's read failed").toBe(
    "error"
  );
  page.getAsk.mockClear();
}

for (const row of [
  {
    event: versionOf("doc-x", "CORE-9"),
    expected: [],
    title: "a version of a document no text on the page is bound to reads no question map",
  },
  {
    event: versionOf("doc-d", "CORE-1"),
    expected: [["artifact", "doc-d"]],
    title: "a version of the document 40 texts are bound to reads that document's map once",
  },
  {
    event: eventOf(
      "ask.opened",
      { issue: "CORE-9" },
      { anchor: null, block_artifact: null, block_id: null, id: "ask-9" }
    ),
    expected: [],
    title: "an ask opened on an issue with no block reads no question map",
  },
  {
    event: eventOf(
      "ask.opened",
      { issue: "CORE-1" },
      { anchor: null, block_artifact: { id: "doc-d" }, block_id: "q3", id: "ask-3" }
    ),
    expected: [["artifact", "doc-d"]],
    title: "an ask that settles into a block of the document reads that document's map once",
  },
  // An ask anchored to D on no block is in no question map: its events read no map, D's among
  // them. A copied block's source ask is read through the maps that hold it (the rows below).
  {
    event: eventOf(
      "ask.opened",
      { issue: "CORE-1" },
      { anchor: { artifact_id: "doc-d" }, block_artifact: null, block_id: null, id: "ask-8" }
    ),
    expected: [],
    title: "an ask anchored to the document on no block reads no question map",
  },
  // A block ask's event from a server that writes no `block_artifact` names its document by its
  // anchor alone: it reads that document's map once.
  {
    event: eventOf(
      "ask.answered",
      { issue: "CORE-1" },
      { anchor: { artifact_id: "doc-d" }, block_artifact: null, block_id: "q3", id: "ask-3" }
    ),
    expected: [["artifact", "doc-d"]],
    title: "a block ask's event that names its document by its anchor alone reads that map once",
  },
  {
    event: eventOf(
      "ask.answered",
      { issue: "CORE-1" },
      { anchor: null, block_artifact: { id: "doc-d" }, block_id: "q2", id: SOURCE_ASK }
    ),
    expected: [
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
    ],
    title:
      "an answer to the source ask of a copied block reads the source document's map and the copying document's map and no other",
  },
  {
    event: eventOf(
      "ask.opened",
      { issue: "CORE-1" },
      { anchor: null, block_artifact: null, block_id: "q5", id: "ask-new" }
    ),
    expected: [
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
      ["artifact", "doc-f"],
    ],
    title: "an ask event that names a block and no document reads each document map once",
  },
  {
    event: eventOf(
      "ask.edited",
      { issue: "CORE-1" },
      { anchor: null, block_artifact: null, block_id: null, id: SOURCE_ASK }
    ),
    expected: [
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
    ],
    title: "an ask event that names no block and no document reads the maps that hold the ask",
  },
  {
    event: eventOf(
      "project.access_changed",
      { issue: null },
      { change: "visibility", project: "CORE" }
    ),
    expected: [
      ...TEXTS.map((source): string[] => [source.kind, source.id]),
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
      ["artifact", "doc-f"],
    ],
    title:
      "a change of project access reads each question-map read again, the read of each source among them",
  },
  // A question block added to another issue's spec: the ask.opened its settlement writes names
  // that spec as the block's document (`block_artifact`), so a page that shows no text bound to
  // it reads no map for it, and the new ask is in no map the page holds.
  {
    event: eventOf(
      "ask.opened",
      { issue: "CORE-9" },
      { anchor: null, block_artifact: { id: "doc-x" }, block_id: "q9", id: "ask-x" }
    ),
    expected: [],
    title: "an ask that settles into a block of another issue's document reads no question map",
  },
  // A hand-on of the block ask of D to another person (ask.asked_of) moves whose list the ask
  // sits in and no block, so the page reads no question map, D's among them.
  {
    event: eventOf(
      "ask.asked_of",
      { issue: "CORE-1" },
      {
        anchor: null,
        asked_of: "bob",
        block_artifact: { id: "doc-d" },
        block_id: "q2",
        id: SOURCE_ASK,
      }
    ),
    expected: [],
    title: "a hand-on of a block ask reads no question map",
  },
]) {
  test(row.title, async () => {
    const page = await openPage();
    try {
      await deliver(page, row.event);
      expectCalls(page, row.expected);
    } finally {
      page.close();
    }
  });
}

test("a version that moves q2 to another ask relinks #q2 after one read", async () => {
  const page = await openPage();
  try {
    page.maps["doc-d"] = {
      document: "doc-d",
      questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
    };
    await deliver(page, versionOf("doc-d", "CORE-1"));
    const links = linksBySource(page.view.container);
    for (const source of BOUND_TO_D) {
      expect(links[source.id], `the #q2 of ${source.id}`).toEqual(["/issues/CORE-1/asks/ask-2"]);
    }
    expectCalls(page, [["artifact", "doc-d"]]);
  } finally {
    page.close();
  }
});

test("a window focus 31 s after the page loaded reads no question map", async () => {
  const page = await openPage();
  try {
    await failTheAskRead(page);
    act(() => focusManager.setFocused(false));
    await tick(31_000);
    act(() => focusManager.setFocused(true));
    await tick(100, 10);
    // The row's control: the ask each link reads is in error (`failTheAskRead`), and a window
    // focus reads a read in error again, so the focus, 31 s past the load, read it again. The
    // question maps beside it, held since the load and 31 s past the app's staleness, are not
    // read.
    expect(page.getAsk, "the focus reached the page's reads").toHaveBeenCalled();
    expectCalls(page, []);
  } finally {
    focusManager.setFocused(undefined);
    page.close();
  }
});

// A text that mounts again 31 s after its map was read, past the app's 30 s staleness
// (`appClient`): the mount draws its `#id` from the map the page holds and reads no map again.
test("a text that mounts again over a held map reads none", async () => {
  const page = await openPage();
  try {
    page.view.rerender(<PageView client={page.client} without="c-0" />);
    await tick(100, 10);
    expect(linksBySource(page.view.container)["c-0"]).toBeUndefined();
    await failTheAskRead(page);
    await tick(31_000);
    page.view.rerender(<PageView client={page.client} />);
    await tick(100, 10);
    expect(linksBySource(page.view.container)["c-0"]).toEqual([
      `/issues/CORE-1/asks/${SOURCE_ASK}`,
    ]);
    // The row's control: the ask the remounted link reads is in error (`failTheAskRead`), and a
    // reference that mounts reads a read in error again, so the remount, 31 s past its map's
    // read, read it again. The question maps beside it, its own source's map among them, are
    // held.
    expect(page.getAsk, "the remount reached the page's failed reads").toHaveBeenCalled();
    expectCalls(page, []);
  } finally {
    page.close();
  }
});

/** A composer's pills under `draft`, written on CORE-1, whose `#id`s its spec declares
 *  (`draftSource`). */
function DraftOnTheSpec({ draft }: { draft: string }): ReactNode {
  return (
    <DraftPills
      holdOn={{ current: undefined }}
      pills={useDraftPills(draft, { needsSpecOf: "CORE-1" })}
    />
  );
}

// A draft that settles on a new `#id` keeps the question map it read the `#id` before against,
// so no new observer brings the map to the scope the settled draft opens. A background refresh of
// that map - a version of the spec that declares the new question - can be waiting then for a
// start the budget never hands out. The settled draft asks for the reads it resolves through by
// their keys, so the map's refresh goes at once as the person's and the new `#id` gets its pill,
// while the page's own unrelated read still waits.
test("read ownership: a draft settling on a new #id sends its kept question map's refresh as the person's while admission stays shut", async () => {
  const summary: IssueReferenceSummary = {
    documents: [
      {
        id: "spec-1",
        kind: "doc",
        latest_version: 1,
        name: "spec.md",
        primary: true,
        slug: "spec",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "todo",
    title: "The host",
  };
  const q1 = { ask: "ask-1", block_id: "q1", reference: "dispatch://CORE-1/ask/ask-1" };
  const q2 = { ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" };
  let map: ReferenceQuestions = { document: "spec-1", questions: [q1] };
  // Each request the pills send, by its path and the read it names.
  const sent: { path: string; read: string | null }[] = [];
  let claims = 0;
  const admission: ReadAdmission = {
    admit: ({ signal }) => {
      claims += 1;
      const { promise, reject } = Promise.withResolvers<never>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  };
  const client = new DispatchQueryClient({
    api: createApiClient(
      async (input, init) => {
        const url = new URL(String(input), "https://dispatch.test");
        const read = new Headers(init?.headers).get("Dispatch-Web-Read");
        sent.push({ path: url.pathname, read });
        if (url.pathname === "/api/v1/issues/CORE-1/summary") return Response.json(summary);
        if (
          url.pathname === "/api/v1/references/questions" &&
          url.searchParams.get("kind") === "artifact" &&
          url.searchParams.get("id") === "spec-1"
        ) {
          return Response.json(map);
        }
        const named = [q1, q2].find(({ ask }) => url.pathname === `/api/v1/asks/${ask}`);
        if (named !== undefined) {
          const ask = answeredAsk({ answer: null, block_id: named.block_id, id: named.ask });
          return Response.json(thread({ ...ask, state: "open" }));
        }
        return Response.json({ code: "NOT_FOUND", error: url.pathname }, { status: 404 });
      },
      undefined,
      undefined,
      "initial",
      admission
    ),
    defaultOptions: { queries: { retry: false } },
  });
  const page = (draft: string) => (
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
        <DraftOnTheSpec draft={draft} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(page(""));
  const pills = () =>
    [...view.container.querySelectorAll('section[aria-label="References"] a')].map((pill) =>
      pill.getAttribute("href")
    );
  const mapReads = () => sent.filter(({ path }) => path === "/api/v1/references/questions");
  try {
    view.rerender(page("See #q1 here."));
    await tick(SEARCH_DEBOUNCE_MS);
    await tick(200, 10);
    expect(pills()).toEqual(["/issues/CORE-1/asks/ask-1"]);
    expect(mapReads()).toEqual([{ path: "/api/v1/references/questions", read: "interactive" }]);
    // The scope the settled draft opened, closed by its quiet wait.
    await tick(READ_SCOPE_QUIET_MS * 2);
    sent.length = 0;

    map = { document: "spec-1", questions: [q1, q2] };
    const asked = claims + 2;
    act(() => {
      readInBackground(client, () => {
        void client.prefetchQuery(issueCoverageQuery("CORE-2"));
        void client.invalidateQueries({
          exact: true,
          queryKey: ["references", "questions", "artifact", "spec-1"],
        });
      });
    });
    await onRealTurns(() => claims === asked, "the background reads waiting for a start");
    expect(sent).toEqual([]);

    view.rerender(page("See #q2 here."));
    await tick(SEARCH_DEBOUNCE_MS);
    await tick(200, 10);
    expect(mapReads(), "the kept map's refresh was not sent as the person's").toEqual([
      { path: "/api/v1/references/questions", read: "interactive" },
    ]);
    expect(pills()).toEqual(["/issues/CORE-1/asks/ask-2"]);
    expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
      "fetching"
    );
  } finally {
    act(() => view.unmount());
    client.clear();
  }
});

// A pill the draft still draws once it settles again stays mounted, keyed by its reference, and
// so do the reads of its link: here CORE-2's summary, which a pill of the issue's address names
// it by and no read of the text makes. A background refresh of that summary can be waiting then
// for a start the budget never hands out. The settled draft is a reach for its pills' reads, so
// that refresh goes once, as the person's, while the page's own unrelated read still waits.
test("read ownership: a pill a draft still draws as it settles again sends its label's refresh as the person's while admission stays shut", async () => {
  const summaryOf = (key: string): IssueReferenceSummary => ({
    documents: [],
    key,
    project: "CORE",
    status: "todo",
    title: `The issue ${key}`,
  });
  // Each request the pills send, by its path and the read it names.
  const sent: { path: string; read: string | null }[] = [];
  let claims = 0;
  const admission: ReadAdmission = {
    admit: ({ signal }) => {
      claims += 1;
      const { promise, reject } = Promise.withResolvers<never>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  };
  const client = new DispatchQueryClient({
    api: createApiClient(
      async (input, init) => {
        const url = new URL(String(input), "https://dispatch.test");
        const read = new Headers(init?.headers).get("Dispatch-Web-Read");
        sent.push({ path: url.pathname, read });
        const key = /^\/api\/v1\/issues\/(CORE-[23])\/summary$/.exec(url.pathname)?.[1];
        if (key !== undefined) return Response.json(summaryOf(key));
        return Response.json({ code: "NOT_FOUND", error: url.pathname }, { status: 404 });
      },
      undefined,
      undefined,
      "initial",
      admission
    ),
    defaultOptions: { queries: { retry: false } },
  });
  // CORE-2's summary as an earlier read of the page left it.
  client.setQueryData(["issue-summary", "CORE-2"], summaryOf("CORE-2"));
  const page = (draft: string) => (
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
        <DraftOnTheSpec draft={draft} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(page(""));
  const pills = () =>
    [...view.container.querySelectorAll('section[aria-label="References"] a')].map((pill) =>
      pill.getAttribute("href")
    );
  const core2Reads = () => sent.filter(({ path }) => path === "/api/v1/issues/CORE-2/summary");
  try {
    view.rerender(page("Blocked on dispatch://CORE-2 today."));
    await tick(SEARCH_DEBOUNCE_MS);
    await tick(200, 10);
    expect(pills()).toEqual(["/issues/CORE-2"]);
    expect(core2Reads()).toEqual([]);
    // The scope the settled draft opened, closed by its quiet wait.
    await tick(READ_SCOPE_QUIET_MS * 2);
    sent.length = 0;

    const asked = claims + 2;
    act(() => {
      readInBackground(client, () => {
        void client.prefetchQuery(issueCoverageQuery("CORE-9"));
        void client.invalidateQueries({ exact: true, queryKey: ["issue-summary", "CORE-2"] });
      });
    });
    await onRealTurns(() => claims === asked, "the background reads waiting for a start");
    expect(sent).toEqual([]);

    view.rerender(page("Blocked on dispatch://CORE-2 and dispatch://CORE-3 today."));
    await tick(SEARCH_DEBOUNCE_MS);
    await tick(200, 10);
    expect(core2Reads(), "the kept pill's label refresh was not sent as the person's").toEqual([
      { path: "/api/v1/issues/CORE-2/summary", read: "interactive" },
    ]);
    expect(pills()).toEqual(["/issues/CORE-2", "/issues/CORE-3"]);
    expect(client.getQueryState(issueCoverageQuery("CORE-9").queryKey)?.fetchStatus).toBe(
      "fetching"
    );
  } finally {
    act(() => view.unmount());
    client.clear();
  }
});
