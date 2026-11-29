// What the Evals tab's section tests read: evals as the list read and the evals view answer them,
// pages of an eval's rows as the items route answers them, and the page's live socket, its frames
// and its parts as those tests find them.
import { expect } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import type { EvalKind } from "../api/queries";
import type {
  DeliveryLiveDelta,
  EvalItemRow,
  EvalItemsResponse,
  EvalListItem,
  EvalListResponse,
  LiveSubscribe,
} from "../api/types";
import type { EvalRange, EvalSeriesValues } from "../features/evals/chart-model";
import type { EvalsViewState } from "../features/evals/useEvalsViews";
import { type FakeLiveSocket, type FakeLiveSockets, snapshotFrame } from "./live-socket-harness";

/** Three whole UTC days, long past, so no day of them is partial. */
export const WINDOW: EvalRange = {
  days: 3,
  from: "2026-11-01T00:00:00Z",
  to: "2026-11-04T00:00:00Z",
};
/** The three days before `WINDOW`. */
export const COMPARE: EvalRange = {
  days: 3,
  from: "2026-10-29T00:00:00Z",
  to: "2026-11-01T00:00:00Z",
};

/** A listed series as the list read answers it: its input began before the window, and it holds
 *  no day row of the window unless `overrides` gives one. */
export function evalSeries(
  name: string,
  unit: string,
  overrides: Partial<EvalSeriesValues> = {}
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
    is_primary: false,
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

/** The computed eval `slug` of `kind` at `version`, holding `series`. */
export function evalItem(
  slug: string,
  kind: EvalKind,
  series: EvalSeriesValues[],
  version = 1
): EvalListItem {
  const written = { id: "alice", kind: "user" } as const;
  return {
    declared_charts: 0,
    definition: {
      answer: "",
      created_at: "2026-10-01T00:00:00Z",
      decision: "",
      direction: "lower_better",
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
      target: null,
      target_inclusive: false,
      target_judges: [],
      unit: series[0]?.unit ?? "count",
      version,
      written_by: written,
      written_via: "seed",
    },
    id: `ACME/${slug}`,
    owner: { person: "alice", role: "", written_by: written },
    series,
    verdict: null,
  };
}

/** An evals view's answer over `window` and `compare`, holding `items`. */
export function evalsAnswer(
  items: EvalListItem[],
  window: EvalRange = WINDOW,
  compare: EvalRange | null = COMPARE
): EvalListResponse {
  return {
    compare,
    delivery_freshness: null,
    freshness: { refresher_age_seconds: null, rows_updated_at: null },
    items,
    limit: 200,
    offset: 0,
    total: items.length,
    window,
  };
}

/** A painted view of `kind` that answered `items`. */
export function evalsView(
  kind: EvalKind,
  items: EvalListItem[],
  compare: EvalRange | null = COMPARE
): EvalsViewState {
  return {
    answer: evalsAnswer(items, WINDOW, compare),
    items,
    kind,
    retry: () => undefined,
    status: "painted",
  };
}

/** One row of an eval's rows, keyed `key`, of kind `kind`, holding `cols`. */
export function itemRow(key: string, kind: string, cols: Record<string, unknown>): EvalItemRow {
  return {
    cols,
    href: kind === "issue" ? `/issues/${key}` : "",
    links: [],
    measured_at: "2026-11-02T10:00:00Z",
    range: "window",
    row_key: key,
    row_kind: kind,
    source: "test",
  };
}

/** One page of an eval's rows, `rows` of `total` from `offset` on, over `WINDOW`, ranked by no
 *  floor (`min_n`, which only pr-ci's slowest jobs name). */
export function itemsPage(
  rows: EvalItemRow[],
  total = rows.length,
  offset = 0,
  limit = 200
): EvalItemsResponse {
  return { compare: null, items: rows, limit, min_n: null, offset, total, window: WINDOW };
}

/** One value a chart's graph draws, as the DOM names it. */
export interface DrawnValue {
  readonly series: string | null;
  readonly statistic: string | null;
  readonly range: string | null;
  readonly x: string | null;
  readonly value: string | null;
}

/** Every value the graphs under `root` draw: a node of one value names it with `data-x` and
 *  `data-value`, and the group of a range of a per-day chart, whose days one path draws, names
 *  its values with `data-xs` and `data-values`, one place for each value
 *  (`features/delivery/Sparkbars.tsx`'s `valueList`). */
export function drawnValues(root: Element): DrawnValue[] {
  return [...root.querySelectorAll("[data-value], [data-values]")].flatMap((element) => {
    const named = (x: string | null, value: string | null): DrawnValue => ({
      range: element.getAttribute("data-range"),
      series: element.getAttribute("data-series"),
      statistic: element.getAttribute("data-statistic"),
      value,
      x,
    });
    if (element.hasAttribute("data-value"))
      return [named(element.getAttribute("data-x"), element.getAttribute("data-value"))];
    const places = (element.getAttribute("data-xs") ?? "").split(" ");
    const values = (element.getAttribute("data-values") ?? "").split(" ").filter(Boolean);
    return values.map((value, index) => named(places[index] ?? null, value));
  });
}

/** Every node of one value under `root` (`data-value`), as one line of its series, statistic,
 *  place, range and value: how a declared chart's test reads what its graph draws. */
export function drawnValueStrings(root: Element): string[] {
  return [...root.querySelectorAll("[data-value]")].map((element) =>
    ["data-series", "data-statistic", "data-x", "data-range", "data-value"]
      .map((name) => element.getAttribute(name))
      .join(" ")
  );
}

/** The page's live socket, once it has opened one, as Dispatch accepts it. */
export async function openLiveSocket(sockets: FakeLiveSockets): Promise<FakeLiveSocket> {
  await waitFor(() => expect(sockets.sockets.length).toBeGreaterThan(0));
  const socket = sockets.latest();
  act(() => socket.open());
  return socket;
}

/** Dispatch answers the tab's evals view of `kind` with `items`. */
export async function answerView(
  socket: FakeLiveSocket,
  kind: EvalKind,
  items: EvalListItem[]
): Promise<void> {
  const frame = await waitFor(() => {
    const sent = socket
      .subscribes()
      .find(
        (subscribe) =>
          subscribe.view.kind === "evals" &&
          new URLSearchParams(subscribe.view.query).get("kind") === kind
      );
    if (sent === undefined) throw new Error(`no ${kind} view was subscribed`);
    return sent;
  });
  act(() => socket.receive(snapshotFrame(frame.sub, evalsAnswer(items))));
}

/** A delta of the evals view `sub` that changes `item`. */
export function deltaOf(sub: string, item: EvalListItem): DeliveryLiveDelta {
  return {
    changed_at: null,
    counts: {},
    items: { items: { remove: [], upsert: [item] } },
    maps: {},
    revs: { items: { items: { [item.id]: "00000000000000bb" } } },
    seq: "2",
    set: {},
    sub,
    type: "delta",
  };
}

/** The query of an evals view's subscribe frame. */
export function queryOf(frame: LiveSubscribe): URLSearchParams {
  return new URLSearchParams(frame.view.kind === "evals" ? frame.view.query : "");
}

/** The page's region (a section) named `name`. */
export function region(name: string): HTMLElement {
  return screen.getByRole("region", { name });
}

/** The page's chart box (an article) titled `title`. */
export function chart(title: string): HTMLElement {
  return screen.getByRole("article", { name: title });
}

/** How many performance marks named `name` the document holds. */
export function marked(name: string): number {
  return performance.getEntriesByName(name, "mark").length;
}

/**
 * What `root` lays out, as markup: each element's tag, its classes, its inline style and its
 * text, which set its size, and no other attribute, which sets none. A chart's marks are left
 * out, since its frame (`svg`) is sized by its classes; so is what an element of an inline
 * height holds, which that height sizes; and a wrapper that lays out no box of its own
 * (`contents`) stands as its children. A section's box and its drawing lay out alike where this
 * reads alike (`features/evals/sectionBoxes.tsx`).
 */
export function laidOut(root: Element): string {
  const copy = root.cloneNode(true) as Element;
  const strip = (element: Element): void => {
    for (const name of element.getAttributeNames()) {
      if (name !== "class" && name !== "style") element.removeAttribute(name);
    }
    if (element.tagName.toLowerCase() === "svg" || (element as HTMLElement).style?.height) {
      element.replaceChildren();
      return;
    }
    for (const child of [...element.children]) strip(child);
    if (element !== copy && element.getAttribute("class") === "contents") {
      element.replaceWith(...element.childNodes);
    }
  };
  strip(copy);
  return copy.outerHTML;
}
