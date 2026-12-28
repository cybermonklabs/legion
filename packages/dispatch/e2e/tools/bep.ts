export interface TestAttempt {
  readonly label: string;
  readonly attempt: number;
  readonly status: string;
  readonly cached: boolean;
  readonly startMs: number;
  readonly durationMs: number;
}

export interface Bep {
  readonly attempts: readonly TestAttempt[];
  readonly summaries: ReadonlyMap<string, string>;
  readonly aborted: ReadonlyMap<string, string>;
  readonly unreusable: ReadonlySet<string>;
}

export function canonicalLabel(label: string): string {
  return label.replace(/^@@?(?=\/\/)/u, "");
}

function field(value: unknown, key: string): unknown {
  if (typeof value !== "object" || value === null || !(key in value)) return undefined;
  return Object.getOwnPropertyDescriptor(value, key)?.value;
}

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
