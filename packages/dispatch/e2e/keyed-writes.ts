import type { APIResponse, Locator, Page, Request, Response, Route } from "@playwright/test";

import type { KeptWrite } from "../web/src/features/writes/write-storage";

declare global {
  interface Window {
    __dispatchTabAtLoad?: Record<string, string>;
    __dispatchUploadAttempts?: UploadAttempt[];
  }
}

/** One write the page made: its JSON body and its key, read from the `Idempotency-Key` header
 *  or from the write store for a PUT. The same action uses the same key on every attempt. */
export interface KeyedWrite<T> {
  readonly input: T;
  readonly key: string | undefined;
}

/** Says whether a body the page sent is the `T` a row reads it as. */
export type BodyShape<T> = (body: unknown) => body is T;

/** The body and the key of `request`, a write the page made. Playwright lower-cases every header
 *  name it reports. A row that reads the body's fields passes the `shape` it reads, and a body
 *  of another shape fails the row there, naming it; without one the body is `unknown`, enough for
 *  `toEqual`. */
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

/** Every `method` request the page makes to `path` from here on, in order, as body and key - a
 *  route that fulfils or aborts a request itself still lists it, since the request event fires
 *  before any route answers. */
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

/** One request the page made that is no read: its method, its path, and the key it went under,
 *  read from the `Idempotency-Key` header (a `PUT` or a `DELETE` sends none). */
export interface PageWrite {
  readonly key: string | undefined;
  readonly method: string;
  readonly path: string;
}

/** Every request but a `GET` the page makes from here on to one of `roots` or to a path under
 *  one, in order, whatever its method and route: a row that holds a surface to one route reads
 *  here a request to any other. A route that fulfils or aborts a request itself still lists it,
 *  as `watchWrites` does. */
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

/** The keys of `writes`, each once, in the order the page first sent them. The store sends an
 *  action again under its own key when its request got no answer. A write whose key was not
 *  observed is listed as `undefined`. */
export function distinctKeys(writes: readonly KeyedWrite<unknown>[]): (string | undefined)[] {
  return [...new Set(writes.map((write) => write.key))];
}

/** The first write sent under each key, in first-sent order. */
export function firstWritePerKey<T extends KeyedWrite<unknown>>(writes: readonly T[]): T[] {
  const seen = new Set<string | undefined>();
  return writes.filter(({ key }) => {
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

/** The first answer the page gets to a `method` request to `path`. */
export function answerTo(page: Page, method: string, path: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method && new URL(response.url()).pathname === path
  );
}

/** The first answer the page gets to a `method` request to `path` that Dispatch replayed from a
 *  key it already answered (`Idempotency-Replayed: ?1`). */
export function replayed(page: Page, method: string, path: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method &&
      new URL(response.url()).pathname === path &&
      response.headers()["idempotency-replayed"] === "?1"
  );
}

/** How long each turn of `runClockUntil` waits in real time, and how far it runs the page's own
 *  clock while a write is out. One number read in both places, so a change to one is a change to
 *  both: each turn runs the clock at most this far and then waits this long, and `runFor` takes
 *  real time of its own, so the page's clock never outruns the wall clock - it crawls a little
 *  behind it rather than at it, which is the pace this row needs. */
const REAL_STEP_MS = 100;

/** Runs `page`'s own clock forward in `stepMs` pieces, `REAL_STEP_MS` of real time apart,
 *  until `landing` settles, and answers what it settled with. A write between two attempts is
 *  waiting on a page `setTimeout` (`pause`, `web/src/features/writes/keyed-write.ts`) armed only
 *  once the attempt before it ended, which is after the row saw that attempt, so the clock is
 *  driven until the write moves rather than jumped once. `runFor` rather than `fastForward`:
 *  it fires a repeating timer every period it covers, where `fastForward` fires each timer once.
 *  The page's clock must be installed before it loaded (`page.clock.install()`, which leaves the
 *  clock running at real speed), so the write loop's timers are the ones driven here.
 *
 *  While a write of the page's is out the clock crawls a little behind real time instead of
 *  running at eleven times it, and it never stops: the crawling step and the wait between turns
 *  are the one `REAL_STEP_MS`, which is what holds it there. An attempt the page has heard
 *  nothing of for
 *  `KEYED_SEND_ATTEMPT_MS` of the page's own time is given up and made again under its key
 *  (`writeUnderKey`), and at the ordinary pace this loop spends `stepMs` of page time for each
 *  `REAL_STEP_MS` of real time — 1.1 s for every 0.1 s. Driven at that pace over an attempt in
 *  flight it reaches that 15 s in under a second and a half of a loaded machine's real time,
 *  abandoning the very attempt the row waits for and raising one more POST than the row counts.
 *  At the crawling pace the same 15 s costs 15 s of real time, which no answer of this harness
 *  takes. The clock crawls rather than stopping because a write that never ends must not hold
 *  the backoff of the write after it: a stopped clock fires no timer at all, and the row then
 *  waits out its whole budget for a retry that was never armed. Reads (`GET`) are left out of
 *  the reckoning: none of them is a keyed attempt, and the page holds some of them open for as
 *  long as it lives. */
export async function runClockUntil<T>(
  page: Page,
  landing: Promise<T>,
  stepMs = 1_100
): Promise<T> {
  // The writes of the page's that are out, by request: an attempt that went out before this was
  // called ends while it runs, and a tally would count that ending as one write fewer than none.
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

/** How many writes the tab keeps in its storage for a reload to resume (`dispatch.write:<key>`),
 *  leaving out read marks: a mark is a quiet write, kept as an entry of its own until Dispatch
 *  answers it, which a row about the writes the reader made does not count. */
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

/** One write the tab keeps, as a reload will read it: where it stood when it was last kept, and
 *  how long before now, on the page's own clock, it was pressed. */
export interface KeptAge {
  readonly age: number;
  readonly status: KeptWrite["state"]["status"];
}

/** Each write the tab keeps for a reload to resume, leaving out read marks as `keptWrites` does,
 *  with where it stood and how long ago it was pressed. A reload makes a write still out again on
 *  its own only within `KEPT_SEND_RESUME_MS` of its press, so a row that reloads past that reads
 *  here that the page's clock has gone past it, and that the write is still out. */
export function keptAges(page: Page): Promise<KeptAge[]> {
  return page.evaluate(() =>
    Object.entries(window.sessionStorage)
      .filter(([name]) => name.startsWith("dispatch.write:"))
      .map(([, json]): KeptWrite => JSON.parse(json))
      .filter((kept) => kept.presentation !== "quiet")
      .map((kept) => ({ age: Date.now() - kept.pressedAt, status: kept.state.status }))
  );
}

/** Records every matching PUT under the write store's own key. A PUT sends no `Idempotency-Key`
 *  (`goesUnderKey` in the API client). The store saves the key and request before sending, so
 *  read that entry while the route still holds the request and before an answer can remove it.
 *  Install this after other matching routes so it records attempts before they hold or drop them. */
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

/** The shell's one account of the writes Dispatch has not confirmed yet that no composer shows
 *  (`PendingWritesIndicator`); gone while none is pending. */
export function pendingWrites(page: Page): Locator {
  return page.getByRole("region", { name: "Pending changes" });
}

/** The tab's sessionStorage entries whose names begin with `prefix`, as the page wrote them. */
export function tabEntries(page: Page, prefix: string): Promise<Record<string, string>> {
  return page.evaluate(
    (start) =>
      Object.fromEntries(
        Object.entries(window.sessionStorage).filter(([name]) => name.startsWith(start))
      ),
    prefix
  );
}

/** The tab's sessionStorage entry `name`, parsed from the JSON the page wrote, or null where the
 *  tab keeps none. */
export async function keptEntry(page: Page, name: string): Promise<unknown> {
  const kept = await page.evaluate((key) => window.sessionStorage.getItem(key), name);
  return JSON.parse(kept ?? "null");
}

/** Keeps, as each document of `page` starts and before any script of its own runs, the tab's
 *  sessionStorage entries whose names begin with `prefix`: what the page before it left in the
 *  tab, what that page wrote as it went included, before this document can read or write any of
 *  it. `tabEntriesAtLoad` reads them from the document that kept them. */
export async function keepTabEntriesAtLoad(page: Page, prefix: string): Promise<void> {
  await page.addInitScript((start) => {
    if (window !== window.top) return;
    window.__dispatchTabAtLoad = Object.fromEntries(
      Object.entries(window.sessionStorage).filter(([name]) => name.startsWith(start))
    );
  }, prefix);
}

/** The entries `keepTabEntriesAtLoad` kept as the page's current document started, by name, as
 *  the page before it left them. */
export function tabEntriesAtLoad(page: Page): Promise<Record<string, string>> {
  return page.evaluate(() => {
    const kept = window.__dispatchTabAtLoad;
    if (kept === undefined) {
      throw new Error("this document kept no entries at its start (keepTabEntriesAtLoad)");
    }
    return kept;
  });
}

/** Fails every `method` request matching `pattern` at the connection until `end`, as a network
 *  that is down fails it: none of them reaches Dispatch. The route stays through a reload. */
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

/** One answer the page got to a write, as a row reads it: the key its request went under, its
 *  status, its error code, and the two headers a keyed answer may carry. */
export interface KeyedAnswer {
  readonly key: string | undefined;
  readonly status: number;
  readonly code?: string;
  readonly retryAfter?: string;
  readonly replayed?: string;
}

/** What a row reads of `answer`, the answer to `request`, with `body` its body as JSON (null where
 *  it holds none): the key the request went under, the status, the error code, and the two headers
 *  a keyed answer may carry. */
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

/** Every answer the page gets from here on to a `method` request to `path`, in order, read from the
 *  page's side. An attempt the page cut off itself has none, so this lists only what reached the
 *  page. An answer is listed once its body has been read, after the response event, so a row that
 *  has just awaited the response (`waitForResponse`, `replayed`) polls the list (`expect.poll`)
 *  rather than reading it once. The body can be gone by then: a page done with the answer before
 *  Playwright asks the browser for its body leaves the browser none (`Network.getResponseBody`: "No
 *  data found for resource with given identifier"), and the answer is then listed with no code. A
 *  row that reads the code takes `watchRoutedAnswers`; this one is for a row whose request must
 *  stay the browser's own: an upload the browser paces, a request made while the context is
 *  offline, or one the page gives up on while Dispatch still runs it. */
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

/**
 * Every answer the page gets from here on to a `method` request to `path`, in order, each as `read`
 * reads it, read from the row's side: a route takes Dispatch's answer (`route.fetch`), hands that
 * one answer to the page (`route.fulfill`), and lists it once the page has it, with the whole body
 * it was given. An attempt the page cut off itself is listed with none: `route.fulfill` does not
 * fail for it, so the request's own response, which it then lacks, decides. A row polls the list
 * (`expect.poll`) as it would `watchAnswers`'s.
 *
 * The route's fetch is Playwright's, outside the browser's network, so two requests stay the
 * browser's to answer, since a fetch from here would reach Dispatch for both: one the page gave up
 * on while an earlier route held it, and one made while the context is offline (`setOffline`),
 * which the page reads in `navigator.onLine`. A request whose fetch from here fails is never sent
 * again, since it may have reached Dispatch before the fetch failed: the page is told it failed,
 * as on a dropped connection (`route.abort`), and the failure is listed as its answer, of status 0
 * and code `FETCH_FAILED`. A route the caller adds afterwards runs first: an outage that fails a
 * request keeps it from here, and one that passes it on (`route.fallback`) leaves it to this one.
 */
export async function routedAnswers<T>(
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
        // A page closed with the request still out has nothing left to answer.
        if (!page.isClosed()) throw error;
      }
    }
  );
  return answers;
}

/** `routedAnswers` of each answer as a `KeyedAnswer`: `watchAnswers`, with every answer's body. */
export function watchRoutedAnswers(
  page: Page,
  method: string,
  path: string
): Promise<KeyedAnswer[]> {
  return routedAnswers(page, method, path, keyedAnswer);
}

/** Lets the first `method` request matching `pattern` through to Dispatch and drops its answer,
 *  as a connection lost on the way back drops it; every later request goes through untouched.
 *  With `until`, the page is left waiting on the dropped answer until that settles (a reload
 *  cancels the request first), rather than told at once that it failed. Resolves with the status
 *  Dispatch answered the dropped request, as soon as Dispatch answers it. */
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
    // A reload cancelled the request already; there is nothing left to answer.
    await route.abort("failed").catch(() => undefined);
  });
  return promise;
}

/** Holds the first `method` request matching `pattern` away from Dispatch, unanswered, until
 *  `until` settles, then fails it at the connection, as a network that has gone silent loses it:
 *  it never reaches Dispatch, and the page waits on it meanwhile, so it starts no other attempt of
 *  its write until that attempt's silence runs out (`KEYED_SEND_ATTEMPT_MS`, 15 s, in
 *  `web/src/features/writes/keyed-write.ts`). Every later request goes through untouched. Resolves
 *  once the request is held. */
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
    // A reload cancelled the request already; there is nothing left to fail.
    await route.abort("internetdisconnected").catch(() => undefined);
  });
  return promise;
}

/** Hands the page the first `method` answer on `path` over a body that errors as it is read,
 *  under that answer's own status and headers, as a connection lost under an answer's body does:
 *  Dispatch made the write and the page learns nothing of what it did. Every later answer is
 *  the page's own.
 *
 *  Why not a `page.route`: Playwright fulfils a route with a body Chromium hands the page as it
 *  was given, so neither a `Content-Encoding` the body does not honour nor a short
 *  `Content-Length` makes a body the page cannot read - the page reads both bodies whole. The cut
 *  therefore goes where the page reads the answer, over the `fetch` the API client calls
 *  (`createApiClient`), from before the page loads. The request itself is the real one, so
 *  Playwright's network events and the row's `watchWrites` list it as any other. */
export async function cutFirstAnswerBody(page: Page, method: string, path: string): Promise<void> {
  await page.addInitScript(
    ({ method, path }) => {
      const sent = window.fetch;
      let cut = false;
      // Every name of the page's own is read off `window`: this module's `Request` and
      // `Response` are Playwright's.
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

/** One attempt of an upload as the page's own `XMLHttpRequest` saw it: the key it went under and
 *  how it ended - `load`, with Dispatch's status and error code; `error`, the connection failed;
 *  `abort`, the page gave it up; `timeout`. `ended` is unset while it is still out. */
export interface UploadAttempt {
  readonly code?: string;
  readonly ended?: "abort" | "error" | "load" | "timeout";
  readonly key?: string;
  readonly status?: number;
}

/** Records, from before the page loads, every `XMLHttpRequest` it sends to `path` (the transport
 *  of its uploads, `xhrUpload`) as the request itself saw it, beside the page's own listeners:
 *  Playwright's network events report a request the engine handed the page an answer to and one
 *  whose connection failed in each engine's own terms, where the page reads only `load` or
 *  `error`. Returns a reader of what was recorded, in send order. */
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
          } catch {
            // An answer that is not JSON carries no code.
          }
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
