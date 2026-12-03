import {
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  DISPATCH_WEB_BUILD_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import type { BrowserContext, Page, Request } from "@playwright/test";
import {
  type BrowserInstrumentOptions,
  installBrowserInstruments,
  type PaintTarget,
  type TimingSnapshot,
  type TimingStage,
} from "../load-instruments";

const PAGE_TIMEOUT = 30_000;
const REPLY_TIMEOUT = 90_000;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const ISSUE_KEY = /^[A-Z][A-Z0-9]*-\d+$/;

export interface BrowserRunOptions {
  origin: string;
  issueKeys: readonly [string, string];
  sessionId: string;
  sample: number;
  signal: AbortSignal;
}

type Step = "inbox" | "issue-one" | "issue-two" | "live";

interface RequestTiming {
  id: number;
  path: string;
  method: string;
  observedAt: number;
  startAt?: number;
  responseAt?: number;
  endAt?: number;
  status?: number;
  failed?: boolean;
}

export interface Timeline extends TimingSnapshot {
  requests: RequestTiming[];
  omittedRequests: number;
}

interface PageReading {
  step: Step;
  press: string;
  firstMs: number;
  pressMs: number;
  timeline: Timeline;
}

interface MessageReading {
  id: string;
  sessionId: string;
  userTurnId: string;
  replyId: string;
  seq: number;
  sentAt: number;
  clickAt: number;
  receivedAt: number;
  drawnAt: number;
  timeline: { step: "live"; start: number; end: number };
}

export interface BrowserRunReading {
  build: string;
  pages: PageReading[];
  message: MessageReading;
}

interface Target {
  step: Step;
  path: string;
  query?: string;
  issueKey?: string;
  first: readonly PaintTarget[];
  press: Press;
  live?: BrowserInstrumentOptions["live"];
}

export class ExpertPathBrowserError extends Error {
  constructor(
    readonly step: Step,
    reason: string,
    readonly timeline?: Partial<Timeline>
  ) {
    super(`${step}: ${reason}`);
  }
}

interface Press {
  name: string;
  control: string;
  result: readonly PaintTarget[];
}

const INBOX_FIRST = [
  { selector: 'main [data-testid="inbox-list"] [data-inbox-row-head]' },
  { selector: 'main [data-testid="inbox-list"] section[aria-label="Inbox empty state"] p' },
  { selector: 'main [data-testid="inbox-list"] h2 button[aria-expanded="false"]' },
];
const INBOX_PRESS: Press = {
  name: "Filter",
  control: "main button[data-inbox-filter]",
  result: [{ selector: "main [data-inbox-filter-fields] button" }],
};
const ISSUE_FIRST = [{ selector: 'main [data-dashboard] [data-testid="dashboard-waiting-count"]' }];
const ISSUE_DETAILS: Press = {
  name: "Details",
  control: 'main [data-testid="issue-details-control"]',
  result: [{ selector: "[data-margin-section] h2 button" }],
};
const OUTLINE_QUERY = "?issue_page=new";
const LIVE_PRESS: Press = {
  name: "What the message box does",
  control: 'main [data-front="true"] [data-testid="agent-help"]',
  result: [{ selector: 'main [data-front="true"] [data-testid="agent-help-popover"] li' }],
};
const DELIVERY_MODE = 'main [data-front="true"] [data-testid="agent-delivery-picker"]';
const COMPOSER = 'main [data-front="true"] [data-testid="agent-composer"]';

interface RequestWatch {
  buildHeader?: Promise<string | null>;
  snapshot(): Pick<Timeline, "requests" | "omittedRequests">;
}

interface WriteGuard {
  armed: boolean;
  used: boolean;
  reason?: string;
  refused: Promise<Error>;
}

function watchRequests(page: Page, origin: string): RequestWatch {
  const requests: RequestTiming[] = [];
  const byRequest = new WeakMap<Request, RequestTiming>();
  let omittedRequests = 0;
  const watch: RequestWatch = {
    snapshot: () => ({ requests, omittedRequests }),
  };
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.origin !== origin) return;
    if (url.pathname === "/auth/whoami") {
      watch.buildHeader ??= request.headerValue(DISPATCH_WEB_BUILD_HEADER).catch(() => null);
    }
    if (requests.length >= 384) {
      omittedRequests++;
      return;
    }
    const reading = {
      id: requests.length + 1,
      method: request.method(),
      observedAt: Date.now(),
      path: url.pathname,
    };
    requests.push(reading);
    byRequest.set(request, reading);
  });
  const update = (request: Request) => {
    const reading = byRequest.get(request);
    if (reading === undefined) return;
    const { startTime, responseStart, responseEnd } = request.timing();
    if (startTime >= 0) {
      reading.startAt = startTime;
      if (responseStart >= 0) reading.responseAt = startTime + responseStart;
      if (responseEnd >= 0) reading.endAt = startTime + responseEnd;
    }
    return reading;
  };
  page.on("response", (response) => {
    const reading = update(response.request());
    if (reading !== undefined) reading.status = response.status();
  });
  page.on("requestfinished", update);
  page.on("requestfailed", (request) => {
    const reading = update(request);
    if (reading !== undefined) reading.failed = true;
  });
  return watch;
}

async function watchWrites(
  context: BrowserContext,
  page: Page,
  origin: string,
  sendPath: string,
  body: string | undefined
): Promise<WriteGuard> {
  const cdp = await context.newCDPSession(page);
  const refused = Promise.withResolvers<Error>();
  const guard: WriteGuard = { armed: false, used: false, refused: refused.promise };
  const stop = (failure: string) => {
    guard.reason ??= failure;
    refused.resolve(new Error(failure));
  };
  cdp.on("Fetch.requestPaused", async ({ request, requestId, networkId, redirectedRequestId }) => {
    try {
      if (request.method === "GET" || request.method === "HEAD") {
        await cdp.send("Fetch.continueRequest", { requestId });
        return;
      }
      const url = new URL(request.url);
      if (
        guard.armed &&
        !guard.used &&
        guard.reason === undefined &&
        body !== undefined &&
        request.method === "POST" &&
        url.origin === origin &&
        url.pathname === sendPath &&
        url.search === "" &&
        redirectedRequestId === undefined &&
        (await page.evaluate(() => window.__expertPathTiming.sendClicked()))
      ) {
        const entries = request.postDataEntries;
        const raw =
          request.postData ??
          entries?.map((part) => Buffer.from(part.bytes ?? "", "base64").toString()).join("") ??
          (networkId === undefined
            ? undefined
            : (await cdp.send("Network.getRequestPostData", { requestId: networkId })).postData);
        if (raw !== undefined) {
          const input = JSON.parse(raw) as { body?: string; delivery?: string };
          if (
            !guard.used &&
            guard.reason === undefined &&
            input.body === body &&
            input.delivery === "steer" &&
            Object.keys(input).length === 2
          ) {
            guard.used = true;
            await cdp.send("Fetch.continueRequest", { requestId });
            return;
          }
        }
      }
      const destination = url.origin === origin ? url.pathname : "(different origin)";
      stop(`blocked ${request.method} ${destination}`);
      await cdp.send("Fetch.failRequest", { requestId, errorReason: "BlockedByClient" });
    } catch {
      if (page.isClosed()) return;
      stop("blocked an ordinary request whose policy could not be read");
      await cdp
        .send("Fetch.failRequest", { requestId, errorReason: "BlockedByClient" })
        .catch(() => {});
    }
  });
  await cdp.send("Network.setBypassServiceWorker", { bypass: true });
  await cdp.send("Fetch.enable", { patterns: [{ urlPattern: "*" }] });
  return guard;
}

async function readBuild(page: Page, watch: RequestWatch): Promise<string> {
  const chunk = await page.evaluate((pattern) => {
    const entry = new RegExp(pattern);
    for (const script of document.querySelectorAll<HTMLScriptElement>(
      'script[type="module"][src]'
    )) {
      const url = new URL(script.src);
      if (url.origin === location.origin && entry.test(url.pathname)) return url.pathname;
    }
  }, DASHBOARD_ENTRY_CHUNK_PATTERN.source);
  if (chunk !== undefined) return chunk;
  const header = await watch.buildHeader;
  if (header && /^[a-zA-Z0-9._-]{1,128}$/.test(header)) return header;
  throw new Error("missing served build mark");
}

async function measurePage(
  context: BrowserContext,
  options: BrowserRunOptions,
  target: Target
): Promise<{ build: string; reading: PageReading; message?: MessageReading }> {
  const { origin, signal } = options;
  const { step, path, query, issueKey, first, live, press } = target;
  signal.throwIfAborted();
  const page = await context.newPage();
  let closing: Promise<void> | undefined;
  const close = () => {
    closing ??= page.close().catch(() => {});
  };
  signal.addEventListener("abort", close, { once: true });
  const watch = watchRequests(page, origin);
  let phase = "install browser instruments";
  let writeGuard: WriteGuard | undefined;
  let measured: { build: string; reading: PageReading; message?: MessageReading };
  const sendPath = `/api/v1/agents/${options.sessionId}/messages`;
  try {
    signal.throwIfAborted();
    writeGuard = await watchWrites(context, page, origin, sendPath, live?.body);
    const guard = writeGuard;
    const blocked = guard.refused.then((error) => {
      throw error;
    });
    const stopOnWrite = <T>(work: Promise<T>): Promise<T> => Promise.race([work, blocked]);
    await page.addInitScript(installBrowserInstruments, { origin, first, issueKey, live });
    const wait = (stage: TimingStage, timeout = PAGE_TIMEOUT) =>
      stopOnWrite(
        page.evaluate(({ stage, timeout }) => window.__expertPathTiming.wait(stage, timeout), {
          stage,
          timeout,
        })
      );
    phase = "navigate to the page";
    const navigation = await stopOnWrite(
      page.goto(new URL(`${path}${query ?? ""}`, origin).href, {
        waitUntil: "commit",
        timeout: PAGE_TIMEOUT,
      })
    );
    const landed = new URL(page.url());
    if (!navigation?.ok() || landed.origin !== origin || landed.pathname !== path)
      throw new Error();
    phase = "observe painted main content";
    await wait("first");
    phase = "read the served build";
    const build = await stopOnWrite(readBuild(page, watch));
    phase = `press ${press.name} and observe its painted result`;
    await page.evaluate(
      ({ control, result }) => window.__expertPathTiming.armPress(control, result),
      press
    );
    await stopOnWrite(page.locator(press.control).click({ timeout: PAGE_TIMEOUT }));
    await wait("press");

    let acceptedId: string | undefined;
    if (live !== undefined) {
      phase = "prepare Send with a settled session";
      await stopOnWrite(page.keyboard.press("Escape"));
      await wait("ready");
      await stopOnWrite(
        page.locator(DELIVERY_MODE).selectOption("steer", { timeout: PAGE_TIMEOUT })
      );
      await stopOnWrite(
        page.locator(`${COMPOSER} textarea[data-agent-message]`).fill(live.body, {
          timeout: PAGE_TIMEOUT,
        })
      );
      await page.evaluate(() => window.__expertPathTiming.armSend());
      const response = page.waitForResponse(
        (response) => {
          const url = new URL(response.url());
          return (
            response.request().method() === "POST" &&
            url.origin === origin &&
            url.pathname === sendPath
          );
        },
        { timeout: PAGE_TIMEOUT }
      );
      phase = "send and read the accepted message id";
      guard.armed = true;
      const [, accepted] = await stopOnWrite(
        Promise.all([page.locator(live.send).click({ timeout: PAGE_TIMEOUT }), response])
      );
      if (!guard.used || !accepted.ok()) throw new Error();
      const result = (await stopOnWrite(accepted.json())) as { id?: string };
      if (typeof result.id !== "string" || !UUID.test(result.id)) throw new Error();
      acceptedId = result.id;
      phase = "observe the matching output paint and settled turn";
      await wait("reply", REPLY_TIMEOUT);
    }
    phase = "read browser timing signals";
    const clock = await stopOnWrite(page.evaluate(() => window.__expertPathTiming.snapshot()));
    if (clock.blocked) throw new Error();
    if (clock.first === undefined || clock.press === undefined) throw new Error();
    const reading: PageReading = {
      step,
      press: press.name,
      firstMs: clock.first.at,
      pressMs: clock.press.paint.at - clock.press.input.click,
      timeline: { ...clock, ...watch.snapshot() },
    };
    if (reading.firstMs <= 0 || reading.pressMs < 0) throw new Error();
    if (live === undefined) {
      measured = { build, reading };
    } else {
      phase = "join Send, its accepted message, and its painted assistant turn";
      const { reply, send, timeOrigin } = clock;
      if (
        reply === undefined ||
        send?.pointer == null ||
        acceptedId !== reply.id ||
        send.pointer > send.click ||
        send.click > reply.received ||
        reply.received > reply.drawn.at
      ) {
        throw new Error();
      }
      measured = {
        build,
        reading,
        message: {
          sessionId: live.sessionId,
          id: reply.id,
          userTurnId: reply.userTurnId,
          replyId: reply.replyId,
          seq: reply.seq,
          sentAt: timeOrigin + send.pointer,
          clickAt: timeOrigin + send.click,
          receivedAt: timeOrigin + reply.received,
          drawnAt: timeOrigin + reply.drawn.at,
          timeline: { step: "live", start: send.pointer, end: reply.drawn.at },
        },
      };
    }
  } catch {
    signal.throwIfAborted();
    const clock = await page
      .evaluate(() => window.__expertPathTiming?.snapshot())
      .catch(() => undefined);
    throw new ExpertPathBrowserError(
      step,
      writeGuard?.reason ?? clock?.blocked ?? `could not ${phase}`,
      {
        ...clock,
        ...watch.snapshot(),
      }
    );
  } finally {
    signal.removeEventListener("abort", close);
    close();
    await closing;
  }
  signal.throwIfAborted();
  if (writeGuard?.reason !== undefined) {
    throw new ExpertPathBrowserError(step, writeGuard.reason, measured.reading.timeline);
  }
  return measured;
}

export async function measureBrowserRun(
  context: BrowserContext,
  options: BrowserRunOptions
): Promise<BrowserRunReading> {
  const origin = new URL(options.origin).origin;
  const { issueKeys, sessionId, sample } = options;
  if (
    !UUID.test(sessionId) ||
    !issueKeys.every((key) => ISSUE_KEY.test(key)) ||
    !Number.isSafeInteger(sample)
  ) {
    throw new Error("expected two issue keys, an owned session UUID, and an integer sample");
  }
  const thread = `main [data-front="true"][data-session-id="${sessionId}"] [data-testid="agent-thread"]`;
  const targets: Target[] = [
    { step: "inbox", path: "/", first: INBOX_FIRST, press: INBOX_PRESS },
    {
      step: "issue-one",
      path: `/issues/${issueKeys[0]}`,
      issueKey: issueKeys[0],
      query: OUTLINE_QUERY,
      first: ISSUE_FIRST,
      press: ISSUE_DETAILS,
    },
    {
      step: "issue-two",
      path: `/issues/${issueKeys[1]}`,
      issueKey: issueKeys[1],
      query: OUTLINE_QUERY,
      first: ISSUE_FIRST,
      press: ISSUE_DETAILS,
    },
    {
      step: "live",
      path: `/agents/${sessionId}/live`,
      first: [
        {
          selector: `${thread} :is([data-testid="agent-message-user"], [data-testid="agent-message-assistant"]) .dispatch-markdown`,
        },
      ],
      press: LIVE_PRESS,
      live: {
        sessionId,
        body: `Timing sample ${sample} for ${sessionId}. Reply with exactly one word: Ready. Do not use tools.`,
        send: `${COMPOSER} button[type="submit"]`,
        thread,
      },
    },
  ];
  const pages: PageReading[] = [];
  let build: string | undefined;
  let message: MessageReading | undefined;
  for (const target of targets) {
    const result = await measurePage(context, { ...options, origin }, target);
    if (build !== undefined && result.build !== build) {
      throw new ExpertPathBrowserError(
        target.step,
        "Dispatch served a different build during the run",
        result.reading.timeline
      );
    }
    build = result.build;
    pages.push(result.reading);
    if (result.message !== undefined) message = result.message;
  }
  if (build === undefined || message === undefined)
    throw new Error("missing the build or live message reading");
  return { build, pages, message };
}
