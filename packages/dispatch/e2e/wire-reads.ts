import { type CDPSession, expect, type Page } from "@playwright/test";

export const AGENTS = "/api/v1/agents";
export const STATES = "/api/v2/agents/states";
export const INBOX = "/api/v2/me/inbox";
export const CREDENTIALS = "/api/v2/me/credential-requests";
export const CREDENTIAL_COUNT = "/api/v2/me/credential-requests?state=pending&limit=0";
export const INBOX_COUNT = "/api/v2/me/inbox?shape=counts";

export function routeOf(url: URL): string {
  if (url.pathname === CREDENTIALS && url.searchParams.has("state")) {
    return `${CREDENTIALS}${url.search}`;
  }
  const shape = url.searchParams.get("shape");
  return shape === null ? url.pathname : `${url.pathname}?shape=${shape}`;
}

export interface WireRead {
  readonly seq: number;
  readonly id: string;
  readonly method: string;
  readonly url: URL;
  readonly status: number | undefined;
  readonly bytes: number | undefined;
  readonly failed: string | undefined;
}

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

export function someAnswers(reads: readonly WireRead[], what: string): readonly WireRead[] {
  if (reads.length === 0) throw new Error(`UNKNOWN: ${what}: no answer was recorded`);
  return reads;
}

export async function pageNow(page: Page): Promise<number> {
  return page.evaluate(() => Date.now());
}

export class WireReads {
  readonly #session: CDPSession;
  readonly #reads = new Map<string, { -readonly [K in keyof WireRead]: WireRead[K] }>();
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

  mark(): number {
    return this.#seq;
  }

  sent(pathname: string, after = 0): readonly WireRead[] {
    return [...this.#reads.values()]
      .filter((read) => read.seq > after && routeOf(read.url) === pathname)
      .map((read) => ({ ...read }));
  }

  answers(pathname: string, after = 0): readonly WireRead[] {
    return this.sent(pathname, after).filter(
      (read) => read.bytes !== undefined && read.status !== undefined
    );
  }

  async body(read: WireRead): Promise<unknown> {
    const { base64Encoded, body } = await this.#session.send("Network.getResponseBody", {
      requestId: read.id,
    });
    return JSON.parse(base64Encoded ? Buffer.from(body, "base64").toString("utf8") : body);
  }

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

export async function recordWireReads(page: Page): Promise<WireReads> {
  const session = await page.context().newCDPSession(page);
  const reads = new WireReads(session);
  await session.send("Network.enable");
  return reads;
}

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
    const moved = (await pageNow(page)) - start;
    if (moved >= options.withinMs) {
      throw new Error(
        `${options.failure()} (the page's clock moved ${moved} ms of ${options.withinMs})`
      );
    }
    await page.clock.fastForward(Math.min(options.stepMs, options.withinMs - moved));
    await page.clock.runFor(1);
  }
}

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
