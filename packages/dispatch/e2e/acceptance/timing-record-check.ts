/**
 * The run terms' check of the records of the issue's Jobs (inbox-open-press.md, "The timing
 * launch path"). Each record is a file that holds the Job's `placement` as `timing-placement.sh`
 * writes it: `run.json` of a c-open Job, `builds.json` of a two-build Job, `placement.json` of any
 * Job, the one a partial launch keeps among them.
 * A timed record passes when its placement names the issue's timing label (the value committed in
 * `timing-label`), a CPU request of 6 CPU (6000m), the machine type committed in
 * `timing-instance-type`, a processor model that every other timed record names too (the pod
 * cannot read its node's type, so the model is what it observed of the machine), the fixed CPU
 * work unit's duration before its browser started and after its last press
 * (`timing-calibration.mjs`), each inside the bound the terms post where they post one, a start
 * after the posted moment, a command that ended, the commit its side builds (the posted head or a
 * posted control on the candidate side, the frozen base on the base side) and a node that no other
 * Job of the record set held in an overlapping window. A record whose calibration falls outside
 * the bound is never judged: its Job is launched once more at the same head and terms. Every pair
 * of records with a node and a start is compared, whatever label each carries. A partial launch's
 * placement whose command never ended ends where the manager's record of the Job ended it (its
 * `endedFrom` names which time); one with no end at all, a Job the manager never showed, holds its
 * node from its start on. An untimed record is never of record: it is held to the label and the
 * commit, and shares no node with a timed one, but takes no CPU, machine, calibration or start
 * rule. Two records of one run must hold one placement.
 *
 *   bun e2e/acceptance/timing-record-check.ts --head <40-hex> [--base <40-hex>] \
 *     [--control <40-hex>]... [--after <RFC 3339>] [--calibration-bound <low ms>,<high ms>] \
 *     <record.json>...
 *
 * `--after` names the moment after which a timed Job must start, `TIMED_RUNS_AFTER` or later, and
 * `--calibration-bound` the bound the terms post for both calibration durations. It prints
 * `pass <file>`, `untimed <file>: never of record` or `fail <file>: <reasons>` for each record, and
 * `fail: no record is timed` where none is. It exits 0 when no record fails and one is timed, 1
 * when one fails or none is timed, and 2 when it cannot read its arguments or a file.
 */

import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";

/** The key of the one label every Job of the issue carries (`timing-job-launch.sh`). */
export const TIMING_LABEL_KEY = "theorem.dev/timing-set";
/** Its one value, committed beside the launch script, which takes no other. */
export const TIMING_LABEL_VALUE = readFileSync(
  new URL("timing-label", import.meta.url),
  "utf8"
).trim();
/** The CPU request, in thousandths of a CPU, that a timed Job's record must show. */
const TIMING_CPU_REQUEST_MILLIS = 6000;
/** The one machine type a timed Job runs on, committed beside the launch script, which pins it. */
export const TIMING_INSTANCE_TYPE = readFileSync(
  new URL("timing-instance-type", import.meta.url),
  "utf8"
).trim();
/** No timed run that started before the build cluster kept held requests counts. */
const TIMED_RUNS_AFTER = "2026-12-16T04:14:04Z";

/** Where and with what one Job ran, as `timing-placement.sh` writes it; `endedFrom` names the
 *  manager's time that `timing-job-launch.sh` took as the end of a command that never ended. */
export interface Placement {
  readonly job: string;
  readonly runId: string;
  readonly label: { readonly key: string; readonly value: string };
  readonly node: string;
  readonly cpuRequestMillis: number | null;
  readonly instanceType: string | null;
  readonly cpuModel: string | null;
  readonly calibration?: {
    readonly before: CalibrationUnit | null;
    readonly after: CalibrationUnit | null;
  } | null;
  readonly builtCommit: string;
  readonly side: string;
  readonly timed: boolean;
  readonly startedAt: string;
  readonly endedAt: string | null;
  readonly endedFrom?: string;
  readonly pressure: unknown;
}

/** One run of `timing-calibration.mjs`: the median of its runs, each run, and the work's result. */
export interface CalibrationUnit {
  readonly ms: number;
  readonly runs: readonly number[];
  readonly check: number;
}

/** The posted terms a record is held to; `after` is `TIMED_RUNS_AFTER` where unset, and with no
 *  `calibration` bound a timed record need only hold both calibration durations. */
export interface RunTerms {
  readonly head: string;
  readonly base?: string;
  readonly controls: readonly string[];
  readonly after?: string;
  readonly calibration?: { readonly low: number; readonly high: number };
}

/** One record file: its name, for the verdict, and its parsed contents. */
export interface StoredRecord {
  readonly name: string;
  readonly record: unknown;
}

/** A record's problems, and whether its Job was timed: an untimed record never counts. */
export interface RecordVerdict {
  readonly name: string;
  readonly timed: boolean;
  readonly problems: readonly string[];
}

const COMMIT = /^[0-9a-f]{40}$/;
const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;

function moment(value: unknown): number | undefined {
  return typeof value === "string" && RFC3339.test(value) ? Date.parse(value) : undefined;
}

function text(value: unknown): value is string {
  return typeof value === "string" && value !== "";
}

/** The record's placement, typed only once each field is checked below. */
function placementOf(record: unknown): Placement | undefined {
  if (typeof record !== "object" || record === null || !("placement" in record)) return undefined;
  const placement = record.placement;
  return typeof placement === "object" && placement !== null ? (placement as Placement) : undefined;
}

/** The problems of each record's placement, alone and against every other record's. */
export function checkRecords(records: readonly StoredRecord[], terms: RunTerms): RecordVerdict[] {
  const after = terms.after ?? TIMED_RUNS_AFTER;
  const placements = records.map(({ record }) => placementOf(record));
  // A run with no end at all, which the manager never showed, holds its node from its start on.
  const windows = placements.map((placement) => {
    const start = moment(placement?.startedAt);
    return start === undefined
      ? undefined
      : { start, end: moment(placement?.endedAt) ?? Number.POSITIVE_INFINITY };
  });
  const timed = placements.map((placement) => placement?.timed !== false);
  return records.map(({ name }, index) => {
    const placement = placements[index];
    if (placement === undefined)
      return {
        name,
        timed: true,
        problems: [
          "it holds no placement, so its Job was not launched through timing-job-launch.sh",
        ],
      };
    const problems: string[] = [];
    if (!text(placement.job)) problems.push("it names no Job");
    if (!text(placement.runId)) problems.push("it names no run");
    const label = placement.label;
    if (label?.key !== TIMING_LABEL_KEY || !text(label.value))
      problems.push(`its pod carried no ${TIMING_LABEL_KEY} label`);
    else if (label.value !== TIMING_LABEL_VALUE)
      problems.push(
        `its pod carried ${TIMING_LABEL_KEY}=${label.value}, not ${TIMING_LABEL_VALUE}`
      );
    if (!text(placement.node)) problems.push("it names no node");
    if (typeof placement.timed !== "boolean")
      problems.push("it does not say whether its Job was timed");
    if (timed[index] && placement.cpuRequestMillis !== TIMING_CPU_REQUEST_MILLIS)
      problems.push(
        typeof placement.cpuRequestMillis === "number"
          ? `its CPU request was ${placement.cpuRequestMillis}m (${placement.cpuRequestMillis / 1000} CPU), not ${TIMING_CPU_REQUEST_MILLIS}m`
          : "it names no CPU request"
      );
    if (timed[index]) {
      if (placement.instanceType !== TIMING_INSTANCE_TYPE)
        problems.push(
          text(placement.instanceType)
            ? `it ran on ${placement.instanceType}, not ${TIMING_INSTANCE_TYPE}`
            : `it names no machine type, so its Job was not pinned to ${TIMING_INSTANCE_TYPE}`
        );
      if (!text(placement.cpuModel)) problems.push("it names no CPU model");
      for (const [point, words] of [
        ["before", "before its browser started"],
        ["after", "after its last press"],
      ] as const) {
        const ms = placement.calibration?.[point]?.ms;
        if (typeof ms !== "number") problems.push(`it names no CPU calibration ${words}`);
        else if (
          terms.calibration !== undefined &&
          (ms < terms.calibration.low || ms > terms.calibration.high)
        )
          problems.push(
            `its CPU calibration ${words} took ${ms} ms, outside the posted bound of ${terms.calibration.low} to ${terms.calibration.high} ms: the run is never judged, and its Job is launched once more at the same head and terms`
          );
      }
    }
    const commit = placement.builtCommit;
    if (typeof commit !== "string" || !COMMIT.test(commit))
      problems.push("it names no full built commit");
    else if (placement.side === "candidate") {
      if (commit !== terms.head && !terms.controls.includes(commit))
        problems.push(
          `a candidate Job built ${commit}, which is neither the head ${terms.head} nor a posted control`
        );
    } else if (placement.side === "base") {
      if (terms.base === undefined) problems.push("a base Job ran, and no frozen base was posted");
      else if (commit !== terms.base)
        problems.push(`a base Job built ${commit}, not the frozen base ${terms.base}`);
    } else problems.push(`its side is ${JSON.stringify(placement.side)}, not candidate or base`);
    const window = windows[index];
    if (window === undefined) problems.push("it names no RFC 3339 start");
    else if (timed[index] && window.start <= Date.parse(after))
      problems.push(`it started at ${placement.startedAt}, not after ${after}`);
    if (placement.endedAt === null || placement.endedAt === undefined)
      problems.push("its run never ended");
    else {
      const ended = moment(placement.endedAt);
      if (ended === undefined || (window !== undefined && ended < window.start))
        problems.push("it names no RFC 3339 end after its start");
      else if (text(placement.endedFrom))
        problems.push(
          `its command never ended: its window ends at ${placement.endedAt}, the ${placement.endedFrom}`
        );
    }
    records.forEach((other, at) => {
      const theirs = placements[at];
      if (at === index || theirs === undefined) return;
      if (text(placement.runId) && theirs.runId === placement.runId) {
        if (JSON.stringify(theirs) !== JSON.stringify(placement))
          problems.push(`${other.name} holds another placement of the same run`);
        return;
      }
      if (
        timed[index] &&
        timed[at] &&
        text(placement.cpuModel) &&
        text(theirs.cpuModel) &&
        theirs.cpuModel !== placement.cpuModel
      )
        problems.push(
          `its CPU model ${placement.cpuModel} is not ${theirs.cpuModel}, which ${other.name} (Job ${theirs.job}) ran on`
        );
      const overlap = windows[at];
      if (
        (timed[index] || timed[at]) &&
        text(placement.node) &&
        theirs.node === placement.node &&
        window !== undefined &&
        overlap !== undefined &&
        window.start < overlap.end &&
        overlap.start < window.end
      )
        problems.push(
          `node ${placement.node} also ran ${other.name} (Job ${theirs.job}) in an overlapping window`
        );
    });
    return { name, timed: timed[index] ?? true, problems };
  });
}

function terms(args: string[]): { terms: RunTerms; files: string[] } {
  const { values, positionals } = parseArgs({
    args,
    allowPositionals: true,
    options: {
      after: { type: "string" },
      base: { type: "string" },
      "calibration-bound": { type: "string" },
      control: { type: "string", multiple: true },
      head: { type: "string" },
      label: { type: "string" },
    },
  });
  if (values.label !== undefined)
    throw new Error(
      `every Job of the issue carries the committed label value of timing-label, ${TIMING_LABEL_VALUE}; --label is not taken`
    );
  const commits = [values.head, values.base, ...(values.control ?? [])].filter(
    (commit) => commit !== undefined
  );
  const after = values.after ?? TIMED_RUNS_AFTER;
  const bound = values["calibration-bound"]?.match(/^(\d+(?:\.\d+)?),(\d+(?:\.\d+)?)$/);
  const calibration =
    bound === undefined || bound === null
      ? undefined
      : { high: Number(bound[2]), low: Number(bound[1]) };
  if (
    values.head === undefined ||
    commits.some((commit) => !COMMIT.test(commit)) ||
    !RFC3339.test(after) ||
    Date.parse(after) < Date.parse(TIMED_RUNS_AFTER) ||
    (values["calibration-bound"] !== undefined &&
      (calibration === undefined || calibration.low >= calibration.high)) ||
    positionals.length === 0
  )
    throw new Error(
      `usage: bun e2e/acceptance/timing-record-check.ts --head <40-hex> [--base <40-hex>] [--control <40-hex>]... [--after <RFC 3339, ${TIMED_RUNS_AFTER} or later>] [--calibration-bound <low ms>,<high ms>, low below high] <record.json>...`
    );
  return {
    files: positionals,
    terms: {
      after,
      base: values.base,
      calibration,
      controls: values.control ?? [],
      head: values.head,
    },
  };
}

if (import.meta.main) {
  let read: { terms: RunTerms; records: StoredRecord[] };
  try {
    const parsed = terms(process.argv.slice(2));
    read = {
      records: parsed.files.map((name) => ({
        name,
        record: JSON.parse(readFileSync(name, "utf8")) as unknown,
      })),
      terms: parsed.terms,
    };
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(2);
  }
  const verdicts = checkRecords(read.records, read.terms);
  for (const { name, timed, problems } of verdicts)
    console.log(
      problems.length > 0
        ? `fail ${name}: ${problems.join("; ")}`
        : timed
          ? `pass ${name}`
          : `untimed ${name}: never of record`
    );
  const anyTimed = verdicts.some((verdict) => verdict.timed);
  if (!anyTimed) console.log("fail: no record is timed");
  process.exitCode = anyTimed && verdicts.every(({ problems }) => problems.length === 0) ? 0 : 1;
}
