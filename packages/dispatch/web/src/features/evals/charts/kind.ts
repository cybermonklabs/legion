// What every kind of declared chart is (dispatch://INFRA-2918/artifact/plan-md, D4, D10): the
// items views its spec reads, a pure model function from the spec and those readings to the model
// `EvalChart` draws, and the renderer that draws that model; with the readers of a spec's fields,
// the texts every kind draws around its chart, and the colour each group of a chart takes. Pure.

import type { EvalDetailResponse } from "../../../api/types";
import {
  chartGroup,
  chartGroupOther,
  chartNotStartedGrey,
  chartState,
  chartStateAttentionText,
  chartStateContextText,
  chartStateNotStartedText,
  chartStatePartialText,
  chartStateProvedText,
} from "../../../theme/classes";
import type { ChartModel, ChartRenderer, EvalRange } from "../chart-model";
import type { DeclaredReading } from "./readings";

/** One declared chart as its eval's detail answers it: an element of `charts`, which the register
 *  write validated (`internal/dispatch/evals/charts`) before it stored it. */
export type DeclaredSpec = Readonly<Record<string, unknown>>;

/** What a kind's model draws from: the eval it is of (its slug), the header's window and compare
 *  range as the items views answered them, the readings those views hold, oldest first, and the
 *  present in epoch milliseconds, which a step line holds its newest value to where its range ends
 *  after it (absent: to the range's end). */
export interface DeclaredInput {
  readonly slug: string;
  readonly window: EvalRange;
  readonly compare: EvalRange | null;
  readonly readings: readonly DeclaredReading[];
  readonly now?: number;
  /** The instants the items views read each range over, [from, to): the window and the compare
   *  range answer the whole UTC days those instants touch, while the items read takes a custom
   *  range's own ends, and a preset's days ending at the present. A step line starts and ends each
   *  range at these (plan D21); absent, or with no compare range, at the whole days. */
  readonly itemsRanges?: {
    readonly window: Instants;
    readonly compare: Instants | null;
  };
}

/** A span of time named by its first instant and the instant after its last, as ISO strings. */
export interface Instants {
  readonly from: string;
  readonly to: string;
}

/** One items view a chart reads: the readings of one series, or of one row kind. */
export interface ChartRead {
  readonly series?: string;
  readonly rowKind?: string;
}

/**
 * A kind of declared chart, as `chartKinds` (registry.ts) holds it:
 * - `reads`: the items views its spec reads, each opened once however many charts name it;
 * - `model`: the chart's model (D4) from its spec and the readings of those views, each value with
 *   its label, state and note, in the order it draws, and with the compare range's readings as D10
 *   says the kind draws them;
 * - `renderer`: draws that model, and names every value it draws as the table does
 *   (`data-chart`, `data-series`, `data-statistic`, `data-x`, `data-range`, `data-value`), so the
 *   table holds every number the graph draws.
 */
export interface ChartKind {
  readonly reads: (spec: DeclaredSpec) => readonly ChartRead[];
  readonly model: (spec: DeclaredSpec, input: DeclaredInput) => ChartModel;
  readonly renderer: ChartRenderer;
}

/** A spec field that is an object, else an empty one. */
export function specObject(value: unknown): DeclaredSpec {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as DeclaredSpec)
    : {};
}

/** The charts an eval's newest version declares, as its detail read answers them (plan D10): none
 *  until the detail has answered, or where the eval declares none. */
export function declaredCharts(detail: EvalDetailResponse | undefined): readonly DeclaredSpec[] {
  const charts = detail?.items?.[0]?.charts;
  return Array.isArray(charts) ? charts.map(specObject) : [];
}

/** A spec field that is text, else null. */
export function specText(value: unknown): string | null {
  return typeof value === "string" ? value : null;
}

/** A spec field that is a finite number, else null. */
export function specNumber(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

/** A spec field that is a list, else an empty one. */
export function specList(value: unknown): readonly unknown[] {
  return Array.isArray(value) ? value : [];
}

/** A spec field that is one line of text or a list of them, as its lines. */
export function specLines(value: unknown): string[] {
  return (typeof value === "string" ? [value] : specList(value)).flatMap((line) =>
    typeof line === "string" && line !== "" ? [line] : []
  );
}

/** `seen`, a chart's rows in the order they came, with those a spec's `order` names first, in its
 *  order. */
export function orderFirst(order: unknown, seen: readonly string[]): string[] {
  const held = new Set(seen);
  const named = new Set(
    specList(order).filter((row): row is string => typeof row === "string" && held.has(row))
  );
  return [...named, ...seen.filter((row) => !named.has(row))];
}

/** The name of a declared chart in the page (`data-chart`): its eval's slug and its own id, which
 *  is unique in the eval. */
export function declaredChartName(slug: string, spec: DeclaredSpec): string {
  return `${slug}/${specText(spec.id) ?? ""}`;
}

/** The title of a declared chart: its own, else its id. */
export function declaredChartTitle(spec: DeclaredSpec): string {
  return specText(spec.title) ?? specText(spec.id) ?? "";
}

/** The words every kind draws around its chart: a heading above its title, the lines under its
 *  title, its footnote under its plot, its side note (beside a half-width plot, else under the
 *  footnote) and its note, and whether it takes half the row. */
export interface ChartTexts {
  readonly heading: string | null;
  readonly subtitle: readonly string[];
  readonly footnote: readonly string[];
  readonly sideNote: readonly string[];
  readonly note: string | null;
  readonly half: boolean;
}

export function chartTexts(spec: DeclaredSpec): ChartTexts {
  const note = specText(spec.note);
  return {
    footnote: specLines(spec.footnote),
    half: spec.width === "half",
    heading: specText(spec.heading),
    note: note === null || note === "" ? null : note,
    sideNote: specLines(spec.side_note),
    subtitle: specLines(spec.subtitle),
  };
}

/** The five states a group, a rule or an annotation of a chart may name. */
const MARK_STATES = ["proved", "partial", "attention", "context", "not-started"] as const;
export type MarkState = (typeof MARK_STATES)[number];

/** A spec field that names one of the five states, else null. */
export function markState(value: unknown): MarkState | null {
  return MARK_STATES.find((state) => state === value) ?? null;
}

/** One entry of a chart's `value_states`: the state a value takes from `from` up (the first entry
 *  has none: it covers every value below the second's), and the words its key gives it. */
export interface ValueStateEntry {
  readonly state: MarkState;
  readonly label: string;
  readonly from: number | null;
}

/** A `value_states` field's entries that name a state, as they are listed, each with its label
 *  ("" where it names none). */
export function valueStateEntries(value: unknown): ValueStateEntry[] {
  return specList(value).flatMap((item): ValueStateEntry[] => {
    const entry = specObject(item);
    const state = markState(entry.state);
    return state === null
      ? []
      : [{ from: specNumber(entry.from), label: specText(entry.label) ?? "", state }];
  });
}

/** The entry `value` takes: the last whose `from` is at or below it, else the first. */
export function entryOf(
  entries: readonly ValueStateEntry[],
  value: number
): ValueStateEntry | null {
  let held = entries[0] ?? null;
  for (const entry of entries.slice(1)) {
    if (entry.from !== null && entry.from <= value) held = entry;
  }
  return held;
}

/** A group's colour: its place among the chart's groups (the palette's first ten, then "other"),
 *  a state, or "overall", the near black of the median over every run. */
export type Tone = number | MarkState | "other" | "overall";

/** How many groups take a hue of their own; a group past them draws as "other". */
export const PALETTE_SIZE = chartGroup.length;

/**
 * Each of `names`, the groups of a chart in the order of their first readings, with its colour
 * and in the order it draws: the groups `order` names first, in its order, then the rest as they
 * came. A group's place is its place in `order`, whether or not the chart draws the groups before
 * it, so charts that declare one order draw each group in one colour; `states` gives a group its
 * state's colour, and `highlight` draws its group in the palette's first colour and every other
 * in grey.
 */
export function groupTones(
  spec: DeclaredSpec,
  names: readonly string[]
): { readonly name: string; readonly tone: Tone }[] {
  const order = specList(spec.order).filter((name): name is string => typeof name === "string");
  const states = specObject(spec.states);
  const highlight = specText(spec.highlight);
  // Each name's first index in `order`, and each other name's first index among the names
  // `order` leaves out, duplicates counted, as `indexOf` over those lists gives them.
  const ordered = new Map<string, number>();
  order.forEach((name, index) => {
    if (!ordered.has(name)) ordered.set(name, index);
  });
  const unnamed = new Map<string, number>();
  let left = 0;
  for (const name of names) {
    if (ordered.has(name)) continue;
    if (!unnamed.has(name)) unnamed.set(name, left);
    left += 1;
  }
  const placed = names.map((name) => ({
    name,
    place: ordered.get(name) ?? order.length + (unnamed.get(name) ?? 0),
  }));
  return placed
    .sort((a, b) => a.place - b.place)
    .map(({ name, place }) => {
      const state = markState(states[name]);
      if (state !== null) return { name, tone: state };
      if (highlight !== null) return { name, tone: name === highlight ? 0 : "other" };
      return { name, tone: place < PALETTE_SIZE ? place : "other" };
    });
}

/** The classes a mark of `tone` draws with: its stroke, fill, faint band fill and key swatch; a
 *  not-started outline grey where the chart sets `not_started_outline: "grey"`. */
export function toneClasses(
  tone: Tone,
  notStartedGrey: boolean
): {
  readonly stroke: string;
  readonly fill: string;
  readonly band: string;
  readonly swatch: string;
} {
  if (typeof tone === "number") return chartGroup[tone] ?? chartGroupOther;
  if (tone === "other") return chartGroupOther;
  if (tone === "not-started" && notStartedGrey) {
    return { ...chartState["not-started"], stroke: chartNotStartedGrey };
  }
  return chartState[tone];
}

/** The colour of the text that states a mark's state (a grid's cell, a lane's end text, a
 *  number's tile), as the eval platform colours the text rather than drawing a swatch beside it. */
export const STATE_TEXT: Readonly<Record<MarkState, string>> = {
  attention: chartStateAttentionText,
  context: chartStateContextText,
  "not-started": chartStateNotStartedText,
  partial: chartStatePartialText,
  proved: chartStateProvedText,
};
