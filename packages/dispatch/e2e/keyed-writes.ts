import type { APIResponse, Locator, Page, Request, Response, Route } from "@playwright/test";

import { KEPT_SEND_RESUME_MS, type KeptWrite } from "../web/src/features/writes/write-storage";
import type { FakeSession } from "./agents";

declare global {
  interface Window {
    __dispatchUploadAttempts?: UploadAttempt[];
  }
}

export interface KeyedWrite<T> {
  readonly input: T;
  readonly key: string | undefined;
}

export type BodyShape<T> = (body: unknown) => body is T;

export function keyedWrite(request: Request): KeyedWrite<unknown>;
export function keyedWrite<T>(request: Request, shape: BodyShape<T>): KeyedWrite<T>;
export function keyedWrite<T>(request: Request, shape?: BodyShape<T>): KeyedWrite<unknown> {
  const input: unknown = request.postDataJSON();
  if (shape !== undefined && !shape(input)) {
    throw new Error(
      `${request.method()} ${new URL(request.url()).pathname} sent a body of another shape: ${JSON.stringify(input)}`
    );
  }
  return { input, key: request.headers()["idempotency-key"] };
}

export function watchWrites(page: Page, method: string, path: string): KeyedWrite<unknown>[];
export function watchWrites<T>(
  page: Page,
  method: string,
  path: string,
  shape: BodyShape<T>
): KeyedWrite<T>[];
export function watchWrites<T>(
  page: Page,
  method: string,
  path: string,
  shape?: BodyShape<T>
): KeyedWrite<unknown>[] {
  const writes: KeyedWrite<unknown>[] = [];
  page.on("request", (request) => {
    if (request.method() === method && new URL(request.url()).pathname === path) {
      writes.push(shape === undefined ? keyedWrite(request) : keyedWrite(request, shape));
    }
  });
  return writes;
}

export interface PageWrite {
  readonly key: string | undefined;
  readonly method: string;
  readonly path: string;
}

export function watchWritesUnder(page: Page, roots: readonly string[]): PageWrite[] {
  const writes: PageWrite[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (
      request.method() === "GET" ||
      !roots.some((root) => path === root || path.startsWith(`${root}/`))
    ) {
      return;
    }
    writes.push({ key: request.headers()["idempotency-key"], method: request.method(), path });
  });
  return writes;
}

export function distinctKeys(writes: readonly Pick<PageWrite, "key">[]): (string | undefined)[] {
  return [...new Set(writes.map((write) => write.key))];
}

export function firstWritePerKey<T extends KeyedWrite<unknown>>(writes: readonly T[]): T[] {
  const seen = new Set<string | undefined>();
  return writes.filter(({ key }) => {
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

export function answerTo(page: Page, method: string, path: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method && new URL(response.url()).pathname === path
  );
}

export function replayed(page: Page, method: string, path: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method &&
      new URL(response.url()).pathname === path &&
      response.headers()["idempotency-replayed"] === "?1"
  );
}

const REAL_STEP_MS = 100;

export async function runClockUntil<T>(
  page: Page,
  landing: Promise<T>,
  stepMs = 1_100
): Promise<T> {
  const out = new Set<Request>();
  const went = (request: Request) => {
    if (request.method() !== "GET") out.add(request);
  };
  const ended = (request: Request) => {
    out.delete(request);
  };
  page.on("request", went);
  page.on("requestfailed", ended);
  page.on("requestfinished", ended);
  let waiting = true;
  const landed = landing.finally(() => {
    waiting = false;
  });
  const quiet = landed.catch(() => undefined);
  try {
    while (waiting) {
      await page.clock.runFor(out.size === 0 ? stepMs : Math.min(stepMs, REAL_STEP_MS));
      const margin = Promise.withResolvers<void>();
      setTimeout(margin.resolve, REAL_STEP_MS);
      await Promise.race([quiet, margin.promise]);
    }
  } finally {
    page.off("request", went);
    page.off("requestfailed", ended);
    page.off("requestfinished", ended);
  }
  return landed;
}

export function keptWrites(page: Page): Promise<number> {
  return page.evaluate(
    () =>
      Object.entries(window.sessionStorage).filter(([name, value]) => {
        if (!name.startsWith("dispatch.write:")) return false;
        try {
          const kept: unknown = JSON.parse(value);
          return !(
            typeof kept === "object" &&
            kept !== null &&
            "presentation" in kept &&
            kept.presentation === "quiet"
          );
        } catch {
          return true;
        }
      }).length
  );
}

export interface KeptAge {
  readonly age: number;
  readonly status: KeptWrite["state"]["status"];
}

export function keptAges(page: Page): Promise<KeptAge[]> {
  return page.evaluate(() =>
    Object.entries(window.sessionStorage)
      .filter(([name]) => name.startsWith("dispatch.write:"))
      .map(([, json]): KeptWrite => JSON.parse(json))
      .filter((kept) => kept.presentation !== "quiet")
      .map((kept) => ({ age: Date.now() - kept.pressedAt, status: kept.state.status }))
  );
}

export async function watchStoredPuts(
  page: Page,
  pattern: string | RegExp
): Promise<KeyedWrite<unknown>[]> {
  const writes: KeyedWrite<unknown>[] = [];
  await page.route(pattern, async (route) => {
    const request = route.request();
    if (request.method() !== "PUT") return route.fallback();
    const key = await page.evaluate(
      ({ path, body }) => {
        const keys: string[] = [];
        for (const [name, json] of Object.entries(sessionStorage)) {
          if (!name.startsWith("dispatch.write:")) continue;
          const entry: KeptWrite = JSON.parse(json);
          if (
            entry.sent &&
            (entry.state.status === "sending" || entry.state.status === "late") &&
            entry.request?.method === "PUT" &&
            entry.request.path === path &&
            "body" in entry.request &&
            JSON.stringify(entry.request.body) === body
          ) {
            keys.push(entry.key);
          }
        }
        return keys.length === 1 ? keys[0] : undefined;
      },
      { body: request.postData(), path: new URL(request.url()).pathname }
    );
    writes.push({ input: request.postDataJSON(), key });
    return route.fallback();
  });
  return writes;
}

export function pendingWrites(page: Page): Locator {
  return page.getByRole("region", { name: "Pending changes" });
}

export function tabEntries(page: Page, prefix: string): Promise<Record<string, string>> {
  return page.evaluate(
    (start) =>
      Object.fromEntries(
        Object.entries(window.sessionStorage).filter(([name]) => name.startsWith(start))
      ),
    prefix
  );
}

export async function keptEntry(page: Page, name: string): Promise<unknown> {
  const kept = await page.evaluate((key) => window.sessionStorage.getItem(key), name);
  return JSON.parse(kept ?? "null");
}

export async function outage(
  page: Page,
  pattern: string,
  method: string
): Promise<{ end: () => void }> {
  let down = true;
  await page.route(pattern, (route) =>
    down && route.request().method() === method
      ? route.abort("internetdisconnected")
      : route.fallback()
  );
  return {
    end: () => {
      down = false;
    },
  };
}

export interface KeyedAnswer {
  readonly key: string | undefined;
  readonly status: number;
  readonly code?: string;
  readonly retryAfter?: string;
  readonly replayed?: string;
}

function keyedAnswer(
  request: Request,
  answer: Pick<APIResponse, "headers" | "status">,
  body: unknown
): KeyedAnswer {
  return {
    code:
      body !== null && typeof body === "object" && "code" in body ? String(body.code) : undefined,
    key: request.headers()["idempotency-key"],
    replayed: answer.headers()["idempotency-replayed"],
    retryAfter: answer.headers()["retry-after"],
    status: answer.status(),
  };
}

export function watchAnswers(page: Page, method: string, path: string): KeyedAnswer[] {
  const answers: KeyedAnswer[] = [];
  page.on("response", async (response) => {
    if (response.request().method() !== method || new URL(response.url()).pathname !== path) {
      return;
    }
    const body: unknown = await response.json().catch(() => null);
    answers.push(keyedAnswer(response.request(), response, body));
  });
  return answers;
}

async function routedAnswers<T>(
  page: Page,
  method: string,
  path: string,
  read: (request: Request, answer: Pick<APIResponse, "headers" | "status">, body: unknown) => T
): Promise<T[]> {
  const answers: T[] = [];
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      const request = route.request();
      try {
        if (request.method() !== method) return await route.fallback();
        const online = await page.evaluate(() => navigator.onLine).catch(() => false);
        if (!online || request.failure() !== null) return await route.fallback();
        let answer: APIResponse;
        try {
          answer = await route.fetch({ timeout: 0 });
        } catch (error) {
          await route.abort("failed");
          const failed = { headers: () => ({}), status: () => 0 };
          answers.push(read(request, failed, { code: "FETCH_FAILED", error: String(error) }));
          return;
        }
        const body: unknown = await answer.json().catch(() => null);
        await route.fulfill({ response: answer });
        if ((await request.response()) !== null) answers.push(read(request, answer, body));
      } catch (error) {
        if (!page.isClosed()) throw error;
      }
    }
  );
  return answers;
}

export function watchRoutedAnswers(
  page: Page,
  method: string,
  path: string
): Promise<KeyedAnswer[]> {
  return routedAnswers(page, method, path, keyedAnswer);
}

export async function dropFirstAnswer(
  page: Page,
  pattern: string,
  method: string,
  until?: Promise<unknown>
): Promise<number> {
  const { promise, resolve } = Promise.withResolvers<number>();
  let dropped = false;
  await page.route(pattern, async (route: Route) => {
    if (route.request().method() !== method || dropped) return route.fallback();
    dropped = true;
    resolve((await route.fetch()).status());
    await until;
    await route.abort("failed").catch(() => undefined);
  });
  return promise;
}

export async function holdFirstRequest(
  page: Page,
  pattern: string,
  method: string,
  until: Promise<unknown>
): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  let held = false;
  await page.route(pattern, async (route: Route) => {
    if (route.request().method() !== method || held) return route.fallback();
    held = true;
    resolve();
    await until;
    await route.abort("internetdisconnected").catch(() => undefined);
  });
  return promise;
}

export async function cutFirstAnswerBody(page: Page, method: string, path: string): Promise<void> {
  await page.addInitScript(
    ({ method, path }) => {
      const sent = window.fetch;
      let cut = false;
      const cutting = async (
        input: Parameters<typeof window.fetch>[0],
        init?: Parameters<typeof window.fetch>[1]
      ) => {
        if (cut) return sent(input, init);
        const asked = input instanceof window.Request ? input.url : String(input);
        const sentMethod = (
          init?.method ?? (input instanceof window.Request ? input.method : "GET")
        ).toUpperCase();
        const response = await sent(input, init);
        if (cut || sentMethod !== method) return response;
        if (new URL(asked, window.location.href).pathname !== path) return response;
        cut = true;
        return new window.Response(
          new ReadableStream<Uint8Array>({ start: (body) => body.error(new TypeError("cut")) }),
          { headers: response.headers, status: response.status, statusText: response.statusText }
        );
      };
      window.fetch = cutting as typeof window.fetch;
    },
    { method, path }
  );
}

export interface UploadAttempt {
  readonly code?: string;
  readonly ended?: "abort" | "error" | "load" | "timeout";
  readonly key?: string;
  readonly status?: number;
}

export async function recordUploadAttempts(
  page: Page,
  path: string
): Promise<() => Promise<UploadAttempt[]>> {
  await page.addInitScript((watched: string) => {
    type Recorded = {
      code?: string;
      ended?: "abort" | "error" | "load" | "timeout";
      key?: string;
      status?: number;
    };
    const attempts: Recorded[] = [];
    window.__dispatchUploadAttempts = attempts;
    const paths = new WeakMap<XMLHttpRequest, string>();
    const keys = new WeakMap<XMLHttpRequest, string>();
    const { open, send, setRequestHeader } = XMLHttpRequest.prototype;
    XMLHttpRequest.prototype.open = function (
      this: XMLHttpRequest,
      ...args: [method: string, url: string | URL, ...rest: unknown[]]
    ) {
      paths.set(this, new URL(String(args[1]), window.location.href).pathname);
      Reflect.apply(open, this, args);
    };
    XMLHttpRequest.prototype.setRequestHeader = function (
      this: XMLHttpRequest,
      name: string,
      value: string
    ) {
      if (name.toLowerCase() === "idempotency-key") keys.set(this, value);
      return setRequestHeader.call(this, name, value);
    };
    XMLHttpRequest.prototype.send = function (
      this: XMLHttpRequest,
      body?: Document | XMLHttpRequestBodyInit | null
    ) {
      if (paths.get(this) === watched) {
        const attempt: Recorded = { key: keys.get(this) };
        attempts.push(attempt);
        this.addEventListener("load", () => {
          attempt.ended = "load";
          attempt.status = this.status;
          try {
            const answer: unknown = JSON.parse(this.responseText);
            if (typeof answer === "object" && answer !== null && "code" in answer) {
              attempt.code = String(answer.code);
            }
          } catch {}
        });
        for (const ended of ["abort", "error", "timeout"] as const) {
          this.addEventListener(ended, () => {
            attempt.ended = ended;
          });
        }
      }
      return send.call(this, body);
    };
  }, path);
  return () => page.evaluate(() => window.__dispatchUploadAttempts ?? []);
}

type KeptStanding = "went out" | "re-pressed" | "stale" | "never out";

export function keptAgentSend(
  agent: FakeSession,
  key: string,
  body: string,
  standing: KeptStanding
): KeptWrite {
  const out = standing === "went out" || standing === "stale";
  return {
    carried: standing === "never out" ? null : "POST",
    detail: {
      draft: {
        ask: { multiple: false, options: [], urgency: "med" },
        draft: { body, replacement: "" },
      },
      mutationKey: ["agent-composer", agent.session_id],
      request: {
        ask: { multiple: false, options: [], urgency: "med" },
        draft: { body, replacement: "" },
        edit: null,
        kind: "comment",
        owner: { kind: "session", sessionId: agent.session_id },
        plainDelivery: "steer",
        replyTo: null,
        sendKey: key,
      },
    },
    key,
    keyed: true,
    kind: "composer",
    label: `Message to ${agent.title}`,
    login: "alice",
    made: "Sent",
    presentation: "composer",
    pressedAt: Date.now() - (standing === "stale" ? KEPT_SEND_RESUME_MS + 60_000 : 1_000),
    request:
      standing === "re-pressed"
        ? null
        : {
            body: { body, delivery: "steer" },
            method: "POST",
            path: `/api/v1/agents/${agent.session_id}/messages`,
          },
    sent: out,
    state: out ? { status: "sending" } : { status: "queued" },
    target: `session:${agent.session_id}`,
  };
}

export async function plantKept(page: Page, kept: KeptWrite): Promise<void> {
  await page.addInitScript(
    ({ name, value }) => {
      const planted = `e2e.planted:${name}`;
      if (window.sessionStorage.getItem(planted) !== null) return;
      window.sessionStorage.setItem(planted, "1");
      window.sessionStorage.setItem(name, value);
    },
    { name: `dispatch.write:${kept.key}`, value: JSON.stringify({ ...kept, version: 1 }) }
  );
}
