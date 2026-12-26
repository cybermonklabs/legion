import { closeSync, fsyncSync, mkdirSync, openSync, writeSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";

let sequence = 0;

export function previousBuildRecord(event: string, data: Readonly<Record<string, unknown>> = {}): void {
  const directory = process.env.DISPATCH_E2E_PREVIOUS_LEDGER;
  if (directory === undefined) return;
  mkdirSync(directory, { recursive: true });
  const path = join(directory, `node-${process.pid}.jsonl`);
  const record = {
    schema: 1,
    event,
    sequence: ++sequence,
    pid: process.pid,
    clock: { domain: `node-hrtime:${process.pid}`, monotonicNs: process.hrtime.bigint().toString(), wallMs: Date.now() },
    data,
  };
  const fd = openSync(path, "a");
  try {
    writeSync(fd, `${JSON.stringify(record)}\n`);
    fsyncSync(fd);
  } finally {
    closeSync(fd);
  }
}

export async function previousBuildClock(page: Page, label: string): Promise<void> {
  if (process.env.DISPATCH_E2E_PREVIOUS_LEDGER === undefined) return;
  previousBuildRecord("browser-clock.begin", { label });
  try {
    const browserClock = await page.evaluate(() => ({
      wallMs: Date.now(),
      monotonicMs: performance.now(),
      timeOriginMs: performance.timeOrigin,
      visibility: document.visibilityState,
      focused: document.hasFocus(),
      online: navigator.onLine,
    }));
    previousBuildRecord("browser-clock.end", { label, browserClock, url: page.url() });
  } catch (error) {
    previousBuildRecord("browser-clock.error", { label, error: String(error) });
  }
}

export function previousBuildTraffic(page: Page, side: string, paths: readonly string[]): void {
  if (process.env.DISPATCH_E2E_PREVIOUS_LEDGER === undefined) return;
  const matches = (url: string) => paths.includes(new URL(url).pathname);
  page.on("request", (request) => {
    if (!matches(request.url())) return;
    previousBuildRecord("document.request", {
      side, path: new URL(request.url()).pathname, method: request.method(),
      key: request.headers()["idempotency-key"],
    });
  });
  page.on("requestfailed", (request) => {
    if (!matches(request.url())) return;
    previousBuildRecord("document.requestfailed", {
      side, path: new URL(request.url()).pathname, method: request.method(),
      key: request.headers()["idempotency-key"], failure: request.failure(),
    });
  });
  page.on("response", async (response) => {
    if (!matches(response.url())) return;
    const request = response.request();
    const record = {
      side, path: new URL(response.url()).pathname, method: request.method(),
      key: request.headers()["idempotency-key"], status: response.status(),
    };
    previousBuildRecord("document.response", record);
    const body: unknown = await response.json().catch(() => null);
    const code = body !== null && typeof body === "object" && "code" in body ? body.code : undefined;
    previousBuildRecord("document.response-body", { ...record, code });
  });
  page.on("websocket", (socket) => {
    previousBuildRecord("document.websocket", { side, url: socket.url() });
    socket.on("close", () => previousBuildRecord("document.websocket.closed", { side, url: socket.url() }));
  });
}
