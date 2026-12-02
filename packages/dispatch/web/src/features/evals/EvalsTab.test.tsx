import { afterEach, beforeEach, test as bunTest, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { deliverySettings } from "../../__tests__/delivery-settings";
import {
  answerJobLists,
  installTextLayout,
  marked,
  openLiveSocket,
  queryOf,
  region,
  sectionHeight,
} from "../../__tests__/evals-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { pickIn } from "../../__tests__/issue-picks";
import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import {
  limitOf,
  timelineAnswer,
  timelineGrowth,
  timelineRows,
  timelineSnapshot,
} from "../../__tests__/timeline-fixture";
import { api } from "../../api/client";
import type { EvalKind } from "../../api/queries";
import type {
  DeliveryLiveDelta,
  EvalDetailResponse,
  EvalItemRow,
  EvalItemsResponse,
  EvalLayoutResponse,
  EvalListItem,
  EvalListResponse,
  LegionSetting,
  LiveServerFrame,
  LiveSubscribe,
  ProjectDeliverySettings,
} from "../../api/types";
import { applyRevs } from "../delivery/lib/applyDelta";
import * as timeline from "../delivery/Timeline";
import {
  deferBootWork,
  firstScreenPainted,
  holdBootWork,
  releaseBootWork,
} from "../shell/boot-work";
import { primarySeries } from "./chart-model";
import bandReadings from "./charts/__fixtures__/band-readings.json";
import xyReadings from "./charts/__fixtures__/xy-readings.json";
import * as sections from "./EvalsSection";
import { EvalsTab } from "./EvalsTab";
import { bootWorkMayRun, holdBootWorkForTab, holdTabFrames } from "./firstPaint";
import { layoutItemOf } from "./layout";
import * as laterSections from "./loadLaterSections";

// The state table of a section (dispatch://INFRA-2918/artifact/plan-md, "The state table of a
// section"): each row a test driven by a fake live socket that sends the frames in the order the
// row names.

const DAEMON: LegionSetting = {
  created_by: { id: "alice", kind: "user" },
  project: "ACME",
  state_url: "http://127.0.0.1:9",
  updated_at: "2026-10-01T00:00:00Z",
};

const WINDOW = { days: 29, from: "2026-10-26T00:00:00Z", to: "2026-11-24T00:00:00Z" };
const COMPARE = { days: 29, from: "2026-09-27T00:00:00Z", to: "2026-10-26T00:00:00Z" };

function evalItem(slug: string, kind: EvalKind): EvalListItem {
  const written = { id: "alice", kind: "user" } as const;
  return {
    declared_charts: 0,
    definition: {
      answer: "",
      created_at: "2026-10-01T00:00:00Z",
      decision: "",
      direction: "",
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
      source: kind === "experiment" ? "logged" : "computed",
      state: "active",
      target: null,
      target_inclusive: false,
      target_judges: [],
      unit: "count",
      version: 1,
      written_by: written,
      written_via: "register",
    },
    id: `ACME/${slug}`,
    owner: { person: "alice", role: "", written_by: written },
    series: [],
    verdict: null,
  };
}

/** An evals view's answer holding `items`, of `total` evals in all. */
function answer(items: EvalListItem[], total = items.length, offset = 0): EvalListResponse {
  return {
    compare: COMPARE,
    delivery_freshness: null,
    freshness: { refresher_age_seconds: null, rows_updated_at: null },
    items,
    limit: 200,
    offset,
    total,
    window: WINDOW,
  };
}

/** One eval of each kind, the answer each view gives a tab with every section drawn. */
const ANSWERS: Record<EvalKind, EvalListResponse> = {
  ci: answer([evalItem("pr-ci", "ci")]),
  delivery: answer([evalItem("deploy-frequency", "delivery")]),
  experiment: answer([evalItem("widget-size", "experiment")]),
  legion: answer([evalItem("legion-work-time", "legion")]),
};

/** A delta of the view `sub` that adds or changes `upsert`. */
function deltaFrame(sub: string, upsert: EvalListItem[], seq = "2"): DeliveryLiveDelta {
  return {
    changed_at: null,
    counts: {},
    items: { items: { remove: [], upsert } },
    maps: {},
    revs: {
      items: { items: Object.fromEntries(upsert.map((item) => [item.id, "00000000000000aa"])) },
    },
    seq,
    set: {},
    sub,
    type: "delta",
  };
}

let sockets: FakeLiveSockets;
const spies: { mockRestore: () => void }[] = [];
beforeEach(() => {
  sockets = installFakeLiveSockets();
});
afterEach(() => {
  sockets.restore();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** A row of this file, its page unmounted inside its body rather than in `afterEach`: the tab's
 *  timers are real ones, and Bun gives the event loop a turn between a row's body and its
 *  `afterEach`, where a timer due then would set state with no act scope open. */
const test = (name: string, body: () => Promise<void>): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });

/** An eval's detail read as Dispatch answers it: its method, `docText`, and no declared chart. */
function detailOf(docText: string | null): EvalDetailResponse {
  return {
    compare: COMPARE,
    doc_text: docText,
    freshness: { refresher_age_seconds: null, rows_updated_at: null },
    items: [],
    limit: 1,
    offset: 0,
    total: 1,
    window: WINDOW,
  };
}

/** A read's answer as a row names it: the row, `null` for none, "pending" for a read that never
 *  answers, or a promise the row settles. */
type Answer<T> = T | null | "pending" | Promise<T | null>;

function answerOf<T>(named: Answer<T>): Promise<T | null> {
  if (named === "pending") return Promise.withResolvers<never>().promise;
  return named instanceof Promise ? named : Promise.resolve(named);
}

/** The tab at `search`, its project's daemon read answering `daemon` and its delivery settings
 *  read `settings` (delivery on, by default), and each eval's detail read answering no method and
 *  no declared chart, over `queryClient`: one that never retries, by default, or the page's own
 *  (`appQueryClient`), whose retry policy asks a refused view again. */
function renderTab(
  daemon: Answer<LegionSetting> = DAEMON,
  search = "?window=28d",
  settings: Answer<ProjectDeliverySettings> = deliverySettings("ACME"),
  queryClient: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const getLegionDaemon = spyOn(api, "getLegionDaemon").mockImplementation(() => answerOf(daemon));
  const getProjectDeliverySettings = spyOn(api, "getProjectDeliverySettings").mockImplementation(
    () => answerOf(settings)
  );
  const listIssues = spyOn(api, "listIssues");
  const getEval = spyOn(api, "getEval").mockResolvedValue(detailOf(null));
  spies.push(getLegionDaemon, getProjectDeliverySettings, listIssues, getEval);
  render(
    <MemoryRouter initialEntries={[`/projects/ACME/evals${search}`]}>
      <QueryClientProvider client={queryClient}>
        <EvalsTab project="ACME" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { getEval, getLegionDaemon, getProjectDeliverySettings, listIssues, queryClient };
}

/** The page's live socket, once it has opened one, as Dispatch accepts it. */
const openSocket = (): Promise<FakeLiveSocket> => openLiveSocket(sockets);

/** The evals views `socket` holds now: subscribed and not unsubscribed since. */
function heldViews(socket: FakeLiveSocket): LiveSubscribe[] {
  const dropped = new Set(socket.unsubscribes().map((frame) => frame.sub));
  return socket
    .subscribes()
    .filter((frame) => frame.view.kind === "evals" && !dropped.has(frame.sub));
}

/** The newest subscribe frame of the `kind` view at `offset`, once the page has sent one. */
function subscription(socket: FakeLiveSocket, kind: EvalKind, offset = 0): Promise<LiveSubscribe> {
  return waitFor(() => {
    const frame = socket
      .subscribes()
      .filter(
        (sent) =>
          sent.view.kind === "evals" &&
          queryOf(sent).get("kind") === kind &&
          Number(queryOf(sent).get("offset") ?? 0) === offset
      )
      .at(-1);
    if (frame === undefined) throw new Error(`no ${kind} view at offset ${offset} was subscribed`);
    return frame;
  });
}

/** Dispatch sends `frame` to the page. */
function serve(socket: FakeLiveSocket, frame: LiveServerFrame): void {
  act(() => socket.receive(frame));
}

/** Dispatch answers the `kind` view's first page with `body`. */
async function answerView(
  socket: FakeLiveSocket,
  kind: EvalKind,
  body = ANSWERS[kind],
  seq = "1"
): Promise<string> {
  const { sub } = await subscription(socket, kind);
  serve(socket, snapshotFrame(sub, body, { seq }));
  return sub;
}

/** The evals a section lists, by slug. */
function listed(name: string): string[] {
  return [...region(name).querySelectorAll("[data-eval]")].map(
    (row) => row.getAttribute("data-eval") ?? ""
  );
}

/** The sections the tab draws, by id, in order. */
function sectionsDrawn(): string[] {
  return [...document.querySelectorAll("[data-section]")].map(
    (section) => section.getAttribute("data-section") ?? ""
  );
}

/** The target cards drawn, by eval slug, in order. */
function cardsDrawn(): string[] {
  return [...region("Target cards").querySelectorAll("[data-card]")].map(
    (card) => card.getAttribute("data-card") ?? ""
  );
}

/** The kinds of the evals views `socket` holds now, sorted. */
function heldKinds(socket: FakeLiveSocket): string[] {
  return heldViews(socket)
    .map((frame) => queryOf(frame).get("kind") ?? "")
    .sort();
}

/** A brush dragged over part of three UTC days, and the whole days it touches. */
const BRUSH = { end: "2026-11-04T12:00:00.000Z", start: "2026-11-02T06:00:00.000Z" };
const BRUSHED_DAYS = { from: "2026-11-02T00:00:00.000Z", to: "2026-11-05T00:00:00.000Z" };

/** Draws the merge timeline's chart as a stand-in, since the chart draws on a canvas the unit DOM
 *  cannot: it counts the rows it is handed and sets the brush on a press. */
function standInChart(): { drawn: () => number } {
  let drawn = 0;
  const chart = spyOn(timeline, "Timeline").mockImplementation((props) => {
    drawn = props.prs.length + props.runs.length;
    return (
      <button onClick={() => props.onBrush(BRUSH)} type="button">
        Brush
      </button>
    );
  });
  spies.push(chart);
  return { drawn: () => drawn };
}

/** Opens the merge timeline, and the project-timeline view it subscribes once it has. */
async function openTimeline(socket: FakeLiveSocket): Promise<LiveSubscribe> {
  await userEvent.setup().click(screen.getByRole("button", { name: "Show the merge timeline" }));
  return waitFor(() => socket.subscribed("project-timeline"));
}

/** The newest project-timeline subscribe frame, once it asks for `limit` rows. */
function grownTo(socket: FakeLiveSocket, limit: number): Promise<LiveSubscribe> {
  return waitFor(() => {
    const frame = socket.subscribed("project-timeline");
    expect(limitOf(frame)).toBe(limit);
    return frame;
  });
}

/** The end of the rows the timeline holds: the line under them. */
function rowsEnd(): Element {
  const end = document.querySelector("[data-timeline-end]");
  if (end === null) throw new Error("the timeline draws no end of its rows");
  return end;
}

/** The evals the facets narrow (plan D7a), each with the series its card and chart draw, that
 *  series' first headline statistic, and its unit. */
const PR_EVALS = [
  { series: "minutes", slug: "merge-to-production", statistic: "median", unit: "minutes" },
  { series: "minutes", slug: "first-commit-to-production", statistic: "median", unit: "minutes" },
  { series: "minutes", slug: "open-to-production", statistic: "median", unit: "minutes" },
  { series: "minutes", slug: "pr-open-to-merge", statistic: "median", unit: "minutes" },
  { series: "prs", slug: "rework-share", statistic: "rate", unit: "ratio" },
] as const;

/** A delivery view's answer: the deploys and the deploy runs as stored, and each pull-request
 *  eval at `value` (minutes, or a share of `value` in a hundred), its series narrowed by
 *  `narrowed`, as Dispatch names the facets it applied. */
function deliveryAnswer(value: number, narrowed: string[] | null = null): EvalListResponse {
  return answer([
    charted(evalItem("deploy-frequency", "delivery"), "deploys", "deploys", {
      deploys: 3,
      per_day: 3,
    }),
    charted(evalItem("deploy-run-success", "delivery"), "runs", "runs", {
      concluded: 4,
      rate: 0.75,
      reached_production: 3,
    }),
    ...PR_EVALS.map(({ series, slug, statistic, unit }) => {
      const item = charted(evalItem(slug, "delivery"), series, unit, {
        [statistic]: unit === "ratio" ? value / 100 : value,
      });
      return { ...item, series: (item.series ?? []).map((each) => ({ ...each, narrowed })) };
    }),
  ]);
}

/** The Deploys and lead time section's chart of `slug`. */
function chartOf(slug: string): Element {
  const found = region("Deploys and lead time").querySelector(`[data-eval="${slug}"]`);
  if (found === null) throw new Error(`no ${slug} chart`);
  return found;
}

/** What a card or a chart says of the facets: its mark's kind and words; null for no mark. */
function markOf(element: Element): [string | null, string | null] | null {
  const mark = element.querySelector("[data-narrowing]");
  return mark === null ? null : [mark.getAttribute("data-narrowing"), mark.textContent];
}

const LOADING: [string, string] = ["loading", "narrowing to the facets set\u2026"];
const WINDOW_ONLY: [string, string] = ["window-only", "window and repository only"];

/** Each pull-request eval's chart, and its card where it has one, draws `value` (as
 *  `deliveryAnswer` holds it) under `mark`, and, while loading, marked busy. */
function expectPullRequestEvals(value: number, mark: [string, string] | null): void {
  for (const { slug, statistic, unit } of PR_EVALS) {
    const drawn = region("Target cards").querySelector(`[data-card="${slug}"]`);
    for (const element of drawn === null ? [chartOf(slug)] : [chartOf(slug), drawn]) {
      expect(element.querySelector(`[data-window-statistic="${statistic}"]`)?.textContent).toBe(
        unit === "ratio" ? `${value.toFixed(1)}%` : `${value}m`
      );
      expect(markOf(element)).toEqual(mark);
      expect(element.querySelector('[aria-busy="true"]') !== null).toBe(mark === LOADING);
    }
  }
}

/** Every card and chart of an eval no facet narrows, and the CI and Legion sections, say "window
 *  and repository only". */
function expectWindowOnly(): void {
  const narrowed = new Set<string>(PR_EVALS.map(({ slug }) => slug));
  const unnarrowed = (name: string, attribute: string) =>
    [...region(name).querySelectorAll(`[${attribute}]`)].filter(
      (element) => !narrowed.has(element.getAttribute(attribute) ?? "")
    );
  const cards = unnarrowed("Target cards", "data-card");
  const charts = unnarrowed("Deploys and lead time", "data-eval");
  expect(cards.map((card) => card.getAttribute("data-card"))).toEqual([
    "deploy-frequency",
    "change-fail-rate",
    "deploy-run-success",
    "unowned-p0",
    "failed-deploy-recovery",
    "deployment-rework-rate",
    "legion-work-time",
    "legion-rework",
  ]);
  expect(charts.map((chart) => chart.getAttribute("data-eval"))).toEqual([
    "deploy-frequency",
    "deploy-run-success",
  ]);
  for (const element of [...cards, ...charts]) expect(markOf(element)).toEqual(WINDOW_ONLY);
  for (const name of ["CI health", "Legion measures"]) {
    expect(markOf(region(name))).toEqual(WINDOW_ONLY);
  }
}

/** The delivery views the page holds now: the unnarrowed one, and the one whose query sets
 *  `key`. */
function deliveryViews(socket: FakeLiveSocket, key: string) {
  const frames = heldViews(socket).filter((frame) => queryOf(frame).get("kind") === "delivery");
  return {
    narrowed: frames.filter((frame) => queryOf(frame).has(key)),
    plain: frames.filter((frame) => !queryOf(frame).has(key)),
  };
}

/** A tab opened from an address that sets the author facet, with its unnarrowed views painted,
 *  and the narrowed delivery view it subscribes once the unnarrowed one has landed (plan D25),
 *  which has not answered: until then the tab holds no narrowed view, so no narrowed read runs
 *  beside the first paint. Nothing holds the shell's later work here, as on a tab the reader
 *  opened from another page, so the narrowing waits for no first screen; `useEvalsScope.test.tsx`
 *  reads the wait of a page opened on the tab. */
async function paintedWithAuthor(): Promise<{
  narrowed: LiveSubscribe;
  plain: LiveSubscribe;
  socket: FakeLiveSocket;
}> {
  renderTab(DAEMON, "?window=28d&author=alice");
  const socket = await openSocket();
  const others: { kind: "legion" | "ci" | "experiment"; sub: string }[] = [];
  for (const kind of ["legion", "ci", "experiment"] as const) {
    const { sub, view } = await subscription(socket, kind);
    // No facet narrows a view of another kind: it is the one view the tab opens without one.
    expect(view.kind === "evals" && new URLSearchParams(view.query).has("author")).toBe(false);
    others.push({ kind, sub });
  }
  // Every view of the first paint is subscribed, the unnarrowed delivery view among them, and the
  // narrowed one is not.
  const plain = await waitFor(() => {
    const views = deliveryViews(socket, "author");
    expect([views.plain.length, views.narrowed.length]).toEqual([1, 0]);
    return views.plain[0];
  });
  serve(socket, snapshotFrame(plain.sub, deliveryAnswer(12)));
  const narrowed = await waitFor(() => {
    const views = deliveryViews(socket, "author");
    expect([views.plain.length, views.narrowed.length]).toEqual([1, 1]);
    return views.narrowed[0];
  });
  expect(queryOf(narrowed).getAll("author")).toEqual(["alice"]);
  for (const { kind, sub } of others) serve(socket, snapshotFrame(sub, ANSWERS[kind]));
  // Every section paints from the unnarrowed views, and the Logged evals' detail reads settle.
  await waitFor(() =>
    expect(
      [...document.querySelectorAll("[data-section]")].map((section) =>
        section.getAttribute("data-state")
      )
    ).toEqual(["painted", "painted", "painted", "painted", "closed", "painted"])
  );
  return { narrowed, plain, socket };
}

/** The layout view's answer to the evals view's `list`: each eval cut down as Dispatch cuts it for
 *  the boxes (`layoutItemOf`), and the primary series whole of each eval `cards` names. */
function layoutAnswer(list: EvalListResponse, cards: readonly string[] = []): EvalLayoutResponse {
  const items = (list.items ?? []).map((item) => ({
    ...layoutItemOf(item, list),
    card: cards.includes(item.definition.slug) ? (primarySeries(item) ?? null) : null,
  }));
  return {
    compare: list.compare,
    items,
    limit: list.limit,
    offset: list.offset,
    total: list.total,
    window: list.window,
  };
}

/** The Legion evals the target cards draw, which the Legion layout view carries whole. */
const LEGION_CARDS = ["legion-work-time", "legion-rework"];

/** The newest subscribe frame of the `kind` layout view, once the page has sent one. */
function layoutSubscription(socket: FakeLiveSocket, kind: EvalKind): Promise<LiveSubscribe> {
  return waitFor(() => {
    const frame = socket
      .subscribes()
      .filter(
        (sent) =>
          sent.view.kind === "evals-layout" &&
          new URLSearchParams(sent.view.query).get("kind") === kind
      )
      .at(-1);
    if (frame === undefined) throw new Error(`no ${kind} layout view was subscribed`);
    return frame;
  });
}

/** Dispatch answers the `kind` layout view's first page with `body`. */
async function answerLayout(
  socket: FakeLiveSocket,
  kind: EvalKind,
  body: EvalLayoutResponse
): Promise<void> {
  const { sub } = await layoutSubscription(socket, kind);
  serve(socket, snapshotFrame(sub, body));
}

/** The Legion work time eval, its median `median` hours. */
const workTime = (median: number): EvalListItem =>
  charted(evalItem("legion-work-time", "legion"), "hours", "hours", { median, n: 4, p90: 20 });

/** The median the card of `slug`, or the section `name`'s chart, draws. */
const drawnMedian = (root: Element): string | null | undefined =>
  root.querySelector('[data-window-statistic="median"]')?.textContent;

/** The height of the Legion measures' box, once the section shows it. */
async function legionBoxHeight(): Promise<string> {
  return waitFor(() => {
    const box = region("Legion measures").querySelector<HTMLElement>("[data-section-box]");
    if (box === null || box.style.height === "") throw new Error("the Legion box has no height");
    return box.style.height;
  });
}

/** A tab whose Legion measures lie below the first screen and are not drawn until the page is
 *  idle, which no row here runs: its box stays, so its height can be read. */
function renderTabWithBoxes() {
  placeSections({ cards: 0, ci: 1000, deploys: 1400, legion: 1200, logged: 2200, timeline: 1800 });
  spies.push({ mockRestore: installTextLayout(COLUMN_WIDTH, { column: false }) });
  holdIdleCallbacks();
  return renderTab();
}

/** The height of the Legion measures' box with the layout view answered first, or the evals view,
 *  once the first has answered and once both have. */
async function legionBoxAfter(first: "evals" | "layout"): Promise<[string, string]> {
  renderTabWithBoxes();
  const socket = await openSocket();
  await answerView(socket, "delivery");
  const list = answer([workTime(12)]);
  const answers = {
    evals: () => answerView(socket, "legion", list),
    layout: () => answerLayout(socket, "legion", layoutAnswer(list, LEGION_CARDS)),
  };
  await answers[first]();
  const alone = await legionBoxHeight();
  await answers[first === "evals" ? "layout" : "evals"]();
  // The evals view's answer is the one the section draws from: wait for it to be applied.
  await waitFor(() => expect(region("Legion measures")).toHaveAttribute("data-state", "painted"));
  return [alone, await legionBoxHeight()];
}

const stateRows: [string, () => Promise<void>][] = [
  [
    "subscribed | own snapshot | painted: the section's numbers",
    async () => {
      renderTab();
      const socket = await openSocket();
      expect(region("CI health")).toHaveAttribute("data-state", "subscribed");
      await answerView(socket, "ci");
      expect(region("CI health")).toHaveAttribute("data-state", "painted");
      // The section draws its evals once its job lists have answered.
      await answerJobLists(socket);
      await waitFor(() => expect(region("CI health")).toHaveAttribute("data-drawn", "true"));
      expect(listed("CI health")).toEqual(["pr-ci"]);
    },
  ],
  [
    "subscribed | another section's snapshot | subscribed: this section's loading line; the other section paints",
    async () => {
      renderTab();
      const socket = await openSocket();
      await answerView(socket, "ci");
      await answerJobLists(socket);
      await waitFor(() => expect(region("CI health")).toHaveAttribute("data-drawn", "true"));
      expect(listed("CI health")).toEqual(["pr-ci"]);
      expect(region("Legion measures")).toHaveAttribute("data-state", "subscribed");
      expect(within(region("Legion measures")).getByRole("status").textContent).toBe(
        "Legion measures: loading…"
      );
      expect(listed("Legion measures")).toEqual([]);
    },
  ],
  [
    "subscribed | own error frame | failed: the section's error line with Retry; others unaffected",
    async () => {
      const user = userEvent.setup();
      renderTab();
      const socket = await openSocket();
      const { sub } = await subscription(socket, "ci");
      serve(socket, errorFrame(sub, "INTERNAL", "the read failed"));
      const failed = region("CI health");
      await waitFor(() => expect(failed).toHaveAttribute("data-state", "failed"));
      expect(within(failed).getByRole("alert").textContent).toContain("CI health: could not load.");
      await answerView(socket, "delivery");
      expect(region("Deploys and lead time")).toHaveAttribute("data-state", "painted");
      await waitFor(() =>
        expect(region("Deploys and lead time")).toHaveAttribute("data-drawn", "true")
      );
      expect(listed("Deploys and lead time")).toEqual(["deploy-frequency"]);

      // Retry subscribes the refused view again, and its answer paints the section.
      await user.click(within(failed).getByRole("button", { name: "Retry" }));
      const again = await waitFor(() => {
        const frame = socket.subscribed("evals");
        expect(frame.sub).not.toBe(sub);
        expect(queryOf(frame).get("kind")).toBe("ci");
        return frame;
      });
      serve(socket, snapshotFrame(again.sub, ANSWERS.ci));
      await waitFor(() => expect(region("CI health")).toHaveAttribute("data-state", "painted"));
    },
  ],
  [
    "painted | own delta | painted: only this section re-renders (render count of the others unchanged)",
    async () => {
      const rendered = spyOn(sections, "EvalsSection");
      spies.push(rendered);
      renderTab();
      const socket = await openSocket();
      const subs = {
        ci: await answerView(socket, "ci"),
        delivery: await answerView(socket, "delivery"),
        experiment: await answerView(socket, "experiment"),
        legion: await answerView(socket, "legion"),
      };
      await waitFor(() =>
        expect(
          [...document.querySelectorAll("[data-section]")].map((section) =>
            section.getAttribute("data-state")
          )
        ).toEqual(["painted", "painted", "painted", "painted", "closed", "painted"])
      );
      // Every section draws its evals, the CI section once its job lists have answered, before
      // the delta is counted.
      await answerJobLists(socket);
      await waitFor(() =>
        expect(document.querySelectorAll('[data-section][data-drawn="false"]')).toHaveLength(0)
      );
      const counts = () => {
        const byId: Record<string, number> = {};
        for (const [props] of rendered.mock.calls) byId[props.id] = (byId[props.id] ?? 0) + 1;
        return byId;
      };
      const before = counts();
      serve(socket, deltaFrame(subs.ci, [evalItem("staging-e2e", "ci")]));
      await waitFor(() => expect(listed("CI health")).toEqual(["pr-ci", "staging-e2e"]));
      const after = counts();
      expect(after.ci).toBeGreaterThan(before.ci ?? 0);
      expect({ ...after, ci: 0 }).toEqual({ ...before, ci: 0 });
    },
  ],
  [
    "painted | header window change | subscribed: a new view; the old one is unsubscribed",
    async () => {
      const user = userEvent.setup();
      renderTab();
      const socket = await openSocket();
      const old = await answerView(socket, "ci");
      expect(region("CI health")).toHaveAttribute("data-state", "painted");

      await pickIn(user, () => screen.getByLabelText("Window"), "Last 7 days");
      const next = await waitFor(() => {
        const frame = socket.subscribed("evals");
        expect(frame.view).toMatchObject({ window: { preset: 7 } });
        return frame;
      });
      await waitFor(() => expect(socket.unsubscribes().map((frame) => frame.sub)).toContain(old));
      expect(
        heldViews(socket).every(
          (frame) =>
            frame.view.kind === "evals" &&
            "preset" in frame.view.window &&
            frame.view.window.preset === 7
        )
      ).toBe(true);
      expect(next.sub).not.toBe(old);
      expect(region("CI health")).toHaveAttribute("data-state", "subscribed");
    },
  ],
  [
    "painted | socket reconnect | painted: resume with the view's revisions, no blank",
    async () => {
      renderTab();
      const socket = await openSocket();
      const sub = await answerView(socket, "ci", ANSWERS.ci, "5");
      await answerJobLists(socket);
      await waitFor(() => expect(region("CI health")).toHaveAttribute("data-drawn", "true"));
      act(() => socket.restart());
      // Lost, and not yet back: the section keeps what it drew.
      expect(region("CI health")).toHaveAttribute("data-state", "painted");
      expect(listed("CI health")).toEqual(["pr-ci"]);

      await waitFor(() => expect(sockets.sockets.length).toBe(2));
      const next = sockets.latest();
      act(() => next.open());
      const resumed = next.subscribes().find((frame) => frame.sub === sub);
      expect(resumed?.resume).toEqual({
        revs: { counts: {}, fields: {}, items: {}, maps: {} },
        seq: "5",
      });
      expect(listed("CI health")).toEqual(["pr-ci"]);
    },
  ],
  [
    'subscribed | sources answer "no daemon" | hidden (Legion): no Legion section, no Legion card',
    async () => {
      renderTab(null);
      const socket = await openSocket();
      await waitFor(() =>
        expect(screen.queryByRole("region", { name: "Legion measures" })).toBeNull()
      );
      await answerView(socket, "delivery");
      // The delivery cards, and neither Legion card.
      expect(
        [...region("Target cards").querySelectorAll("[data-card]")].map((card) =>
          card.getAttribute("data-card")
        )
      ).toEqual([
        "deploy-frequency",
        "change-fail-rate",
        "merge-to-production",
        "pr-open-to-merge",
        "deploy-run-success",
        "unowned-p0",
        "failed-deploy-recovery",
        "deployment-rework-rate",
      ]);
      expect(
        heldViews(socket)
          .map((frame) => queryOf(frame).get("kind"))
          .sort()
      ).toEqual(["ci", "delivery", "experiment"]);
      // Nor does the header hold a read of a daemon the project does not name.
      const dropped = new Set(socket.unsubscribes().map((frame) => frame.sub));
      expect(
        socket
          .subscribes()
          .filter((frame) => frame.view.kind === "legion-read" && !dropped.has(frame.sub))
      ).toEqual([]);
    },
  ],
  [
    "painted | the repository filter set | subscribed: the stored views with `repo` (no narrowed view)",
    async () => {
      const user = userEvent.setup();
      renderTab();
      const socket = await openSocket();
      const old = await answerView(socket, "delivery");

      await user.type(screen.getByLabelText("Repository"), "acme/widgets{Enter}");
      await waitFor(() => expect(socket.unsubscribes().map((frame) => frame.sub)).toContain(old));
      const views = heldViews(socket);
      expect(views.map((frame) => queryOf(frame).get("kind")).sort()).toEqual([
        "ci",
        "delivery",
        "experiment",
        "legion",
      ]);
      for (const frame of views) {
        expect(queryOf(frame).getAll("repo")).toEqual(["acme/widgets"]);
        expect([...new Set(queryOf(frame).keys())].sort()).toEqual([
          "compare_from",
          "compare_to",
          "kind",
          "limit",
          "repo",
        ]);
      }
      expect(region("Deploys and lead time")).toHaveAttribute("data-state", "subscribed");
    },
  ],
  [
    "closed (timeline) | open | subscribed with limit=200",
    async () => {
      standInChart();
      renderTab();
      const socket = await openSocket();
      const section = region("Merge timeline");
      expect(section).toHaveAttribute("data-state", "closed");
      expect(socket.subscribes().filter((frame) => frame.view.kind === "project-timeline")).toEqual(
        []
      );

      const opened = await openTimeline(socket);
      expect(opened.view).toEqual({
        kind: "project-timeline",
        project: "ACME",
        query: "limit=200",
        window: { preset: 28 },
      });
      expect(opened.resume).toBeUndefined();
      expect(section).toHaveAttribute("data-state", "subscribed");
      serve(socket, timelineSnapshot(opened.sub, timelineAnswer(timelineRows(0, 200), 1300)));
      expect(section).toHaveAttribute("data-state", "painted");
    },
  ],
  [
    "painted (timeline) | scrolled to the end | growing: same sub, limit + 200, a resume with the held revisions; rows kept on screen; only the lacking rows arrive, past 500 as below it",
    async () => {
      const chart = standInChart();
      const observers = installIntersectionObserver();
      spies.push({ mockRestore: observers.restore });
      renderTab();
      const socket = await openSocket();
      const opened = await openTimeline(socket);
      const snapshot = timelineSnapshot(opened.sub, timelineAnswer(timelineRows(0, 200), 1300));
      serve(socket, snapshot);
      const section = region("Merge timeline");
      expect(section).toHaveAttribute("data-state", "painted");

      act(() => observers.show(rowsEnd()));
      let held = snapshot.revs;
      let seq = snapshot.seq;
      // A window of 1,300 rows grows past 500 on the one view as it grew below it.
      for (const limit of [400, 600]) {
        const grown = await grownTo(socket, limit);
        expect(grown.sub).toBe(opened.sub);
        expect(grown.resume).toEqual({ revs: held, seq });
        expect(section).toHaveAttribute("data-state", "growing");
        expect(chart.drawn()).toBe(limit - 200);
        // Dispatch answers the rows the page lacked, and those alone.
        const growth = timelineGrowth(
          opened.sub,
          timelineRows(limit - 200, limit),
          limit,
          String(Number(seq) + 1)
        );
        serve(socket, growth);
        expect(chart.drawn()).toBe(limit);
        held = applyRevs(held, growth.revs);
        seq = growth.seq;
      }
      expect(socket.unsubscribes()).toEqual([]);
    },
  ],
  [
    "painted (timeline) | limit reaches total | painted: no further growth",
    async () => {
      const chart = standInChart();
      const observers = installIntersectionObserver();
      spies.push({ mockRestore: observers.restore });
      renderTab();
      const socket = await openSocket();
      const opened = await openTimeline(socket);
      serve(socket, timelineSnapshot(opened.sub, timelineAnswer(timelineRows(0, 200), 450)));
      act(() => observers.show(rowsEnd()));
      await grownTo(socket, 400);
      serve(socket, timelineGrowth(opened.sub, timelineRows(200, 400), 400, "2"));
      await grownTo(socket, 450);
      serve(socket, timelineGrowth(opened.sub, timelineRows(400, 450), 450, "3"));
      const section = region("Merge timeline");
      expect(section).toHaveAttribute("data-state", "painted");
      expect(chart.drawn()).toBe(450);

      act(() => observers.hide(rowsEnd()));
      act(() => observers.show(rowsEnd()));
      expect(section).toHaveAttribute("data-state", "painted");
      expect(
        socket
          .subscribes()
          .filter((frame) => frame.view.kind === "project-timeline")
          .map(limitOf)
      ).toEqual([200, 400, 450]);
    },
  ],
  [
    "painted | the brush set on the timeline | subscribed: the cards' views over the brushed days; the cards name the days",
    async () => {
      const user = userEvent.setup();
      standInChart();
      renderTab();
      const socket = await openSocket();
      for (const kind of ["delivery", "legion", "ci", "experiment"] as const) {
        await answerView(socket, kind);
      }
      expect(region("Target cards")).toHaveAttribute("data-state", "painted");
      const opened = await openTimeline(socket);
      serve(socket, timelineSnapshot(opened.sub, timelineAnswer(timelineRows(0, 20), 20)));

      await user.click(within(region("Merge timeline")).getByRole("button", { name: "Brush" }));
      const brushed = await waitFor(() => {
        const frames = heldViews(socket).filter(
          (frame) => frame.view.kind === "evals" && "from" in frame.view.window
        );
        expect(frames.map((frame) => queryOf(frame).get("kind")).sort()).toEqual([
          "delivery",
          "legion",
        ]);
        return frames;
      });
      for (const frame of brushed) expect(frame.view).toMatchObject({ window: BRUSHED_DAYS });
      expect(region("Target cards")).toHaveAttribute("data-state", "subscribed");
      // The other sections keep the header's window and what they drew.
      expect(region("Deploys and lead time")).toHaveAttribute("data-state", "painted");
      for (const card of region("Target cards").querySelectorAll("[data-card]")) {
        expect(card.querySelector("[data-card-days]")?.textContent).toBe(
          "brushed days 2026-11-02 to 2026-11-04"
        );
      }

      for (const frame of brushed) {
        const kind = queryOf(frame).get("kind") as EvalKind;
        serve(socket, snapshotFrame(frame.sub, ANSWERS[kind]));
      }
      expect(region("Target cards")).toHaveAttribute("data-state", "painted");
    },
  ],
  [
    "painted, an open panel | the evals view's delta carries a new definition.version | re-reading: the detail read again; then the new method (D11a)",
    async () => {
      const user = userEvent.setup();
      const deploys = (version: number): EvalListItem => {
        const item = charted(evalItem("deploy-frequency", "delivery"), "deploys", "deploys", {
          deploys: 3,
          per_day: 3,
        });
        return { ...item, definition: { ...item.definition, version } };
      };
      const { getEval } = renderTab();
      // Each detail read, held until the row answers it.
      const reads: ((detail: EvalDetailResponse) => void)[] = [];
      getEval.mockImplementation(() => {
        const read = Promise.withResolvers<EvalDetailResponse>();
        reads.push(read.resolve);
        return read.promise;
      });
      const socket = await openSocket();
      const sub = await answerView(socket, "delivery", answer([deploys(1)]));
      // The cards above answer too, so the section draws, and its chart's title opens the panel.
      await answerView(socket, "legion");
      await user.click(
        await within(region("Deploys and lead time")).findByRole("button", {
          name: "Deploy frequency",
        })
      );
      // The panel's code loads as it first opens (`EvalPanelDialog`).
      const panel = await screen.findByRole("dialog", { name: "deploy-frequency" });
      await waitFor(() => expect(reads).toHaveLength(1));
      act(() => reads[0]?.(detailOf("Deploys a day, as version 1 counts them.")));
      await waitFor(() =>
        expect(panel.querySelector("[data-method-text]")?.textContent).toBe(
          "Deploys a day, as version 1 counts them."
        )
      );

      // A register write rewrote the method: the delivery view's delta carries version 2.
      serve(socket, deltaFrame(sub, [deploys(2)]));
      await waitFor(() => expect(reads).toHaveLength(2));
      expect(
        within(panel)
          .getAllByRole("status")
          .map((line) => line.textContent)
      ).toContain("Reading the method…");
      act(() => reads[1]?.(detailOf("Deploys a day, as version 2 counts them.")));
      await waitFor(() =>
        expect(panel.querySelector("[data-method-text]")?.textContent).toBe(
          "Deploys a day, as version 2 counts them."
        )
      );
      // The open panel read it on the one view it had: no view was subscribed again.
      expect(screen.getByRole("dialog", { name: "deploy-frequency" })).toBe(panel);
      expect(heldViews(socket).filter((frame) => frame.sub === sub)).toHaveLength(1);
    },
  ],
  [
    'painted | a facet or the search set (header or timeline) | subscribed: the delivery view again with the facets; the cards and the Deploys and lead time section\'s five pull-request charts draw its narrowed values; the other delivery charts and the window-only cards show the "window and repository only" mark',
    async () => {
      const user = userEvent.setup();
      standInChart();
      renderTab();
      const socket = await openSocket();
      const plain = await answerView(socket, "delivery", deliveryAnswer(12));
      const others: string[] = [];
      for (const kind of ["legion", "ci", "experiment"] as const) {
        others.push(await answerView(socket, kind));
      }
      expectPullRequestEvals(12, null);
      expect(document.querySelector("[data-narrowing]")).toBeNull();

      // The timeline's search, once it holds still, narrows the delivery view.
      const opened = await openTimeline(socket);
      serve(socket, timelineSnapshot(opened.sub, timelineAnswer(timelineRows(0, 20), 20)));
      await user.type(
        within(region("Merge timeline")).getByLabelText("Search pull requests"),
        "fix"
      );
      const narrowed = await waitFor(() => {
        const frame = socket.subscribed("evals");
        expect(queryOf(frame).get("q")).toBe("fix");
        return frame;
      });
      expect(queryOf(narrowed).get("kind")).toBe("delivery");
      // Until it answers, the delivery view drawn stays, under the loading mark.
      expect(deliveryViews(socket, "q").plain.map((frame) => frame.sub)).toEqual([plain]);
      expectPullRequestEvals(12, LOADING);
      expectWindowOnly();

      serve(socket, snapshotFrame(narrowed.sub, deliveryAnswer(7, ["q"])));
      expectPullRequestEvals(7, ["narrowed", "narrowed by Search"]);
      expectWindowOnly();
      await waitFor(() => expect(socket.unsubscribes().map((frame) => frame.sub)).toContain(plain));
      // No view of another kind was subscribed again: no facet narrows it.
      expect(
        heldViews(socket)
          .map((frame) => frame.sub)
          .sort()
      ).toEqual([narrowed.sub, ...others].sort());
    },
  ],
  [
    "opened from an address with a facet | the unnarrowed snapshots land | painted: every section; the narrowed cards and the Deploys and lead time section's five pull-request charts show a loading mark over their unnarrowed values",
    async () => {
      const { narrowed, plain, socket } = await paintedWithAuthor();
      // The narrowed delivery view has not answered: both are held.
      expect(deliveryViews(socket, "author")).toEqual({ narrowed: [narrowed], plain: [plain] });
      expectPullRequestEvals(12, LOADING);
      expectWindowOnly();
    },
  ],
  [
    "painted, the narrowed cards and charts loading | the narrowed delivery view's snapshot | painted: those cards and charts draw the narrowed values and name the facets applied; the unnarrowed delivery view is unsubscribed",
    async () => {
      const { narrowed, plain, socket } = await paintedWithAuthor();
      serve(socket, snapshotFrame(narrowed.sub, deliveryAnswer(7, ["author"])));
      expectPullRequestEvals(7, ["narrowed", "narrowed by Author"]);
      expectWindowOnly();
      await waitFor(() =>
        expect(socket.unsubscribes().map((frame) => frame.sub)).toContain(plain.sub)
      );
      expect(deliveryViews(socket, "author")).toEqual({ narrowed: [narrowed], plain: [] });
      expect(
        [...document.querySelectorAll("[data-section]")].map((section) =>
          section.getAttribute("data-state")
        )
      ).toEqual(["painted", "painted", "painted", "painted", "closed", "painted"]);
    },
  ],
  [
    "subscribed (first paint) | the four evals views' snapshots | painted: no detail read and no items view for an eval whose declared_charts is 0; an eval with charts reads its detail after",
    async () => {
      const { getEval } = renderTab();
      const socket = await openSocket();
      const declared: EvalListItem = {
        ...evalItem("convergence", "experiment"),
        declared_charts: 1,
      };
      await answerView(
        socket,
        "experiment",
        answer([declared, evalItem("widget-size", "experiment")])
      );
      for (const kind of ["delivery", "legion"] as const) await answerView(socket, kind);
      // Three of the four views have landed: the first paint is not over, and no detail is read.
      expect(region("Logged")).toHaveAttribute("data-state", "subscribed");
      expect(getEval).not.toHaveBeenCalled();
      await answerView(socket, "ci");
      await waitFor(() => expect(region("Logged")).toHaveAttribute("data-drawn", "true"));
      expect(listed("Logged")).toEqual(["convergence", "widget-size"]);
      await waitFor(() => expect(getEval).toHaveBeenCalledTimes(1));
      expect(getEval.mock.calls.map(([, slug]) => slug)).toEqual(["convergence"]);
      // No items view of either eval of the Logged section: their rows are closed.
      expect(
        socket
          .subscribes()
          .filter((frame) => frame.view.kind === "items" && frame.view.slug !== "pr-ci")
      ).toEqual([]);
    },
  ],
  [
    "painted, a logged eval's box | its rows opened | subscribed: one rows view (source=readings, no repository); closing them unsubscribes it",
    async () => {
      const user = userEvent.setup();
      renderTab();
      const socket = await openSocket();
      for (const kind of ["delivery", "legion", "ci", "experiment"] as const) {
        await answerView(socket, kind);
      }
      const box = await waitFor(() =>
        within(region("Logged")).getByRole("article", { name: "widget-size" })
      );
      const held = () => {
        const dropped = new Set(socket.unsubscribes().map((frame) => frame.sub));
        return socket
          .subscribes()
          .filter(
            (frame) =>
              frame.view.kind === "items" &&
              frame.view.slug === "widget-size" &&
              !dropped.has(frame.sub)
          );
      };
      expect(held()).toEqual([]);
      const rows = within(box).getByRole("button", { name: "Rows" });
      await user.click(rows);
      const opened = await waitFor(() => {
        const views = held();
        expect(views).toHaveLength(1);
        return views[0];
      });
      const query = new URLSearchParams(opened?.view.kind === "items" ? opened.view.query : "");
      expect(query.getAll("source")).toEqual(["readings"]);
      expect(query.has("repo")).toBe(false);
      await user.click(rows);
      await waitFor(() => expect(held()).toEqual([]));
      expect(rows).toHaveAttribute("aria-expanded", "false");
    },
  ],
  [
    "painted, a declared eval | the evals view's delta carries a new definition.version | re-reading: the detail read again; then the new charts and answer (D11a)",
    async () => {
      const declared = (version: number, said: string): EvalListItem => {
        const item = evalItem("convergence", "experiment");
        return {
          ...item,
          declared_charts: 1,
          definition: { ...item.definition, answer: said, version },
        };
      };
      const detail = (version: number, chart: object, said: string): EvalDetailResponse => {
        const { definition, owner } = declared(version, said);
        return {
          ...detailOf(null),
          items: [{ charts: [chart], definition, owner, series: [], verdict: null }],
        };
      };
      /** Dispatch answers the eval's items view of `series` with its rows in `fixture`. */
      const serveItems = async (series: string, fixture: { items: unknown[] }) => {
        const frame = await waitFor(() => {
          const sent = socket
            .subscribes()
            .filter(
              (one) =>
                one.view.kind === "items" &&
                new URLSearchParams(one.view.query).get("series") === series
            )
            .at(-1);
          if (sent === undefined) throw new Error(`no items view of ${series} was subscribed`);
          return sent;
        });
        const rows = (fixture.items as EvalItemRow[]).filter((row) => row.cols?.series === series);
        const body: EvalItemsResponse = {
          compare: COMPARE,
          items: rows,
          limit: 200,
          min_n: null,
          offset: 0,
          total: rows.length,
          window: WINDOW,
        };
        serve(socket, snapshotFrame(frame.sub, body));
      };
      const { getEval } = renderTab();
      // Each detail read, held until the row answers it.
      const reads: ((detail: EvalDetailResponse) => void)[] = [];
      getEval.mockImplementation(() => {
        const read = Promise.withResolvers<EvalDetailResponse>();
        reads.push(read.resolve);
        return read.promise;
      });
      const socket = await openSocket();
      for (const kind of ["delivery", "legion", "ci"] as const) await answerView(socket, kind);
      const first = "Arm A converges in fewer tokens.";
      const sub = await answerView(socket, "experiment", answer([declared(1, first)]));
      await waitFor(() => expect(reads).toHaveLength(1));
      act(() =>
        reads[0]?.(
          detail(
            1,
            {
              group: "col",
              id: "tokens-over-time",
              kind: "xy",
              title: "Tokens to converge",
              y: { series: "tokens" },
            },
            first
          )
        )
      );
      await serveItems("tokens", xyReadings);
      const logged = region("Logged");
      await waitFor(() => within(logged).getByRole("figure", { name: "Tokens to converge" }));
      const eval_ = () => {
        const found = logged.querySelector('[data-declared="convergence"]');
        if (!(found instanceof HTMLElement)) throw new Error("no declared eval is drawn");
        return found;
      };
      expect(eval_().querySelector("[data-answer]")?.textContent).toBe(first);

      // A register write changed the charts and the answer: the view's delta carries version 2.
      const next = "Arm A converges sooner, and its latency spread narrows.";
      serve(socket, deltaFrame(sub, [declared(2, next)]));
      await waitFor(() => expect(reads).toHaveLength(2));
      expect(within(eval_()).getByRole("status").textContent).toBe("Reading the charts…");
      act(() =>
        reads[1]?.(
          detail(
            2,
            {
              group: "col",
              id: "latency-band",
              kind: "band",
              title: "Latency",
              y: { series: "latency" },
            },
            next
          )
        )
      );
      await serveItems("latency", bandReadings);
      const band = await waitFor(() => within(eval_()).getByRole("figure", { name: "Latency" }));
      expect(band).toHaveAttribute("data-chart-kind", "band");
      expect(within(eval_()).queryByRole("figure", { name: "Tokens to converge" })).toBeNull();
      expect(eval_().querySelector("[data-answer]")?.textContent).toBe(next);
      expect(within(eval_()).queryByRole("status")).toBeNull();
      // The one view it had: no view was subscribed again.
      expect(heldViews(socket).filter((frame) => frame.sub === sub)).toHaveLength(1);
    },
  ],
  [
    'subscribed | sources answer "delivery off" | hidden (delivery, CI)',
    async () => {
      const settings = Promise.withResolvers<ProjectDeliverySettings | null>();
      renderTab(DAEMON, "?window=28d", settings.promise);
      const socket = await openSocket();
      // Until the settings answer, the delivery and CI views open with the others and paint.
      const delivery = await answerView(socket, "delivery");
      const ci = await answerView(socket, "ci");
      await answerView(socket, "legion");
      expect(cardsDrawn()).toContain("deploy-frequency");

      act(() => settings.resolve(deliverySettings("ACME", { delivery: false })));
      await waitFor(() =>
        expect(sectionsDrawn()).toEqual(["cards", "legion", "timeline", "logged"])
      );
      // The delivery view held the delivery evals: the tab hides them from the settings alone.
      expect(cardsDrawn()).toEqual(["legion-work-time", "legion-rework"]);
      await waitFor(() =>
        expect(socket.unsubscribes().map((frame) => frame.sub)).toEqual(
          expect.arrayContaining([delivery, ci])
        )
      );
      expect(heldKinds(socket)).toEqual(["experiment", "legion"]);
      // The project has its settings, with delivery off: no "not set up" line.
      expect(document.querySelector("[data-missing-sources]")).toBeNull();
    },
  ],
  [
    'subscribed | sources answer "no settings row" | hidden (delivery, CI); the header\'s "Delivery: not set up" line with its link',
    async () => {
      renderTab(DAEMON, "?window=28d", null);
      const socket = await openSocket();
      const link = await screen.findByRole("link", { name: "Delivery: not set up" });
      expect(link).toHaveAttribute("href", "/projects/ACME/settings");
      expect(document.querySelectorAll("[data-missing-sources]")).toHaveLength(1);
      await waitFor(() =>
        expect(sectionsDrawn()).toEqual(["cards", "legion", "timeline", "logged"])
      );
      await waitFor(() => expect(heldKinds(socket)).toEqual(["experiment", "legion"]));
      await answerView(socket, "legion");
      expect(cardsDrawn()).toEqual(["legion-work-time", "legion-rework"]);
    },
  ],
  [
    "subscribed | the layout view's snapshot, before the evals view's | the section's box and the Legion cards from the layout; the section draws once the evals view lands",
    async () => {
      renderTab();
      const socket = await openSocket();
      await answerView(socket, "delivery");
      const list = answer([workTime(12)]);
      await answerLayout(socket, "legion", layoutAnswer(list, LEGION_CARDS));
      const legion = region("Legion measures");
      // The evals view has not answered: `data-state` is its own, and the section is not drawn.
      expect(legion).toHaveAttribute("data-state", "subscribed");
      expect(legion).toHaveAttribute("data-drawn", "false");
      expect(within(legion).queryByRole("status")).toBeNull();
      expect(listed("Legion measures")).toEqual([]);
      // The card of the Legion evals draws from the layout's `card`.
      const card = region("Target cards").querySelector('[data-card="legion-work-time"]');
      expect(drawnMedian(card ?? legion)).toContain("12");

      await answerView(socket, "legion", list);
      await waitFor(() => expect(legion).toHaveAttribute("data-state", "painted"));
      await waitFor(() => expect(legion).toHaveAttribute("data-drawn", "true"));
      expect(listed("Legion measures")).toEqual(["legion-work-time"]);
      expect(drawnMedian(legion)).toContain("12");
    },
  ],
  [
    "subscribed | the evals view's snapshot, before the layout view's | painted from the evals view; the layout view's snapshot moves no box",
    async () => {
      renderTab();
      const socket = await openSocket();
      await answerView(socket, "delivery");
      const list = answer([workTime(12)]);
      await answerView(socket, "legion", list);
      const legion = region("Legion measures");
      await waitFor(() => expect(legion).toHaveAttribute("data-state", "painted"));
      await answerLayout(socket, "legion", layoutAnswer(list, LEGION_CARDS));
      await waitFor(() => expect(legion).toHaveAttribute("data-drawn", "true"));
      expect(listed("Legion measures")).toEqual(["legion-work-time"]);
      expect(drawnMedian(legion)).toContain("12");
      const card = region("Target cards").querySelector('[data-card="legion-work-time"]');
      expect(drawnMedian(card ?? legion)).toContain("12");
    },
  ],
  [
    "subscribed | the layout view's snapshot and the evals view's, in either order | the Legion box has the one height whichever answered first or both",
    async () => {
      const [layoutAlone, layoutThenEvals] = await legionBoxAfter("layout");
      cleanup();
      // The second pass lays out and measures anew: the first one's stubs are taken back.
      for (const spy of spies.splice(0)) spy.mockRestore();
      sockets.sockets.splice(0);
      const [evalsAlone, evalsThenLayout] = await legionBoxAfter("evals");
      expect([layoutThenEvals, evalsAlone, evalsThenLayout]).toEqual([
        layoutAlone,
        layoutAlone,
        layoutAlone,
      ]);
    },
  ],
  [
    "subscribed | the layout views refused as a kind the server does not know | the socket stays, the held evals frames apply, and no section says the views are not served",
    async () => {
      bootWorkMayRun();
      holdBootWorkForTab();
      const { queryClient } = renderTab();
      holdTabFrames(queryClient, "ACME");
      try {
        const socket = await openSocket();
        // The Legion evals view's snapshot arrives first, and is kept.
        await answerView(socket, "legion", answer([workTime(12)]));
        expect(region("Legion measures")).toHaveAttribute("data-state", "subscribed");
        for (const kind of ["legion", "experiment"] as const) {
          const { sub } = await layoutSubscription(socket, kind);
          serve(
            socket,
            errorFrame(sub, "INVALID_FRAME", "view kind must be one of timeline, pipeline, evals")
          );
        }
        expect(socket.closedWith).toBeUndefined();
        expect(sockets.sockets).toHaveLength(1);
        // The held kind is released, and its section paints from the evals view as it did before.
        await waitFor(() =>
          expect(region("Legion measures")).toHaveAttribute("data-state", "painted")
        );
        expect(document.querySelector("[data-unserved]")).toBeNull();
        expect(cardsDrawn()).toContain("legion-work-time");
      } finally {
        act(() => bootWorkMayRun());
      }
    },
  ],
  [
    "subscribed | the Legion evals view's snapshot and a delta, before the first screen has painted | the drawn number is the server's answer after the delta",
    async () => {
      placeSections({
        cards: 0,
        ci: 1000,
        deploys: 1400,
        legion: 400,
        logged: 2200,
        timeline: 1800,
      });
      spies.push({ mockRestore: installTextLayout(COLUMN_WIDTH, { column: false }) });
      bootWorkMayRun();
      holdBootWorkForTab();
      const { queryClient } = renderTab();
      holdTabFrames(queryClient, "ACME");
      try {
        const socket = await openSocket();
        const before = answer([workTime(12)]);
        // The layout views answer first, as Dispatch sends the small frame before the large one.
        await answerLayout(socket, "legion", layoutAnswer(before, LEGION_CARDS));
        await answerLayout(socket, "experiment", layoutAnswer(ANSWERS.experiment));
        // The Legion evals view's snapshot and a delta that moves the median arrive before the
        // first screen has painted, and are kept: the card draws the layout's number.
        const { sub } = await subscription(socket, "legion");
        serve(socket, snapshotFrame(sub, before));
        serve(socket, deltaFrame(sub, [workTime(15)]));
        const card = () => region("Target cards").querySelector('[data-card="legion-work-time"]');
        expect(drawnMedian(card() ?? document.body)).toContain("12");
        expect(region("Legion measures")).toHaveAttribute("data-drawn", "false");

        // The rest of the first screen answers, the first screen paints, and the frames kept are
        // applied in order: every number drawn is the server's answer after the delta.
        await answerCharted(socket, ["delivery", "ci", "experiment"]);
        await answerJobLists(socket);
        await waitFor(() =>
          expect(region("Legion measures")).toHaveAttribute("data-drawn", "true")
        );
        expect(drawnMedian(region("Legion measures"))).toContain("15");
        expect(drawnMedian(card() ?? document.body)).toContain("15");
      } finally {
        act(() => bootWorkMayRun());
      }
    },
  ],
];

bunTest.each(stateRows)("%s", async (_row, run) => {
  try {
    await run();
  } finally {
    cleanup();
  }
});

// Spec R5, R19: with no daemon, every source is missing whether the project has no settings row,
// has delivery off, or has saved no deploy source (Dispatch saves delivery on only with one). The
// tab names both settings on one line and keeps the Logged section's view of the experiments open,
// and the section draws under that line once its view holds an eval. A logged eval of kind
// `legion` is the Legion view's, which the tab does not open, so it shows nowhere.
const everySourceMissingRows: [string, ProjectDeliverySettings | null][] = [
  ["no settings row", null],
  ["delivery off", deliverySettings("ACME", { delivery: false })],
  ["no deploy source", deliverySettings("ACME", { delivery: false, sources: [] })],
];

bunTest.each(everySourceMissingRows)(
  "with no daemon and %s, one line names both settings with links; an experiment draws in Logged under it, a legion eval nowhere",
  async (_row, settings) => {
    try {
      const { queryClient } = renderTab(null, "?window=28d", settings);
      const socket = await openSocket();
      const line = await waitFor(() => {
        const found = document.querySelector<HTMLElement>("[data-missing-sources]");
        expect(found?.textContent).toBe(
          "Nothing to show yet: set this project's Legion daemon or its delivery settings."
        );
        return found as HTMLElement;
      });
      expect(document.querySelectorAll("[data-missing-sources]")).toHaveLength(1);
      expect(within(line).getByRole("link", { name: "Legion daemon" })).toHaveAttribute(
        "href",
        "/settings"
      );
      expect(within(line).getByRole("link", { name: "delivery settings" })).toHaveAttribute(
        "href",
        "/projects/ACME/settings"
      );
      expect(screen.queryByRole("link", { name: "Delivery: not set up" })).toBeNull();
      // The Logged section's view of the experiments stays open, and no other evals view: a
      // logged eval of kind legion, which only the Legion view answers, shows nowhere.
      await waitFor(() => expect(heldKinds(socket)).toEqual(["experiment"]));
      expect(sectionsDrawn()).toEqual([]);

      // The view answers no eval: still no section.
      // Dispatch sends the layout view's frame first, and the evals view's after it.
      await answerLayout(socket, "experiment", layoutAnswer(answer([])));
      const sub = await answerView(socket, "experiment", answer([]));
      // The first load ends with the snapshot, as a page's does before any later frame lands.
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      expect(sectionsDrawn()).toEqual([]);

      // An experiment is logged: the Logged section draws it, under the line, once its code has
      // loaded, which the tab loads only once the section has mounted (`LaterSection`).
      serve(socket, deltaFrame(sub, [evalItem("widget-size", "experiment")]));
      await waitFor(() => expect(sectionsDrawn()).toEqual(["logged"]));
      await waitFor(() => expect(listed("Logged")).toEqual(["widget-size"]));
      expect(
        line.compareDocumentPosition(region("Logged")) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
      expect(heldKinds(socket)).toEqual(["experiment"]);
    } finally {
      cleanup();
    }
  }
);

// A page of this tree that a server of the release before serves, whose live hub
// knows no view kind of the tab's, is refused each of the tab's views as a frame the server
// cannot read (the hub's INVALID_FRAME for an unknown `view.kind`). The page closes its socket at
// the first refusal, so the refusals after it never reach it. Each section then says that the
// server does not serve the tab's views yet, in place of its loading line or its error, the merge
// timeline too once opened, and the rest of the tab works.
test("a server that refuses the tab's view kinds: each section says it does not serve the tab's views yet", async () => {
  const user = userEvent.setup();
  renderTab();
  const socket = await openSocket();
  await waitFor(() =>
    expect(heldKinds(socket)).toEqual(["ci", "delivery", "experiment", "legion"])
  );
  const refusal = "view.kind must be timeline, measures, pipeline, legion or legion_issue";
  for (const frame of socket.subscribes()) {
    serve(socket, errorFrame(frame.sub, "INVALID_FRAME", refusal));
  }
  const unserved = (name: string) => region(name).querySelector("[data-unserved]")?.textContent;
  const sectionNames = ["Target cards", "Legion measures", "CI health", "Deploys and lead time"];
  await waitFor(() => {
    for (const name of [...sectionNames, "Logged"]) {
      expect(unserved(name)).toBe(`${name}: the server does not serve the Evals tab's views yet.`);
    }
  });
  for (const name of [...sectionNames, "Logged"]) {
    expect(within(region(name)).queryByRole("alert")).toBeNull();
    expect(within(region(name)).queryByText(`${name}: loading…`)).toBeNull();
  }
  expect(sectionsDrawn()).toEqual(["cards", "legion", "ci", "deploys", "timeline", "logged"]);

  // The rest of the tab works: the merge timeline opens, and says so too.
  await user.click(screen.getByRole("button", { name: "Show the merge timeline" }));
  await waitFor(() =>
    expect(unserved("Merge timeline")).toBe(
      "Merge timeline: the server does not serve the Evals tab's views yet."
    )
  );
});

/** What an older server refuses a view kind it does not know with (`INVALID_FRAME`). */
const OLDER_SERVER_REFUSAL =
  "view.kind must be timeline, measures, pipeline, legion or legion_issue";

/** Every section but the merge timeline (which says so once opened), the target cards first, says
 *  the server does not serve the tab's views, in place of its loading line or its error. The
 *  tab tells its first screen painted two animation frames after it has drawn it
 *  (`firstScreenDrawn`), which ends a hold of the boot work that a later row takes
 *  (`holdBootWorkForTab`) if it lands in that row, so the frames pass here. */
async function expectEverySectionUnserved(): Promise<void> {
  const names = ["Target cards", "Legion measures", "CI health", "Deploys and lead time", "Logged"];
  await waitFor(() => {
    for (const name of names) {
      expect(region(name).querySelector("[data-unserved]")?.textContent).toBe(
        `${name}: the server does not serve the Evals tab's views yet.`
      );
    }
  });
  for (const name of names) {
    expect(within(region(name)).queryByRole("alert")).toBeNull();
    expect(within(region(name)).queryByText(`${name}: loading…`)).toBeNull();
  }
  await afterFrameAndTasks();
}

// The page's own queries ask a view the server refused twice more (`queryRetry`: INVALID_FRAME is
// no definitive outcome), and the page closes its socket at a refusal of a view it cannot do
// without, so a socket carries one view's refusal. A view's query holds that refusal as its error
// only after its third, each on a socket of its own after a longer backoff: until then it is the
// reason of the attempt that failed (`failureReason`). The tab says the server does not serve its
// views from the first refusal, not the third.
test("a server that refuses the first view the page sends, which the page asks again and whose socket it closes: each section says it does not serve the tab's views at once", async () => {
  renderTab(DAEMON, "?window=28d", deliverySettings("ACME"), appQueryClient());
  const socket = await openSocket();
  await waitFor(() =>
    expect(heldKinds(socket)).toEqual(["ci", "delivery", "experiment", "legion"])
  );
  const first = socket.subscribes()[0];
  if (first === undefined) throw new Error("the page sent no subscription");
  serve(socket, errorFrame(first.sub, "INVALID_FRAME", OLDER_SERVER_REFUSAL));
  // The page let the socket go at that refusal, so no other subscription is answered.
  expect(socket.closedWith).toBeDefined();
  await expectEverySectionUnserved();
});

// The layout view is one the page can do without, so its refusal leaves the socket open
// (`optionalView`): here the connection is lost after it, and no evals view answers or is
// refused. A server that serves no evals view serves no layout view either, so the tab says it
// does not serve its views while none of the others has answered.
test("a server that refuses the layout view the page sends, and the socket is lost before any other view answers: each section says it does not serve the tab's views", async () => {
  renderTab();
  const socket = await openSocket();
  await waitFor(() =>
    expect(heldKinds(socket)).toEqual(["ci", "delivery", "experiment", "legion"])
  );
  const { sub } = await layoutSubscription(socket, "legion");
  serve(socket, errorFrame(sub, "INVALID_FRAME", OLDER_SERVER_REFUSAL));
  expect(socket.closedWith).toBeUndefined();
  act(() => socket.drop());
  await expectEverySectionUnserved();
});

test('a live section with no data reads "no data", not 0', async () => {
  renderTab();
  const socket = await openSocket();
  // The delivery view holds deploy-frequency with no series, and no deployment-rework-rate.
  await answerView(socket, "delivery");
  for (const slug of ["deploy-frequency", "deployment-rework-rate"]) {
    const card = region("Target cards").querySelector<HTMLElement>(`[data-card="${slug}"]`);
    if (card === null) throw new Error(`no ${slug} card`);
    expect(within(card).getAllByText("no data").length).toBeGreaterThan(0);
    expect(within(card).queryByText(/^0/)).toBeNull();
  }
});

// Plan D2: the header's freshness line is SourceFreshness fed by the delivery evals view's
// `delivery_freshness`, which Dispatch answers null for a project with no deploy source.
test("the header's freshness line is the delivery view's delivery_freshness, and none while it is null", async () => {
  renderTab();
  const socket = await openSocket();
  await answerView(socket, "legion");
  await waitFor(() => expect(screen.getByTestId("evals-days")).toBeTruthy());
  const sub = await answerView(socket, "delivery");
  await waitFor(() => expect(cardsDrawn()).toContain("deploy-frequency"));
  expect(screen.queryByRole("region", { name: "Source freshness" })).toBeNull();

  serve(socket, {
    ...deltaFrame(sub, []),
    set: {
      delivery_freshness: {
        last_error: "acme/deploys: rate limited",
        last_event_at: "2026-11-23T10:00:00Z",
        last_reconcile_at: "2026-11-23T10:00:00Z",
        unfetchable_count: 2,
      },
    },
  });
  const line = await screen.findByRole("region", { name: "Source freshness" });
  const prs = line.querySelector<HTMLElement>('[data-source="prs"]');
  expect(prs).toHaveAttribute("data-red", "true");
  expect(prs?.textContent).toContain("acme/deploys: rate limited");
  expect(line.querySelector('[data-source="unfetchable"]')?.textContent).toBe(
    "2 pull requests can no longer be fetched from GitHub"
  );
});

test("the four views open at once, with the header's daemon read view and the Legion daemon and delivery settings reads in parallel", async () => {
  const { getLegionDaemon, getProjectDeliverySettings } = renderTab(
    "pending",
    "?window=28d",
    "pending"
  );
  const socket = await openSocket();
  await waitFor(() =>
    expect(
      heldViews(socket)
        .map((frame) => queryOf(frame).get("kind"))
        .sort()
    ).toEqual(["ci", "delivery", "experiment", "legion"])
  );
  expect(getLegionDaemon).toHaveBeenCalledWith("ACME");
  expect(getProjectDeliverySettings).toHaveBeenCalledWith("ACME");
  for (const frame of heldViews(socket)) {
    expect(frame.view).toMatchObject({ kind: "evals", project: "ACME", window: { preset: 28 } });
    expect(queryOf(frame).get("limit")).toBe("200");
    expect(queryOf(frame).has("offset")).toBe(false);
  }
  // The header's read of the project's daemon is a first-paint view too (plan D23): it opens with
  // the four, before the daemon read answers.
  expect(
    socket
      .subscribes()
      .filter((frame) => frame.view.kind === "legion-read")
      .map((frame) => frame.view)
  ).toEqual([{ kind: "legion-read", project: "ACME" }]);
  // Nothing has answered: every section that reads a view says so, and the timeline is closed.
  expect(
    [...document.querySelectorAll("[data-section]")].map((section) =>
      section.getAttribute("data-state")
    )
  ).toEqual(["subscribed", "subscribed", "subscribed", "subscribed", "closed", "subscribed"]);
});

test("a view whose total exceeds 200 subscribes the next offset as a second view of the same section", async () => {
  renderTab();
  const socket = await openSocket();
  await answerView(
    socket,
    "ci",
    answer([evalItem("pr-ci", "ci"), evalItem("staging-e2e", "ci")], 250)
  );
  const second = await subscription(socket, "ci", 200);
  expect(queryOf(second).get("limit")).toBe("200");
  serve(socket, snapshotFrame(second.sub, answer([evalItem("production-deploy", "ci")], 250, 200)));
  // The section draws its evals once its job lists have answered.
  await answerJobLists(socket);
  await waitFor(() =>
    expect(listed("CI health")).toEqual(["pr-ci", "staging-e2e", "production-deploy"])
  );
  // 250 evals are two pages: no third view.
  expect(socket.subscribes().filter((frame) => queryOf(frame).get("offset") === "400")).toEqual([]);
});

test("the tab lists no issues", async () => {
  const { listIssues } = renderTab();
  const socket = await openSocket();
  for (const kind of ["delivery", "legion", "ci", "experiment"] as const) {
    await answerView(socket, kind);
  }
  await waitFor(() =>
    expect(
      [...document.querySelectorAll("[data-section]")].map((section) =>
        section.getAttribute("data-state")
      )
    ).toEqual(["painted", "painted", "painted", "painted", "closed", "painted"])
  );
  expect(document.querySelector("[data-issue-row]")).toBeNull();
  expect(screen.queryByRole("table", { name: /issue/i })).toBeNull();
  expect(listIssues).not.toHaveBeenCalled();
});

/** `item` with one listed primary series `name` in `unit`, whose first window day holds
 *  `statistics`, as do the window's figures: an eval each section draws a chart of. */
function charted(
  item: EvalListItem,
  name: string,
  unit: string,
  statistics: Record<string, number>
): EvalListItem {
  return {
    ...item,
    series: [
      {
        agg: "quantile",
        change: null,
        compare: null,
        compare_days: [],
        created_at: "2026-10-01T00:00:00Z",
        data_since: "2026-09-01",
        days: [{ day: WINDOW.from.slice(0, 10), statistics }],
        eval_id: item.id,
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
        window: statistics,
      },
    ],
  };
}

test("in Table mode the tab holds no [data-issue-row]", async () => {
  const user = userEvent.setup();
  renderTab();
  const socket = await openSocket();
  const timing = { median: 12, n: 4, p90: 20 };
  await answerView(
    socket,
    "delivery",
    answer([
      charted(evalItem("deploy-frequency", "delivery"), "deploys", "deploys", {
        deploys: 3,
        per_day: 3,
      }),
      charted(evalItem("merge-to-production", "delivery"), "minutes", "minutes", timing),
    ])
  );
  await answerView(
    socket,
    "legion",
    answer([charted(evalItem("legion-work-time", "legion"), "hours", "hours", timing)])
  );
  await answerView(
    socket,
    "ci",
    answer([charted(evalItem("pr-ci", "ci"), "minutes", "minutes", timing)])
  );
  await answerView(socket, "experiment");
  const toggles = await waitFor(() => {
    const found = screen.getAllByRole("button", { name: "Table" });
    expect(found.length).toBeGreaterThan(0);
    return found;
  });
  for (const toggle of toggles) await user.click(toggle);
  expect(document.querySelectorAll("figure table")).toHaveLength(toggles.length);
  expect(document.querySelector("[data-issue-row]")).toBeNull();
  expect(document.querySelectorAll("table [data-row]").length).toBeGreaterThan(0);
});

// INFRA-979's ruling (A) on where the first paint ends
// (dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0): a section with any part
// in the first screen draws its charts at once; every other one shows its header and a box of its
// drawn size, and draws its charts in the page's idle time, in the order of the page, or as it is
// scrolled into view; and nothing in a box moves when it draws (`sectionDraw.tsx`).

/** How wide the tab's column lies, as each section does (`placeSections`). */
const COLUMN_WIDTH = 1000;

/** Where each section lies, from the viewport's top (happy-dom's is 768 px tall), as the page
 *  would lay it out: every element the stub does not name lies nowhere. */
function placeSections(tops: Readonly<Record<string, number>>): void {
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    // The tab's column, as wide as its sections.
    if (this.hasAttribute("data-evals-column")) return new DOMRect(0, 0, COLUMN_WIDTH, 0);
    const top = tops[this.getAttribute("data-section") ?? ""];
    return top === undefined ? new DOMRect() : new DOMRect(0, top, COLUMN_WIDTH, 300);
  });
  spies.push(spy);
}

/** Holds every idle callback the page asks for, for the row to run one at a time. */
function holdIdleCallbacks(): { run: () => void; held: () => number } {
  const held: IdleRequestCallback[] = [];
  const page = globalThis as { requestIdleCallback?: unknown; cancelIdleCallback?: unknown };
  page.requestIdleCallback = (run: IdleRequestCallback) => held.push(run);
  page.cancelIdleCallback = () => undefined;
  spies.push({
    mockRestore: () => {
      page.requestIdleCallback = undefined;
      page.cancelIdleCallback = undefined;
    },
  });
  return {
    held: () => held.length,
    run: () => act(() => held.shift()?.({ didTimeout: false, timeRemaining: () => 50 })),
  };
}

/** The four views, each with an eval its section draws a chart of. */
async function answerCharted(socket: FakeLiveSocket, kinds: readonly EvalKind[]): Promise<void> {
  const timing = { median: 12, n: 4, p90: 20, success_rate: 0.5 };
  const bodies: Record<EvalKind, EvalListResponse> = {
    ci: answer([charted(evalItem("pr-ci", "ci"), "minutes", "minutes", timing)]),
    delivery: answer([
      charted(evalItem("deploy-frequency", "delivery"), "deploys", "deploys", {
        deploys: 3,
        per_day: 3,
      }),
    ]),
    experiment: ANSWERS.experiment,
    legion: answer([charted(evalItem("legion-work-time", "legion"), "hours", "hours", timing)]),
  };
  for (const kind of kinds) await answerView(socket, kind, bodies[kind]);
}

/** Whether every chart of a section draws its marks, or some do not. */
function charts(section: Element): "drawn" | "some" {
  const all = [...section.querySelectorAll("svg")];
  if (all.length === 0) throw new Error("the section draws no chart");
  return all.every((chart) => chart.childElementCount > 0) ? "drawn" : "some";
}

test("a section below the first screen shows its box at its drawn size, then draws its charts in the page's idle time in page order; one in it draws at once, once its code is in", async () => {
  placeSections({ cards: 0, ci: 1000, deploys: 1400, legion: 400, logged: 2200, timeline: 1800 });
  // Each box's words measured on a canvas, and each section's read through the same one.
  spies.push({ mockRestore: installTextLayout(COLUMN_WIDTH, { column: false }) });
  const idle = holdIdleCallbacks();
  renderTab();
  const socket = await openSocket();
  await answerCharted(socket, ["delivery", "legion", "ci", "experiment"]);
  await answerJobLists(socket);
  const ci = region("CI health");
  await waitFor(() => expect(marked("dispatch:evals-section-box:ci")).toBe(1));

  // The first screen: the cards draw their charts at once, and the Legion measures as soon as
  // their code is in.
  await waitFor(() => expect(region("Legion measures")).toHaveAttribute("data-drawn", "true"));
  for (const name of ["Target cards", "Legion measures"]) {
    expect(region(name)).toHaveAttribute("data-drawn", "true");
    expect(charts(region(name))).toBe("drawn");
  }
  expect(marked("dispatch:evals-section:cards")).toBe(1);
  expect(marked("dispatch:evals-section:legion")).toBe(1);
  // Below it, the CI section's box: its header over one element of its drawn height, and no
  // chart or job list drawn yet.
  expect(ci).toHaveAttribute("data-state", "painted");
  expect(ci).toHaveAttribute("data-drawn", "false");
  expect(ci.querySelectorAll("[data-section-box]")).toHaveLength(1);
  expect(ci.querySelectorAll("svg, h3, [data-job-list]")).toHaveLength(0);
  expect(marked("dispatch:evals-section:ci")).toBe(0);
  const box = sectionHeight(ci, COLUMN_WIDTH);
  const deploys = region("Deploys and lead time");
  expect(deploys).toHaveAttribute("data-drawn", "false");

  // The page's idle time draws one section a callback, in the order of the page, each into its
  // box at its size.
  await waitFor(() => expect(idle.held()).toBe(1));
  idle.run();
  expect(ci).toHaveAttribute("data-drawn", "true");
  expect(charts(ci)).toBe("drawn");
  expect(ci.querySelectorAll("[data-job-list]")).toHaveLength(2);
  expect(marked("dispatch:evals-section:ci")).toBe(1);
  expect(sectionHeight(ci, COLUMN_WIDTH)).toBe(box);
  expect(deploys).toHaveAttribute("data-drawn", "false");
  const deploysBox = sectionHeight(deploys, COLUMN_WIDTH);
  idle.run();
  expect(deploys).toHaveAttribute("data-drawn", "true");
  expect(charts(deploys)).toBe("drawn");
  expect(sectionHeight(deploys, COLUMN_WIDTH)).toBe(deploysBox);
  const loggedBox = sectionHeight(region("Logged"), COLUMN_WIDTH);
  idle.run();
  expect(region("Logged")).toHaveAttribute("data-drawn", "true");
  expect(sectionHeight(region("Logged"), COLUMN_WIDTH)).toBe(loggedBox);
  expect(idle.held()).toBe(0);
});

test("a section lies in the first screen only once the sections above it have answered, and one scrolled into view draws as it comes", async () => {
  placeSections({ cards: 0, ci: 500, deploys: 1400, legion: 300, logged: 2200, timeline: 1800 });
  const idle = holdIdleCallbacks();
  const screens = installIntersectionObserver();
  spies.push({ mockRestore: screens.restore });
  renderTab();
  const socket = await openSocket();
  await answerCharted(socket, ["legion", "ci", "experiment"]);
  await answerJobLists(socket);
  const ci = region("CI health");
  await waitFor(() => expect(marked("dispatch:evals-section-box:ci")).toBe(1));
  // The cards above are still out, so where the CI section will lie is not known: it waits,
  // and the page's idle time waits for every section to answer.
  expect(ci).toHaveAttribute("data-drawn", "false");
  expect(idle.held()).toBe(0);

  // The cards answer: the CI section lies in the first screen and draws at once.
  await answerCharted(socket, ["delivery"]);
  await waitFor(() => expect(ci).toHaveAttribute("data-drawn", "true"));
  expect(charts(ci)).toBe("drawn");
  const deploys = region("Deploys and lead time");
  expect(deploys).toHaveAttribute("data-drawn", "false");

  // The reader scrolls the deploys into view before the idle time reaches them.
  act(() => screens.show(deploys));
  expect(deploys).toHaveAttribute("data-drawn", "true");
  expect(charts(deploys)).toBe("drawn");
  expect(region("Logged")).toHaveAttribute("data-drawn", "false");
});

test("a view that never answers keeps no section from drawing: a second after the first box, the page's idle time draws the waiting ones", async () => {
  placeSections({ cards: 0, ci: 1000, deploys: 1400, legion: 400, logged: 2200, timeline: 1800 });
  const idle = holdIdleCallbacks();
  renderTab();
  const socket = await openSocket();
  // The CI view never answers, so the sections below it never learn where they stay.
  await answerCharted(socket, ["delivery", "legion", "experiment"]);
  const deploys = region("Deploys and lead time");
  await waitFor(() => expect(marked("dispatch:evals-section-box:deploys")).toBe(1));
  expect(region("CI health")).toHaveAttribute("data-state", "subscribed");
  expect(deploys).toHaveAttribute("data-drawn", "false");
  expect(idle.held()).toBe(0);

  await waitFor(() => expect(idle.held()).toBe(1));
  idle.run();
  expect(deploys).toHaveAttribute("data-drawn", "true");
  expect(charts(deploys)).toBe("drawn");
});

test("the page's boot work, held for the tab, runs once every section has drawn, not before", async () => {
  placeSections({ cards: 0, ci: 1000, deploys: 1400, legion: 400, logged: 2200, timeline: 1800 });
  const idle = holdIdleCallbacks();
  renderTab();
  const socket = await openSocket();
  await answerCharted(socket, ["delivery", "legion", "ci", "experiment"]);
  await answerJobLists(socket);
  await waitFor(() => expect(region("Legion measures")).toHaveAttribute("data-drawn", "true"));
  await waitFor(() => expect(idle.held()).toBe(1));

  // The page held its boot work on the tab's address (main.tsx), and asked for it.
  holdBootWorkForTab();
  const ran: string[] = [];
  deferBootWork(() => ran.push("boot"));
  // A timer set after the work's own fires after it: once it has, the work found the hold.
  let after = false;
  setTimeout(() => {
    after = true;
  }, 0);
  await waitFor(() => expect(after).toBe(true));
  expect(ran).toEqual([]);
  await waitFor(() => expect(region("CI health")).toHaveAttribute("data-drawn", "false"));
  // Each section below the first screen draws in an idle callback; the work waits for the last.
  idle.run();
  idle.run();
  expect(region("Deploys and lead time")).toHaveAttribute("data-drawn", "true");
  expect(region("Logged")).toHaveAttribute("data-drawn", "false");
  await Promise.resolve();
  expect(ran).toEqual([]);
  idle.run();
  expect(region("Logged")).toHaveAttribute("data-drawn", "true");
  await waitFor(() => expect(ran).toEqual(["boot"]));
});

/** Where the sections lie, by the top of each: the Legion measures inside the viewport, and every
 *  other section but the cards below it. */
const LEGION_IN_VIEW = {
  cards: 0,
  ci: 1000,
  deploys: 1400,
  legion: 400,
  logged: 2200,
  timeline: 1800,
};
/** Where they lie with every section but the cards below the viewport. */
const ALL_BELOW_VIEW = {
  cards: 0,
  ci: 1400,
  deploys: 1800,
  legion: 1000,
  logged: 2600,
  timeline: 2200,
};

/** The state a row about when the tab asks for its later sections' code starts from: the sections
 *  lie at `tops`, the page has not loaded that code, and `loads` counts the tab's asks for it. */
function startWithoutLaterCode(tops: Readonly<Record<string, number>>): {
  idle: { held: () => number; run: () => void };
  loads: { mock: { calls: unknown[] } };
} {
  placeSections(tops);
  spies.push({ mockRestore: installTextLayout(COLUMN_WIDTH, { column: false }) });
  const idle = holdIdleCallbacks();
  laterSections.forgetLaterSections();
  const loads = spyOn(laterSections, "loadLaterSections");
  spies.push(loads);
  return { idle, loads };
}

test("held as the page starts, a section below the viewport asks for its code only once the shell's later work goes, and draws once it is in", async () => {
  const { idle, loads } = startWithoutLaterCode(ALL_BELOW_VIEW);
  bootWorkMayRun();
  // A holder of the shell's later work that the tab's own first screen does not let go of.
  holdBootWork("test");
  renderTab();
  try {
    const socket = await openSocket();
    await answerCharted(socket, ["delivery", "legion", "ci", "experiment"]);
    await answerJobLists(socket);
    await waitFor(() => expect(marked("dispatch:evals-section-box:ci")).toBe(1));
    // Every section shows its box, and none has asked for its code.
    expect(loads.mock.calls).toHaveLength(0);
    expect(region("Legion measures")).toHaveAttribute("data-drawn", "false");

    act(() => firstScreenPainted("test"));
    await waitFor(() => expect(loads.mock.calls.length).toBeGreaterThan(0));
    // Once its code is in, the page's idle time draws it into its box.
    await waitFor(() => expect(idle.held()).toBe(1));
    idle.run();
    expect(region("Legion measures")).toHaveAttribute("data-drawn", "true");
    expect(charts(region("Legion measures"))).toBe("drawn");
  } finally {
    act(() => releaseBootWork("test"));
  }
});

test("held as the page starts, a section in the viewport asks for its code as it shows its box, and the sections below it wait for the shell's later work", async () => {
  const { loads } = startWithoutLaterCode(LEGION_IN_VIEW);
  bootWorkMayRun();
  holdBootWork("test");
  renderTab();
  try {
    const socket = await openSocket();
    await answerCharted(socket, ["delivery", "legion", "ci", "experiment"]);
    await answerJobLists(socket);
    await waitFor(() => expect(marked("dispatch:evals-section-box:ci")).toBe(1));
    // The Legion measures lie in the viewport: its charts draw in the first paint, so only its
    // section has asked for its code, though the shell's later work is held.
    expect(loads.mock.calls).toHaveLength(1);
    await waitFor(() => expect(region("Legion measures")).toHaveAttribute("data-drawn", "true"));
    expect(charts(region("Legion measures"))).toBe("drawn");
    expect(region("CI health")).toHaveAttribute("data-drawn", "false");
    expect(loads.mock.calls).toHaveLength(1);

    // The shell's later work goes: the sections below the viewport ask for theirs.
    act(() => firstScreenPainted("test"));
    await waitFor(() => expect(loads.mock.calls).toHaveLength(4));
  } finally {
    act(() => releaseBootWork("test"));
  }
});

test("held for the tab as the page starts, the tab's sections draw once its first screen has painted", async () => {
  const { loads } = startWithoutLaterCode(LEGION_IN_VIEW);
  bootWorkMayRun();
  holdBootWorkForTab();
  renderTab();
  try {
    const socket = await openSocket();
    await answerCharted(socket, ["delivery", "legion", "ci", "experiment"]);
    await answerJobLists(socket);
    await waitFor(() => expect(region("Legion measures")).toHaveAttribute("data-drawn", "true"));
    expect(loads.mock.calls.length).toBeGreaterThan(0);
  } finally {
    act(() => bootWorkMayRun());
  }
});

test("with no hold the tab asks for its later sections' code as its sections first mount", async () => {
  const { loads } = startWithoutLaterCode(LEGION_IN_VIEW);
  bootWorkMayRun();
  renderTab();
  const socket = await openSocket();
  await answerCharted(socket, ["delivery", "legion", "ci", "experiment"]);
  await answerJobLists(socket);
  await waitFor(() => expect(loads.mock.calls.length).toBeGreaterThan(0));
  await waitFor(() => expect(region("Legion measures")).toHaveAttribute("data-drawn", "true"));
});
