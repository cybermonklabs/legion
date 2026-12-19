/** The one reader of a Build Event Protocol file (`bazel test --build_event_json_file`, one JSON
 *  event a line) that lane-cost.ts, planted-fault.ts and selection-replay.ts share, so the three
 *  read a label, an aborted test and a cache hit alike. */

/** One `TestResult` event: one attempt of one test. */
export interface TestAttempt {
  readonly label: string;
  /** Bazel's attempt number, 1 for the first. */
  readonly attempt: number;
  readonly status: string;
  /** A cache served it: `cachedLocally` (the server held it) or `executionInfo.cachedRemotely` (a
   *  disk or remote cache, measured with Bazel 8.9.0: strategy "disk cache hit", this run's
   *  `testAttemptStart`, the stored run's duration and outputs). */
  readonly cached: boolean;
  /** Epoch milliseconds, NaN where the event gives none. */
  readonly startMs: number;
  /** NaN where the event gives none. */
  readonly durationMs: number;
}

export interface Bep {
  /** Every attempt, in the file's order. An event that carries `aborted` and no `testResult` is a
   *  test Bazel announced and never ran (8.9.0's NO STATUS), so it is no attempt. */
  readonly attempts: readonly TestAttempt[];
  /** Each test's `TestSummary` status. */
  readonly summaries: ReadonlyMap<string, string>;
  /** Each label an `aborted` event names, with Bazel's reason and description. */
  readonly aborted: ReadonlyMap<string, string>;
  /** The targets whose `targetConfigured` tags hold `external` or `no-cache`, whose results
   *  Bazel never takes from a cache (bazel/sh/defs.bzl tags the alone and bus step targets so). */
  readonly unreusable: ReadonlySet<string>;
}

/** A label as a test or an expectation spells it: a bzlmod BEP may write `@@//` or `@//` for the
 *  main repository. */
export function canonicalLabel(label: string): string {
  return label.replace(/^@@?(?=\/\/)/u, "");
}

/** `value`'s own field `key`, or undefined where `value` is no object or has no such field. */
function field(value: unknown, key: string): unknown {
  if (typeof value !== "object" || value === null || !(key in value)) return undefined;
  return Object.getOwnPropertyDescriptor(value, key)?.value;
}

/** An RFC 3339 time as epoch milliseconds, with every fractional digit it holds (`Date.parse`
 *  reads milliseconds only), or NaN. */
export function epochMs(text: string): number {
  const match = /^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)$/u.exec(text);
  if (!match) return Number.NaN;
  const [, year, month, day, hour, minute, second, fraction, zone] = match;
  const offsetMinutes =
    zone === "Z" || zone === undefined
      ? 0
      : (zone.startsWith("-") ? -1 : 1) *
        (Number(zone.slice(1, 3)) * 60 + Number(zone.slice(4, 6)));
  return (
    Date.UTC(
      Number(year),
      Number(month) - 1,
      Number(day),
      Number(hour),
      Number(minute),
      Number(second)
    ) +
    Number(fraction ?? 0) * 1000 -
    offsetMinutes * 60_000
  );
}

/** The events of a BEP file's `text`; `where` names it in the error a line that is no JSON
 *  throws. */
export function readBep(text: string, where: string): Bep {
  const attempts: TestAttempt[] = [];
  const summaries = new Map<string, string>();
  const aborted = new Map<string, string>();
  const unreusable = new Set<string>();
  text.split("\n").forEach((line, index) => {
    if (line.trim() === "") return;
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch {
      throw new Error(`line ${index + 1} of ${where} is not JSON`);
    }
    const id = field(event, "id");
    const named = Object.values(typeof id === "object" && id !== null ? id : {})
      .map((part) => field(part, "label"))
      .find((label): label is string => typeof label === "string");
    if (named === undefined) return;
    const label = canonicalLabel(named);
    const abort = field(event, "aborted");
    if (abort !== undefined) {
      aborted.set(
        label,
        [field(abort, "reason"), field(abort, "description")].filter(Boolean).join(": ")
      );
    }
    const summary = field(field(event, "testSummary"), "overallStatus");
    if (typeof summary === "string") summaries.set(label, summary);
    const tags = field(field(event, "configured"), "tag");
    if (
      field(id, "targetConfigured") !== undefined &&
      Array.isArray(tags) &&
      (tags.includes("external") || tags.includes("no-cache"))
    ) {
      unreusable.add(label);
    }
    const result = field(event, "testResult");
    if (field(id, "testResult") === undefined || result === undefined) return;
    const start = field(result, "testAttemptStart");
    const duration = field(result, "testAttemptDuration");
    attempts.push({
      attempt: Number(field(field(id, "testResult"), "attempt") ?? 1),
      cached:
        field(result, "cachedLocally") === true ||
        field(field(result, "executionInfo"), "cachedRemotely") === true,
      durationMs:
        typeof duration === "string" && duration.endsWith("s")
          ? Number(duration.slice(0, -1)) * 1000
          : Number(field(result, "testAttemptDurationMillis") ?? Number.NaN),
      label,
      startMs:
        typeof start === "string"
          ? epochMs(start)
          : Number(field(result, "testAttemptStartMillisEpoch") ?? Number.NaN),
      status: String(field(result, "status") ?? ""),
    });
  });
  return { aborted, attempts, summaries, unreusable };
}
