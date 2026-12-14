import { readFileSync } from "node:fs";

import { stackValue } from "./harness-ports";

/** The pool's copy of complete `dispatch: request` lines. It exists for a one-stack run too,
 *  whose ordinary output still goes to stderr. No page clock supplies a measurement here. */
export const requestLogVariable = "DISPATCH_E2E_REQUEST_LOG";

export interface ServerRequest {
  readonly fields: Readonly<Record<string, string>>;
  readonly loggedAt: number | undefined;
  readonly startedAt: number | undefined;
}

/** RFC 3339, including its calendar date and offset, as the production parser accepts it.
 *  Date.parse alone normalizes impossible dates such as February 30 instead of refusing them. */
export function serverTimestamp(value: string | undefined): number | undefined {
  if (value === undefined) return undefined;
  const match =
    /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$/.exec(value);
  if (match === null) return undefined;
  const [year, month, day, hour, minute, second] = match.slice(1, 7).map(Number);
  const civil = new Date(0);
  civil.setUTCFullYear(year, month - 1, day);
  civil.setUTCHours(hour, minute, second, 0);
  if (
    civil.getUTCFullYear() !== year ||
    civil.getUTCMonth() !== month - 1 ||
    civil.getUTCDate() !== day ||
    civil.getUTCHours() !== hour ||
    civil.getUTCMinutes() !== minute ||
    civil.getUTCSeconds() !== second
  )
    return undefined;
  const zone = match[8];
  const hours = zone === "Z" ? 0 : Number(zone.slice(1, 3));
  const minutes = zone === "Z" ? 0 : Number(zone.slice(4, 6));
  if (hours > 23 || minutes > 59) return undefined;
  const offset = (hours * 60 + minutes) * 60_000 * (zone.startsWith("-") ? -1 : 1);
  const stamp = civil.getTime() + Number(match[7] ?? 0) * 1_000 - offset;
  return stamp < 0 ? undefined : stamp;
}

/** Slog's text fields can be quoted; keep a quoted token's whole value, not its first word. */
export function parseRequestLines(text: string): ServerRequest[] {
  return text.split("\n").flatMap((line) => {
    if (!line.includes(' msg="dispatch: request" ')) return [];
    const fields: Record<string, string> = {};
    for (const match of line.matchAll(/(?:^|\s)([a-z_]+)=("(?:[^"\\]|\\.)*"|[^\s]*)/g)) {
      fields[match[1]] = match[2].startsWith('"') ? match[2].slice(1, -1) : match[2];
    }
    return [
      {
        fields,
        loggedAt: serverTimestamp(fields.time),
        startedAt: serverTimestamp(fields.started_at),
      },
    ];
  });
}

/** Largest half-open rolling minute, [t, t + 60 s), after sorting on the server's own clock. */
export function largestRollingMinute(starts: readonly number[]): number {
  const sorted = [...starts].sort((a, b) => a - b);
  let largest = 0;
  let end = 0;
  for (let at = 0; at < sorted.length; at += 1) {
    while (end < sorted.length && sorted[end] < sorted[at] + 60_000) end += 1;
    largest = Math.max(largest, end - at);
  }
  return largest;
}

export const validWebIdentifier = (value: string | undefined): value is string =>
  value !== undefined && /^[-A-Za-z0-9_]{1,256}$/.test(value);

export function backgroundBound(lines: readonly ServerRequest[]): {
  readonly complete: number;
  readonly incomplete: number;
  readonly maximum: number;
  readonly verdict: "PASS" | "FAIL" | "UNKNOWN";
} {
  const browsers = new Map<string, number[]>();
  let complete = 0;
  let incomplete = 0;
  for (const line of lines) {
    if (line.fields.web_read !== "background") continue;
    const browser = line.fields.web_browser;
    if (!validWebIdentifier(browser) || line.startedAt === undefined) {
      incomplete += 1;
      continue;
    }
    const starts = browsers.get(browser) ?? [];
    starts.push(line.startedAt);
    browsers.set(browser, starts);
    complete += 1;
  }
  const maximum = Math.max(0, ...Array.from(browsers.values(), largestRollingMinute));
  const verdict = incomplete > 0 || complete === 0 ? "UNKNOWN" : maximum > 120 ? "FAIL" : "PASS";
  return { complete, incomplete, maximum, verdict };
}

export function totalsByPurpose(lines: readonly ServerRequest[]): Record<string, number> {
  const totals: Record<string, number> = {
    background: 0,
    initial: 0,
    interactive: 0,
    none: 0,
    write: 0,
  };
  for (const line of lines) {
    const purpose = line.fields.web_read ?? "none";
    totals[purpose] = (totals[purpose] ?? 0) + 1;
  }
  return totals;
}

/** The row keeps an index into this run's file, not a time from the client. A missing file is
 *  UNKNOWN rather than an empty sample that could appear to meet the bound. */
export function requestLog(): { read(): ServerRequest[] } {
  const path = stackValue(process.env, requestLogVariable);
  if (path === undefined)
    throw new Error(`UNKNOWN: ${requestLogVariable} names no server request log`);
  return { read: () => parseRequestLines(readFileSync(path, "utf8")) };
}
