/**
 * What crossed the wire for a page's requests, read through a CDP session of the row's own
 * (`page.context().newCDPSession(page)`, `Network.enable`), so Chromium only. Per request id it
 * keeps the URL (`Network.requestWillBeSent`), the status the server sent
 * (`Network.responseReceivedExtraInfo`'s `statusCode`: `Network.responseReceived` reports a
 * revalidated 304 as the 200 the browser's cache held) and the bytes that crossed the wire
 * (`Network.loadingFinished`'s `encodedDataLength`), and it answers the reads of a pathname
 * recorded after a mark. A read's pathname here is its URL's, with `?shape=<shape>` where its
 * query names one (`routeOf`): the one Inbox read and its count share a URL path and are two
 * reads.
 *
 * It routes nothing. `page.route` and `routeFromHAR` turn the browser's HTTP cache off, and a
 * conditional read is one only through that cache: the browser sends `If-None-Match` with the tag
 * of the answer it holds, and a 304 is then what crosses the wire. No fixture of `e2e/test.ts` or
 * `e2e/users.ts` sets a route, so a row that takes this and sets none reads the cache as a
 * person's browser does.
 *
 * A step that expects answers and records none has measured nothing, and an assertion over every
 * answer of an empty list passes: `someAnswers` fails such a step with `UNKNOWN` instead.
 *
 * The polls the rows count run on the page's clock (`page.clock.install()` before the load), and
 * `moveClockUntil` moves it a step at a time, each step followed by the end of every read it
 * started, so a 15 s poll costs no wall time and a deadline is read on the page's own clock.
 */
import { type CDPSession, expect, type Page } from "@playwright/test";

/** The agents list, every session's row: read only while a reader of every session is open. */
export const AGENTS = "/api/v1/agents";
/** The states read of the sessions and the roles a page draws. */
export const STATES = "/api/v1/agents/states";
/** The Inbox's own list, the one Inbox read, which only the Inbox page and its drawer read. */
export const INBOX = "/api/v2/me/inbox";
/** The credential requests that wait on the reader, which the shell polls. */
export const CREDENTIALS = "/api/v1/credential-requests";
/** The one Inbox read's counts alone: the Inbox number's read off the Inbox page. */
export const INBOX_COUNT = "/api/v2/me/inbox?shape=counts";

/** The pathname `sent` and `answers` file `url` under: its path, with `?shape=<shape>` where its
 *  query names one, so a read's form of its own is its own route. */
export function routeOf(url: URL): string {
  const shape = url.searchParams.get("shape");
  return shape === null ? url.pathname : `${url.pathname}?shape=${shape}`;
}

/** One request the page sent, and what came back for it on the wire. */
export interface WireRead {
  /** Its place among the requests the session heard of, from 1: what `WireReads.mark` counts. */
  readonly seq: number;
  /** Chromium's id of the request. */
  readonly id: string;
  readonly method: string;
  readonly url: URL;
  /** The status the server sent (`responseReceivedExtraInfo`), until it is heard undefined. */
  readonly status: number | undefined;
  /** The bytes that crossed the wire for it (`loadingFinished`), until it ends undefined. */
  readonly bytes: number | undefined;
  /** Why it failed (`loadingFailed`), for a read that did. */
  readonly failed: string | undefined;
}

/** `reads`, one per line, for a step's message: each one's method, path and query, status and
 *  bytes; `none` where there are none. */
export function describeReads(reads: readonly WireRead[]): string {
  if (reads.length === 0) return "none";
  return reads
    .map((read) => {
      const ending =
        read.failed !== undefined
          ? `failed (${read.failed})`
          : `${read.status ?? "no status"} ${read.bytes === undefined ? "still out" : `${read.bytes} B`}`;
      return `#${read.seq} ${read.method} ${read.url.pathname}${read.url.search} ${ending}`;
    })
    .join("\n");
}

/** `reads`, failing the step with `UNKNOWN` where it expected some and recorded none. `what`
 *  names the answers the step expected. */
export function someAnswers(reads: readonly WireRead[], what: string): readonly WireRead[] {
  if (reads.length === 0) throw new Error(`UNKNOWN: ${what}: no answer was recorded`);
  return reads;
}

/** The page's own clock now, in epoch milliseconds: under `page.clock`, the fake clock's. */
export async function pageNow(page: Page): Promise<number> {
  return page.evaluate(() => Date.now());
}

/** The reads of one page, from the moment `recordWireReads` answered. */
export class WireReads {
  readonly #session: CDPSession;
  readonly #reads = new Map<string, { -readonly [K in keyof WireRead]: WireRead[K] }>();
  /** The server's status for an id, which Chromium may report before the request itself. */
  readonly #statuses = new Map<string, number>();
  #seq = 0;

  constructor(session: CDPSession) {
    this.#session = session;
    session.on("Network.requestWillBeSent", (event) => {
      if (!/^https?:/.test(event.request.url) || this.#reads.has(event.requestId)) return;
      this.#seq += 1;
      this.#reads.set(event.requestId, {
        bytes: undefined,
        failed: undefined,
        id: event.requestId,
        method: event.request.method,
        seq: this.#seq,
        status: this.#statuses.get(event.requestId),
        url: new URL(event.request.url),
      });
    });
    session.on("Network.responseReceivedExtraInfo", (event) => {
      this.#statuses.set(event.requestId, event.statusCode);
      const read = this.#reads.get(event.requestId);
      if (read !== undefined) read.status = event.statusCode;
    });
    session.on("Network.loadingFinished", (event) => {
      const read = this.#reads.get(event.requestId);
      if (read !== undefined) read.bytes = event.encodedDataLength;
    });
    session.on("Network.loadingFailed", (event) => {
      const read = this.#reads.get(event.requestId);
      if (read !== undefined) read.failed = event.errorText;
    });
  }

  /** The place of the newest request heard so far: the reads after it are the ones a step that
   *  takes this mark counts. */
  mark(): number {
    return this.#seq;
  }

  /** Every request sent on `pathname` after `after`, answered or not, in the order sent. */
  sent(pathname: string, after = 0): readonly WireRead[] {
    return [...this.#reads.values()]
      .filter((read) => read.seq > after && routeOf(read.url) === pathname)
      .map((read) => ({ ...read }));
  }

  /** The answers recorded on `pathname` after `after`: each request that finished with the
   *  server's status heard, in the order sent. */
  answers(pathname: string, after = 0): readonly WireRead[] {
    return this.sent(pathname, after).filter(
      (read) => read.bytes !== undefined && read.status !== undefined
    );
  }

  /** The body Chromium kept for `read`'s answer, parsed as JSON: what the page's own read of it
   *  was handed, the cached body for a 304. */
  async body(read: WireRead): Promise<unknown> {
    const { base64Encoded, body } = await this.#session.send("Network.getResponseBody", {
      requestId: read.id,
    });
    return JSON.parse(base64Encoded ? Buffer.from(body, "base64").toString("utf8") : body);
  }

  /** Waits until every request on `pathnames` the browser has sent has failed, or is answered
   *  with its status and its bytes both heard (`answers` counts no other), after a round trip on
   *  the session, so a request the page sent before the call is heard. */
  async settle(pathnames: readonly string[]): Promise<void> {
    await this.#session.send("Runtime.evaluate", { expression: "0" });
    const out = () =>
      pathnames.flatMap((pathname) =>
        this.sent(pathname).filter(
          (read) =>
            read.failed === undefined && (read.bytes === undefined || read.status === undefined)
        )
      );
    await expect
      .poll(() => describeReads(out()), { message: `reads still out on ${pathnames.join(", ")}` })
      .toBe("none");
  }

  /** Waits, on the wall clock, until `count` answers on `pathname` after `after` are recorded,
   *  and answers them; fails with `UNKNOWN` where none came. For reads the page sends without its
   *  clock moving, such as a load's; a poll's needs `moveClockUntil`. */
  async waitForAnswers(
    pathname: string,
    count: number,
    after: number,
    what: string
  ): Promise<readonly WireRead[]> {
    await expect
      .poll(() => this.answers(pathname, after).length)
      .toBeGreaterThanOrEqual(count)
      .catch(() => undefined);
    const got = someAnswers(this.answers(pathname, after), what);
    expect(got.length, `${what}:\n${describeReads(got)}`).toBeGreaterThanOrEqual(count);
    return got;
  }
}

/** Starts recording `page`'s reads: call it before the page's first load, since a request sent
 *  before it is not heard. */
export async function recordWireReads(page: Page): Promise<WireReads> {
  const session = await page.context().newCDPSession(page);
  const reads = new WireReads(session);
  await session.send("Network.enable");
  return reads;
}

/**
 * Moves `page`'s clock `stepMs` at a time from now until `done` holds, and answers how far the
 * clock had moved when it did. Before each look at `done`, every read on `pathnames` the steps
 * started has ended, so `done` reads what the last poll brought. Once the clock is `withinMs` on
 * and `done` still does not hold, it fails with `failure()`. The clock flows on its own between
 * steps too, as installed, so a step's move is the least the clock moved.
 */
export async function moveClockUntil(
  page: Page,
  reads: WireReads,
  options: {
    readonly failure: () => string;
    readonly pathnames: readonly string[];
    readonly stepMs: number;
    readonly withinMs: number;
  },
  done: () => boolean | Promise<boolean>
): Promise<number> {
  const start = await pageNow(page);
  for (;;) {
    await reads.settle(options.pathnames);
    if (await done()) return (await pageNow(page)) - start;
    // The page's clock is the deadline's own measure and no drawn state, so one reading is right.
    const moved = (await pageNow(page)) - start;
    if (moved >= options.withinMs) {
      throw new Error(
        `${options.failure()} (the page's clock moved ${moved} ms of ${options.withinMs})`
      );
    }
    await page.clock.fastForward(Math.min(options.stepMs, options.withinMs - moved));
    // TanStack's notifyManager batches its delivery on a zero-delay page timer.
    await page.clock.runFor(1);
  }
}

/** A failure for `moveClockUntil` that waits for a change made at `change` (a mark) to show on
 *  the page through the reads on `pathname`: it names the answers recorded there since, and is
 *  `UNKNOWN` where there were none. */
export function failureSince(
  reads: WireReads,
  options: {
    readonly change: number;
    readonly pathname: string;
    readonly step: string;
    readonly withinMs: number;
  }
): () => string {
  const { change, pathname, step, withinMs } = options;
  return () => {
    const answers = reads.answers(pathname, change);
    return answers.length === 0
      ? `UNKNOWN: ${step}: no answer on ${pathname} was recorded since the change`
      : `${step}, not within ${withinMs} ms of the change; the answers on ${pathname} since:\n${describeReads(answers)}`;
  };
}

/** `moveClockUntil` until `count` answers on `pathname` after `after` are recorded, and answers
 *  them: a step that waits for a poll's reads. It fails with `UNKNOWN` where none came. */
export async function moveClockUntilAnswers(
  page: Page,
  reads: WireReads,
  options: {
    readonly after: number;
    readonly count: number;
    readonly pathname: string;
    readonly stepMs: number;
    readonly what: string;
    readonly withinMs: number;
  }
): Promise<readonly WireRead[]> {
  const { after, count, pathname, what } = options;
  await moveClockUntil(
    page,
    reads,
    {
      failure: () => {
        const got = reads.answers(pathname, after);
        return got.length === 0
          ? `UNKNOWN: ${what}: no answer was recorded`
          : `${what}: ${got.length} of ${count} answers recorded:\n${describeReads(got)}`;
      },
      pathnames: [pathname],
      stepMs: options.stepMs,
      withinMs: options.withinMs,
    },
    () => reads.answers(pathname, after).length >= count
  );
  return reads.answers(pathname, after);
}
