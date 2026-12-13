/**
 * The verdict file of a tab-work run and the report the runner prints from it.
 *
 * The Playwright row writes `verdict.json` into the run directory once it has measured: every
 * `tab-work` line as printed, the two lists of fields left out of the compare, the broad rules
 * with their reasons, the summary block, every breach and every UNKNOWN. The runner reads it
 * (`readVerdict`), prints the report (`reportLines`), and exits as `exitOf` says: 2 when any checked
 * page, class or group is UNKNOWN, or the run itself is, for any cause but a renderer crash of its
 * own page or a busy settle that a breach of the run names; else 1 when any checked bound breaks,
 * or when such an UNKNOWN stands; else 0. A zero count with neither cause exits 2, as does an
 * UNKNOWN naming a breach the run does not name. A run that wrote no verdict file is UNKNOWN as
 * well, which the runner says itself.
 */

import { spawnSync } from "node:child_process";
import { isEventType } from "@legion/contracts";

import { withoutGitVariables } from "../../web/scripts/census/git";
import {
  type Breach,
  type BusySettle,
  type BusySettleCause,
  type CrashWhere,
  field,
  type GroupUnknown,
  isCrashWhere,
  isTabWorkGroup,
  type RendererCrash,
  type SettleProbe,
  sameBusySettle,
  type TabWorkGroup,
  type TaskTimeRead,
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

/** Which checkout a run measured, as git says. */
export type GitRun = Pick<TabWorkRun, "commit" | "dirty">;

/** What `verdict.json` holds. A verdict of version 2 names its `run`; one of version 1 may leave it
 *  out. */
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
  if (
    cause === undefined ||
    item.busyOf !== undefined ||
    item.group === "run" ||
    cause.page !== item.page
  ) {
    return false;
  }
  return verdict.breaches.some(
    (named) =>
      named.page === cause.page &&
      named.crash?.page === cause.page &&
      named.crash.where === cause.where
  );
}

/** A busy settle can stop any still-read page and the run itself, not only a stalled page.
 *  An UNKNOWN with both causes is not explained by one breach. */
function isNamedBusy(verdict: TabWorkVerdict, item: GroupUnknown): boolean {
  const cause = item.busyOf;
  if (cause === undefined || item.crashOf !== undefined) return false;
  return verdict.breaches.some(
    (named) => named.busy !== undefined && sameBusySettle(named.busy, cause)
  );
}

/** The UNKNOWNs that decide `verdict`'s exit: the run's own, and each of a checked group. */
function standingUnknowns(verdict: TabWorkVerdict): GroupUnknown[] {
  return verdict.unknowns.filter(
    (item) => item.group === "run" || verdict.checked.includes(item.group)
  );
}

/** The runner's exit: 2 where an UNKNOWN of the run, or of a checked group, stands for any cause
 *  but a named crash of its own page or a named busy settle; else 1 where a checked group breaks
 *  or an UNKNOWN with one of those causes stands; else 0. */
export function exitOf(verdict: TabWorkVerdict): 0 | 1 | 2 {
  const standing = standingUnknowns(verdict);
  if (standing.some((item) => !isNamedCrash(verdict, item) && !isNamedBusy(verdict, item)))
    return 2;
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
    ? "tab-work: a checked bound breaks; each UNKNOWN is a renderer crash or busy settle the run names (exit 1)"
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

function numberOf(value: unknown, what: string): number {
  if (typeof value === "number" && Number.isFinite(value)) return value;
  throw new Error(`verdict.json's ${what} is no finite number`);
}

function requiredPageOf(value: unknown, what: string): NonNullable<Breach["page"]> {
  const page = pageOf(value, what);
  if (page !== null) return page;
  throw new Error(`verdict.json's ${what} names no page: null`);
}

function whereOf(value: unknown, what: string): CrashWhere {
  if (typeof value === "string" && isCrashWhere(value)) return value;
  throw new Error(`verdict.json's ${what} names no step or class: ${JSON.stringify(value)}`);
}

/** The renderer crash `value` names, or undefined where it is absent, as it is on every breach and
 *  UNKNOWN that no crash caused. */
function crashOf(value: unknown, what: string): RendererCrash | undefined {
  if (value === undefined) return undefined;
  const item = plainObject(value);
  if (item === undefined) throw new Error(`verdict.json's ${what} is no crash`);
  return {
    page: requiredPageOf(item.page, `${what}.page`),
    where: whereOf(item.where, `${what}.where`),
  };
}

function taskTimeOf(value: unknown, what: string): TaskTimeRead {
  const item = plainObject(value);
  if (item?.state === "read") {
    return {
      answeredAtMs: numberOf(item.answeredAtMs, `${what}.answeredAtMs`),
      ms: numberOf(item.ms, `${what}.ms`),
      state: "read",
    };
  }
  if (
    item === undefined ||
    (item.state !== "missing" &&
      item.state !== "rejected" &&
      item.state !== "no-task-duration" &&
      item.state !== "unanswered")
  ) {
    throw new Error(`verdict.json's ${what} is no task-time read`);
  }
  if (item.detail !== undefined && typeof item.detail !== "string") {
    throw new Error(`verdict.json's ${what}.detail is no string`);
  }
  return {
    ...(item.detail === undefined ? {} : { detail: item.detail }),
    state: item.state,
  };
}

function probeOf(value: unknown, what: string): SettleProbe {
  const item = plainObject(value);
  if (
    item === undefined ||
    typeof item.answered !== "boolean" ||
    (item.clockRead !== "read" && item.clockRead !== "rejected" && item.clockRead !== "unanswered")
  ) {
    throw new Error(`verdict.json's ${what} is no settle probe`);
  }
  if (item.clockDetail !== undefined && typeof item.clockDetail !== "string") {
    throw new Error(`verdict.json's ${what}.clockDetail is no string`);
  }
  return {
    answered: item.answered,
    ...(item.clockDetail === undefined ? {} : { clockDetail: item.clockDetail }),
    clockMs: item.clockMs === null ? null : numberOf(item.clockMs, `${what}.clockMs`),
    clockRead: item.clockRead,
    page: requiredPageOf(item.page, `${what}.page`),
    taskTime: taskTimeOf(item.taskTime, `${what}.taskTime`),
  };
}

/** The busy settle `value` names, or undefined where it is absent, as it is on every breach and
 *  UNKNOWN that no busy settle caused. */
function busyCauseOf(value: unknown, what: string): BusySettleCause | undefined {
  if (value === undefined) return undefined;
  const item = plainObject(value);
  if (item === undefined || typeof item.what !== "string") {
    throw new Error(`verdict.json's ${what} is no busy settle`);
  }
  const pages = listOf(item.pages, `${what}.pages`).map((page, at) =>
    requiredPageOf(page, `${what}.pages[${at}]`)
  );
  if (pages.length === 0) throw new Error(`verdict.json's ${what}.pages names no stalled page`);
  return { pages, what: item.what, where: whereOf(item.where, `${what}.where`) };
}

function busySettleOf(value: unknown, what: string): BusySettle | undefined {
  const cause = busyCauseOf(value, what);
  if (cause === undefined) return undefined;
  return {
    ...cause,
    boundMs: numberOf(field(value, "boundMs"), `${what}.boundMs`),
    probes: listOf(field(value, "probes"), `${what}.probes`).map((probe, at) =>
      probeOf(probe, `${what}.probes[${at}]`)
    ),
    stalled: listOf(field(value, "stalled"), `${what}.stalled`).map((tab, at) => {
      const name = `${what}.stalled[${at}]`;
      return {
        clockMs: numberOf(field(tab, "clockMs"), `${name}.clockMs`),
        page: requiredPageOf(field(tab, "page"), `${name}.page`),
        readWallMs: numberOf(field(tab, "readWallMs"), `${name}.readWallMs`),
        taskMs: numberOf(field(tab, "taskMs"), `${name}.taskMs`),
      };
    }),
    targetMs: numberOf(field(value, "targetMs"), `${what}.targetMs`),
    waitedMs: numberOf(field(value, "waitedMs"), `${what}.waitedMs`),
  };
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
 *  missing or refuses; never throws. `timeoutMs`, where given, bounds each git child, which is
 *  killed with SIGKILL at it and then reads as a refusal. */
export function readGitRun(cwd: string, gitBinary = "git", timeoutMs?: number): GitRun {
  const git = (args: readonly string[]): string | null => {
    try {
      const result = spawnSync(gitBinary, [...args], {
        cwd,
        encoding: "utf8",
        env: withoutGitVariables(process.env),
        stdio: ["ignore", "pipe", "ignore"],
        ...(timeoutMs === undefined ? {} : { killSignal: "SIGKILL" as const, timeout: timeoutMs }),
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
    const busy = busySettleOf(item.busy, `${what}.busy`);
    return {
      classType: classOf(item.classType, `${what}.classType`),
      ...(busy === undefined ? {} : { busy }),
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
    const busyOf = busyCauseOf(item.busyOf, `${what}.busyOf`);
    return {
      classType: classOf(item.classType, `${what}.classType`),
      ...(busyOf === undefined ? {} : { busyOf }),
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
