import { afterEach, test as bunTest, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";

import { drawnValues, openLiveSocket, queryOf } from "../../__tests__/evals-fixture";
import { installFakeLiveSockets, snapshotFrame } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import type { EvalListItem, EvalListResponse } from "../../api/types";
import { boxViewsOf, type CardView, cardViewsOf } from "./boxViews";
import type { EvalSeriesValues } from "./chart-model";
import * as chartModel from "./chart-model";
import { EvalsSection } from "./EvalsSection";
import { layoutItemOf } from "./layout";
import { TargetCards } from "./TargetCards";
import type { EvalsScope, EvalsViewFacets, EvalsViewState } from "./useEvalsViews";
import type { LayoutViewState } from "./useLayoutViews";

// The target cards' rows (dispatch://INFRA-2918/artifact/plan-md), and the P0 link's rows of
// "The state table of the drill-down's controls and the P0 link", each read answered by a fake
// client in the order the row names.

const WINDOW = { days: 29, from: "2026-10-26T00:00:00Z", to: "2026-11-24T00:00:00Z" };
const COMPARE = { days: 29, from: "2026-09-27T00:00:00Z", to: "2026-10-26T00:00:00Z" };

type Verdict = EvalListItem["verdict"];

/** A series as the list read answers it: its input began before the window, and no row of it is
 *  in the window unless the row says so. */
function series(
  name: string,
  unit: string,
  overrides: Partial<EvalSeriesValues>
): EvalSeriesValues {
  return {
    agg: "quantile",
    change: null,
    compare: null,
    compare_days: null,
    created_at: "2026-10-01T00:00:00Z",
    data_since: "2026-09-01",
    days: [],
    eval_id: "ACME/eval",
    is_primary: true,
    links: [],
    listed: true,
    min_n: null,
    narrowed: null,
    role: "headline",
    series: name,
    unit,
    version: 1,
    via_repository: 0,
    window: null,
    ...overrides,
  };
}

/** The eval `slug` of `kind`, its primary series `primary`, judged by `verdict`. */
function evalItem(
  slug: string,
  kind: "delivery" | "legion",
  primary: EvalSeriesValues,
  verdict: Verdict = null
): EvalListItem {
  const written = { id: "alice", kind: "user" } as const;
  return {
    declared_charts: 0,
    definition: {
      answer: "",
      created_at: "2026-10-01T00:00:00Z",
      decision: "",
      direction: verdict?.direction ?? "lower_better",
      doc_block: "",
      eval_id: `ACME/${slug}`,
      failure_modes: [],
      issue_key: "",
      kind,
      links: [],
      name: slug,
      number_rule: "",
      owner_role: "",
      person: "alice",
      project_key: "ACME",
      question: "",
      replaced_by: "",
      slug,
      source: "computed",
      state: "active",
      target: verdict?.target ?? null,
      target_inclusive: verdict?.inclusive ?? false,
      target_judges: (verdict?.judges ?? []).map((judge) => judge.judge),
      unit: primary.unit,
      version: 1,
      written_by: written,
      written_via: "seed",
    },
    id: `ACME/${slug}`,
    owner: { person: "alice", role: "", written_by: written },
    series: [primary],
    verdict,
  };
}

/** The answer of a view that holds `items`. */
function answerOf(items: EvalListItem[]): EvalListResponse {
  return {
    compare: COMPARE,
    delivery_freshness: null,
    freshness: { refresher_age_seconds: null, rows_updated_at: null },
    items,
    limit: 200,
    offset: 0,
    total: items.length,
    window: WINDOW,
  };
}

/** A view of `kind` that answered `items`, the facets standing as `facets` (none where absent). */
function view(
  kind: "delivery" | "legion",
  items: EvalListItem[],
  facets?: EvalsViewFacets
): EvalsViewState {
  return {
    answer: answerOf(items),
    facets,
    items,
    kind,
    retry: () => undefined,
    status: "painted",
  };
}

/** unowned-p0 counting `count` issues now. */
function unowned(count: number): EvalListItem {
  return evalItem(
    "unowned-p0",
    "delivery",
    series("issues", "issues", {
      agg: "last",
      days: [{ day: "2026-11-23", statistics: { value: count } }],
      window: { value: count },
    })
  );
}

/** Where the cards' links land: the issue table's address. */
function Landed() {
  const location = useLocation();
  return <p data-testid="landed">{`${location.pathname}${location.search}`}</p>;
}

function renderCards(views: readonly CardView[], delivery = true): void {
  render(
    <MemoryRouter initialEntries={["/projects/ACME/evals"]}>
      <Routes>
        <Route
          element={<TargetCards delivery={delivery} project="ACME" views={views} />}
          path="/projects/:key/evals"
        />
        <Route element={<Landed />} path="/projects/:key/issues" />
      </Routes>
    </MemoryRouter>
  );
}

function card(slug: string): HTMLElement {
  const found = document.querySelector<HTMLElement>(`[data-card="${slug}"]`);
  if (found === null) throw new Error(`no ${slug} card`);
  return found;
}

/** The card's window figure of `statistic`. */
function figure(slug: string, statistic: string): string | null | undefined {
  return card(slug).querySelector(`[data-window-statistic="${statistic}"]`)?.textContent;
}

/** One page of unowned-p0's rows: the issues `keys`, of `total` in all. */
function itemsPage(keys: string[], total = keys.length, offset = 0) {
  return {
    compare: null,
    items: keys.map((key) => ({
      cols: { title: `Issue ${key}` },
      href: `/issues/${key}`,
      links: [],
      measured_at: "2026-11-23T10:00:00Z",
      range: "window" as const,
      row_key: key,
      row_kind: "issue",
      source: "delivery.ListUnownedP0",
    })),
    limit: 200,
    min_n: null,
    offset,
    total,
    window: WINDOW,
  };
}

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
  localStorage.clear();
});

/** A row of this file, its cards unmounted inside its body. */
const test = (name: string, body: () => Promise<void>): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });

test('a card reads "no data" for absent day rows and never 0', async () => {
  renderCards([
    view("delivery", [
      evalItem(
        "deploy-frequency",
        "delivery",
        series("deploys", "deploys", {
          agg: "sum",
          window: { deploys: null, per_day: null, with_prs: null, with_prs_per_day: null },
        })
      ),
    ]),
  ]);
  expect(figure("deploy-frequency", "per_day")).toBe("no data");
  expect(figure("deploy-frequency", "deploys")).toBe("no data");
  expect(within(card("deploy-frequency")).queryByText(/^0/)).toBeNull();
  // No day of the window holds a row: the graph draws no value at all.
  expect(
    drawnValues(card("deploy-frequency")).filter((value) => value.range === "window")
  ).toHaveLength(0);
  // An eval the view does not hold reads the same.
  expect(within(card("deployment-rework-rate")).getByText("no data")).toBeInTheDocument();
});

test("a window before data_since names that day", async () => {
  renderCards([
    view("delivery", [
      evalItem(
        "pr-open-to-merge",
        "delivery",
        series("minutes", "minutes", {
          data_since: "2026-11-10",
          days: [{ day: "2026-11-12", statistics: { max: 50, median: 45, n: 1, p90: 50 } }],
          window: { max: 50, median: 45, n: 1, p90: 50 },
        })
      ),
    ]),
  ]);
  expect(
    within(card("pr-open-to-merge")).getByText("no data before 2026-11-10")
  ).toBeInTheDocument();
  expect(figure("pr-open-to-merge", "median")).toBe("45m");
});

test("a lead-time card writes its median and p90 in minutes and hours", async () => {
  renderCards([
    view("delivery", [
      evalItem(
        "pr-open-to-merge",
        "delivery",
        series("minutes", "minutes", { window: { max: 120, median: 5, n: 2, p90: 120 } })
      ),
    ]),
  ]);
  expect(figure("pr-open-to-merge", "median")).toBe("5.0m");
  expect(figure("pr-open-to-merge", "p90")).toBe("2.0h");
});

test("a value of 0 shows 0", async () => {
  renderCards([view("delivery", [unowned(0)])]);
  expect(figure("unowned-p0", "value")).toBe("0");
  // Nothing to open: no link to an empty list.
  expect(card("unowned-p0").querySelector("[data-group-count]")).toBeNull();
});

test("a via-repository count of 2 shows the note with 2 and a count of 0 none", async () => {
  const leadTime = (slug: string, via: number) =>
    evalItem(
      slug,
      "delivery",
      series("minutes", "minutes", {
        via_repository: via,
        window: { max: 300, median: 120, n: 4, p90: 240 },
      })
    );
  renderCards([
    view("delivery", [leadTime("merge-to-production", 2), leadTime("pr-open-to-merge", 0)]),
  ]);
  const figures = card("merge-to-production").querySelector('[data-window-series="minutes"]');
  expect(figures?.querySelector('[data-window-statistic="median"]')?.textContent).toBe("2.0h");
  expect(figures?.querySelector('[data-note="repository"]')?.textContent).toBe(
    "2 by default repository"
  );
  expect(card("pr-open-to-merge").querySelector('[data-note="repository"]')).toBeNull();
  expect(within(card("pr-open-to-merge")).queryByText(/by default repository/)).toBeNull();
});

// A count is the whole number it is whatever its series' unit: the three ratio cards' counts of
// deploys and runs are counts, beside the rate that is the share. Written as shares, one failed
// deploy read "100.0%".
test("a ratio card writes its counts as counts and its rate as a share", async () => {
  const ratio = (name: string, window: Record<string, number>) =>
    series(name, "ratio", { agg: "ratio", window });
  renderCards([
    view("delivery", [
      evalItem("change-fail-rate", "delivery", ratio("per_deploy", { failed: 1, rate: 0.05 })),
      evalItem(
        "deploy-run-success",
        "delivery",
        ratio("runs", { concluded: 10, rate: 0.9, reached_production: 9 })
      ),
      evalItem(
        "deployment-rework-rate",
        "delivery",
        ratio("rework_deploys", { rate: 0.1, restoring: 2 })
      ),
    ]),
  ]);
  const written = (slug: string) =>
    Object.fromEntries(
      [...card(slug).querySelectorAll<HTMLElement>("[data-window-statistic]")].map((figure) => [
        figure.dataset.windowStatistic,
        figure.textContent,
      ])
    );
  expect({
    "change-fail-rate": written("change-fail-rate"),
    "deploy-run-success": written("deploy-run-success"),
    "deployment-rework-rate": written("deployment-rework-rate"),
  }).toEqual({
    "change-fail-rate": { failed: "1", rate: "5.0%" },
    "deploy-run-success": { concluded: "10", rate: "90.0%", reached_production: "9" },
    "deployment-rework-rate": { rate: "10.0%", restoring: "2" },
  });
});

test("each card's verdict", async () => {
  const judged = (met: boolean | null, value: number | null): Verdict => ({
    direction: "higher_better",
    inclusive: true,
    judges: [{ judge: "deploys.per_day", met, value }],
    met,
    target: 1,
  });
  const deploys = (perDay: number | null) =>
    series("deploys", "deploys", { agg: "sum", window: { deploys: perDay, per_day: perDay } });
  const rate = (value: number) =>
    series("per_deploy", "ratio", { agg: "ratio", window: { failed: 1, rate: value, total: 20 } });
  renderCards([
    view("delivery", [
      evalItem("deploy-frequency", "delivery", deploys(2), judged(true, 2)),
      evalItem("change-fail-rate", "delivery", rate(0.05), {
        direction: "lower_better",
        inclusive: false,
        judges: [{ judge: "per_deploy.rate", met: false, value: 0.05 }],
        met: false,
        target: 0.05,
      }),
      evalItem("deploy-run-success", "delivery", series("runs", "ratio", {}), {
        direction: "higher_better",
        inclusive: true,
        judges: [{ judge: "runs.rate", met: null, value: null }],
        met: null,
        target: 0.9,
      }),
      evalItem("failed-deploy-recovery", "delivery", series("minutes", "minutes", {})),
    ]),
  ]);
  const badge = (slug: string) => card(slug).querySelector("[data-target-met]");
  // Met: the badge, and the judged figure in its tone, written on its side of the target.
  expect(badge("deploy-frequency")?.getAttribute("data-target-met")).toBe("true");
  expect(badge("deploy-frequency")?.textContent).toBe("\u2713 met");
  expect(within(card("deploy-frequency")).getByText("target \u2265 1/day")).toBeInTheDocument();
  // Missed on a strict target it sits on.
  expect(badge("change-fail-rate")?.getAttribute("data-target-met")).toBe("false");
  expect(badge("change-fail-rate")?.textContent).toBe("\u2717 missed");
  expect(figure("change-fail-rate", "rate")).toBe("5.0%");
  // A target with nothing to judge: no verdict.
  expect(badge("deploy-run-success")?.getAttribute("data-target-met")).toBe("none");
  expect(badge("deploy-run-success")?.textContent).toBe("no data");
  // No target: no badge.
  expect(badge("failed-deploy-recovery")).toBeNull();
  expect(within(card("failed-deploy-recovery")).getByText("no target")).toBeInTheDocument();
});

// A day's change from the compare range is worked out as the table reads it (`chartSeries`): the
// card's graph draws each day's value and compare value, and its table each day's change too.
test("a card's table holds each day's value, its compare value and the change between them", async () => {
  const user = userEvent.setup();
  renderCards([
    view("delivery", [
      evalItem(
        "deploy-frequency",
        "delivery",
        series("deploys", "deploys", {
          agg: "sum",
          change: { deploys: 2, per_day: 0.1 },
          compare: { deploys: 1, per_day: 0.03 },
          // The compare range's days at the window's offsets: 2026-09-28 is the window's second.
          compare_days: [
            { day: "2026-09-28", statistics: { deploys: 1, per_day: 1 } },
            { day: "2026-09-29", statistics: { deploys: 4, per_day: 4 } },
          ],
          days: [
            { day: "2026-10-27", statistics: { deploys: 3, per_day: 3 } },
            { day: "2026-10-28", statistics: { deploys: 2, per_day: 2 } },
            { day: "2026-10-29", statistics: { deploys: 1, per_day: 1 } },
          ],
          window: { deploys: 3, per_day: 0.13 },
        }),
        {
          direction: "higher_better",
          inclusive: true,
          judges: [{ judge: "deploys.per_day", met: true, value: 0.13 }],
          met: true,
          target: 0.1,
        }
      ),
    ]),
  ]);
  await user.click(within(card("deploy-frequency")).getByRole("button", { name: "Table" }));
  const cell = (x: string, range: string) => {
    const value = card("deploy-frequency").querySelector(
      `[data-x="${x}"][data-range="${range}"][data-statistic="per_day"]`
    );
    return [value?.textContent, value?.getAttribute("data-value") ?? null];
  };
  expect(cell("2026-10-27", "window")).toEqual(["3.0/day", "3"]);
  expect(cell("2026-10-27", "compare")).toEqual(["1.0/day", "1"]);
  expect(cell("2026-10-27", "change")).toEqual(["+2.0/day", "2"]);
  expect(cell("2026-10-28", "change")).toEqual(["\u22122.0/day", "-2"]);
  // No compare day at the window's fourth: nothing to change from.
  expect(cell("2026-10-29", "compare")).toEqual(["no data", null]);
  expect(cell("2026-10-29", "change")).toEqual(["no data", null]);
  // A day with no row of its own reads no data, and so does its change.
  expect(cell("2026-10-26", "window")).toEqual(["no data", null]);
  expect(cell("2026-10-26", "change")).toEqual(["no data", null]);
});

test("a delivery card is not drawn when the tab passes it delivery off, though its eval is in the view", async () => {
  const delivery = view("delivery", [
    unowned(3),
    evalItem("deploy-frequency", "delivery", series("deploys", "deploys", { agg: "sum" })),
  ]);
  const legion = view("legion", [
    evalItem("legion-work-time", "legion", series("hours", "hours", { window: { median: 5 } })),
  ]);
  renderCards([delivery, legion], false);
  expect(
    [...document.querySelectorAll("[data-card]")].map((drawn) => drawn.getAttribute("data-card"))
  ).toEqual(["legion-work-time", "legion-rework"]);
  expect(figure("legion-work-time", "median")).toBe("5.0 h");
});

// The narrowed cards' rows (dispatch://INFRA-2918/artifact/plan-md, D3): the cards of a
// section's views, subscribed on a fake live socket, and of views handed in.

const SCOPE: EvalsScope = { compare: null, project: "ACME", repos: [], window: { preset: 28 } };

/** The two lead-time cards' evals at `median` minutes, their series narrowed by `narrowed`. */
function leadTimes(median: number, narrowed: string[] | null = null): EvalListItem[] {
  return ["merge-to-production", "pr-open-to-merge"].map((slug) =>
    evalItem(
      slug,
      "delivery",
      series("minutes", "minutes", {
        narrowed,
        window: { max: median * 2, median, n: 4, p90: median * 2 },
      })
    )
  );
}

/** The cards of the section reading the delivery and the Legion views over `scope`, as the tab
 *  draws them; the function returned draws them over another scope, as the tab does when a facet
 *  is set. */
function renderSubscribedCards(scope: EvalsScope): (next: EvalsScope) => void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (current: EvalsScope) => (
    <MemoryRouter initialEntries={["/projects/ACME/evals"]}>
      <QueryClientProvider client={client}>
        <EvalsSection
          id="cards"
          kinds={["delivery", "legion"]}
          scope={current}
          title="Target cards"
        >
          {(views) => <TargetCards delivery project="ACME" views={views} />}
        </EvalsSection>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const { rerender } = render(tree(scope));
  return (next) => rerender(tree(next));
}

/** What a card says of the facets: its mark's kind and words; null for no mark. */
function markOf(slug: string): [string | null, string | null] | null {
  const mark = card(slug).querySelector("[data-narrowing]");
  return mark === null ? null : [mark.getAttribute("data-narrowing"), mark.textContent];
}

test("a facet set re-subscribes the delivery view with the facets, and the narrowed cards draw its values", async () => {
  const sockets = installFakeLiveSockets();
  spies.push({ mockRestore: sockets.restore });
  const rescope = renderSubscribedCards(SCOPE);
  const socket = await openLiveSocket(sockets);
  const [plain, legion] = await waitFor(() =>
    ["delivery", "legion"].map((kind) => {
      const frame = socket.subscribes().find((sent) => queryOf(sent).get("kind") === kind);
      if (frame === undefined) throw new Error(`no ${kind} view was subscribed`);
      return frame;
    })
  );
  act(() => socket.receive(snapshotFrame(plain.sub, answerOf(leadTimes(45)))));
  act(() => socket.receive(snapshotFrame(legion.sub, answerOf([]))));
  expect(figure("merge-to-production", "median")).toBe("45m");
  expect(document.querySelector("[data-narrowing]")).toBeNull();

  // The author facet set: the tab reads the delivery view with it, holding the view it drew.
  const narrowing = "author=alice";
  act(() => rescope({ ...SCOPE, held: "", narrowing }));
  const narrowed = await waitFor(() => {
    const frame = socket.subscribed("evals");
    expect(queryOf(frame).getAll("author")).toEqual(["alice"]);
    return frame;
  });
  expect(queryOf(narrowed).get("kind")).toBe("delivery");
  // No facet narrows the Legion view: it is not subscribed again.
  expect(socket.subscribes().filter((frame) => queryOf(frame).get("kind") === "legion")).toEqual([
    legion,
  ]);
  expect(socket.unsubscribes()).toEqual([]);
  // Until the narrowed view answers, the narrowed cards keep the values drawn, marked loading.
  for (const slug of ["merge-to-production", "pr-open-to-merge"]) {
    expect(figure(slug, "median")).toBe("45m");
    expect(markOf(slug)).toEqual(["loading", "narrowing to the facets set\u2026"]);
    expect(card(slug).querySelector('[aria-busy="true"]')).not.toBeNull();
  }

  act(() => socket.receive(snapshotFrame(narrowed.sub, answerOf(leadTimes(20, ["author"])))));
  for (const slug of ["merge-to-production", "pr-open-to-merge"]) {
    expect(figure(slug, "median")).toBe("20m");
    expect(markOf(slug)).toEqual(["narrowed", "narrowed by Author"]);
    expect(card(slug).querySelector('[aria-busy="true"]')).toBeNull();
  }

  // Once the tab holds the narrowed view, the view it drew before is unsubscribed.
  act(() => rescope({ ...SCOPE, held: narrowing, narrowing }));
  await waitFor(() => expect(socket.unsubscribes().map((frame) => frame.sub)).toEqual([plain.sub]));
  expect(figure("merge-to-production", "median")).toBe("20m");
});

// The held cards' row: while the view of another window has not answered, `useEvalsViews` keeps
// the answer the kind painted last, and a card that draws it says the numbers are still loading.
test("a window change keeps a card's chart under a loading mark until the new window's view answers", async () => {
  const sockets = installFakeLiveSockets();
  spies.push({ mockRestore: sockets.restore });
  const rescope = renderSubscribedCards(SCOPE);
  const socket = await openLiveSocket(sockets);
  /** The evals view of `kind` over the last `preset` days, once the cards have subscribed it. */
  const viewOf = (kind: string, preset: number) =>
    waitFor(() => {
      const frame = socket
        .subscribes()
        .find(
          (sent) =>
            sent.view.kind === "evals" &&
            "preset" in sent.view.window &&
            sent.view.window.preset === preset &&
            queryOf(sent).get("kind") === kind
        );
      if (frame === undefined) throw new Error(`no ${kind} view of ${preset} days was subscribed`);
      return frame;
    });
  const cards = ["merge-to-production", "pr-open-to-merge"];
  const [delivery, legion] = await Promise.all([viewOf("delivery", 28), viewOf("legion", 28)]);
  act(() => socket.receive(snapshotFrame(delivery.sub, answerOf(leadTimes(45)))));
  act(() => socket.receive(snapshotFrame(legion.sub, answerOf([]))));
  for (const slug of cards) {
    expect(card(slug)).toHaveAttribute("data-state", "painted");
    expect(figure(slug, "median")).toBe("45m");
    expect(within(card(slug)).queryByRole("status")).toBeNull();
    expect(card(slug)).not.toHaveAttribute("aria-busy");
  }

  // The header's window changed: its delivery view is subscribed and has not answered, so each
  // card keeps the chart it drew, marked as loading and busy.
  act(() => rescope({ ...SCOPE, window: { preset: 7 } }));
  const next = await viewOf("delivery", 7);
  for (const slug of cards) {
    expect(card(slug)).toHaveAttribute("data-state", "subscribed");
    expect(figure(slug, "median")).toBe("45m");
    const mark = within(card(slug)).getByRole("status");
    expect(mark.textContent).toBe("loading\u2026");
    // The mark is laid over the card's target line and takes no room: the card keeps its size.
    expect(mark).toHaveClass("absolute");
    expect(card(slug)).toHaveAttribute("aria-busy", "true");
  }
  // A card whose eval the held answer does not hold has no chart to keep: it reads "loading…" in
  // the chart's place, as it does before any answer.
  expect(within(card("deploy-frequency")).getByText("loading\u2026")).toBeInTheDocument();
  expect(within(card("deploy-frequency")).queryByRole("status")).toBeNull();
  expect(card("deploy-frequency")).not.toHaveAttribute("aria-busy");

  act(() => socket.receive(snapshotFrame(next.sub, answerOf(leadTimes(20)))));
  for (const slug of cards) {
    expect(card(slug)).toHaveAttribute("data-state", "painted");
    expect(figure(slug, "median")).toBe("20m");
    expect(within(card(slug)).queryByRole("status")).toBeNull();
    expect(card(slug)).not.toHaveAttribute("aria-busy");
  }
});

test('a window-only card says "window and repository only" while a facet is set, and nothing with none', async () => {
  const delivery = [
    evalItem(
      "deploy-frequency",
      "delivery",
      series("deploys", "deploys", { agg: "sum", window: { deploys: 6, per_day: 0.2 } })
    ),
    unowned(2),
    ...leadTimes(20, ["author", "q"]),
  ];
  const legion = [
    evalItem("legion-work-time", "legion", series("hours", "hours", { window: { median: 5 } })),
  ];
  const facets = { loading: false, set: true };
  renderCards([view("delivery", delivery, facets), view("legion", legion, facets)]);
  const cards = [...document.querySelectorAll("[data-card]")].map(
    (drawn) => drawn.getAttribute("data-card") ?? ""
  );
  for (const slug of cards) {
    expect(markOf(slug)).toEqual(
      slug === "merge-to-production" || slug === "pr-open-to-merge"
        ? ["narrowed", "narrowed by Author, Search"]
        : ["window-only", "window and repository only"]
    );
  }
  // Their stored values, as the view answers them.
  expect(figure("legion-work-time", "median")).toBe("5.0 h");
  expect(figure("unowned-p0", "value")).toBe("2");
  cleanup();

  renderCards([view("delivery", delivery), view("legion", legion)]);
  expect(document.querySelector("[data-narrowing]")).toBeNull();
});

test("the P0 link opens only= with the items' keys", async () => {
  const user = userEvent.setup();
  const listEvalItems = spyOn(api, "listEvalItems").mockResolvedValue(
    itemsPage(["ACME-7", "ACME-9"])
  );
  spies.push(listEvalItems);
  renderCards([view("delivery", [unowned(2)])]);
  const link = within(card("unowned-p0")).getByRole("button", { name: "Open the 2 issues" });
  expect(link).toHaveAttribute("data-group-count", "2");
  await user.click(link);
  expect((await screen.findByTestId("landed")).textContent).toBe(
    "/projects/ACME/issues?only=ACME-7%2CACME-9&onlyLabel=P0+with+no+owner&nofilter=1"
  );
});

// The P0 link's rows of the state table.

test("P0 card | pressed | resolving: the card marked busy, the unowned-p0 items read", async () => {
  const user = userEvent.setup();
  const listEvalItems = spyOn(api, "listEvalItems").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  spies.push(listEvalItems);
  renderCards([view("delivery", [unowned(3)])]);
  expect(card("unowned-p0")).not.toHaveAttribute("aria-busy");

  await user.click(within(card("unowned-p0")).getByRole("button", { name: "Open the 3 issues" }));
  expect(card("unowned-p0")).toHaveAttribute("aria-busy", "true");
  expect(
    within(card("unowned-p0")).getByRole("button", { name: "Reading the issues\u2026" })
  ).toBeDisabled();
  expect(listEvalItems.mock.calls).toEqual([
    ["ACME", "unowned-p0", { limit: 200, offset: 0, row_kind: "issue" }],
  ]);
  expect(screen.queryByTestId("landed")).toBeNull();
});

test("resolving | items answered | navigated to only=<keys>&onlyLabel=…&nofilter=1", async () => {
  const user = userEvent.setup();
  // Two pages: the link reads every row the count counts.
  const listEvalItems = spyOn(api, "listEvalItems").mockImplementation((_project, _slug, query) =>
    Promise.resolve(
      query?.offset === 0 ? itemsPage(["ACME-1", "ACME-2"], 3) : itemsPage(["ACME-3"], 3, 2)
    )
  );
  spies.push(listEvalItems);
  renderCards([view("delivery", [unowned(3)])]);
  await user.click(within(card("unowned-p0")).getByRole("button", { name: "Open the 3 issues" }));
  const landed = new URL((await screen.findByTestId("landed")).textContent ?? "", "http://x");
  expect(landed.pathname).toBe("/projects/ACME/issues");
  expect(landed.searchParams.get("only")).toBe("ACME-1,ACME-2,ACME-3");
  expect(landed.searchParams.get("onlyLabel")).toBe("P0 with no owner");
  expect(landed.searchParams.get("nofilter")).toBe("1");
  expect(listEvalItems.mock.calls.map(([, , query]) => query?.offset)).toEqual([0, 2]);
});

test("resolving | items read failed | the card shows the error and a retry", async () => {
  const user = userEvent.setup();
  const listEvalItems = spyOn(api, "listEvalItems")
    .mockImplementationOnce(() => Promise.reject(new Error("the read failed")))
    .mockImplementationOnce(() => Promise.resolve(itemsPage(["ACME-4"])));
  spies.push(listEvalItems);
  renderCards([view("delivery", [unowned(1)])]);
  await user.click(within(card("unowned-p0")).getByRole("button", { name: "Open the issue" }));

  const alert = await within(card("unowned-p0")).findByRole("alert");
  expect(alert.textContent).toContain("Could not read the P0 issues with no owner.");
  expect(card("unowned-p0")).not.toHaveAttribute("aria-busy");
  expect(screen.queryByTestId("landed")).toBeNull();

  await user.click(within(alert).getByRole("button", { name: "Retry" }));
  await waitFor(() =>
    expect(screen.getByTestId("landed").textContent).toBe(
      "/projects/ACME/issues?only=ACME-4&onlyLabel=P0+with+no+owner&nofilter=1"
    )
  );
});

test("a frame of one of the cards' two views draws none of the other view's cards again", async () => {
  const delivery = view("delivery", [
    unowned(0),
    evalItem(
      "deploy-frequency",
      "delivery",
      series("deploys", "deploys", { window: { deploys: 3, per_day: 1 } })
    ),
  ]);
  const legion = (median: number) =>
    view("legion", [
      evalItem(
        "legion-work-time",
        "legion",
        series("hours", "hours", { window: { median, n: 2, p90: median * 2 } })
      ),
    ]);
  const tree = (views: EvalsViewState[]) => (
    <MemoryRouter initialEntries={["/projects/ACME/evals"]}>
      <TargetCards delivery project="ACME" views={views} />
    </MemoryRouter>
  );
  const { rerender } = render(tree([delivery, legion(2)]));
  // primarySeries runs once a draw of a card whose eval its view holds.
  const drawn = spyOn(chartModel, "primarySeries");
  spies.push(drawn);

  rerender(tree([delivery, legion(3)]));
  expect(drawn.mock.calls.map(([item]) => (item as EvalListItem).definition.slug)).toEqual([
    "legion-work-time",
  ]);
  expect(figure("legion-work-time", "median")).toBe("3.0 h");
});

test("a Legion card drawn from the layout view's card is the card drawn from the evals view's item", async () => {
  const verdict: Verdict = {
    direction: "lower_better",
    inclusive: true,
    judges: [{ judge: "hours.median", met: false, value: 6 }],
    met: false,
    target: 5,
  };
  const items = [
    evalItem(
      "legion-work-time",
      "legion",
      series("hours", "hours", {
        change: { median: 1, n: 1, p90: 2 },
        compare: { median: 5, n: 1, p90: 8 },
        compare_days: [{ day: "2026-09-27", statistics: { median: 5, n: 1, p90: 8 } }],
        days: [
          { day: "2026-10-27", statistics: { median: 4, n: 2, p90: 7 } },
          { day: "2026-10-28", statistics: { median: 6, n: 1, p90: 9 } },
        ],
        via_repository: 2,
        window: { median: 6, n: 3, p90: 9 },
      }),
      verdict
    ),
    evalItem(
      "legion-rework",
      "legion",
      series("review_rounds", "count", { data_since: null, window: { median: null } })
    ),
  ];
  const evals = view("legion", items);
  const ranges = answerOf(items);
  // The layout view of the same evals, Dispatch's `card` its primary series, as the list holds it.
  const layoutItems = items.map((item) => ({
    ...layoutItemOf(item, ranges),
    card: chartModel.primarySeries(item) ?? null,
  }));
  const layout: LayoutViewState = {
    answer: {
      compare: ranges.compare,
      items: layoutItems,
      limit: 200,
      offset: 0,
      total: items.length,
      window: ranges.window,
    },
    items: layoutItems,
    kind: "legion",
  };
  // The evals view is held: not answered, the layout's card sizes the box and draws the card.
  const held: EvalsViewState = { ...evals, answer: undefined, items: [], status: "subscribed" };
  const boxes = boxViewsOf([held], [layout]);
  expect(boxes.map((box) => [box.source, box.status])).toEqual([["layout", "painted"]]);
  renderCards(cardViewsOf([held], boxes));
  const slugs = ["legion-work-time", "legion-rework"];
  // The markup of each card, but for the ids React hands each render's elements.
  const markup = () => slugs.map((slug) => card(slug).innerHTML.replace(/_r_[0-9a-z]+_/g, "_id_"));
  const fromLayout = markup();
  expect(figure("legion-work-time", "median")).toContain("6");
  cleanup();

  renderCards([evals]);
  expect(markup()).toEqual(fromLayout);
});
