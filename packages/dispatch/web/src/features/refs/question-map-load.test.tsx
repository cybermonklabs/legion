import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { focusManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import type { AskRead, DispatchEvent, EventType, ReferenceQuestions } from "../../api/types";
import { appClient } from "../issue-page/window-focus-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import type { TextSource } from "./text-references";

/**
 * What one event costs a page in question-map requests (R1, R2 and R4 of dispatch://INFRA-6470,
 * the first slice, dispatch://INFRA-6593). The page draws 50 texts through `MarkdownBody`: 40
 * comments of CORE-1 whose text the server binds to document D, each writing `#q2` and `#6224`;
 * 5 comments of CORE-2 bound to document E, whose `copy` block is a copy of D's ask; and 5
 * comments of CORE-3 bound to document F, which declares no question. Each row refreshes the
 * page for one event as the feed does (`eventRefreshTargets`, then `refreshQueries`), runs the
 * scheduler's timers, and counts the page's calls of `GET /api/v1/references/questions`.
 *
 * The page runs on the app's client (`appClient`: a 30 s `staleTime`, a fetch on window focus
 * once stale), on the fake clock, so the scheduler's one-second interval
 * (`MIN_REFETCH_INTERVAL_MS`) and the app's staleness are moved through and never waited for.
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

/** Holds the page's question-map calls since it opened to `expected`, as a set: both sorted
 *  (`byKindAndId`). The message names how many calls there were. */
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

/** A new version of `document`, a document of `issue`. */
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

test("a version of a document no text on the page is bound to reads no question map", async () => {
  const page = await openPage();
  try {
    await deliver(page, versionOf("doc-x", "CORE-9"));
    expectCalls(page, []);
  } finally {
    page.close();
  }
});

test("a version of the document 40 texts are bound to reads that document's map once", async () => {
  const page = await openPage();
  try {
    await deliver(page, versionOf("doc-d", "CORE-1"));
    expectCalls(page, [["artifact", "doc-d"]]);
  } finally {
    page.close();
  }
});

test("an ask opened on an issue with no block reads no question map", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.opened",
        { issue: "CORE-9" },
        { anchor: null, block_artifact: null, block_id: null, id: "ask-9" }
      )
    );
    expectCalls(page, []);
  } finally {
    page.close();
  }
});

test("an ask that settles into a block of the document reads that document's map once", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.opened",
        { issue: "CORE-1" },
        { anchor: null, block_artifact: { id: "doc-d" }, block_id: "q3", id: "ask-3" }
      )
    );
    expectCalls(page, [["artifact", "doc-d"]]);
  } finally {
    page.close();
  }
});

// An ask anchored to D on no block is in no question map: its events read no map, D's among
// them. A copied block's source ask is read through the maps that hold it (the next rows).
test("an ask anchored to the document on no block reads no question map", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.opened",
        { issue: "CORE-1" },
        { anchor: { artifact_id: "doc-d" }, block_artifact: null, block_id: null, id: "ask-8" }
      )
    );
    expectCalls(page, []);
  } finally {
    page.close();
  }
});

// A block ask's event from a server that writes no `block_artifact` names its document by its
// anchor alone: it reads that document's map once.
test("a block ask's event that names its document by its anchor alone reads that map once", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.answered",
        { issue: "CORE-1" },
        { anchor: { artifact_id: "doc-d" }, block_artifact: null, block_id: "q3", id: "ask-3" }
      )
    );
    expectCalls(page, [["artifact", "doc-d"]]);
  } finally {
    page.close();
  }
});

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

test("an answer to the source ask of a copied block reads the source document's map and the copying document's map and no other", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.answered",
        { issue: "CORE-1" },
        { anchor: null, block_artifact: { id: "doc-d" }, block_id: "q2", id: SOURCE_ASK }
      )
    );
    expectCalls(page, [
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
    ]);
  } finally {
    page.close();
  }
});

test("an ask event that names a block and no document reads each document map once", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.opened",
        { issue: "CORE-1" },
        { anchor: null, block_artifact: null, block_id: "q5", id: "ask-new" }
      )
    );
    expectCalls(page, [
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
      ["artifact", "doc-f"],
    ]);
  } finally {
    page.close();
  }
});

test("an ask event that names no block and no document reads the maps that hold the ask", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.edited",
        { issue: "CORE-1" },
        { anchor: null, block_artifact: null, block_id: null, id: SOURCE_ASK }
      )
    );
    expectCalls(page, [
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
    ]);
  } finally {
    page.close();
  }
});

test("a change of project access reads each question-map read again, the read of each source among them", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf("project.access_changed", { issue: null }, { change: "visibility", project: "CORE" })
    );
    expectCalls(page, [
      ...TEXTS.map((source): string[] => [source.kind, source.id]),
      ["artifact", "doc-d"],
      ["artifact", "doc-e"],
      ["artifact", "doc-f"],
    ]);
  } finally {
    page.close();
  }
});

test("a window focus 31 s after the page loaded reads no question map", async () => {
  const page = await openPage();
  try {
    act(() => focusManager.setFocused(false));
    await tick(31_000);
    act(() => focusManager.setFocused(true));
    await tick(100, 10);
    // The row's control: the ask each link reads keeps the app's staleness, so the focus, 31 s
    // past it, read it again. The question maps beside it are held.
    expect(page.getAsk, "the focus reached the page's reads").toHaveBeenCalled();
    expectCalls(page, []);
  } finally {
    focusManager.setFocused(undefined);
    page.close();
  }
});

test("a text that mounts again over a held map reads none", async () => {
  const page = await openPage();
  try {
    page.view.rerender(<PageView client={page.client} without="c-0" />);
    await tick(100, 10);
    expect(linksBySource(page.view.container)["c-0"]).toBeUndefined();
    page.view.rerender(<PageView client={page.client} />);
    await tick(100, 10);
    expect(linksBySource(page.view.container)["c-0"]).toEqual([
      `/issues/CORE-1/asks/${SOURCE_ASK}`,
    ]);
    expectCalls(page, []);
  } finally {
    page.close();
  }
});

// R4's remount clause, past the app's 30 s staleness (`appClient`): the row above remounts within
// 200 ms, where the base's 30 s `staleTime` holds the read too, so it passes at the base and cannot
// fail for the reason R4 names. This row remounts the text 31 s after its map was read.
test("a text that mounts again 31 s after its map was read reads none", async () => {
  const page = await openPage();
  try {
    page.view.rerender(<PageView client={page.client} without="c-0" />);
    await tick(100, 10);
    expect(linksBySource(page.view.container)["c-0"]).toBeUndefined();
    await tick(31_000);
    page.view.rerender(<PageView client={page.client} />);
    await tick(100, 10);
    expect(linksBySource(page.view.container)["c-0"]).toEqual([
      `/issues/CORE-1/asks/${SOURCE_ASK}`,
    ]);
    // The row's control: the ask the remounted link reads keeps the app's staleness, so the
    // remount, 31 s past its read, read it again. The question maps beside it are held.
    expect(page.getAsk, "the remount reached the page's stale reads").toHaveBeenCalled();
    expectCalls(page, []);
  } finally {
    page.close();
  }
});

// A question block added to another issue's spec: the ask.opened its settlement writes names that
// spec as the block's document (`block_artifact`), so a page that shows no text bound to it reads
// no map for it, and the new ask is in no map the page holds.
test("an ask that settles into a block of another issue's document reads no question map", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.opened",
        { issue: "CORE-9" },
        { anchor: null, block_artifact: { id: "doc-x" }, block_id: "q9", id: "ask-x" }
      )
    );
    expectCalls(page, []);
  } finally {
    page.close();
  }
});

// A hand-on of the block ask of D to another person (ask.asked_of) moves whose list the ask sits
// in and no block, so the page reads no question map, D's among them.
test("a hand-on of a block ask reads no question map", async () => {
  const page = await openPage();
  try {
    await deliver(
      page,
      eventOf(
        "ask.asked_of",
        { issue: "CORE-1" },
        {
          anchor: null,
          asked_of: "bob",
          block_artifact: { id: "doc-d" },
          block_id: "q2",
          id: SOURCE_ASK,
        }
      )
    );
    expectCalls(page, []);
  } finally {
    page.close();
  }
});
