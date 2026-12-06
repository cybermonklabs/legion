import { afterEach, beforeEach, test as bunTest, expect } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { ReactElement } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  advance,
  COMPARE,
  evalItem,
  evalSeries,
  evalsView,
  installTextLayout,
  itemRow,
  itemsPage,
  logged,
  sectionHeight,
} from "../../__tests__/evals-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import {
  errorFrame,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import type { EvalItemsResponse, EvalListItem } from "../../api/types";
import { type BoxView, boxViewsOf } from "./boxViews";
import type { EvalSeriesValues } from "./chart-model";
import { LaterSectionContent } from "./laterSections";
import { layoutItemOf } from "./layout";
import { LAYOUT_KINDS } from "./layoutViews";
import { SectionBox } from "./sectionBoxes";
import type { LaterSectionId } from "./sectionCharts";
import { SectionColumn } from "./sectionLayout";
import { countLines, floorUnit } from "./textLayout";
import type { EvalsScope, EvalsViewState } from "./useEvalsViews";
import type { LayoutViewState } from "./useLayoutViews";

// The box each section below the target cards shows from the tab's first chunk, before its code
// has loaded (dispatch://INFRA-2918, the architect's (c),
// dispatch://INFRA-2918/comment/507a422f-1677-45c9-aa32-4be4ed45b6d1), against what that code
// draws: each row lays both out from one set of views, in the tab's column at a phone's width and
// at a wide screen's, its words measured on a canvas a fixed advance a character
// (`installTextLayout`). The box is one element whose height the size functions give
// (`sectionSizes.ts`); the section's height is read off what it draws, its words through the same
// canvas (`sectionHeight`). The two are equal, so the section draws into its box at the box's
// size (INFRA-979's ruling (A), item 4); the browser row (`e2e/evals-tab.e2e.ts`, k4) reads the
// same of the page Chromium lays out.

const SCOPE: EvalsScope = {
  compare: null,
  project: "ACME",
  repos: ["acme/widgets"],
  window: { preset: 28 },
};

/** The tab's column at a phone's width, one box a grid row, and at a wide screen's, two. */
const WIDTHS = [360, 1000] as const;

/** How wide a section's box's parts are inside it (`TILE`'s border and `px-2.5`) at a column
 *  `width` px wide: one box a row below 42rem, two from it, `gap-2` apart. */
function inner(width: number): number {
  return (width >= 672 ? floorUnit((width - 8) / 2) : width) - 22;
}

/** Words that wrap to `lines` lines `room` px wide in a face of `size` px, as the stubbed canvas
 *  measures them, after `prefix`, which they are given whole. */
function wrapping(lines: number, room: number, size = 12, prefix = ""): string {
  const width = (text: string) => [...text].length * advance(size, 400);
  for (let count = 1; count < 400; count += 1) {
    const text = `${prefix}${Array.from({ length: count }, (_, at) => `word${at % 10}`).join(" ")}`;
    if (countLines(width, text, room) === lines) return text;
  }
  throw new Error(`no words wrap to ${lines} lines ${room} px wide`);
}

let sockets: FakeLiveSockets;
let restoreLayout: (() => void) | undefined;
beforeEach(() => {
  sockets = installFakeLiveSockets();
});
afterEach(() => {
  sockets.restore();
  localStorage.clear();
});

/** Unmounts what a row drew, takes the layout's stubs back and the trace's holders off the page. */
function reset(): void {
  cleanup();
  restoreLayout?.();
  restoreLayout = undefined;
  Reflect.deleteProperty(globalThis, "__evalsBoxParts");
  Reflect.deleteProperty(globalThis, "__evalsBoxSources");
}

/** A row of this file, its sections unmounted and the layout's stubs taken back inside its body. */
const test = (name: string, body: () => Promise<void>): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      reset();
    }
  });

/** Where a row's boxes read their evals from (`boxViewsOf`): the evals views, or the layout views
 *  that answered the same evals while the evals views were still held. */
type Source = "evals" | "layout";
const SOURCES: readonly Source[] = ["evals", "layout"];

/** A row of this file at each of `WIDTHS`, and from each of `SOURCES`. */
const atEachWidth = (
  name: string,
  body: (width: number, source: Source) => Promise<void>
): void => {
  for (const width of WIDTHS) {
    for (const source of SOURCES) {
      test(`${name}, at ${width} px, from the ${source} view`, () => body(width, source));
    }
  }
};

/** A series of the window with `window` as its figures and as its second day's, and the compare
 *  range's figures `compare` on its second day, the change between them stated. */
function compared(
  name: string,
  unit: string,
  window: Record<string, number>,
  compare: Record<string, number> | null,
  overrides: Partial<EvalSeriesValues> = {}
): EvalSeriesValues {
  return evalSeries(name, unit, {
    change:
      compare === null
        ? null
        : Object.fromEntries(
            Object.keys(window).map((id) => [id, (window[id] ?? 0) - (compare[id] ?? 0)])
          ),
    compare,
    compare_days: compare === null ? [] : [{ day: "2026-10-30", statistics: compare }],
    days: [{ day: "2026-11-02", statistics: window }],
    is_primary: true,
    window,
    ...overrides,
  });
}

/** `item` named `name`, in `unit` where given. */
function named(item: EvalListItem, name: string, unit?: string): EvalListItem {
  return { ...item, definition: { ...item.definition, name, unit: unit ?? item.definition.unit } };
}

/** The layout view of `view`'s kind that answers the evals `view` holds: each eval as the layout
 *  states it (`layoutItemOf`). One that has not answered, answers nothing. */
function layoutOf(view: EvalsViewState): LayoutViewState {
  const { answer } = view;
  if (answer === undefined) return { answer: undefined, items: [], kind: view.kind };
  const items = view.items.map((item) => layoutItemOf(item, answer));
  return {
    answer: {
      compare: answer.compare,
      items,
      limit: answer.limit,
      offset: answer.offset,
      total: answer.total,
      window: answer.window,
    },
    items,
    kind: view.kind,
  };
}

/** The boxes' views of `views` from `source`: of the evals views as they stand, or of the layout
 *  views that answered while the evals views were not yet applied (`subscribed`). */
function boxesOf(views: readonly EvalsViewState[], source: Source): BoxView[] {
  if (source === "evals") return boxViewsOf(views, []);
  return boxViewsOf(
    views.map((view) => ({ ...view, status: "subscribed" as const })),
    views.map(layoutOf)
  );
}

/** Section `id` over `views`, twice, in the tab's column `width` px wide: its box, sized from
 *  `source`'s views, and as its code draws the evals views, each in its own element. */
function renderBoth(
  id: LaterSectionId,
  views: readonly EvalsViewState[],
  width: number,
  source: Source
): { box: HTMLElement; drawn: HTMLElement } {
  restoreLayout = installTextLayout(width);
  const boxes = boxesOf(views, source);
  expect(boxes.every((box) => box.source === source || box.items.length === 0)).toBe(true);
  const { container } = render(
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <SectionColumn className="flex flex-col">
          <section data-side="box">
            <SectionBox id={id} scope={SCOPE} views={boxes} />
          </section>
        </SectionColumn>
        <section data-side="drawn">
          <LaterSectionContent id={id} project="ACME" scope={SCOPE} views={views} />
        </section>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const side = (name: string) => {
    const element = container.querySelector<HTMLElement>(`[data-side="${name}"]`);
    if (element === null) throw new Error(`no ${name} side`);
    return element;
  };
  return { box: side("box"), drawn: side("drawn") };
}

/** Dispatch answers the CI section's job list sorted by `sort`, as the newest render subscribed
 *  it, with `body`, or refuses it. */
async function answerJobList(sort: string, body: EvalItemsResponse | "refused"): Promise<void> {
  await waitFor(() => expect(sockets.sockets.length).toBeGreaterThan(0));
  const socket = sockets.latest();
  // The fake socket has no `WebSocket.OPEN`; 0 is a socket the page opened and the server has not.
  if (socket.readyState === 0) act(() => socket.open());
  const frame = await waitFor(() => {
    const sent = socket
      .subscribes()
      .filter(
        (one) =>
          one.view.kind === "items" && new URLSearchParams(one.view.query).get("sort") === sort
      )
      .at(-1);
    if (sent === undefined) throw new Error(`no job list sorted by ${sort} was subscribed`);
    return sent;
  });
  act(() =>
    socket.receive(
      body === "refused"
        ? errorFrame(frame.sub, "internal", "the read failed")
        : snapshotFrame(frame.sub, body)
    )
  );
}

/** That the box is one element and nothing else, inert and hidden from assistive technology, and
 *  that it is as tall as the drawn section at the column's `width` (`sectionHeight`). */
function expectOneHeight(box: HTMLElement, drawn: HTMLElement, width: number): void {
  const element = box.querySelector<HTMLElement>("[data-section-box]");
  expect(element).not.toBeNull();
  expect(element).toHaveAttribute("inert");
  expect(element).toHaveAttribute("aria-hidden", "true");
  // The box alone: nothing is drawn in it.
  expect(box.querySelectorAll("*")).toHaveLength(1);
  expect(sectionHeight(box, width)).toBe(sectionHeight(drawn, width));
}

const TIMING = {
  cancelled: 1,
  failure: 3,
  median: 12,
  n: 20,
  p90: 30,
  success: 16,
  success_rate: 0.8,
};
const TIMED_BEFORE = {
  cancelled: 0,
  failure: 2,
  median: 10,
  n: 18,
  p90: 24,
  success: 16,
  success_rate: 0.89,
};
const ROLES = ["architect", "planner", "implementer", "tester", "reviewer", "merger", "no_role"];
const PHASE = {
  ci_wait: 1,
  hours: 6,
  idle: 0.5,
  in_a_turn: 3,
  issues: 2,
  median_per_issue: 3,
  waiting_on_children: 0.5,
  waiting_on_person: 1,
};

/** The Legion view: work time with its headline's link, phase time by role with a step of the
 *  deployment's named `step` among its bars, slot wait with no data, rework whose input has not
 *  begun, and an eval no chart names, called `unnamed`. */
function legionViews(step: string, unnamed: string): EvalsViewState[] {
  return [
    evalsView("legion", [
      evalItem("legion-work-time", "legion", [
        compared(
          "hours",
          "hours",
          { median: 4, n: 3, p90: 9 },
          { median: 5, n: 2, p90: 8 },
          { via_repository: 2 }
        ),
      ]),
      evalItem("legion-phase-time", "legion", [
        ...ROLES.map((role) =>
          compared(role, "hours", PHASE, { ...PHASE, hours: 4 }, { days: [] })
        ),
        compared(step, "hours", PHASE, null, { days: [] }),
      ]),
      evalItem("legion-slot-wait", "legion", []),
      evalItem("legion-rework", "legion", [
        compared("review_rounds", "count", { median: 1, n: 4, p90: 2 }, null, {
          data_since: null,
        }),
      ]),
      named(
        evalItem("legion-new-measure", "legion", [
          compared("value", "count", { value: 7 }, { value: 5 }),
        ]),
        unnamed
      ),
    ]),
  ];
}

for (const lines of [1, 2, 3]) {
  atEachWidth(
    `the Legion measures' box is the section's height: day charts with their links, a chart by role with a step's label of ${lines} lines, one with no data, one whose input has not begun, and an eval no chart names titled in ${lines} lines`,
    async (width, source) => {
      // A role's label stands in its 8rem column, an eval's title across its box.
      const step = wrapping(lines, 128);
      const title = wrapping(lines, inner(width));
      const { box, drawn } = renderBoth("legion", legionViews(step, title), width, source);
      await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(5));
      expect(drawn.textContent).toContain(step);
      expect(drawn.textContent).toContain(title);
      expectOneHeight(box, drawn, width);
    }
  );
}

atEachWidth(
  "the CI section's box is the section's height: its timing charts, one not begun, an eval no chart names, and its job lists, one of jobs and one empty, each table the height its row count gives",
  async (width, source) => {
    for (const lines of [1, 2, 3]) {
      const title = wrapping(lines, inner(width));
      const views = [
        evalsView("ci", [
          evalItem("pr-ci", "ci", [compared("minutes", "minutes", TIMING, TIMED_BEFORE)]),
          evalItem("staging-e2e", "ci", [
            compared("minutes", "minutes", TIMING, null, { data_since: null }),
          ]),
          evalItem("production-deploy", "ci", [
            compared("minutes", "minutes", TIMING, TIMED_BEFORE, { via_repository: 3 }),
          ]),
          named(
            evalItem("nightly-build", "ci", [compared("value", "count", { value: 3 }, null)]),
            title
          ),
        ]),
      ];
      const { box, drawn } = renderBoth("ci", views, width, source);
      const jobs = ["build", "lint", "e2e (chromium)"].map((name, index) =>
        itemRow(name, "job", {
          median_minutes: 4 + index,
          n: 40,
          p90_minutes: 9,
          success_rate: 0.9,
        })
      );
      await answerJobList("median", { ...itemsPage(jobs, 3, 0, 5), min_n: 30 });
      await answerJobList("failures", itemsPage([]));
      await waitFor(() =>
        expect(drawn.querySelectorAll('[data-job-list] [role="status"]')).toHaveLength(0)
      );
      await waitFor(() =>
        expect(drawn.querySelectorAll("[data-job-list] [data-row]")).toHaveLength(3)
      );
      await waitFor(() => expect(box.querySelector("[data-section-box]")).not.toBeNull());
      expectOneHeight(box, drawn, width);
      // The slowest jobs' table stands in a box of three rows' height.
      const slowest = drawn.querySelector('[data-job-list="slowest-jobs"] > :last-child');
      expect((slowest as HTMLElement | null)?.style.height).toBe("119px");
      reset();
    }
  }
);

atEachWidth(
  "the CI section's box is the section's height with a refused job list",
  async (width, source) => {
    const views = [
      evalsView("ci", [evalItem("pr-ci", "ci", [compared("minutes", "minutes", TIMING, null)])]),
    ];
    const { box, drawn } = renderBoth("ci", views, width, source);
    await answerJobList("median", "refused");
    await answerJobList(
      "failures",
      itemsPage([itemRow("deploy", "job", { failures: 2, results: 9 })])
    );
    await waitFor(() => expect(drawn.querySelectorAll('[role="alert"]')).toHaveLength(1));
    await waitFor(() =>
      expect(drawn.querySelectorAll("[data-job-list] [data-row]")).toHaveLength(1)
    );
    await waitFor(() => expect(box.querySelector("[data-section-box]")).not.toBeNull());
    expectOneHeight(box, drawn, width);
  }
);

for (const lines of [1, 2, 3]) {
  atEachWidth(
    `the deploys' box is the section's height, with the facets' marks under the charts they narrow, one of ${lines} lines, and an eval no chart names titled in ${lines} lines`,
    async (width, source) => {
      // What a narrowed chart says, `narrowed by <the facets>` in 11px words across its box.
      const facets = wrapping(lines, inner(width), 11, "narrowed by ").slice("narrowed by ".length);
      const title = wrapping(lines, inner(width));
      const view: EvalsViewState = {
        ...evalsView("delivery", [
          evalItem("deploy-frequency", "delivery", [
            compared(
              "deploys",
              "deploys",
              { deploys: 6, per_day: 2, with_prs: 4 },
              { deploys: 3, per_day: 1, with_prs: 2 }
            ),
          ]),
          evalItem("merge-to-production", "delivery", [
            compared("minutes", "minutes", { max: 90, median: 30, n: 8, p90: 60 }, null, {
              narrowed: [facets],
            }),
          ]),
          evalItem("pr-open-to-merge", "delivery", []),
          named(
            evalItem("deploys-a-week", "delivery", [
              compared("value", "count", { value: 3 }, null),
            ]),
            title
          ),
        ]),
        facets: { loading: false, set: true },
      };
      const { box, drawn } = renderBoth("deploys", [view], width, source);
      await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(4));
      expect(drawn.querySelectorAll("[data-narrowing]")).toHaveLength(2);
      expect(drawn.querySelector('[data-narrowing="narrowed"]')?.textContent).toContain(facets);
      expectOneHeight(box, drawn, width);
    }
  );
}

atEachWidth(
  "the deploys' box is the section's height while the facets' view has not answered",
  async (width, source) => {
    const view: EvalsViewState = {
      ...evalsView("delivery", [
        evalItem("deploy-frequency", "delivery", [
          compared("deploys", "deploys", { deploys: 6, per_day: 2, with_prs: 4 }, null),
        ]),
        evalItem("merge-to-production", "delivery", [
          compared("minutes", "minutes", { max: 90, median: 30, n: 8, p90: 60 }, null),
        ]),
        evalItem("pr-open-to-merge", "delivery", []),
      ]),
      facets: { loading: true, set: true },
    };
    const { box, drawn } = renderBoth("deploys", [view], width, source);
    await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(3));
    expect(drawn.querySelectorAll("[data-narrowing]")).toHaveLength(3);
    expectOneHeight(box, drawn, width);
  }
);

for (const lines of [1, 2, 3]) {
  atEachWidth(
    `the Logged section's box is the section's height, every view's evals with their rows' toggles: one titled in ${lines} lines, one with no series titled in ${lines} lines, one with its notes and facts of ${lines} lines`,
    async (width, source) => {
      const title = wrapping(lines, inner(width));
      const unit = wrapping(lines, inner(width), 11);
      const views = [
        evalsView("delivery", []),
        evalsView("legion", [
          logged(
            named(
              evalItem("agent-turns", "legion", [
                compared("turns", "count", { n: 9, value: 4 }, { n: 7, value: 3 }),
              ]),
              title
            )
          ),
        ]),
        evalsView("ci", [logged(named(evalItem("flaky-tests", "ci", []), title))]),
        evalsView(
          "experiment",
          [
            logged(
              named(
                evalItem("widget-size", "experiment", [
                  compared("size", "bytes", { value: 120 }, null, {
                    data_since: "2026-11-02",
                    via_repository: 4,
                  }),
                ]),
                "widget size",
                unit
              )
            ),
          ],
          null
        ),
      ];
      const { box, drawn } = renderBoth("logged", views, width, source);
      await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(3));
      expect(drawn.querySelectorAll('[data-note="data"], [data-note="repository"]')).toHaveLength(
        2
      );
      expectOneHeight(box, drawn, width);
    }
  );
}

atEachWidth(
  "a section's box with nothing to chart is the section's height: no data, and a compare range that holds no day",
  async (width, source) => {
    const emptyCompare = evalsView("legion", [
      evalItem("legion-work-time", "legion", [
        evalSeries("hours", "hours", {
          compare_days: [],
          days: [{ day: "2026-11-02", statistics: { median: 2, n: 1, p90: 3 } }],
          is_primary: true,
          window: { median: 2, n: 1, p90: 3 },
        }),
      ]),
    ]);
    const noted = renderBoth("legion", [emptyCompare], width, source);
    await waitFor(() => expect(noted.drawn.querySelector("[data-compare-legend]")).not.toBeNull());
    expect(noted.drawn.querySelector("[data-compare-legend]")?.textContent).toBe(
      "compare 2026-10-29 to 2026-10-31: no data"
    );
    expectOneHeight(noted.box, noted.drawn, width);
    reset();

    for (const id of ["legion", "logged"] as const) {
      const views = ["delivery", "legion", "ci", "experiment"].map((kind) =>
        evalsView(kind as EvalsViewState["kind"], [], COMPARE)
      );
      const { box, drawn } = renderBoth(id, views, width, source);
      await waitFor(() => expect(drawn.textContent).toContain("no data"));
      expectOneHeight(box, drawn, width);
      reset();
    }
  }
);

test("a section that draws nothing of its views shows no box", async () => {
  // The Logged section while a view is still out and none holds an eval: it draws nothing yet.
  const views = [
    { ...evalsView("experiment", []), answer: undefined, status: "subscribed" as const },
  ];
  const { box, drawn } = renderBoth("logged", views, 360, "evals");
  // Past the column's first reading, which happy-dom's `ResizeObserver` never reports, so the
  // reading comes at the end of the first frame (`SectionColumn`).
  await afterFrameAndTasks();
  expect(drawn.childElementCount).toBe(0);
  expect(box.childElementCount).toBe(0);
});

/** Section `id`'s box over `boxes` in the tab's column, under the providers a box reads. */
function boxPage(id: LaterSectionId, boxes: readonly BoxView[], client: QueryClient): ReactElement {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <SectionColumn className="flex flex-col">
          <SectionBox id={id} scope={SCOPE} views={boxes} />
        </SectionColumn>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** A page that keeps the trace of its boxes (the browser row's init script,
 *  `e2e/evals-tab.e2e.ts`): the parts of each section's latest box, and the figures of its boxes
 *  under the source each was sized from. */
function keepTrace(): {
  parts: Record<string, unknown>;
  sources: Record<string, Record<string, unknown>>;
} {
  const parts: Record<string, unknown> = {};
  const sources: Record<string, Record<string, unknown>> = {};
  Object.assign(globalThis, { __evalsBoxParts: parts, __evalsBoxSources: sources });
  return { parts, sources };
}

/** Section `id`'s box over `boxes` alone, in the tab's column `width` px wide, on a page that keeps
 *  the trace of its boxes (`keepTrace`): what the page holds once the box is shown. */
async function tracedBox(
  id: LaterSectionId,
  boxes: readonly BoxView[],
  width = 360
): Promise<{ parts: Record<string, unknown>; sources: Record<string, Record<string, unknown>> }> {
  restoreLayout = installTextLayout(width);
  const trace = keepTrace();
  const { container } = render(
    boxPage(id, boxes, new QueryClient({ defaultOptions: { queries: { retry: false } } }))
  );
  await waitFor(() => expect(container.querySelector("[data-section-box]")).not.toBeNull());
  return trace;
}

/** Section `id`'s box in the tab's column at a phone's width, on a page that keeps the trace of its
 *  boxes (`keepTrace`), laid out over each of `steps` in turn: the boxes' views as the tab's views
 *  land one after another. The figures of its boxes under the source each was sized from, once
 *  the last step has been laid out. */
async function tracedSteps(
  id: LaterSectionId,
  steps: readonly (readonly BoxView[])[]
): Promise<Record<string, unknown>> {
  restoreLayout = installTextLayout(360);
  const { sources } = keepTrace();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const [first = [], ...rest] = steps;
  const { rerender } = render(boxPage(id, first, client));
  // Past the column's first reading, at the end of the first frame (`SectionColumn`), before which
  // the box lays nothing out.
  await afterFrameAndTasks();
  for (const boxes of rest) rerender(boxPage(id, boxes, client));
  return sources[id] ?? {};
}

for (const source of SOURCES) {
  test(`the Legion box's figures are traced under the source it was sized from, the ${source} view`, async () => {
    const { parts, sources } = await tracedBox(
      "legion",
      boxesOf(legionViews("a step", "unnamed"), source)
    );
    expect(Object.keys(sources.legion ?? {})).toEqual([source]);
    // The box's parts are the trace the latest layout left.
    expect(sources.legion?.[source]).toBe(parts.legion);
    expect(JSON.stringify(parts.legion)).toContain('"part":"tile legion-work-time"');
  });
}

test("the CI box and the Deploys box say the evals view, the only one they read from", async () => {
  const ci = await tracedBox("ci", boxesOf([evalsView("ci", [])], "evals"));
  expect(Object.keys(ci.sources.ci ?? {})).toEqual(["evals"]);
  reset();
  const deploys = await tracedBox("deploys", boxesOf([evalsView("delivery", [])], "evals"));
  expect(Object.keys(deploys.sources.deploys ?? {})).toEqual(["evals"]);
});

test("the Logged box's source is that of the views that hold an eval, mixed where they differ", async () => {
  const widget = logged(
    named(
      evalItem("widget-size", "experiment", [compared("size", "bytes", { value: 120 }, null)]),
      "widget size"
    )
  );
  const turns = logged(
    evalItem("agent-turns", "legion", [
      compared("turns", "count", { n: 9, value: 4 }, { n: 7, value: 3 }),
    ])
  );
  const delivery = evalsView("delivery", []);
  const experiment = evalsView("experiment", [widget], null);
  const legion = evalsView("legion", [turns]);
  /** The source section Logged's box says over `views`, the evals views of the kinds `held` still
   *  held, whose layout views have answered (`boxViewsOf`). */
  const sourceOf = async (views: EvalsViewState[], held: string[]) => {
    const heldViews = views.filter((view) => held.includes(view.kind));
    const { sources } = await tracedBox(
      "logged",
      boxViewsOf(
        views.map((view) =>
          heldViews.includes(view) ? { ...view, status: "subscribed" as const } : view
        ),
        heldViews.map(layoutOf)
      )
    );
    const kept = Object.keys(sources.logged ?? {});
    reset();
    return kept;
  };
  // A view that holds no eval says nothing of the source: the delivery view's is the evals view's.
  expect(await sourceOf([delivery, experiment], ["experiment"])).toEqual(["layout"]);
  expect(await sourceOf([delivery, legion, experiment], ["legion", "experiment"])).toEqual([
    "layout",
  ]);
  expect(await sourceOf([delivery, legion, experiment], ["experiment"])).toEqual(["mixed"]);
  expect(await sourceOf([delivery, legion, experiment], [])).toEqual(["evals"]);
  // Where none holds an eval, the box says "no data" from every view's state.
  expect(await sourceOf([delivery, evalsView("experiment", [])], ["experiment"])).toEqual([
    "mixed",
  ]);
});

/** `view` before it answers: out, or held. */
function unanswered(view: EvalsViewState): EvalsViewState {
  return { ...view, answer: undefined, items: [], status: "subscribed" };
}

/** The kinds the Logged section reads where every source is on, in the tab's order. */
const LOGGED_KINDS = ["delivery", "legion", "ci", "experiment"] as const;

/** The Logged section's box views on the browser row's page (`e2e/evals-tab.e2e.ts`, k4) as its
 *  views land: the evals views of `LOGGED_KINDS`, of which `painted` have painted and the rest are
 *  out or held, and the layout views of the kinds that have one (`LAYOUT_KINDS`), of which
 *  `answered` have answered. The experiment view holds the one logged eval, as there. */
function loggedLanding(painted: readonly string[], answered: readonly string[]): BoxView[] {
  const widget = logged(
    named(
      evalItem("widget-size", "experiment", [compared("size", "bytes", { value: 120 }, null)]),
      "widget size"
    )
  );
  const views = LOGGED_KINDS.map((kind) =>
    evalsView(kind, kind === "experiment" ? [widget] : [], null)
  );
  return boxViewsOf(
    views.map((view) => (painted.includes(view.kind) ? view : unanswered(view))),
    views
      .filter((view) => LAYOUT_KINDS.includes(view.kind))
      .map((view) => layoutOf(answered.includes(view.kind) ? view : unanswered(view)))
  );
}

test("the Logged box lays nothing out from views of both sources, whichever layout view lands first", async () => {
  // Before any view has answered, then the CI and delivery views painted and the layout views
  // answering, one by one, while the Legion and experiment evals views are held, then the hold
  // gone.
  const legionFirst = await tracedSteps("logged", [
    loggedLanding([], []),
    loggedLanding(["delivery", "ci"], ["legion"]),
    loggedLanding(["delivery", "ci"], ["legion", "experiment"]),
    loggedLanding(LOGGED_KINDS, ["legion", "experiment"]),
  ]);
  // The Legion layout view, which holds no logged eval, answered first: the box read every view's
  // state, the Legion view's from its layout view and the others' from their evals view, and laid
  // nothing out while the experiment view was held.
  expect(Object.keys(legionFirst)).toEqual(["evals", "mixed", "layout"]);
  expect(legionFirst.mixed).toEqual([]);
  expect(JSON.stringify(legionFirst.layout)).toContain('"part":"tile widget-size"');
  reset();
  const experimentFirst = await tracedSteps("logged", [
    loggedLanding([], []),
    loggedLanding(["delivery", "ci"], ["experiment"]),
    loggedLanding(["delivery", "ci"], ["legion", "experiment"]),
    loggedLanding(LOGGED_KINDS, ["legion", "experiment"]),
  ]);
  expect(Object.keys(experimentFirst)).toEqual(["evals", "layout"]);
  expect(JSON.stringify(experimentFirst.layout)).toContain('"part":"tile widget-size"');
});

test("a box whose evals view painted before its layout view answered lays nothing out from the layout view", async () => {
  // The Legion and experiment evals views painting at once, as with no hold, before their layout
  // views answer.
  const loggedBox = await tracedSteps("logged", [
    loggedLanding([], []),
    loggedLanding(LOGGED_KINDS, []),
    loggedLanding(LOGGED_KINDS, ["legion", "experiment"]),
  ]);
  expect(Object.keys(loggedBox)).toEqual(["evals"]);
  reset();
  const legion = legionViews("a step", "unnamed");
  const layoutsOut = legion.map((view) => layoutOf(unanswered(view)));
  const legionBox = await tracedSteps("legion", [
    boxViewsOf(legion.map(unanswered), layoutsOut),
    boxViewsOf(legion, layoutsOut),
    boxViewsOf(legion, legion.map(layoutOf)),
  ]);
  expect(Object.keys(legionBox)).toEqual(["evals"]);
});
