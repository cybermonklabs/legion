// What the Evals tab's section tests read: evals as the list read and the evals view answer them,
// pages of an eval's rows as the items route answers them, and the page's live socket, its frames
// and its parts as those tests find them.
import { expect, spyOn } from "bun:test";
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
import { holdBootWorkForTab } from "../features/evals/firstPaint";
import type { BoxLayout } from "../features/evals/sectionSizes";
import {
  collapsed,
  countLines,
  type FlexAlign,
  type FlexItem,
  fixedItem,
  floorUnit,
  layoutUnit,
  minContentWidth,
  rowItem,
  snappedWidth,
  TEXT_CLASSES,
  type TextFont,
  type TextKind,
  textLayout,
  wrapRow,
} from "../features/evals/textLayout";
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

/** `item` as a logged eval: one an agent or a job writes readings of. */
export function logged(item: EvalListItem): EvalListItem {
  return { ...item, definition: { ...item.definition, source: "logged" } };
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

/** Holds the page's boot work for the tab, as the page does on the tab's address (`main.tsx`),
 *  with the timer that would end the hold BOOT_WORK_HOLD_MS on never run: only the tab ends the
 *  wait the row reads, its first screen painted (`firstScreenDrawn`) or every section drawn
 *  (`bootWorkMayRun`), however slowly the row runs. A row that holds it with
 *  `holdBootWorkForTab` reads what the timer leaves once its body takes longer than that. */
export function holdBootWorkForTabUncapped(): void {
  const timers = spyOn(window, "setTimeout").mockImplementation(
    (() => 0) as unknown as typeof window.setTimeout
  );
  try {
    holdBootWorkForTab();
  } finally {
    timers.mockRestore();
  }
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
    const sent = socket.subscribes().find((subscribe) => queryOf(subscribe).get("kind") === kind);
    if (sent === undefined) throw new Error(`no ${kind} view was subscribed`);
    return sent;
  });
  act(() => socket.receive(snapshotFrame(frame.sub, evalsAnswer(items))));
}

/** Dispatch answers both of the CI section's job lists `socket` holds, each the newest subscribe of
 *  its sort, with no job. The CI section shows its box, and so draws, only once both have
 *  answered (`useHoldBox`, `features/evals/sectionBoxes.tsx`'s `CiBox`). */
export async function answerJobLists(socket: FakeLiveSocket): Promise<void> {
  for (const sort of ["median", "failures"]) {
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
    act(() => socket.receive(snapshotFrame(frame.sub, itemsPage([], 0, 0, 5))));
  }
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

// ---------------------------------------------------------------------------------------------
// The tab's layout as a browser would answer it: the unit DOM has no layout, no canvas and no
// style sheet, so a row of the section boxes' (dispatch://INFRA-2918, the architect's (c)) stubs
// the three reads the tab makes of them (`installTextLayout`), and reads a drawn section's height
// off its markup through the same stub (`sectionHeight`).

/** The family the stubbed computed style sets every face in. */
const FAMILY = "Inter, sans-serif";

/** How wide the stubbed canvas draws each character of a face `size` px at `weight`: one advance
 *  a character, wider for a heavier face. */
export function advance(size: number, weight: number): number {
  return size * (weight >= 600 ? 0.6 : weight >= 500 ? 0.55 : 0.5);
}

/** A face's ascent and descent as the stubbed canvas's font box gives them. */
function metricsOf(size: number): { ascent: number; descent: number } {
  return { ascent: Math.round(size * 0.9), descent: Math.round(size * 0.25) };
}

/** How wide the stubbed canvas draws `text` in a face of `size` and `weight`: `advance` a
 *  character. */
function drawnWidth(text: string, size: number, weight: number): number {
  return [...text].length * advance(size, weight);
}

/** The root's font size the stubbed page is laid out at, in px. */
const REM = 16;

/** The text size classes the tab's parts carry, in rem (or px), each with the line height it sets
 *  as a multiple of its size, as Tailwind's theme defines them; one that sets none
 *  (`text-[11px]`) keeps the multiple it inherits. */
const SIZES: Readonly<
  Record<string, { readonly rem?: number; readonly px?: number; readonly leading?: number }>
> = {
  "text-[11px]": { px: 11 },
  "text-[15px]": { px: 15 },
  "text-lg": { leading: 1.75 / 1.125, rem: 1.125 },
  "text-sm": { leading: 1.25 / 0.875, rem: 0.875 },
  "text-xs": { leading: 1 / 0.75, rem: 0.75 },
};

/** The weights the tab's parts' classes set. */
const WEIGHTS: Readonly<Record<string, number>> = { "font-medium": 500, "font-semibold": 600 };

/** One element's face as its classes and its ancestors' set it. */
interface Face {
  readonly size: number;
  readonly weight: number;
  readonly lineHeight: number;
  /** Its baseline below the top of one of its lines. */
  readonly above: number;
}

/** The face `element` sets its words in: its text size, its weight and its line height's multiple
 *  each the nearest class's on it or an ancestor, else the root's 1rem, 400 and 1.5. */
function faceOf(element: Element): Face {
  let size: number | undefined;
  let weight: number | undefined;
  let leading: number | undefined;
  for (let at: Element | null = element; at !== null; at = at.parentElement) {
    for (const name of at.classList) {
      const sized = SIZES[name];
      if (sized !== undefined) {
        size ??= sized.px ?? (sized.rem ?? 1) * REM;
        if (sized.leading !== undefined) leading ??= sized.leading;
      }
      weight ??= WEIGHTS[name];
    }
  }
  const px = size ?? REM;
  const lineHeight = layoutUnit(px * (leading ?? 1.5));
  const { ascent, descent } = metricsOf(px);
  return {
    above: ascent + Math.floor((lineHeight - ascent - descent) / 2),
    lineHeight,
    size: px,
    weight: weight ?? 400,
  };
}

/** What the stubbed canvas's font string, as the tab sets it from a computed style, says. */
function fontOf(font: string): { size: number; weight: number } {
  const [, weight, size] = /^\S+ (\d+) ([\d.]+)px/.exec(font) ?? [];
  return { size: Number(size ?? 16), weight: Number(weight ?? 400) };
}

/**
 * Answers the reads the tab's section boxes make of the page's layout, as a browser laid out at
 * one rem of 16 px would: the tab's column `width` px wide (where `column`), a canvas whose words
 * are `advance` a character with `metricsOf`'s font box, and each element's computed face as its
 * classes set it (`faceOf`). The function it returns takes the stubs back.
 */
export function installTextLayout(width: number, { column = true } = {}): () => void {
  const canvas = spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation((() => {
    let font = "";
    return {
      get font() {
        return font;
      },
      set font(value: string) {
        font = value;
      },
      letterSpacing: "0px",
      measureText: (text: string) => {
        const { size, weight } = fontOf(font);
        const { ascent, descent } = metricsOf(size);
        return {
          fontBoundingBoxAscent: ascent,
          fontBoundingBoxDescent: descent,
          width: drawnWidth(text, size, weight),
        };
      },
    };
  }) as unknown as HTMLCanvasElement["getContext"]);
  const computed = window.getComputedStyle.bind(window);
  const style = spyOn(window, "getComputedStyle").mockImplementation((element, pseudo) => {
    const real = computed(element, pseudo);
    const face = faceOf(element);
    const named: Record<string, string> =
      element === document.documentElement
        ? { fontSize: `${REM}px` }
        : {
            fontFamily: FAMILY,
            fontSize: `${face.size}px`,
            fontStyle: "normal",
            fontWeight: String(face.weight),
            letterSpacing: "normal",
            lineHeight: `${face.lineHeight}px`,
          };
    return new Proxy(real, {
      get: (target, key) => {
        if (typeof key === "string" && key in named) return named[key];
        const value: unknown = Reflect.get(target, key);
        return typeof value === "function" ? value.bind(target) : value;
      },
    });
  });
  const box = column
    ? spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
        this: Element
      ) {
        return new DOMRect(0, 0, this.hasAttribute("data-evals-column") ? width : 0, 0);
      })
    : undefined;
  return () => {
    canvas.mockRestore();
    style.mockRestore();
    box?.mockRestore();
  };
}

/** What a section's box is laid out at in a column `width` px wide (`sectionSizes.ts`), as the
 *  tab reads it through `installTextLayout`'s stubs: each face as its classes set it
 *  (`faceOf`), its words measured on the stubbed canvas, and, where `floor`, the style sheet's
 *  floor on its controls below 1280px (`styles.css`). For a row of the size functions alone. */
export function boxLayout(width: number, { floor = false } = {}): BoxLayout {
  const fonts = Object.fromEntries(
    (Object.entries(TEXT_CLASSES) as [TextKind, string][]).map(([kind, classes]) => {
      const probe = document.createElement("span");
      probe.className = classes;
      const face = faceOf(probe);
      const font: TextFont = {
        above: face.above,
        font: `normal ${face.weight} ${face.size}px ${FAMILY}`,
        letterSpacing: "normal",
        lineHeight: face.lineHeight,
      };
      return [kind, font];
    })
  ) as Record<TextKind, TextFont>;
  const measure = (font: TextFont, text: string) => {
    const { size, weight } = fontOf(font.font);
    return drawnWidth(text, size, weight);
  };
  const controls = floor
    ? { buttonFlex: true, buttonMinHeight: 44, buttonMinWidth: 44, checkLabelMinHeight: 44 }
    : { buttonFlex: false, buttonMinHeight: 0, buttonMinWidth: 0, checkLabelMinHeight: 0 };
  return { controls, rem: REM, text: textLayout(fonts, measure), width };
}

/** A part of a drawn section, read off its markup: how wide it is at the most and at the least,
 *  and how it lays out at a width. */
type Part = FlexItem;

/** A length a part's style or class names (`12px`, `2.25rem`), in px. */
function lengthOf(value: string): number {
  return value.endsWith("rem") ? Number.parseFloat(value) * REM : Number.parseFloat(value);
}

/** The length a spacing class (`gap-1`, `px-2.5`, `h-7`, `w-px`) of `prefix` sets, in px; null for
 *  none. */
function spacing(classes: DOMTokenList, prefix: string): number | null {
  for (const name of classes) {
    if (!name.startsWith(`${prefix}-`)) continue;
    const step = name.slice(prefix.length + 1);
    if (step === "px") return 1;
    const steps = Number(step);
    if (Number.isFinite(steps)) return steps * 0.25 * REM;
  }
  return null;
}

/** The gaps a flex row's classes set: across its lines and between its lines. */
function gapsOf(classes: DOMTokenList): { x: number; y: number } {
  const both = spacing(classes, "gap") ?? 0;
  return { x: spacing(classes, "gap-x") ?? both, y: spacing(classes, "gap-y") ?? both };
}

/** How a flex row's classes align its items across a line. */
function alignOf(classes: DOMTokenList): FlexAlign {
  if (classes.contains("items-baseline")) return "baseline";
  return classes.contains("items-center") ? "center" : "stretch";
}

/** A run of words in `face`, measured on the stubbed canvas, as a part. */
function wordsPart(face: Face, text: string): Part {
  const width = (words: string) => drawnWidth(words, face.size, face.weight);
  return {
    at: (room) => ({ above: face.above, height: countLines(width, text, room) * face.lineHeight }),
    max: snappedWidth(width(collapsed(text))),
    min: () => minContentWidth(width, text),
  };
}

/** A block's inline content: its words in its own face, or the one button it holds on the
 *  block's line, whose strut is the block's own face, aligned with it by the button's first
 *  line's baseline (a button is laid out as a flex container). */
function inlinePart(element: Element): Part {
  const face = faceOf(element);
  const button = element.querySelector(":scope > button");
  if (button === null || button.textContent !== element.textContent) {
    return wordsPart(face, element.textContent ?? "");
  }
  const inner = faceOf(button);
  const words = wordsPart(inner, button.textContent ?? "");
  return {
    ...words,
    at: (room) => {
      const { height } = words.at(room);
      if (height === 0) return { above: 0, height: 0 };
      const above = Math.max(face.above, inner.above);
      return {
        above,
        height: above + Math.max(face.lineHeight - face.above, height - inner.above),
      };
    },
  };
}

/** The parts a flex row lays out of `element`'s children: each element, and each run of words
 *  between them (an anonymous item in the row's face). */
function itemsOf(element: Element): Part[] {
  return [...element.childNodes].flatMap((node) => {
    if (node instanceof Element) return [partOf(node)];
    const text = node.textContent ?? "";
    return text.trim() === "" ? [] : [wordsPart(faceOf(element), text)];
  });
}

/** What `element` lays out inside its padding and border, as its classes say. */
function contentOf(element: Element): Part {
  const classes = element.classList;
  const children = [...element.children];
  const tag = element.tagName.toLowerCase();
  if (tag === "svg" || tag === "input") {
    const side = tag === "input" ? 13 : 0;
    return fixedItem(spacing(classes, "w") ?? side, spacing(classes, "h") ?? side);
  }
  if (classes.contains("@container")) return partOf(children[0] ?? element);
  if (classes.contains("grid") && classes.contains("@min-[42rem]:grid-cols-2")) {
    const gap = spacing(classes, "gap") ?? 0;
    const tiles = children.map((child) => partOf(child));
    return {
      at: (width) => {
        const columns = width >= 42 * REM ? 2 : 1;
        const tile = columns === 2 ? floorUnit((width - gap) / 2) : width;
        const rows: number[] = [];
        for (let at = 0; at < tiles.length; at += columns) {
          rows.push(Math.max(...tiles.slice(at, at + columns).map((one) => one.at(tile).height)));
        }
        return { above: 0, height: stacked(rows, gap) };
      },
      max: 0,
      min: () => 0,
    };
  }
  if (classes.contains("grid-cols-[8rem_minmax(0,1fr)_4rem]")) {
    const [label, bar, value] = children.map((child) => partOf(child));
    return fixedItem(
      0,
      Math.max(
        label?.at(8 * REM).height ?? 0,
        bar?.at(0).height ?? 0,
        value?.at(4 * REM).height ?? 0
      )
    );
  }
  if (classes.contains("flex") && classes.contains("flex-col")) {
    const gap = spacing(classes, "gap") ?? 0;
    const parts = children.map((child) => partOf(child));
    return {
      at: (width) => ({
        above: 0,
        height: stacked(
          parts.map((part) => part.at(width).height),
          gap
        ),
      }),
      max: Math.max(0, ...parts.map((part) => part.max)),
      min: () => Math.max(0, ...parts.map((part) => part.min())),
    };
  }
  if (classes.contains("flex") && classes.contains("flex-wrap")) {
    const items = itemsOf(element);
    const { x, y } = gapsOf(classes);
    return {
      at: (width) => wrapRow(items, width, { align: alignOf(classes), gapX: x, gapY: y }),
      max: stacked(
        items.map((item) => item.max),
        x
      ),
      min: () => Math.max(0, ...items.map((item) => item.min())),
    };
  }
  if (classes.contains("flex")) {
    return rowItem(itemsOf(element), gapsOf(classes).x, alignOf(classes));
  }
  return inlinePart(element);
}

/** `element` as a part of the section it is in: its content inside its padding and border, as
 *  tall as its own style or its height class says where either says. */
function partOf(element: Element): Part {
  const classes = element.classList;
  const stated = (element as HTMLElement).style?.height ?? "";
  const inline = 2 * (spacing(classes, "px") ?? 0);
  const block = 2 * (spacing(classes, "py") ?? 0);
  const border = classes.contains("border") ? 2 : 0;
  const tag = element.tagName.toLowerCase();
  const fixed = tag === "svg" || tag === "input" ? null : spacing(classes, "h");
  const wide = tag === "svg" ? null : spacing(classes, "w");
  if (stated !== "") return fixedItem(wide ?? 0, lengthOf(stated));
  const content = contentOf(element);
  const max = wide ?? content.max + inline + border;
  return {
    at: (width) => {
      const laid = content.at(width - inline - border);
      const height = fixed ?? laid.height + block + border;
      return { above: laid.above + block / 2 + border / 2, height };
    },
    max,
    min: () => wide ?? content.min() + inline + border,
  };
}

/** `parts` one under another `gap` apart. */
function stacked(parts: readonly number[], gap: number): number {
  return parts.reduce((sum, part) => sum + part, 0) + gap * Math.max(0, parts.length - 1);
}

/**
 * The height of what section `root` holds under its heading, `width` px wide: its box's while it
 * shows one (`features/evals/sectionBoxes.tsx`, one element whose style states its height), else
 * its parts' as a browser lays them out, read off their markup (`partOf`): each column's parts its
 * gap apart inside its padding and border, each grid of boxes by its rows, each row of words that
 * wraps as Chromium wraps a flex row, and each part's words on the lines the stubbed canvas
 * measures them to (`installTextLayout`), in the face its classes set, `gap-2` apart as a section
 * lays its parts out. A section's box and its drawing are one height where these read alike.
 */
export function sectionHeight(root: Element, width: number): number {
  return stacked(
    [...root.children]
      .filter((part) => part.tagName.toLowerCase() !== "h2")
      .map((part) => partOf(part).at(width).height),
    0.5 * REM
  );
}
