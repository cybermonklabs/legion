import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { focusManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { realClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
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
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(realClock);

const SOURCE_ASK = "ask-1";
const SOURCE_ASK_REFERENCE = `dispatch://CORE-1/ask/${SOURCE_ASK}`;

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

function textsOf(named: boolean): readonly TextSource[] {
  return [
    ...Array.from({ length: 40 }, (_, n) => ({ id: `c-${n}`, issue: "CORE-1" })),
    ...Array.from({ length: 5 }, (_, n) => ({ id: `e-${n}`, issue: "CORE-2" })),
    ...Array.from({ length: 5 }, (_, n) => ({ id: `f-${n}`, issue: "CORE-3" })),
  ].map(({ id, issue }) => ({
    document: named ? documentOf("comment", id) : undefined,
    id,
    issue,
    kind: "comment" as const,
  }));
}
const TEXTS = textsOf(true);
const BOUND_TO_D = TEXTS.filter((source) => source.issue === "CORE-1");

const DOCUMENT_MAPS = [
  ["artifact", "doc-d"],
  ["artifact", "doc-e"],
  ["artifact", "doc-f"],
];

function PageView({
  client,
  texts = TEXTS,
  without,
}: {
  client: QueryClient;
  texts?: readonly TextSource[];
  without?: string;
}): ReactNode {
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
        {texts
          .filter((source) => source.id !== without)
          .map((source) => (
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
  readonly maps: Record<string, ReferenceQuestions>;
  readonly view: RenderResult;
  close(): void;
}

function linksBySource(container: HTMLElement): Record<string, (string | null)[]> {
  const links: Record<string, (string | null)[]> = {};
  for (const section of container.querySelectorAll<HTMLElement>("section[data-source]")) {
    links[section.dataset.source ?? ""] = [...section.querySelectorAll("a[data-dispatch-ref]")].map(
      (anchor) => anchor.getAttribute("href")
    );
  }
  return links;
}

const byKindAndId = (one: readonly string[], other: readonly string[]): number =>
  `${one[0]} ${one[1]}`.localeCompare(`${other[0]} ${other[1]}`);

function expectCalls(
  page: Pick<Page, "getReferenceQuestions">,
  expected: readonly string[][]
): void {
  const calls = page.getReferenceQuestions.mock.calls
    .map(([kind, id]): string[] => [kind, id])
    .sort(byKindAndId);
  expect(calls, `the page made ${calls.length} question-map calls`).toEqual(
    [...expected].sort(byKindAndId)
  );
}

async function openPage({ named = true }: { named?: boolean } = {}): Promise<Page> {
  const texts = textsOf(named);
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
  trackQueryFetches(client);
  const view = render(<PageView client={client} texts={texts} />);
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
    expect(linksBySource(view.container), "the page drew each text's #id").toEqual(
      Object.fromEntries(
        texts.map((source) => [
          source.id,
          source.issue === "CORE-3" ? [] : [`/issues/CORE-1/asks/${SOURCE_ASK}`],
        ])
      )
    );
    // Texts whose reads named their documents read each document's map once and no source's
    // binding; texts no read named read each source's binding, then each document's map once.
    expectCalls(
      { getReferenceQuestions },
      named
        ? DOCUMENT_MAPS
        : [...texts.map((source): string[] => [source.kind, source.id]), ...DOCUMENT_MAPS]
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

async function deliver(page: Page, event: DispatchEvent): Promise<void> {
  act(() => refreshQueries(page.client, eventRefreshTargets(event, "alice")));
  await tick(MIN_REFETCH_INTERVAL_MS + 100, 100);
}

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
  {
    event: eventOf(
      "ask.opened",
      { issue: "CORE-1" },
      { anchor: { artifact_id: "doc-d" }, block_artifact: null, block_id: null, id: "ask-8" }
    ),
    expected: [],
    title: "an ask anchored to the document on no block reads no question map",
  },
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
  // A change of who may see a project can change every map the reader holds and which document
  // each text belongs to: it reads every question-map read the page holds again. A page whose
  // reads named each text's document holds no source's binding, so that is each document's map;
  // a page an older Dispatch answered holds each source's binding too, which the change reaches.
  {
    event: eventOf(
      "project.access_changed",
      { issue: null },
      { change: "visibility", project: "CORE" }
    ),
    expected: DOCUMENT_MAPS,
    title: "a change of project access reads each document's map again",
  },
  {
    event: eventOf(
      "project.access_changed",
      { issue: null },
      { change: "visibility", project: "CORE" }
    ),
    expected: [
      ...textsOf(false).map((source): string[] => [source.kind, source.id]),
      ...DOCUMENT_MAPS,
    ],
    named: false,
    title:
      "a change of project access reads each question-map read again, the read of each source a page an older Dispatch answered holds among them",
  },
  {
    event: eventOf(
      "ask.opened",
      { issue: "CORE-9" },
      { anchor: null, block_artifact: { id: "doc-x" }, block_id: "q9", id: "ask-x" }
    ),
    expected: [],
    title: "an ask that settles into a block of another issue's document reads no question map",
  },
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
    const page = await openPage({ named: "named" in row ? row.named : true });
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
    await failTheAskRead(page);
    await tick(31_000);
    page.view.rerender(<PageView client={page.client} />);
    await tick(100, 10);
    expect(linksBySource(page.view.container)["c-0"]).toEqual([
      `/issues/CORE-1/asks/${SOURCE_ASK}`,
    ]);
    expect(page.getAsk, "the remount reached the page's failed reads").toHaveBeenCalled();
    expectCalls(page, []);
  } finally {
    page.close();
  }
});
