import type {
  Delivered,
  ExperimentNumbers,
  RoleNumbers,
  ToolNumbers,
  Unknown,
} from "@legion/contracts/dispatch-api-v2";

import { clockWords } from "../activity-shell/activity-words";
import {
  BAND_WORDS,
  bandsOf,
  lostParts,
  type MoneyFigure,
  moneyOf,
  peakSessions,
  stoppedAt,
  totalOf,
} from "./experiment-figures";
import {
  countWords,
  dollarWords,
  hourWords,
  reasonTitle,
  reasonWords,
  shareWords,
  signedWords,
} from "./experiment-words";

export type Tone = "bad" | "bold" | "muted" | "plain";

export interface Segment {
  readonly text: string;
  readonly title?: string;
  readonly tone: Tone;
}

export type Line = readonly Segment[];

const plain = (text: string, title?: string): Segment =>
  title === undefined ? { text, tone: "plain" } : { text, title, tone: "plain" };
const bold = (text: string, title?: string): Segment =>
  title === undefined ? { text, tone: "bold" } : { text, title, tone: "bold" };
const muted = (text: string, title?: string): Segment =>
  title === undefined ? { text, tone: "muted" } : { text, title, tone: "muted" };

export const SEPARATOR = " · ";

export function joinParts(parts: readonly Line[]): Line {
  const line: Segment[] = [];
  for (const part of parts) {
    if (part.length === 0) continue;
    if (line.length > 0) line.push(plain(SEPARATOR));
    line.push(...part);
  }
  return line;
}

export function lineText(line: Line): string {
  return line.map((segment) => segment.text).join("");
}

function unknownPart(what: string, unknown: Unknown): Line {
  return [muted(`${what}: ${reasonWords(unknown)}`, reasonTitle(unknown))];
}

function changePart(
  change: number | null | undefined,
  from: string | null | undefined,
  unknown: Unknown | null | undefined
): Line {
  if (typeof change === "number") {
    return [
      plain(", "),
      bold(signedWords(change)),
      plain(from === null || from === undefined ? " in the window" : ` since ${clockWords(from)}`),
    ];
  }
  if (unknown !== null && unknown !== undefined) {
    return [muted(`, change not known: ${reasonWords(unknown)}`, reasonTitle(unknown))];
  }
  return [];
}

export function pointsPart(delivered: Delivered): Line {
  const end = delivered.points_end;
  if (typeof end !== "number") {
    return delivered.points_unknown === null || delivered.points_unknown === undefined
      ? []
      : unknownPart("point theorems", delivered.points_unknown);
  }
  const note = delivered.points_note ?? undefined;
  const of =
    typeof delivered.points_total === "number" ? ` of ${countWords(delivered.points_total)}` : "";
  const at =
    delivered.points_to === null || delivered.points_to === undefined
      ? ""
      : ` on ${clockWords(delivered.points_to)}`;
  return [
    bold(countWords(end), note),
    plain(`${of} point theorems${at}`),
    ...changePart(delivered.points, delivered.points_from, delivered.points_unknown),
  ];
}

export function functionsPart(delivered: Delivered): Line {
  const end = delivered.functions_end;
  if (typeof end !== "number") {
    return delivered.functions_unknown === null || delivered.functions_unknown === undefined
      ? []
      : unknownPart("proved functions", delivered.functions_unknown);
  }
  const unmeasured = delivered.functions_unmeasured ?? 0;
  const note = delivered.functions_note ?? undefined;
  const of =
    typeof delivered.functions_total === "number"
      ? ` of ${countWords(delivered.functions_total)}`
      : "";
  const at =
    delivered.functions_to === null || delivered.functions_to === undefined
      ? ""
      : ` on ${clockWords(delivered.functions_to)}`;
  return [
    ...(unmeasured > 0 ? [plain("at least ")] : []),
    bold(countWords(end), note),
    plain(`${of} functions proved${at}`),
    ...changePart(delivered.functions, delivered.functions_from, delivered.functions_unknown),
    ...(unmeasured > 0 ? [muted(` (${countWords(unmeasured)} not measured)`)] : []),
  ];
}

export function proofParts(delivered: Delivered): readonly Line[] {
  const points = delivered.points_unknown;
  const functions = delivered.functions_unknown;
  if (
    typeof delivered.points_end !== "number" &&
    typeof delivered.functions_end !== "number" &&
    points !== null &&
    points !== undefined &&
    functions !== null &&
    functions !== undefined &&
    points.reason === functions.reason
  ) {
    return [unknownPart("proofs", points)];
  }
  return [pointsPart(delivered), functionsPart(delivered)];
}

export function mergesPart(delivered: Delivered): Line {
  if (typeof delivered.merged_pulls === "number") {
    const last =
      delivered.last_merged_at === null || delivered.last_merged_at === undefined
        ? ""
        : `, last ${clockWords(delivered.last_merged_at)}`;
    return [bold(countWords(delivered.merged_pulls)), plain(` merged pull requests${last}`)];
  }
  const unknown = delivered.merged_pulls_unknown;
  if (unknown === null || unknown === undefined) return [];
  return [
    muted(
      unknown.reason === "not_read"
        ? reasonWords(unknown)
        : `merged pull requests: ${reasonWords(unknown)}`,
      reasonTitle(unknown)
    ),
  ];
}

export function stoppedPart(numbers: ExperimentNumbers, cut: string): Line {
  const last = stoppedAt(numbers, cut);
  return last === null ? [] : [{ text: "Stopped", tone: "bad" }, plain(` ${clockWords(last)}`)];
}

export function deliveredLine(numbers: ExperimentNumbers, cut: string): Line {
  return joinParts([
    ...proofParts(numbers.delivered),
    stoppedPart(numbers, cut),
    mergesPart(numbers.delivered),
  ]);
}

function perProof(money: MoneyFigure, count: number | null | undefined, what: string): Line {
  if (money.usd === null || typeof count !== "number" || count <= 0) return [];
  return [
    plain(`${money.atLeast ? "at least " : ""}${dollarWords(money.usd / count)} per ${what}`),
  ];
}

export function moneyPart(numbers: ExperimentNumbers, money: MoneyFigure): Line {
  if (money.usd === null) {
    return money.unknown === null ? [] : unknownPart("model cost", money.unknown);
  }
  if (!money.atLeast) return [bold(dollarWords(money.usd))];
  const calls = numbers.cost.model_calls;
  const unpriced = numbers.cost.unpriced;
  const words =
    typeof calls === "number" && typeof unpriced === "number"
      ? ` (${countWords(unpriced)} of ${countWords(calls)} model calls ${unpriced === 1 ? "has" : "have"} no price)`
      : ` (${reasonWords(money.unknown ?? { detail: "", reason: "unpriced_call" })})`;
  return [plain("at least "), bold(dollarWords(money.usd)), muted(words, money.unknown?.detail)];
}

function topRole(
  roles: readonly RoleNumbers[],
  value: (role: RoleNumbers) => number | null | undefined
): { readonly role: string; readonly value: number; readonly total: number } | null {
  let total = 0;
  let best: { role: string; value: number } | null = null;
  for (const role of roles) {
    const one = value(role);
    if (typeof one !== "number") return null;
    total += one;
    if (best === null || one > best.value) best = { role: role.role, value: one };
  }
  return best === null || total <= 0 ? null : { ...best, total };
}

export function rolesPart(roles: readonly RoleNumbers[]): Line {
  const hours = topRole(roles, (role) => role.open_ms);
  const dollars = topRole(roles, (role) => role.usd);
  if (hours !== null && dollars !== null && hours.role === dollars.role) {
    return [
      bold(hours.role),
      plain(
        ` ${shareWords(hours.value, hours.total)} of hours and ${shareWords(dollars.value, dollars.total)} of $`
      ),
    ];
  }
  const parts: Line[] = [];
  if (hours !== null) {
    parts.push([bold(hours.role), plain(` ${shareWords(hours.value, hours.total)} of hours`)]);
  }
  if (dollars !== null) {
    parts.push([bold(dollars.role), plain(` ${shareWords(dollars.value, dollars.total)} of $`)]);
  }
  return parts.flatMap((part, index) => (index === 0 ? part : [plain(", "), ...part]));
}

export function costLine(numbers: ExperimentNumbers): Line {
  const money = moneyOf(numbers.cost, numbers.hours);
  const hours =
    typeof numbers.open_ms === "number"
      ? [bold(hourWords(numbers.open_ms)), plain(" agent h")]
      : numbers.open_ms_unknown === null || numbers.open_ms_unknown === undefined
        ? []
        : unknownPart("agent hours", numbers.open_ms_unknown);
  const delivered = numbers.delivered;
  const counted = typeof delivered.points === "number" || typeof delivered.functions === "number";
  const rose =
    (typeof delivered.points === "number" && delivered.points > 0) ||
    (typeof delivered.functions === "number" && delivered.functions > 0);
  return joinParts([
    hours,
    moneyPart(numbers, money),
    perProof(money, delivered.points, "new point theorem"),
    perProof(money, delivered.functions, "newly proved function"),
    !counted || rose || money.usd === null ? [] : [muted("no new proof, so no $ per proof")],
    rolesPart(numbers.roles),
  ]);
}

export function topTool(tools: readonly ToolNumbers[]): ToolNumbers | null {
  return tools.reduce<ToolNumbers | null>(
    (best, tool) => (best === null || tool.ms > best.ms ? tool : best),
    null
  );
}

export function timeLostLine(numbers: ExperimentNumbers): Line {
  const bands = bandsOf(numbers.states);
  const total = totalOf(bands);
  if (total <= 0) {
    return numbers.open_ms_unknown === null || numbers.open_ms_unknown === undefined
      ? [muted("no agent time in this window")]
      : unknownPart("agent time", numbers.open_ms_unknown);
  }
  const [first, second] = lostParts(bands);
  const parts: Line[] = [];
  if (first !== undefined) {
    parts.push([
      bold(BAND_WORDS[first.band]),
      plain(` ${hourWords(first.ms)} h (`),
      bold(shareWords(first.ms, total)),
      plain(")"),
    ]);
  }
  if (second !== undefined) {
    parts.push([plain(`${BAND_WORDS[second.band]} ${shareWords(second.ms, total)}`)]);
  }
  const tool = topTool(numbers.tools);
  if (tool !== null && tool.ms > 0) {
    parts.push([plain(`${tool.class}: ${hourWords(tool.ms)} h of tool calls`)]);
  }
  if (bands.unsplit > 0) parts.push([muted(`${shareWords(bands.unsplit, total)} not split`)]);
  if (bands.unknown > 0) {
    parts.push([muted(`${shareWords(bands.unknown, total)} work or wait not known`)]);
  }
  return joinParts(parts);
}

export function summaryLine(numbers: ExperimentNumbers): Line {
  const sessions = numbers.sessions;
  const parts: Line[] = [];
  if (sessions !== null && sessions !== undefined) {
    parts.push([bold(countWords(sessions.total)), plain(" agent sessions")]);
    if (typeof sessions.named === "number" && typeof sessions.subagents === "number") {
      parts.push([
        plain(
          `${countWords(sessions.named)} named, ${countWords(sessions.subagents)} subagent${sessions.subagents === 1 ? "" : "s"}`
        ),
      ]);
    } else if (sessions.subagents_unknown !== null && sessions.subagents_unknown !== undefined) {
      parts.push([
        muted(reasonWords(sessions.subagents_unknown), reasonTitle(sessions.subagents_unknown)),
      ]);
    }
  } else if (numbers.sessions_unknown !== null && numbers.sessions_unknown !== undefined) {
    parts.push(unknownPart("agent sessions", numbers.sessions_unknown));
  }
  if (numbers.first_seen && numbers.last_seen) {
    parts.push([
      plain(`active ${clockWords(numbers.first_seen)} to ${clockWords(numbers.last_seen)}`),
    ]);
  }
  const peak = peakSessions(numbers.hours);
  if (peak > 0)
    parts.push([plain("peak "), bold(countWords(peak)), plain(" sessions in one hour")]);
  parts.push([muted("not all agents are counted")]);
  if (numbers.read_short !== null && numbers.read_short !== undefined) {
    parts.push([muted(reasonWords(numbers.read_short), reasonTitle(numbers.read_short))]);
  }
  return joinParts(parts);
}
