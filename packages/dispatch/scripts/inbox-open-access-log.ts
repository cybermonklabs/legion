import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { PRESS_LIMIT_MS } from "../web/src/lib/timing-contract";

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

export interface PressRead {
  readonly name: string;
  readonly startTime: number;
  readonly responseEnd: number;
}

export interface PressReads<R extends PressRead> {
  readonly userAgent: string;
  readonly clickedAt: number;
  readonly inputAt: number | null;
  readonly prePress: readonly R[];
  readonly resources: readonly R[];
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

export function serverLog(out: string): string {
  const path = join(out, "server.log");
  return existsSync(path) ? readFileSync(path, "utf8") : "";
}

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
