/**
 * The verdict file of a tab-work run and the report the runner prints from it.
 *
 * The Playwright row writes `verdict.json` into the run directory once it has measured: every
 * `tab-work` line as printed, the two lists of fields left out of the compare, the broad rules
 * with their reasons, the summary block, every breach and every UNKNOWN. The runner reads it
 * (`readVerdict`), prints the report (`reportLines`), and exits as `exitOf` says: 2 when any checked
 * page, class or group is UNKNOWN, or the run itself is; else 1 when any checked bound breaks;
 * else 0. A run that wrote no verdict file is UNKNOWN as well, which the runner says itself.
 */

import { isEventType } from "@legion/contracts";

import { type Breach, type GroupUnknown, isTabWorkGroup, type TabWorkGroup } from "./bounds";
import { breachLines, unknownLines } from "./line";
import { isTabWorkPage } from "./pages";

/** What `verdict.json` holds. */
export interface TabWorkVerdict {
  readonly verdictVersion: 1;
  readonly shape: string;
  readonly checked: readonly TabWorkGroup[];
  /** Every `tab-work` line, as the row printed it. */
  readonly lines: readonly string[];
  /** The fields left out of the compare and the broad rules, each with its reason. */
  readonly leftOut: readonly string[];
  readonly broadRules: readonly string[];
  readonly summary: readonly string[];
  readonly breaches: readonly Breach[];
  readonly unknowns: readonly GroupUnknown[];
}

/** The runner's exit: 2 where an UNKNOWN of the run, or of a checked group, stands; else 1 where a
 *  checked group breaks; else 0. */
export function exitOf(verdict: TabWorkVerdict): 0 | 1 | 2 {
  const checked = (group: TabWorkGroup | "run") =>
    group === "run" || verdict.checked.includes(group);
  if (verdict.unknowns.some((item) => checked(item.group))) return 2;
  if (verdict.breaches.some((item) => checked(item.group))) return 1;
  return 0;
}

/** The report: every `tab-work` line, the left-out fields and the broad rules, the summary, then
 *  every breach, then every UNKNOWN, and last the exit and why. */
export function reportLines(verdict: TabWorkVerdict): string[] {
  const exit = exitOf(verdict);
  return [
    ...verdict.lines,
    ...verdict.leftOut,
    ...verdict.broadRules,
    ...verdict.summary,
    ...breachLines(verdict.breaches),
    ...unknownLines(verdict.unknowns),
    exit === 2
      ? "tab-work: UNKNOWN (exit 2)"
      : exit === 1
        ? "tab-work: a checked bound breaks (exit 1)"
        : "tab-work: every checked bound holds (exit 0)",
  ];
}

function plainObject(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Object.fromEntries(Object.entries(value))
    : undefined;
}

function listOf(value: unknown, what: string): readonly unknown[] {
  if (!Array.isArray(value)) throw new Error(`verdict.json's ${what} is no list`);
  return value;
}

function strings(value: unknown, what: string): string[] {
  return listOf(value, what).map((item, at) => {
    if (typeof item !== "string") throw new Error(`verdict.json's ${what}[${at}] is no string`);
    return item;
  });
}

function nullableString(value: unknown, what: string): string | null {
  if (value === null || value === undefined) return null;
  if (typeof value === "string") return value;
  throw new Error(`verdict.json's ${what} is neither a string nor null`);
}

function groupOf(value: unknown, what: string): TabWorkGroup {
  if (typeof value === "string" && isTabWorkGroup(value)) return value;
  throw new Error(`verdict.json's ${what} names no group: ${JSON.stringify(value)}`);
}

function pageOf(value: unknown, what: string): Breach["page"] {
  const page = nullableString(value, what);
  if (page === null || isTabWorkPage(page)) return page;
  throw new Error(`verdict.json's ${what} names no page: ${page}`);
}

function classOf(value: unknown, what: string): Breach["classType"] {
  const type = nullableString(value, what);
  if (type === null || isEventType(type)) return type;
  throw new Error(`verdict.json's ${what} names no event type: ${type}`);
}

/** The verdict `text` holds; a file that holds none throws, naming what it lacks. */
export function readVerdict(text: string): TabWorkVerdict {
  const file = plainObject(JSON.parse(text));
  if (file === undefined || file.verdictVersion !== 1) {
    throw new Error("verdict.json holds no verdict of version 1");
  }
  if (typeof file.shape !== "string") throw new Error("verdict.json names no shape");
  const breaches = listOf(file.breaches, "breaches").map((value, at): Breach => {
    const item = plainObject(value);
    const what = `breaches[${at}]`;
    if (item === undefined || typeof item.count !== "number" || typeof item.why !== "string") {
      throw new Error(`verdict.json's ${what} is no breach`);
    }
    return {
      classType: classOf(item.classType, `${what}.classType`),
      count: item.count,
      group: groupOf(item.group, `${what}.group`),
      hookWindow: item.hookWindow === true,
      page: pageOf(item.page, `${what}.page`),
      read: nullableString(item.read, `${what}.read`),
      why: item.why,
    };
  });
  const unknowns = listOf(file.unknowns, "unknowns").map((value, at): GroupUnknown => {
    const item = plainObject(value);
    const what = `unknowns[${at}]`;
    if (item === undefined || typeof item.why !== "string") {
      throw new Error(`verdict.json's ${what} is no UNKNOWN`);
    }
    return {
      classType: classOf(item.classType, `${what}.classType`),
      group: item.group === "run" ? "run" : groupOf(item.group, `${what}.group`),
      page: pageOf(item.page, `${what}.page`),
      why: item.why,
    };
  });
  return {
    breaches,
    broadRules: strings(file.broadRules, "broadRules"),
    checked: listOf(file.checked, "checked").map((group, at) => groupOf(group, `checked[${at}]`)),
    leftOut: strings(file.leftOut, "leftOut"),
    lines: strings(file.lines, "lines"),
    shape: file.shape,
    summary: strings(file.summary, "summary"),
    unknowns,
    verdictVersion: 1,
  };
}
