import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";

export const TIMING_LABEL_KEY = "theorem.dev/timing-set";
export const TIMING_LABEL_VALUE = readFileSync(
  new URL("timing-label", import.meta.url),
  "utf8"
).trim();
const TIMING_CPU_REQUEST_MILLIS = 6000;
export const TIMING_INSTANCE_TYPE = readFileSync(
  new URL("timing-instance-type", import.meta.url),
  "utf8"
).trim();
const TIMED_RUNS_AFTER = "2026-12-16T04:14:04Z";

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

export interface CalibrationUnit {
  readonly ms: number;
  readonly runs: readonly number[];
  readonly check: number;
}

export interface RunTerms {
  readonly head: string;
  readonly base?: string;
  readonly controls: readonly string[];
  readonly after?: string;
  readonly calibration?: { readonly low: number; readonly high: number };
}

export interface StoredRecord {
  readonly name: string;
  readonly record: unknown;
}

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

function placementOf(record: unknown): Placement | undefined {
  if (typeof record !== "object" || record === null || !("placement" in record)) return undefined;
  const placement = record.placement;
  return typeof placement === "object" && placement !== null ? (placement as Placement) : undefined;
}

export function checkRecords(records: readonly StoredRecord[], terms: RunTerms): RecordVerdict[] {
  const after = terms.after ?? TIMED_RUNS_AFTER;
  const placements = records.map(({ record }) => placementOf(record));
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
