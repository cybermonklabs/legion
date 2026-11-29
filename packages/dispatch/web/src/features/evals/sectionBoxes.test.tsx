import { afterEach, beforeEach, test as bunTest, expect } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import {
  COMPARE,
  drawnValues,
  evalItem,
  evalSeries,
  evalsView,
  itemRow,
  itemsPage,
  laidOut,
} from "../../__tests__/evals-fixture";
import {
  errorFrame,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import type { EvalItemsResponse, EvalListItem } from "../../api/types";
import type { EvalSeriesValues } from "./chart-model";
import { LaterSectionContent } from "./laterSections";
import { SectionBox } from "./sectionBoxes";
import type { LaterSectionId } from "./sectionCharts";
import type { EvalsScope, EvalsViewState } from "./useEvalsViews";

// The box each section below the target cards shows from the tab's first chunk, before its code
// has loaded (dispatch://INFRA-2918), against what that code draws: each row lays both out
// from one set of views and reads them alike (`laidOut`), so the section draws into its box at
// the box's size (INFRA-979's ruling (A), items 2 and 4).

const SCOPE: EvalsScope = {
  compare: null,
  project: "ACME",
  repos: ["acme/widgets"],
  window: { preset: 28 },
};

let sockets: FakeLiveSockets;
beforeEach(() => {
  sockets = installFakeLiveSockets();
});
afterEach(() => {
  sockets.restore();
  localStorage.clear();
});

/** A row of this file, its sections unmounted inside its body. */
const test = (name: string, body: () => Promise<void>): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });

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

/** A logged eval: one an agent or a job writes readings of. */
function logged(item: EvalListItem): EvalListItem {
  return { ...item, definition: { ...item.definition, source: "logged" } };
}

/** Section `id` over `views`, twice: as its box and as its code draws it, each in its own
 *  element; and the page's live socket, open, where one of them read a live view. */
function renderBoth(
  id: LaterSectionId,
  views: readonly EvalsViewState[]
): { box: HTMLElement; drawn: HTMLElement } {
  const { container } = render(
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <section data-side="box">
          <SectionBox id={id} project="ACME" scope={SCOPE} views={views} />
        </section>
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

/** Dispatch answers the CI section's job list sorted by `sort` with `body`, or refuses it. */
async function answerJobList(sort: string, body: EvalItemsResponse | "refused"): Promise<void> {
  await waitFor(() => expect(sockets.sockets.length).toBeGreaterThan(0));
  const socket = sockets.latest();
  // The fake socket has no `WebSocket.OPEN`; 0 is a socket the page opened and the server has not.
  if (socket.readyState === 0) act(() => socket.open());
  const frame = await waitFor(() => {
    const sent = socket
      .subscribes()
      .find(
        (one) =>
          one.view.kind === "items" && new URLSearchParams(one.view.query).get("sort") === sort
      );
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

/** What the box shows of itself beside how it lays out: it is inert and hidden from assistive
 *  technology, draws no chart's marks and names no value one draws, and names no job list, method
 *  or rows the way the drawn section does, since it draws none of them; it names each eval it
 *  holds, as the section does. */
function expectBox(box: HTMLElement, drawn: HTMLElement): void {
  const wrapper = box.firstElementChild;
  expect(wrapper).toHaveAttribute("inert");
  expect(wrapper).toHaveAttribute("aria-hidden", "true");
  const frames = [...box.querySelectorAll('svg[role="img"]')];
  expect(frames.length).toBeGreaterThan(0);
  expect(frames.every((chart) => chart.childElementCount === 0)).toBe(true);
  expect(drawnValues(box)).toEqual([]);
  expect(box.querySelector("[data-job-list], [data-method], [data-eval-rows]")).toBeNull();
  const evals = (side: HTMLElement) =>
    [...side.querySelectorAll("[data-eval]")].map((one) => one.getAttribute("data-eval"));
  expect(evals(box)).toEqual(evals(drawn));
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

test("the Legion measures' box lays out as the section draws them: day charts with their links, a chart by role, one with no data, one whose input has not begun, and an eval no chart names", async () => {
  const roles = ["architect", "planner", "implementer", "tester", "reviewer", "merger", "no_role"];
  const phase = {
    ci_wait: 1,
    hours: 6,
    idle: 0.5,
    in_a_turn: 3,
    issues: 2,
    median_per_issue: 3,
    waiting_on_children: 0.5,
    waiting_on_person: 1,
  };
  const views = [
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
      evalItem(
        "legion-phase-time",
        "legion",
        roles.map((role) => compared(role, "hours", phase, { ...phase, hours: 4 }, { days: [] }))
      ),
      evalItem("legion-slot-wait", "legion", []),
      evalItem("legion-rework", "legion", [
        compared("review_rounds", "count", { median: 1, n: 4, p90: 2 }, null, {
          data_since: null,
        }),
      ]),
      evalItem("legion-new-measure", "legion", [
        compared("value", "count", { value: 7 }, { value: 5 }),
      ]),
    ]),
  ];
  const { box, drawn } = renderBoth("legion", views);
  await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(5));
  expect(laidOut(box)).toBe(laidOut(drawn));
  expectBox(box, drawn);
  // The box holds the section's numbers and its charts' frames, as the drawing does.
  expect(box.querySelector('[data-window-statistic="median"]')?.textContent).toBe("4.0 h");
  expect(box.querySelectorAll("svg").length).toBe(drawn.querySelectorAll("svg").length);
});

test("the CI section's box lays out as the section draws it: its timing charts, one not begun, and its job lists, one of jobs and one empty, each table the height its row count gives", async () => {
  const views = [
    evalsView("ci", [
      evalItem("pr-ci", "ci", [compared("minutes", "minutes", TIMING, TIMED_BEFORE)]),
      evalItem("staging-e2e", "ci", [
        compared("minutes", "minutes", TIMING, null, { data_since: null }),
      ]),
      evalItem("production-deploy", "ci", [
        compared("minutes", "minutes", TIMING, TIMED_BEFORE, { via_repository: 3 }),
      ]),
    ]),
  ];
  const { box, drawn } = renderBoth("ci", views);
  const jobs = ["build", "lint", "e2e (chromium)"].map((name, index) =>
    itemRow(name, "job", { median_minutes: 4 + index, n: 40, p90_minutes: 9, success_rate: 0.9 })
  );
  await answerJobList("median", { ...itemsPage(jobs, 3, 0, 5), min_n: 30 });
  await answerJobList("failures", itemsPage([]));
  await waitFor(() =>
    expect(drawn.querySelectorAll('[data-job-list] [role="status"]')).toHaveLength(0)
  );
  await waitFor(() => expect(drawn.querySelectorAll("[data-job-list] [data-row]")).toHaveLength(3));
  expect(laidOut(box)).toBe(laidOut(drawn));
  expectBox(box, drawn);
  // The slowest jobs' table stands in a box of three rows' height, which the box holds empty.
  const table = box.querySelector<HTMLElement>('[style*="height"]');
  expect(table?.style.height).toBe("119px");
  expect(table?.childElementCount).toBe(0);
  expect(table?.textContent).toBe("");
});

test("the CI section's box lays out a refused job list as the section draws it", async () => {
  const views = [
    evalsView("ci", [evalItem("pr-ci", "ci", [compared("minutes", "minutes", TIMING, null)])]),
  ];
  const { box, drawn } = renderBoth("ci", views);
  await answerJobList("median", "refused");
  await answerJobList(
    "failures",
    itemsPage([itemRow("deploy", "job", { failures: 2, results: 9 })])
  );
  await waitFor(() => expect(drawn.querySelectorAll('[role="alert"]')).toHaveLength(1));
  await waitFor(() => expect(drawn.querySelectorAll("[data-job-list] [data-row]")).toHaveLength(1));
  expect(laidOut(box)).toBe(laidOut(drawn));
  expectBox(box, drawn);
});

test("the deploys' box lays out as the section draws it, with the facets' marks over the charts they narrow and the others", async () => {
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
        compared("minutes", "minutes", { max: 90, median: 30, n: 8, p90: 60 }, null),
      ]),
      evalItem("pr-open-to-merge", "delivery", []),
    ]),
    facets: { loading: true, set: true },
  };
  const { box, drawn } = renderBoth("deploys", [view]);
  await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(3));
  expect(laidOut(box)).toBe(laidOut(drawn));
  expectBox(box, drawn);
  expect(box.querySelectorAll("[data-narrowing]")).toHaveLength(3);
});

test("the Logged section's box lays out as the section draws it, every view's evals in slug order with their rows' toggles, one with no series", async () => {
  const views = [
    evalsView("delivery", []),
    evalsView("legion", [
      logged(
        evalItem("agent-turns", "legion", [
          compared("turns", "count", { n: 9, value: 4 }, { n: 7, value: 3 }),
        ])
      ),
    ]),
    evalsView("ci", [logged(evalItem("flaky-tests", "ci", []))]),
    evalsView(
      "experiment",
      [
        logged(
          evalItem("widget-size", "experiment", [compared("size", "bytes", { value: 120 }, null)])
        ),
      ],
      null
    ),
  ];
  const { box, drawn } = renderBoth("logged", views);
  await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(3));
  expect(laidOut(box)).toBe(laidOut(drawn));
  expectBox(box, drawn);
});

test("a box draws no chart's content, only what sets its size: each tile, its title, figures and facts, and each chart's frame, empty, where the section draws each chart whole", async () => {
  const roles = ["architect", "planner", "implementer", "tester", "reviewer", "merger", "no_role"];
  const phase = {
    ci_wait: 1,
    hours: 6,
    idle: 0.5,
    in_a_turn: 3,
    issues: 2,
    median_per_issue: 3,
    waiting_on_children: 0.5,
    waiting_on_person: 1,
  };
  const legion = evalsView("legion", [
    evalItem("legion-work-time", "legion", [
      compared("hours", "hours", { median: 4, n: 3, p90: 9 }, { median: 5, n: 2, p90: 8 }),
    ]),
    evalItem(
      "legion-phase-time",
      "legion",
      roles.map((role) => compared(role, "hours", phase, { ...phase, hours: 4 }, { days: [] }))
    ),
  ]);
  // The Logged section's view, as the tab keeps it: its logged evals alone (`keepLogged`).
  const loggedView = evalsView("legion", [
    logged(
      evalItem("agent-turns", "legion", [
        compared("turns", "count", { n: 9, value: 4 }, { n: 7, value: 3 }),
      ])
    ),
  ]);
  for (const [id, view, slugs] of [
    ["legion", legion, ["legion-work-time", "legion-phase-time"]],
    ["logged", loggedView, ["agent-turns"]],
  ] as const) {
    const { box, drawn } = renderBoth(id, [view]);
    await waitFor(() => expect(drawn.querySelectorAll("[data-eval]")).toHaveLength(slugs.length));
    expect(laidOut(box), id).toBe(laidOut(drawn));
    const frames = (side: HTMLElement) => [...side.querySelectorAll("figure svg")];
    const texts = (side: HTMLElement, selector: string) =>
      [...side.querySelectorAll(selector)].map((one) => one.textContent);
    expect(texts(box, "[data-window-series]").join(""), id).not.toBe("");
    for (const slug of slugs) {
      const tile = (side: HTMLElement) => {
        const found = side.querySelector<HTMLElement>(`article[data-eval="${slug}"]`);
        if (found === null) throw new Error(`no tile of ${slug}`);
        return found;
      };
      const [boxTile, drawnTile] = [tile(box), tile(drawn)];
      // The box: the tile, its title line, its figures and its facts, as the section draws them.
      expect(boxTile.className, slug).toBe(drawnTile.className);
      expect(texts(boxTile, "figcaption"), slug).toEqual(texts(drawnTile, "figcaption"));
      expect(texts(boxTile, "[data-window-series]"), slug).toEqual(
        texts(drawnTile, "[data-window-series]")
      );
      expect(boxTile.querySelectorAll("fieldset button"), slug).toHaveLength(2);
      // Each chart's frame, at the classes that size it, with nothing in it: no bar, line, point,
      // legend swatch or title of a mark, and no value a mark names.
      expect(frames(boxTile).length, slug).toBeGreaterThan(0);
      expect(
        frames(boxTile).map((frame) => frame.getAttribute("class")),
        slug
      ).toEqual(frames(drawnTile).map((frame) => frame.getAttribute("class")));
      expect(boxTile.querySelectorAll("figure svg *"), slug).toHaveLength(0);
      expect(drawnValues(boxTile), slug).toEqual([]);
      // The section: each chart drawn whole into the same frames.
      expect(
        frames(drawnTile).every((frame) => frame.childElementCount > 0),
        slug
      ).toBe(true);
      expect(drawnValues(drawnTile).length, slug).toBeGreaterThan(0);
    }
    if (id === "legion") {
      // Phase time's legend: each entry's words in the box, beside an empty swatch.
      const legend = (side: HTMLElement) =>
        [...side.querySelectorAll('[data-eval="legion-phase-time"] li')].map((entry) => ({
          swatch: entry.querySelector("svg")?.childElementCount,
          words: entry.textContent,
        }));
      expect(legend(box).map(({ words }) => words)).toEqual([
        "In a turn",
        "CI wait",
        "Waiting on a person",
        "Waiting on children",
        "Idle",
      ]);
      expect(legend(box).every(({ swatch }) => swatch === 0)).toBe(true);
      expect(legend(drawn).map(({ words }) => words)).toEqual(
        legend(box).map(({ words }) => words)
      );
      expect(legend(drawn).every(({ swatch }) => swatch === 1)).toBe(true);
    } else {
      // A logged eval's facts line under its chart: the box's is the section's, unmarked.
      const facts = "in count \u00b7 no target";
      expect(drawn.querySelector('[data-eval="agent-turns"] [data-eval-facts]')?.textContent).toBe(
        facts
      );
      expect(box.querySelector('[data-eval="agent-turns"] figure + div')?.textContent).toBe(facts);
    }
    cleanup();
  }
});

test("a section's box with nothing to chart reads as the section does: no data, and a compare range that holds no day", async () => {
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
  const noted = renderBoth("legion", [emptyCompare]);
  await waitFor(() => expect(noted.drawn.querySelector("[data-compare-legend]")).not.toBeNull());
  expect(noted.box.querySelector("[data-compare-legend]")?.textContent).toBe(
    `compare 2026-10-29 to 2026-10-31: no data`
  );
  expect(laidOut(noted.box)).toBe(laidOut(noted.drawn));
  cleanup();

  for (const id of ["legion", "logged"] as const) {
    const views = ["delivery", "legion", "ci", "experiment"].map((kind) =>
      evalsView(kind as EvalsViewState["kind"], [], COMPARE)
    );
    const { box, drawn } = renderBoth(id, views);
    await waitFor(() => expect(drawn.textContent).toContain("no data"));
    expect(laidOut(box), id).toBe(laidOut(drawn));
    cleanup();
  }
});
