import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { focusManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { received, serve } from "../../__tests__/fake-server";
import { eventRefreshTargets } from "../../api/event-refresh";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import type { DispatchEvent, EventType } from "../../api/types";
import type { WholeList } from "../../api/whole-list";
import { appClient } from "../issue-page/window-focus-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { askRow, askWithThread, questionsRead } from "./reference-fixture";
import type { TextSource } from "./text-references";

/**
 * What one event costs a page in question-map requests. The page draws 50 texts through
 * `MarkdownBody`: 40 comments of CORE-1 whose text the server binds to document D, each writing
 * `#q2` and `#6224`; 5 comments of CORE-2 bound to document E, whose `copy` block is a copy of D's
 * ask; and 5 comments of CORE-3 bound to document F, which declares no question. Each row
 * refreshes the page for one event as the feed does (`eventRefreshTargets`, then
 * `refreshQueries`), runs the scheduler's timers, and counts the requests
 * `GET /api/v2/asks?source=<kind>:<id>` the fake server received.
 *
 * The page runs on the app's client (`appClient`: a 30 s `staleTime`, a fetch on window focus
 * once stale), on the fake clock, so the scheduler's one-second interval
 * (`MIN_REFETCH_INTERVAL_MS`) and the app's staleness are moved through and never waited for.
 * A read reaches the fake server and answers on turns of the real event loop, which the fake
 * clock leaves alone, so each step that sends reads then takes those turns until none is out
 * (`readsAnswered`).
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
  /** The map the server answers for each document, which a row may change. */
  readonly maps: Record<string, WholeList<"/api/v2/asks">>;
  /** How many question-map reads and ask reads the server had received when the page had drawn
   *  every text's links: a row counts only what its own event sends after them. */
  readonly drawnAfter: { readonly asks: number; readonly maps: number };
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

/** The question-map reads the fake server received from the `from`th on, each as the
 *  `[kind, id]` of the source it names, in the order compared by `byKindAndId`. */
function mapReads(from = 0): string[][] {
  return received({ method: "get", route: "/api/v2/asks" })
    .slice(from)
    .map(({ query }): string[] => String(query.source).split(":"))
    .sort(byKindAndId);
}

/** The ask reads the fake server received from the `from`th on, each as the ask's id. */
function askReads(from = 0): string[] {
  return received({ method: "get", route: "/api/v2/asks/{id}" })
    .slice(from)
    .map(({ params }) => params.id ?? "");
}

function expectMapReads(page: Page, expected: readonly string[][]): void {
  const reads = mapReads(page.drawnAfter.maps);
  expect(reads, `the page made ${reads.length} question-map reads`).toEqual(
    [...expected].sort(byKindAndId)
  );
}

/** Takes turns of the real event loop until no read the page sent is out. */
async function readsAnswered(client: QueryClient): Promise<void> {
  await onRealTurns(() => client.isFetching() === 0, "every read the page sent answered", {
    state: () => `${client.isFetching()} reads out`,
  });
}

/** The links every text draws once its reads have answered: each text of D and E links its one
 *  `#id` to the source ask, and no text of F anything. */
const DRAWN_LINKS = Object.fromEntries(
  TEXTS.map((source) => [
    source.id,
    source.issue === "CORE-3" ? [] : [`/issues/CORE-1/asks/${SOURCE_ASK}`],
  ])
);

/** Opens the page, its every read answered by the fake server, and waits until each text has
 *  drawn its links from its reads. */
async function openPage(): Promise<Page> {
  const maps: Record<string, WholeList<"/api/v2/asks">> = {
    "doc-d": questionsRead(
      [askRow({ id: SOURCE_ASK, question_block_id: "q2", ref: SOURCE_ASK_REFERENCE })],
      "doc-d"
    ),
    "doc-e": questionsRead(
      [askRow({ id: SOURCE_ASK, question_block_id: "copy", ref: SOURCE_ASK_REFERENCE })],
      "doc-e"
    ),
    "doc-f": questionsRead([], "doc-f"),
  };
  serve("get", "/api/v2/asks", ({ query }) => {
    const [kind = "", id = ""] = String(query.source).split(":");
    const map = maps[documentOf(kind, id)];
    if (map === undefined) {
      throw new Error(`no map for ${kind} ${id}`);
    }
    return structuredClone(map);
  });
  // The ask an `#id` names, which its link reads to title itself.
  serve("get", "/api/v2/asks/{id}", ({ params }) =>
    askWithThread({ block_id: "q2", created_at: "2026-11-29T00:00:00Z", id: params.id })
  );
  const client = appClient();
  // The feed starts the scheduler's record of each fetch as it subscribes (`useEventFeed`).
  trackQueryFetches(client);
  const view = render(<PageView client={client} />);
  const close = () => {
    act(() => view.unmount());
    client.clear();
  };
  try {
    await tick(200, 10);
    // The control of every row: the page drew each text's link from a read of its own source,
    // so a row that counts no read counts it over 50 mounted reads.
    await onRealTurns(
      () =>
        client.isFetching() === 0 &&
        JSON.stringify(linksBySource(view.container)) === JSON.stringify(DRAWN_LINKS),
      "the page drew each text's #id from its answered reads",
      { state: () => `${client.isFetching()} reads out` }
    );
    expect(
      mapReads().filter(([kind]) => kind === "comment"),
      "the page read the question map of each text's source"
    ).toEqual(TEXTS.map((source): string[] => [source.kind, source.id]).sort(byKindAndId));
  } catch (error) {
    close();
    throw error;
  }
  return {
    client,
    close,
    drawnAfter: { asks: askReads().length, maps: mapReads().length },
    maps,
    view,
  };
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

/** Refreshes the page for `event` as the feed does, runs the scheduler's timers past its
 *  interval, and lets every read the event asked for reach the server and answer. */
async function deliver(page: Page, event: DispatchEvent): Promise<void> {
  act(() => refreshQueries(page.client, eventRefreshTargets(event, "alice")));
  await tick(MIN_REFETCH_INTERVAL_MS + 100, 100);
  await readsAnswered(page.client);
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
      expectMapReads(page, row.expected);
    } finally {
      page.close();
    }
  });
}

test("a version that moves q2 to another ask relinks #q2 after one read", async () => {
  const page = await openPage();
  try {
    page.maps["doc-d"] = questionsRead(
      [askRow({ id: "ask-2", question_block_id: "q2", ref: "dispatch://CORE-1/ask/ask-2" })],
      "doc-d"
    );
    await deliver(page, versionOf("doc-d", "CORE-1"));
    const links = linksBySource(page.view.container);
    for (const source of BOUND_TO_D) {
      expect(links[source.id], `the #q2 of ${source.id}`).toEqual(["/issues/CORE-1/asks/ask-2"]);
    }
    expectMapReads(page, [["artifact", "doc-d"]]);
  } finally {
    page.close();
  }
});

test("a window focus 31 s after the page loaded reads no question map", async () => {
  const page = await openPage();
  // Each text of D and E draws its one `#id` as the question of the ask it names.
  const drawnQuestions = TEXTS.filter((source) => source.issue !== "CORE-3").map(
    () => "Which way round?"
  );
  const questions = () =>
    [...page.view.container.querySelectorAll("a[data-dispatch-ref]")].map(
      (link) => link.textContent
    );
  try {
    expect(questions()).toEqual(drawnQuestions);
    act(() => focusManager.setFocused(false));
    await tick(31_000);
    act(() => focusManager.setFocused(true));
    await tick(100, 10);
    await readsAnswered(page.client);
    // The row's control: the ask each link reads keeps the app's staleness, so the focus, 31 s
    // past it, read it again. The question maps beside it are held.
    expect(askReads(page.drawnAfter.asks), "the focus reached the page's reads").toEqual([
      SOURCE_ASK,
    ]);
    expectMapReads(page, []);
    // Each `#id` still names the ask the map settled it into, by that ask's question.
    expect(linksBySource(page.view.container)).toEqual(DRAWN_LINKS);
    expect(questions()).toEqual(drawnQuestions);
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
    await tick(31_000);
    page.view.rerender(<PageView client={page.client} />);
    await tick(100, 10);
    await readsAnswered(page.client);
    expect(linksBySource(page.view.container)["c-0"]).toEqual([
      `/issues/CORE-1/asks/${SOURCE_ASK}`,
    ]);
    // The row's control: the ask the remounted link reads keeps the app's staleness, so the
    // remount, 31 s past its read, read it again. The question maps beside it are held.
    expect(askReads(page.drawnAfter.asks), "the remount reached the page's stale reads").toEqual([
      SOURCE_ASK,
    ]);
    expectMapReads(page, []);
  } finally {
    page.close();
  }
});
