/**
 * The verdict file of a tab-work run and the report the runner prints from it.
 *
 * The Playwright row writes `verdict.json` into the run directory once it has measured: every
 * `tab-work` line as printed, the two lists of fields left out of the compare, the broad rules
 * with their reasons, the summary block, every breach and every UNKNOWN. The runner reads it
 * (`readVerdict`), prints the report (`reportLines`), and exits as `exitOf` says: 2 when any checked
 * page, class or group is UNKNOWN, or the run itself is, for any cause but a renderer crash of its
 * own page that a breach of the run names; else 1 when any checked bound breaks, or when an
 * UNKNOWN of a checked group stands whose one cause is such a crash; else 0. So a zero count with
 * no crash exits 2, as does an UNKNOWN of one page that names another page's crash, or a crash no
 * breach names (spec v6). A run that wrote no verdict file is UNKNOWN as well, which the runner
 * says itself.
 */

import { spawnSync } from "node:child_process";
import { isEventType } from "@legion/contracts";

import { withoutGitVariables } from "../../web/scripts/census/git";
import {
  type Breach,
  type GroupUnknown,
  isCrashWhere,
  isTabWorkGroup,
  type RendererCrash,
  type TabWorkGroup,
} from "./bounds";
import { breachLines, unknownLines } from "./line";
import { isTabWorkPage } from "./pages";
import { plainObject } from "./reads";

/** Which checkout and web build a run measured. */
export interface TabWorkRun {
  readonly commit: string;
  readonly dirty: boolean | "unknown";
  readonly web: string;
}

/** What `verdict.json` holds. Version 1 predates `run`; version 2 carries it. */
export interface TabWorkVerdict {
  readonly verdictVersion: 1 | 2;
  readonly run?: TabWorkRun;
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

/** Whether `item`'s one cause is a renderer crash of its own page that a breach of `verdict`
 *  names. A run-level UNKNOWN is never one. */
function isNamedCrash(verdict: TabWorkVerdict, item: GroupUnknown): boolean {
  const cause = item.crashOf;
  if (cause === undefined || item.group === "run" || cause.page !== item.page) return false;
  return verdict.breaches.some(
    (named) =>
      named.page === cause.page &&
      named.crash?.page === cause.page &&
      named.crash.where === cause.where
  );
}

/** The UNKNOWNs that decide `verdict`'s exit: the run's own, and each of a checked group. */
function standingUnknowns(verdict: TabWorkVerdict): GroupUnknown[] {
  return verdict.unknowns.filter(
    (item) => item.group === "run" || verdict.checked.includes(item.group)
  );
}

/** The runner's exit: 2 where an UNKNOWN of the run, or of a checked group, stands for any cause
 *  but a renderer crash of its own page that a breach of the run names; else 1 where a checked
 *  group breaks or such a crash's UNKNOWN of a checked group stands; else 0. */
export function exitOf(verdict: TabWorkVerdict): 0 | 1 | 2 {
  const standing = standingUnknowns(verdict);
  if (standing.some((item) => !isNamedCrash(verdict, item))) return 2;
  if (standing.length > 0) return 1;
  if (verdict.breaches.some((item) => verdict.checked.includes(item.group))) return 1;
  return 0;
}

/** The report's last line: the exit and why. */
function exitLine(verdict: TabWorkVerdict): string {
  const exit = exitOf(verdict);
  if (exit === 2) return "tab-work: UNKNOWN (exit 2)";
  if (exit === 0) return "tab-work: every checked bound holds (exit 0)";
  return standingUnknowns(verdict).length > 0
    ? "tab-work: a checked bound breaks; each UNKNOWN is a renderer crash the run names (exit 1)"
    : "tab-work: a checked bound breaks (exit 1)";
}

/** The report: every `tab-work` line, the left-out fields and the broad rules, the summary, then
 *  every breach, then every UNKNOWN, and last the exit and why. */
export function reportLines(verdict: TabWorkVerdict): string[] {
  return [
    ...verdict.lines,
    ...verdict.leftOut,
    ...verdict.broadRules,
    ...verdict.summary,
    ...breachLines(verdict.breaches),
    ...unknownLines(verdict.unknowns),
    exitLine(verdict),
  ];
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

/** The renderer crash `value` names, or undefined where it is absent, as on a verdict written
 *  before a crash had a field. */
function crashOf(value: unknown, what: string): RendererCrash | undefined {
  if (value === undefined) return undefined;
  const item = plainObject(value);
  if (item === undefined) throw new Error(`verdict.json's ${what} is no crash`);
  const page = pageOf(item.page, `${what}.page`);
  if (page === null) throw new Error(`verdict.json's ${what}.page names no page: null`);
  if (typeof item.where !== "string" || !isCrashWhere(item.where)) {
    throw new Error(
      `verdict.json's ${what}.where names no step or class: ${JSON.stringify(item.where)}`
    );
  }
  return { page, where: item.where };
}

function readRun(value: unknown, what: string): TabWorkRun {
  const item = plainObject(value);
  if (item === undefined) throw new Error(`verdict.json's ${what} is no object`);
  if (typeof item.commit !== "string" || item.commit === "") {
    throw new Error(`verdict.json's ${what}.commit is no string`);
  }
  if (typeof item.dirty !== "boolean" && item.dirty !== "unknown") {
    throw new Error(`verdict.json's ${what}.dirty is neither a boolean nor "unknown"`);
  }
  if (typeof item.web !== "string" || item.web === "") {
    throw new Error(`verdict.json's ${what}.web is no string`);
  }
  return { commit: item.commit, dirty: item.dirty, web: item.web };
}

/** The checkout's commit and dirty state in `cwd`'s repository, or `"unknown"` where git is
 *  missing or refuses; never throws. */
export function readGitRun(cwd: string, web: string, gitBinary = "git"): TabWorkRun {
  const git = (args: readonly string[]): string | null => {
    try {
      const result = spawnSync(gitBinary, [...args], {
        cwd,
        encoding: "utf8",
        env: withoutGitVariables(process.env),
        stdio: ["ignore", "pipe", "ignore"],
      });
      if (result.error !== undefined || result.status !== 0) return null;
      return result.stdout;
    } catch {
      return null;
    }
  };
  const top = git(["rev-parse", "--show-toplevel"])?.trim();
  const repoDir = top !== undefined && top !== "" ? top : cwd;
  const head = git(["-C", repoDir, "rev-parse", "HEAD"])?.trim();
  const status = git(["-C", repoDir, "status", "--porcelain", "--", "."]);
  return {
    commit: head !== undefined && head !== "" ? head : "unknown",
    dirty: status === null ? "unknown" : status.trim() !== "",
    web,
  };
}
/** The verdict `text` holds; a file that holds none throws, naming what it lacks. */
export function readVerdict(text: string): TabWorkVerdict {
  const file = plainObject(JSON.parse(text));
  if (file === undefined || (file.verdictVersion !== 1 && file.verdictVersion !== 2)) {
    throw new Error("verdict.json holds no verdict of version 1 or 2");
  }
  const version = file.verdictVersion;
  let run: TabWorkRun | undefined;
  if (version === 2) {
    if (file.run === undefined) throw new Error("verdict.json of version 2 names no run");
    run = readRun(file.run, "run");
  } else if (file.run !== undefined) {
    run = readRun(file.run, "run");
  }
  if (typeof file.shape !== "string") throw new Error("verdict.json names no shape");
  const breaches = listOf(file.breaches, "breaches").map((value, at): Breach => {
    const item = plainObject(value);
    const what = `breaches[${at}]`;
    if (item === undefined || typeof item.count !== "number" || typeof item.why !== "string") {
      throw new Error(`verdict.json's ${what} is no breach`);
    }
    const crash = crashOf(item.crash, `${what}.crash`);
    return {
      classType: classOf(item.classType, `${what}.classType`),
      count: item.count,
      ...(crash === undefined ? {} : { crash }),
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
    const cause = crashOf(item.crashOf, `${what}.crashOf`);
    return {
      classType: classOf(item.classType, `${what}.classType`),
      ...(cause === undefined ? {} : { crashOf: cause }),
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
    ...(run === undefined ? {} : { run }),
    shape: file.shape,
    summary: strings(file.summary, "summary"),
    unknowns,
    verdictVersion: version,
  };
}
