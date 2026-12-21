/**
 * The access log of an Inbox open press run: the lines of the presses' requests in the run's
 * `server.log`, and the line each read of a press joins. The press report
 * (`e2e/acceptance/inbox-open-press-report.ts`) and the cause tables (`inbox-open-causes.ts`) both
 * read it, so a figure the cause tables take from the log is the report's.
 */
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { PRESS_LIMIT_MS } from "../web/src/lib/timing-contract";

/** One access log line; a figure the line does not give is null. */
export interface AccessLine {
  readonly time: string;
  readonly path: string;
  readonly route: string;
  readonly userAgent: string;
  readonly requestId: string | undefined;
  readonly elapsedMs: number | null;
  readonly dbMs: number | null;
  readonly dbCalls: number | null;
  readonly dbWaitMs: number | null;
  readonly bytes: number | null;
}

/** A read a press's page made, from its Resource Timing (page clock). */
export interface PressRead {
  readonly name: string;
  readonly startTime: number;
  readonly responseEnd: number;
}

/** What a press's record gives to join its reads to the access log. */
export interface PressReads<R extends PressRead> {
  readonly userAgent: string;
  /** Epoch milliseconds just before the input. */
  readonly clickedAt: number;
  /** Page clock of the input. */
  readonly inputAt: number | null;
  /** The reads from the end of the previous press (or the page's start) to the input. */
  readonly prePress: readonly R[];
  /** The reads from the input to the end of the press. */
  readonly resources: readonly R[];
  /** Every response from the end of the previous press to the end of this one. */
  readonly responses: readonly { readonly url: string; readonly timingId: string | null }[];
}

function field(line: string, name: string): string | undefined {
  const match = new RegExp(`(?:^| )${name}=("(?:[^"\\\\]|\\\\.)*"|\\S+)`).exec(line);
  if (match?.[1] === undefined) return undefined;
  return match[1].startsWith('"') ? (JSON.parse(match[1]) as string) : match[1];
}

function figure(line: string, name: string): number | null {
  const value = Number(field(line, name));
  return Number.isFinite(value) ? value : null;
}

/** The access log's lines of the run's presses, from the text of `server.log`. */
export function accessLinesOf(log: string): AccessLine[] {
  return log
    .split("\n")
    .filter(
      (line) => line.includes('msg="dispatch: request"') && line.includes("inbox-open-press/")
    )
    .map((line) => ({
      bytes: figure(line, "bytes"),
      dbCalls: figure(line, "db_calls"),
      dbMs: figure(line, "db_ms"),
      dbWaitMs: figure(line, "db_wait_ms"),
      elapsedMs: figure(line, "elapsed_ms"),
      path: field(line, "path") ?? "",
      requestId: field(line, "request_id"),
      route: field(line, "route") ?? "",
      time: field(line, "time") ?? "",
      userAgent: field(line, "user_agent") ?? "",
    }));
}

/** The text of the run's access log in the directory `out`, empty where the run kept none. */
export function serverLog(out: string): string {
  const path = join(out, "server.log");
  return existsSync(path) ? readFileSync(path, "utf8") : "";
}

/** Refuses the press record read from `path` where it lacks a field the join reads, so the run
 *  fails at that record rather than at a later read of it or with a window of no time. */
export function checkPressReads(
  record: { readonly prePress?: unknown; readonly clickedAt?: unknown },
  path: string
): void {
  if (!Array.isArray(record.prePress)) {
    throw new Error(
      `${path} holds a press record with no \`prePress\`, the list of the reads before its input`
    );
  }
  if (typeof record.clickedAt !== "number") {
    throw new Error(
      `${path} holds a press record with no \`clickedAt\`, the time of its input on the driver's clock`
    );
  }
}

/** The access line of each request the press made, before its input and from it: by the timing
 *  ID of its response, else by the press's user agent, the path and the request's time, around the
 *  read itself for one before the input and from the press to past its bound for one after.
 *  Responses pair with the press's resources, those before the input first, by URL in order. */
export function pressLines<R extends PressRead>(
  press: PressReads<R>,
  access: readonly AccessLine[],
  used: Set<AccessLine>
): Map<R, AccessLine> {
  const responses = [...press.responses];
  const timingIds = new Map<R, string | null>();
  for (const resource of [...press.prePress, ...press.resources]) {
    const at = responses.findIndex((response) => response.url === resource.name);
    if (at === -1) continue;
    timingIds.set(resource, responses[at]?.timingId ?? null);
    responses.splice(at, 1);
  }
  // A read's page-clock time on the driver's clock, where the input stands just after `clickedAt`.
  const epoch = (at: number) => press.clickedAt + at - (press.inputAt ?? at);
  const lines = new Map<R, AccessLine>();
  const joinLine = (resource: R, from: number, to: number) => {
    const timingId = timingIds.get(resource);
    const path = new URL(resource.name).pathname;
    const line =
      (timingId ? access.find((entry) => entry.requestId === timingId) : undefined) ??
      access.find(
        (entry) =>
          !used.has(entry) &&
          entry.userAgent === press.userAgent &&
          entry.path === path &&
          Date.parse(entry.time) >= from &&
          Date.parse(entry.time) <= to
      );
    if (line === undefined) return;
    used.add(line);
    lines.set(resource, line);
  };
  for (const resource of press.prePress) {
    joinLine(resource, epoch(resource.startTime) - 1_000, epoch(resource.responseEnd) + 1_000);
  }
  for (const resource of press.resources) {
    joinLine(resource, press.clickedAt - 1_000, press.clickedAt + PRESS_LIMIT_MS + 5_000);
  }
  return lines;
}
