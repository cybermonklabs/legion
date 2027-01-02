import type {
  Comparison,
  GradeNumbers,
  HourNumbers,
  Measure,
  Parts,
  Selection,
} from "@legion/contracts/dispatch-api-v2";

import { GROUPS, type Group, type Split, zeros } from "./experiment-figures";
import { joinParts, type Line, type Segment } from "./experiment-lines";
import { countWords, hourWords, shareWords } from "./experiment-words";

const RATE_WORDS: Readonly<Record<string, string>> = {
  functions_per_agent_hour: "functions proved per agent h",
  functions_per_dollar: "functions proved per $",
  merged_pulls_per_agent_hour: "merged PRs per agent h",
  points_per_agent_hour: "point theorems per agent h",
  points_per_dollar: "point theorems per $",
};

const PART_SHARE_WORDS: Readonly<Record<string, string>> = {
  ci_wait: "waiting on CI",
  interrupted: "interrupted",
  merge_queue_wait: "in the merge queue",
  outside_classifier: "not split (no activity record)",
  person_wait: "waiting on people",
  stalled: "stalled",
  unknown: "work or wait not known",
  waiting: "waiting or polling",
  work: "working",
};

export function measureWords(measure: string): string {
  const rate = RATE_WORDS[measure];
  if (rate !== undefined) return rate;
  const [kind, name = ""] = splitMeasure(measure);
  if (kind === "part_share") return `share of agent h ${PART_SHARE_WORDS[name] ?? name}`;
  if (kind === "tool_share") return `share of tool time in ${name}`;
  if (kind === "role_share") return `share of agent work by ${name}`;
  return measure;
}

function splitMeasure(measure: string): readonly [string, string | undefined] {
  const at = measure.indexOf(":");
  return at < 0 ? [measure, undefined] : [measure.slice(0, at), measure.slice(at + 1)];
}

export function isShare(measure: string): boolean {
  return RATE_WORDS[measure] === undefined;
}

const RATE = new Intl.NumberFormat("en-US", { maximumSignificantDigits: 2 });

export function measureValueWords(measure: string, value: number | null): string {
  if (value === null) return "—";
  if (isShare(measure)) return shareWords(value, 1);
  return RATE.format(value);
}

export function signedMeasureWords(measure: string, difference: number): string {
  const sign = difference > 0 ? "+" : difference < 0 ? "−" : "";
  const size = Math.abs(difference);
  if (isShare(measure)) {
    const points = size * 100;
    return `${sign}${points > 0 && points < 0.5 ? "<1" : countWords(points)} points`;
  }
  return `${sign}${RATE.format(size)}`;
}

type NoteRule = readonly [RegExp, (match: RegExpMatchArray, sides: SideNames) => string];

export interface SideNames {
  readonly baseline: string;
  readonly compared: string;
}

const sideOf = (word: string | undefined, sides: SideNames): string =>
  word === "compared" ? sides.compared : sides.baseline;

const NOTE_RULES: readonly NoteRule[] = [
  [
    /needs ([\d,]+) hours of agent time open in each selection; the (baseline|compared) selection has ([\d,]+(?:\.\d+)?)/,
    (match, sides) =>
      `needs ${match[1]} agent h each side, ${sideOf(match[2], sides)} has ${match[3]}`,
  ],
  [
    /needs ([\d,]+) hours of agent time open in each selection; the (baseline|compared) selection's agent time open is unknown/,
    (match, sides) =>
      `needs ${match[1]} agent h each side, ${sideOf(match[2], sides)}'s is not known`,
  ],
  [/grader/i, () => "no grader data"],
  [/merge facts/i, () => "merges not known yet"],
  [/no price/i, () => "a model call has no price"],
  [/tool work by class/i, () => "tool time by class not recorded"],
  [/gives this wait/i, () => "not recorded"],
  [/no time of reading|read only through/i, () => "records not read to the end of the window"],
  [/agent work (?:is|are) 0|hours of agent work are 0/i, () => "an hour with no agent work"],
  [/agent time open is 0/i, () => "an hour with no agent time"],
  [/spread is 0/i, () => "the same in every hour, so no size for chance"],
  [/doubled values/i, () => "a doubling would be missed"],
  [/false-alarm limit/i, () => "chance alone passed the test too often"],
  [/held-out fit needs/i, () => "too few past experiments to test against chance"],
  [/have not been measured/i, () => "not yet tested against chance"],
];

export function noteWords(text: string, sides: SideNames): string {
  for (const [pattern, words] of NOTE_RULES) {
    const match = text.match(pattern);
    if (match !== null) return words(match, sides);
  }
  return "can't tell yet";
}

export function measureNote(measure: Measure, sides: SideNames): string {
  if (measure.verdict === "real") return "real difference";
  if (measure.verdict === "too_small_to_tell") return "too small to tell";
  return noteWords(measure.reason, sides);
}

export function measureTitle(measure: Measure): string {
  return [measure.reason, measure.baseline_reason, measure.compared_reason, measure.spread_reason]
    .filter((text): text is string => text !== null && text !== "")
    .filter((text, index, all) => all.indexOf(text) === index)
    .join(" ");
}

export function sideNames(comparison: Comparison): SideNames {
  if (comparison.form === "before_after") return { baseline: "before", compared: "after" };
  return {
    baseline: comparison.selections[0]?.experiment ?? "first",
    compared: comparison.selections[1]?.experiment ?? "second",
  };
}

const bold = (text: string, title?: string): Segment =>
  title === undefined ? { text, tone: "bold" } : { text, title, tone: "bold" };
const plain = (text: string): Segment => ({ text, tone: "plain" });
const muted = (text: string, title?: string): Segment =>
  title === undefined ? { text, tone: "muted" } : { text, title, tone: "muted" };

function sizeParts(comparison: Comparison, sides: SideNames): Line[] {
  const parts: Line[] = [];
  for (const [measure, hours] of Object.entries(comparison.method.smallest_open_hours)) {
    const short = comparison.selections
      .map((selection, index) => ({ index, selection }))
      .filter(
        ({ selection }) => selection.open_ms === null || selection.open_ms < hours * 3_600_000
      );
    const first = short[0];
    if (first === undefined) continue;
    const name = first.index === 0 ? sides.baseline : sides.compared;
    const has =
      first.selection.open_ms === null
        ? "is not known"
        : `has ${hourWords(first.selection.open_ms)}`;
    parts.push([
      plain(`${measureWords(measure)} `),
      plain(`needs ${countWords(hours)} agent h each side, ${name} ${has}`),
    ]);
  }
  return parts;
}

export function verdictLine(comparison: Comparison): Line {
  const sides = sideNames(comparison);
  const question =
    comparison.form === "before_after" ? "whether the rate changed" : "which setup is better";
  const real = comparison.measures.filter((measure) => measure.verdict === "real");
  const small = comparison.measures.filter((measure) => measure.verdict === "too_small_to_tell");
  if (real.length > 0) {
    return joinParts(
      real.map((measure) => [
        bold(`Real: ${measureWords(measure.measure)} `),
        plain(
          `${sides.baseline} ${measureValueWords(measure.measure, measure.baseline)}, ${sides.compared} ${measureValueWords(measure.measure, measure.compared)}`
        ),
      ])
    );
  }
  if (small.length > 0) {
    return joinParts([
      [bold(`Too small to tell ${question}`)],
      [plain(small.map((measure) => measureWords(measure.measure)).join(", "))],
    ]);
  }
  return joinParts([
    [bold(`Can't tell yet ${question}`, comparison.method.rule)],
    [muted("no measure is yet tested against chance", comparison.method.rule)],
    ...sizeParts(comparison, sides),
  ]);
}

export function partsGroups(parts: Parts): Split<Group> {
  const groups = zeros(GROUPS);
  groups.working += parts.work ?? 0;
  groups.waiting += parts.waiting ?? 0;
  groups.stopped += (parts.stalled ?? 0) + (parts.interrupted ?? 0);
  groups.unsplit += parts.outside_classifier ?? 0;
  groups.unknown += parts.unknown ?? 0;
  return groups;
}

export interface GradeChange {
  readonly change: number | null;
  readonly end: number | null;
}

export function gradeChange(
  grades: readonly GradeNumbers[],
  from: string,
  to: string,
  value: (grade: GradeNumbers) => number | null | undefined
): GradeChange {
  const start = Date.parse(from);
  const end = Date.parse(to);
  let before: number | null = null;
  let last: number | null = null;
  for (const grade of grades) {
    const at = Date.parse(grade.at);
    const count = value(grade);
    if (typeof count !== "number" || at >= end) continue;
    if (at < start) before = count;
    last = count;
  }
  const inside = grades.filter((grade) => {
    const at = Date.parse(grade.at);
    return at >= start && at < end && typeof value(grade) === "number";
  });
  const firstInside = inside[0] === undefined ? null : (value(inside[0]) ?? null);
  const base = before ?? firstInside;
  return {
    change: last === null || base === null || inside.length === 0 ? null : last - base,
    end: last,
  };
}

export interface HalfMoney {
  readonly atLeast: boolean;
  readonly usd: number | null;
}

export function selectionMoney(selection: Selection, hours: readonly HourNumbers[]): HalfMoney {
  if (selection.usd !== null) return { atLeast: false, usd: selection.usd };
  const start = Date.parse(selection.from);
  const end = Date.parse(selection.to);
  const inside = hours.filter((hour) => {
    const at = Date.parse(hour.hour);
    return at >= start && at < end;
  });
  const priced = inside.filter((hour) => typeof hour.usd === "number");
  if (priced.length === 0) return { atLeast: false, usd: null };
  return { atLeast: true, usd: priced.reduce((sum, hour) => sum + (hour.usd ?? 0), 0) };
}
