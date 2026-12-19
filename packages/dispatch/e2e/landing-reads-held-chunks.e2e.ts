/**
 * No read of a cold landing waits on a lazy chunk: each page and shape the landing row drives
 * (`e2e/landing-reads.e2e.ts`, `PAGES` of `e2e/landing-reads-seed.ts`) sends every read of its
 * first two waves before any lazy chunk has arrived.
 *
 * Why this row exists. Every page is held to two waves of reads, and a read that waits on a lazy
 * chunk breaks that wherever the chunk arrives after the landing has answered, as it does on a slow
 * link: the read goes out only once the chunk's code runs, a wave after the reads beside it. The
 * rows that hold one chunk each - the Markdown engine's (`e2e/landing-reads-held-engine.e2e.ts`),
 * the margin's (`e2e/landing-reads-held-margin.e2e.ts`) and Dashboard's (a landing of the landing
 * row) - catch a read that waits on that one chunk.
 * This row holds every lazy chunk of every landing at once, so a read that waits on any of them is
 * named, whichever chunk it is.
 *
 * What it does. Each landing is loaded twice, each time in a browser context of its own
 * (`openLanding`), with the reader's state the landing sets up and without the chunk the landing
 * row holds for one of them. The free load holds no chunk: its reads are recorded until the
 * landing's own content is visible and grouped into waves, and the reads of its first two waves
 * are the ones the page must send with its entry alone; it then records on until its network is
 * quiet, so a read it sends after its content shows still counts as one it sends. The held load
 * holds every lazy chunk - every script under `/assets/` that the entry does not name - until its
 * network has been quiet for `QUIET_MS` after the landing answered; its reads are the ones it sent
 * before it let any chunk go. Then it lets them go and waits for the landing's content, so the
 * page ends drawn and its context closes cleanly. Neither load lets a write through
 * (`holdWrites`).
 *
 * The entry is what `index.html` of the server the row talks to names: its module script and
 * every chunk it names as `<link rel="modulepreload">`, read once at the start of the row
 * (`entryOf`) rather than written here, since each build names its chunks by their hash. The
 * browser's own parser reads the page (`DOMParser`), so the entry is the elements the browser
 * reads in it, and a comment of the page that names a script in prose names none.
 *
 * What it holds. For each landing: each read of the free load's first two waves that the held
 * load did not send, a read that waits on a chunk; and each read the held load sent that the free
 * load never sent, which is waste. It fails where either list is not empty for any landing, and
 * first where it drove other landings than `PAGES` names. A read that waits on a chunk fails only
 * a landing the page-wave bound covers: the landing row marks the one it does not
 * (`wavesUnbounded`, Settings, whose page reads go out once its chunk has loaded, beside the
 * landing read since the entry preloads the page at its address, `preloadRouteAt`); the report
 * still lists that landing's waits, and the shell's reads, which every landing makes, are held
 * by every other one. What a READ and a WAVE are is what `e2e/landing-reads.e2e.ts` says they
 * are (`e2e/landing-waves.ts`).
 *
 * @stack real it loads each cold landing free and with its lazy chunks held against the real
 * server, whose answers decide when each read can start, which a recording cannot answer for
 */
import { once } from "node:events";

import type { LandingResponse } from "../web/src/api/types";
import { baseUrl, createComment, createIssue, createProject, listComments } from "./api";
import { expectTimeout } from "./expect-timeout";
import { inboxRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { isLanding, watchLandings } from "./landing";
import {
  credentialOrderFaults,
  type Landing,
  landingsOf,
  openLanding,
  PAGES,
} from "./landing-reads-seed";
import { seedWorld } from "./landing-reads-world";
import {
  drawnScope,
  initialRegistryScope,
  requestedScope,
  type ScopeEvidence,
  scopeEvidence,
  scopeFaults,
  scopeReport,
} from "./landing-scope";
import {
  isServerPath,
  type Read,
  recordReads,
  stamp,
  WAVE_BOUND,
  waterfall,
  wavesOf,
} from "./landing-waves";
import { issueReferenceName, type NamedIssue } from "./reference-surfaces";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Page,
  type Request,
  type Route,
  test,
} from "./test";

/** How long the network must stay quiet - no request in flight but what the load holds, and none
 *  started - before the held load lets its chunks go, and before the free load stops recording.
 *  A read the page sends with its entry alone after an answer goes out in the commit that answer
 *  starts, and the longest this row knows a commit to stand behind its answer is React's fallback
 *  throttle, which holds a reveal up to 300 ms after a fallback commit
 *  (`e2e/landing-reads-arrived-chunks.e2e.ts`). A second is more than three times that, and far
 *  inside the 15 s the page's agent registry and credential reads poll at
 *  (`AGENT_REGISTRY_POLL_MS`, `CREDENTIAL_POLL_INTERVAL_MS` in `web/src`), so a load reaches it. */
const QUIET_MS = 1_000;

/** The entry of the build the row talks to, as its `index.html` names it. */
interface Entry {
  /** The path of each module script, the one Vite writes. */
  readonly scripts: readonly string[];
  /** The path of each chunk it names as `<link rel="modulepreload">`. */
  readonly preloads: readonly string[];
  /** Every path above: the scripts no load holds. */
  readonly paths: ReadonlySet<string>;
}

/** The entry `index.html` of the server at `origin` names: its module scripts and its module
 *  preloads, each resolved against `origin`. The page is parsed by the browser's own parser
 *  (`DOMParser`), in a page of a fresh context of `browser` that loads nothing of the app
 *  (`about:blank`): a comment is no element, so nothing the page says in prose reads as a script.
 *  It refuses a page that names no module script, since every script would then read as a lazy
 *  chunk and the held load would hold the entry itself. */
async function entryOf(browser: Browser, origin: string): Promise<Entry> {
  const address = new URL("/", origin);
  const response = await fetch(address);
  const html = await response.text();
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    // A parsed document runs none of its scripts and fetches nothing it names.
    const { preloads, scripts } = await page.evaluate(
      ({ markup, server }) => {
        const parsed = new DOMParser().parseFromString(markup, "text/html");
        const paths = (selector: string, attribute: string): string[] =>
          Array.from(parsed.querySelectorAll(selector)).flatMap((element) => {
            const value = element.getAttribute(attribute);
            return value === null ? [] : [new URL(value, server).pathname];
          });
        return {
          preloads: paths('link[rel~="modulepreload"][href]', "href"),
          scripts: paths('script[type="module"][src]', "src"),
        };
      },
      { markup: html, server: origin }
    );
    if (!response.ok || scripts.length === 0) {
      throw new Error(
        `${address} answered ${response.status} and names no module script:\n${html}`
      );
    }
    return { paths: new Set([...scripts, ...preloads]), preloads, scripts };
  } finally {
    await context.close();
  }
}

/** Whether a request for `pathname` is one for a lazy chunk: a script of the build's assets that
 *  the entry does not name. The hold and the quiet both read it, so they agree on what is held. */
function isLazyChunk(pathname: string, entry: Entry): boolean {
  return pathname.startsWith("/assets/") && pathname.endsWith(".js") && !entry.paths.has(pathname);
}

/** Whether `request` is a write: a request to the server that is no GET. */
function isWrite(request: Request): boolean {
  return request.method() !== "GET" && isServerPath(new URL(request.url()).pathname);
}

/** How long each of a hold's two waits at its close waits for its route to refuse every write the
 *  load's context issued (`HeldWrites.close`): a refusal is one message to the browser and its
 *  answer, which take milliseconds, so a second is far past it and still short against the row's
 *  budget. */
const WRITES_END_MS = 1_000;

/** A write by its method and its path with the query string. */
function writeName(request: Request): string {
  const { pathname, search } = new URL(request.url());
  return `${request.method()} ${pathname}${search}`;
}

/** The writes a load holds (`holdWrites`): each by method and path, and the hold's close. */
interface HeldWrites {
  /** Each write the page made while the hold stood, by method and path, in the order it made
   *  them. */
  readonly writes: readonly string[];
  /** Ends the hold and closes its context with no write let through: refuses every write still
   *  held and every write made after, waits up to `WRITES_END_MS` until the route has refused
   *  every write the context issued, moves `tab` to `about:blank` while the route still stands,
   *  waits so once more, and only then closes the context. Answers each write still unrefused at
   *  the second wait, by method and path; called again, it answers the same. */
  readonly close: (tab: Page) => Promise<readonly string[]>;
}

/**
 * Holds every write `context`'s page makes from now on, so none reaches the server: each stays
 * stalled while the load runs, and `close` refuses every one of them, and every write made after
 * it, before it closes the load's context.
 *
 * A cold landing writes nothing to draw, but a page left on the screen does: a thread's read mark
 * once its newest reply has been on the screen for a second (`useMarkThreadRead`, `DWELL_MS` in
 * `web/src/features/shell/useDwell.ts`), and an issue's once its outline's end has. Each load here
 * stays on the screen past that second - the held load for `QUIET_MS` before its chunks go, the
 * free load for as long after its content shows - so a write let through could change what the
 * next load of the same reader opens: the held load would open a thread already read, which reads
 * no unread set, and an issue read through a later event, whose unread boundary is another read.
 * Its answer would also start reads (`invalidateQueries`) that no landing makes: a read again of
 * the reader's threads, which the landing carried, would stand as waste. Held, every load opens
 * the world the seed left, and a landing's two loads are compared over the same reads.
 *
 * A held write is left stalled rather than refused while the load runs, since the page reads a
 * refusal and could read again on it. The app sends every `PUT` with `keepalive`
 * (`web/src/api/client.ts`), and a keepalive request outlives its page, so this route must stand,
 * and the page with it, until the context is gone: Playwright continues a write a route stalls
 * once that route is taken down (`unrouteAll`; `Route.removeHandler` in playwright-core 1.64.1),
 * and continues on its own a write that pauses after its page's frames have gone, which no route
 * sees (`CRNetworkManager._onRequest`, for a request of no frame it knows). So `close`
 * marks the hold ended, refuses each stalled write and every write made after it at once, and
 * waits until the route has refused every write the context issued (each `request` event
 * `isWrite` names), with no page closed and no route taken down. It then moves the page to
 * `about:blank` while the route still stands, so no app code runs as the context goes and a write
 * the page makes as it leaves meets the ended hold and is refused, and waits on the route once
 * more before it closes the context.
 */
async function holdWrites(context: BrowserContext): Promise<HeldWrites> {
  const writes: string[] = [];
  const stalled: Route[] = [];
  // Every write the context issued, and those the route has refused.
  const issued = new Set<Request>();
  const refused = new Set<Request>();
  let ended = false;
  // Ends a wait for the route to refuse every issued write, while one is out.
  let allRefused: (() => void) | undefined;
  let closing: Promise<readonly string[]> | undefined;
  const settle = (): void => {
    if (allRefused !== undefined && [...issued].every((request) => refused.has(request))) {
      allRefused();
    }
  };
  // A refusal the browser turns down - the page ended the request itself - leaves nothing to
  // refuse, so the write counts as refused all the same.
  const refuse = async (route: Route): Promise<void> => {
    await route.abort().catch(() => undefined);
    refused.add(route.request());
    settle();
  };
  context.on("request", (request) => {
    if (isWrite(request)) issued.add(request);
  });
  await context.route(
    (url) => isServerPath(url.pathname),
    async (route) => {
      const request = route.request();
      if (!isWrite(request)) {
        // A read the context's close overtakes has nowhere left to go.
        await route.continue().catch(() => undefined);
        return;
      }
      if (ended) {
        await refuse(route);
        return;
      }
      writes.push(writeName(request));
      stalled.push(route);
    }
  );
  /** Waits up to `WRITES_END_MS` until the route has refused every write the context issued, and
   *  answers each it has not refused by then. */
  const refusedWithin = async (): Promise<readonly string[]> => {
    const wait = Promise.withResolvers<void>();
    allRefused = wait.resolve;
    settle();
    await Promise.race([wait.promise, once(AbortSignal.timeout(WRITES_END_MS), "abort")]);
    allRefused = undefined;
    return [...issued].filter((request) => !refused.has(request)).map(writeName);
  };
  const close = async (tab: Page): Promise<readonly string[]> => {
    try {
      ended = true;
      await Promise.all(stalled.map(refuse));
      await refusedWithin();
      // A page already gone has nothing left to move.
      await tab.goto("about:blank").catch(() => undefined);
      return await refusedWithin();
    } finally {
      await context.close();
    }
  };
  return {
    close: (tab) => {
      closing ??= close(tab);
      return closing;
    },
    writes,
  };
}

/** The quiet of a load's network, as `watchQuiet` reads it. */
interface QuietWatch {
  /** Starts the count of quiet: from here on the network is quiet once no watched request has
   *  been in flight, and none has started, for `QUIET_MS`. */
  readonly arm: () => void;
  /** Whether the network went quiet after `arm` within `expectTimeout` of this call, the bound a
   *  row's wait outside `expect` takes (`e2e/expect-timeout.ts`): a load that never does is named
   *  then rather than at the row's own timeout. */
  readonly quiet: () => Promise<boolean>;
}

/** Watches every request of `context` from now on but those `held` names, which never end while
 *  the load holds them. */
function watchQuiet(context: BrowserContext, held: (request: Request) => boolean): QuietWatch {
  const inFlight = new Set<Request>();
  const quiet = Promise.withResolvers<void>();
  let armed = false;
  let timer: Timer | undefined;
  // Each request that starts or ends counts the quiet from its start again, and the count runs
  // only while it is armed and nothing watched is in flight.
  const settle = (): void => {
    clearTimeout(timer);
    timer = armed && inFlight.size === 0 ? setTimeout(quiet.resolve, QUIET_MS) : undefined;
  };
  const ended = (request: Request): void => {
    if (inFlight.delete(request)) settle();
  };
  context.on("request", (request) => {
    if (held(request)) return;
    inFlight.add(request);
    settle();
  });
  context.on("requestfinished", ended);
  context.on("requestfailed", ended);
  return {
    arm: () => {
      armed = true;
      settle();
    },
    quiet: async () => {
      const went = await Promise.race([
        quiet.promise.then(() => true),
        once(AbortSignal.timeout(expectTimeout), "abort").then(() => false),
      ]);
      armed = false;
      clearTimeout(timer);
      return went;
    },
  };
}

/** What a load that never drew `landing`'s own content fails with. */
function neverDrew(landing: Landing<string>): string {
  const never = `${landing.name} never drew its own content`;
  return landing.opens === undefined ? never : `${never}: ${landing.opens}`;
}

/** What the free load of one landing sent. */
interface FreeLoad {
  /** Its first two waves, each in start order. */
  readonly waves: readonly (readonly Read[])[];
  /** Every read it sent, until its network was quiet after its content showed. */
  readonly sent: readonly Read[];
  /** The reads it started by the time its content showed, the window the landing row groups into
   *  waves. */
  readonly contentReads: readonly Read[];
  readonly scope: ScopeEvidence;
  /** Whether its network went quiet after its content showed; where it did not, `sent` holds what
   *  it sent until the bound. */
  readonly quiet: boolean;
  /** The writes it held (`holdWrites`). */
  readonly writes: readonly string[];
  /** The writes its route had not refused when its context closed, which may have reached the
   *  server (`HeldWrites.close`). */
  readonly unrefused: readonly string[];
}

/** Loads `landing` with every chunk free and records what it sends. */
async function freeLoad(browser: Browser, landing: Landing<string>): Promise<FreeLoad> {
  const { context, tab } = await openLanding(browser, landing, { withHold: false });
  let holding: HeldWrites | undefined;
  try {
    holding = await holdWrites(context);
    const network = watchQuiet(context, isWrite);
    const from = performance.now();
    const reads = recordReads(tab, from);
    await tab.goto(landing.address);
    await expect(landing.content(tab), neverDrew(landing)).toBeVisible();
    const until = performance.now() - from;
    network.arm();
    const quiet = await network.quiet();
    // The window's reads are the ones started by its close. They are grouped once the network is
    // quiet, when each has its answer, as the landing row groups its reads after theirs; an answer
    // that came after the close comes after every read of the window started, so it cuts no wave.
    const contentReads = reads.filter((read) => read.startedAt <= until);
    const waves = wavesOf(contentReads).slice(0, 2);
    const sent = [...reads];
    const scope = scopeEvidence(sent, await drawnScope(tab), await initialRegistryScope(tab));
    const unrefused = await holding.close(tab);
    return {
      contentReads,
      quiet,
      scope,
      sent,
      unrefused,
      waves,
      writes: [...holding.writes],
    };
  } finally {
    // The hold closes the context once no write can get through (`holdWrites`); it answers the
    // same here where the load closed it above.
    await (holding === undefined ? context.close() : holding.close(tab));
  }
}

/** What the held load of one landing sent before it let its chunks go. */
interface HeldLoad {
  /** Every read it sent before it let any chunk go. */
  readonly sent: readonly Read[];
  /** Reads inside the same first-content-visible boundary as the normal landing row. */
  readonly contentReads: readonly Read[];
  readonly scope: ScopeEvidence;
  /** Exact selected membership, captured while chunks are still held, before a late first
   *  scoped request could make the post-release initial-scope snapshot look complete. */
  readonly selectedScope: Pick<ScopeEvidence, "initial" | "registered"> | undefined;
  /** The lazy chunks it held by then, in the order the page asked for them. */
  readonly chunks: readonly string[];
  /** When the landing answered, from the navigation; undefined where it never did. */
  readonly landedAt: number | undefined;
  /** When it let its chunks go, from the navigation. */
  readonly releasedAt: number;
  /** Whether its network went quiet after the landing answered; where it did not, it let its
   *  chunks go at the bound. */
  readonly quiet: boolean;
  /** The writes it held (`holdWrites`). */
  readonly writes: readonly string[];
  /** The writes its route had not refused when its context closed, which may have reached the
   *  server (`HeldWrites.close`). */
  readonly unrefused: readonly string[];
}

/** Loads `landing` with every lazy chunk held until its network is quiet after the landing has
 *  answered, and records what it sends before it lets them go. */
async function heldLoad(
  browser: Browser,
  landing: Landing<string>,
  entry: Entry
): Promise<HeldLoad> {
  const { context, tab } = await openLanding(browser, landing, { withHold: false });
  let holding: HeldWrites | undefined;
  try {
    holding = await holdWrites(context);
    const release = Promise.withResolvers<void>();
    const chunks: string[] = [];
    await context.route(
      (url) => isLazyChunk(url.pathname, entry),
      async (route) => {
        chunks.push(new URL(route.request().url()).pathname);
        await release.promise;
        // A chunk the context's close overtakes has nowhere left to go.
        await route.continue().catch(() => undefined);
      }
    );
    const network = watchQuiet(
      context,
      (request) => isWrite(request) || isLazyChunk(new URL(request.url()).pathname, entry)
    );
    const from = performance.now();
    let landedAt: number | undefined;
    context.on("response", (response) => {
      if (!isLanding(new URL(response.url()))) return;
      landedAt ??= performance.now() - from;
      network.arm();
    });
    const reads = recordReads(tab, from);
    const contentShown = landing
      .content(tab)
      .waitFor({ state: "visible" })
      .then(
        () => ({ at: performance.now() - from }),
        (error: unknown) => ({ error })
      );
    // The navigation is over once its document answers: the `load` it waits for by default can
    // wait on a held chunk's preload, which only the quiet below lets go.
    await tab.goto(landing.address, { waitUntil: "commit" });
    const quiet = await network.quiet();
    const selectedInitial =
      landing.expectedScope === undefined ? undefined : await initialRegistryScope(tab);
    // Nothing the page asks for has started for `QUIET_MS`, so these are every read it sent
    // before any chunk came, and no read its chunks start is among them.
    const sent = [...reads];
    const selectedScope =
      landing.expectedScope === undefined
        ? undefined
        : {
            initial: selectedInitial ?? { roles: [], sessions: [] },
            registered: requestedScope(sent),
          };
    const heldChunks = [...chunks];
    const releasedAt = performance.now() - from;
    release.resolve();
    await expect(
      landing.content(tab),
      `${neverDrew(landing)} once its held chunks were let go`
    ).toBeVisible();
    const content = await contentShown;
    if ("error" in content) throw content.error;
    const contentReads = reads.filter((read) => read.startedAt <= content.at);
    await expect
      .poll(async () => (await drawnScope(tab)).unresolved, {
        message: `${landing.name}: every drawn session has its final name and state`,
      })
      .toEqual([]);
    const scope = scopeEvidence(sent, await drawnScope(tab), await initialRegistryScope(tab));
    const unrefused = await holding.close(tab);
    return {
      chunks: heldChunks,
      contentReads,
      landedAt,
      quiet,
      releasedAt,
      scope,
      selectedScope,
      sent,
      unrefused,
      writes: [...holding.writes],
    };
  } finally {
    // The hold closes the context once no write can get through (`holdWrites`); it answers the
    // same here where the load closed it above.
    await (holding === undefined ? context.close() : holding.close(tab));
  }
}

/** One landing's two loads, compared. */
interface Comparison {
  readonly landing: Landing<string>;
  readonly free: FreeLoad;
  readonly held: HeldLoad;
  /** Each read of the free load's first two waves that the held load did not send, with the wave
   *  it first stood in on the free load: a read that waits on a chunk. */
  readonly waits: readonly { readonly read: string; readonly wave: number }[];
  /** Each read the held load sent that the free load never sent: waste. */
  readonly waste: readonly string[];
}

/** A read's identity as the page asks it: its method and its path with the query string. Every
 *  read `recordReads` keeps is a GET. */
function identity(read: Read): string {
  return `GET ${read.path}`;
}

/** Compares `landing`'s two loads by the identity of their reads, each identity once. A read the
 *  free load sends twice in its first two waves is one read, listed with the wave of its first
 *  send, and waits on a chunk only where the held load did not send it even once: the page holds
 *  that read's answer from its first send, so a second send that waits on a chunk is no read the
 *  page waits for. In the same way a read the held load sends twice is waste only where the free
 *  load never sent it at all. */
function compare(landing: Landing<string>, free: FreeLoad, held: HeldLoad): Comparison {
  const heldSent = new Set(held.sent.map(identity));
  const freeSent = new Set(free.sent.map(identity));
  const waits = new Map<string, number>();
  for (const [index, wave] of free.waves.entries()) {
    for (const read of wave) {
      const sent = identity(read);
      if (!heldSent.has(sent) && !waits.has(sent)) waits.set(sent, index + 1);
    }
  }
  return {
    free,
    held,
    landing,
    waits: [...waits].map(([read, wave]) => ({ read, wave })),
    waste: [...heldSent].filter((sent) => !freeSent.has(sent)),
  };
}

/** One landing's part of the printed block: the counts, the free load's first two waves, what
 *  the held load held and sent, the writes each load held and left unrefused, and both lists. */
function reportOf({ free, held, landing, waits, waste }: Comparison): string {
  const firstTwo = free.waves.flat();
  const landed = held.landedAt === undefined ? "never" : stamp(held.landedAt);
  const quiet = held.quiet
    ? `quiet for ${QUIET_MS} ms`
    : `not quiet for ${QUIET_MS} ms within ${expectTimeout} ms`;
  const lines = [
    `${landing.name} (${landing.address}): ${firstTwo.length} reads in the free load's first ` +
      `two waves, ${held.sent.length} sent by the held load before it let any chunk go`,
    waterfall(free.waves),
    `  free ${scopeReport(free.scope)}`,
    `  held ${scopeReport(held.scope)}`,
    ...(held.selectedScope === undefined
      ? []
      : [`  held selected scope before chunk release ${JSON.stringify(held.selectedScope)}`]),
    ...(free.quiet ? [] : [`  free load: not quiet for ${QUIET_MS} ms after its content showed`]),
    `  held load: landing answered ${landed}, ${quiet}, ${held.chunks.length} chunk(s) let go ` +
      `at ${stamp(held.releasedAt)}: ${held.chunks.join(", ") || "none"}`,
    ...held.sent.map(
      (read) =>
        `  held  started ${stamp(read.startedAt)}  answered ${stamp(read.respondedAt)}  ` +
        identity(read)
    ),
    ...(free.writes.length === 0 ? [] : [`  writes the free load held: ${free.writes.join(", ")}`]),
    ...(held.writes.length === 0 ? [] : [`  writes the held load held: ${held.writes.join(", ")}`]),
    ...(free.unrefused.length === 0
      ? []
      : [`  writes the free load left unrefused at its close: ${free.unrefused.join(", ")}`]),
    ...(held.unrefused.length === 0
      ? []
      : [`  writes the held load left unrefused at its close: ${held.unrefused.join(", ")}`]),
    `  waits on a chunk: ${waits.length === 0 ? "none" : ""}`,
    ...waits.map(({ read, wave }) => `    wave ${wave}  ${read}`),
    `  waste: ${waste.length === 0 ? "none" : ""}`,
    ...waste.map((read) => `    ${read}`),
  ];
  return lines
    .filter((line) => line !== "")
    .map((line) => line.trimEnd())
    .join("\n");
}

/** What fails one landing: either list not empty (the waits only where the page-wave bound covers
 *  the landing, `wavesUnbounded`), a held load that never went quiet, a hold that reached no route
 *  chunk of a page that has one, which would leave the check holding nothing that page draws with,
 *  and a load that closed its context with a write its route had not refused. */
function faultsOf({ free, held, landing, waits, waste }: Comparison, entry: Entry): string[] {
  const faults: string[] = [];
  if (JSON.stringify(free.scope.initial) !== JSON.stringify(held.scope.initial)) {
    faults.push(
      `${landing.name}: free and held initial session/role scopes differ: ${JSON.stringify(free.scope.initial)} vs ${JSON.stringify(held.scope.initial)}`
    );
  }
  if (landing.expectedScope !== undefined) {
    const expected = {
      roles: [...landing.expectedScope.roles].sort(),
      sessions: landing.expectedScope.sessions.map((session) => session.id).sort(),
    };
    for (const kind of ["initial", "registered"] as const) {
      const selected = held.selectedScope?.[kind];
      if (JSON.stringify(selected) !== JSON.stringify(expected)) {
        faults.push(
          `${landing.name} held: ${kind} scope before chunk release must name exactly the selected sessions and roles: ` +
            `${JSON.stringify(selected)} vs ${JSON.stringify(expected)}`
        );
      }
    }
  }
  if (landing.credentialSessions !== undefined) {
    const waves = wavesOf(held.contentReads);
    if (waves.length > WAVE_BOUND) {
      faults.push(
        `the held credential Inbox drew in ${waves.length} waves before its first pane item:\n${waterfall(waves)}`
      );
    }
  }
  if (waits.length > 0 && !landing.wavesUnbounded) {
    faults.push(
      `the ${landing.name} sent ${waits.length} read(s) of its free load's first two waves ` +
        "that its held load did not send before a chunk came, reads that wait on a chunk, which " +
        `R9 of dispatch://INFRA-6276/spec refuses: ` +
        waits.map(({ read, wave }) => `${read} (wave ${wave})`).join(", ")
    );
  }
  if (waste.length > 0) {
    faults.push(
      `the held load of the ${landing.name} sent ${waste.length} read(s) its free load never ` +
        `sent, which is waste: ${waste.join(", ")}`
    );
  }
  if (!held.quiet) {
    faults.push(
      held.landedAt === undefined
        ? `the held load of the ${landing.name} had no landing answered within ` +
            `${expectTimeout} ms of its navigation, so the hold may have taken a script its ` +
            "entry needs to send the landing read"
        : `the held load of the ${landing.name} was not quiet for ${QUIET_MS} ms within ` +
            `${expectTimeout} ms of its navigation, so what it sends before a chunk is not known`
    );
  }
  const routeChunk = landing.routeChunk;
  if (
    routeChunk !== undefined &&
    ![...held.chunks, ...entry.paths].some((path) => routeChunk.test(path))
  ) {
    faults.push(
      `the held load of the ${landing.name} held no route chunk of its own (${routeChunk}), ` +
        "so the hold reached nothing that page draws with"
    );
  }
  for (const [name, load] of [
    ["free", free],
    ["held", held],
  ] as const) {
    faults.push(...credentialOrderFaults(landing, load.sent).map((fault) => `${name}: ${fault}`));
    faults.push(...scopeFaults(load.scope).map((fault) => `${landing.name} ${name}: ${fault}`));
    if (load.unrefused.length > 0) {
      faults.push(
        `the ${name} load of the ${landing.name} closed its context with ` +
          `${load.unrefused.length} write(s) its route had not refused within ${WRITES_END_MS} ms ` +
          `of its page's move to about:blank, which may have reached the server: ` +
          load.unrefused.join(", ")
      );
    }
  }
  return faults;
}

// SLOW(>=2s): eighteen cold landings loaded twice, each load a fresh Chromium context of its own,
// and each held load quiet for a second before its chunks go. The cost is the measurement: a warm
// context would answer reads from its caches and parse chunks an earlier load fetched.
// No `@pr` tag: the pull-request lane's real-stack budget is full. It runs on the full lane at the
// merge queue, as the landing row does.
test("no read of a cold landing's first two waves waits on a lazy chunk", async ({ browser }) => {
  // Thirty-six cold loads: the landing row drives eighteen under the suite's 60 s row budget
  // (`testTimeout`, e2e/playwright.config.ts), and this row drives each of them twice, holding
  // each load on the screen for `QUIET_MS` besides, so it is given four times that budget.
  test.setTimeout(240_000);
  const world = await seedWorld();
  const entry = await entryOf(browser, baseUrl);
  const compared: Comparison[] = [];
  for (const landing of landingsOf(world)) {
    const free = await freeLoad(browser, landing);
    const held = await heldLoad(browser, landing, entry);
    compared.push(compare(landing, free, held));
  }

  const headline =
    `${compared.length} landings driven, of the ${PAGES.length} PAGES names; quiet window ` +
    `${QUIET_MS} ms; entry ${entry.scripts.join(", ")} and ${entry.preloads.length} module ` +
    `preload(s): ${entry.preloads.join(", ") || "none"}`;
  const report = [headline, ...compared.map(reportOf)].join("\n\n");
  console.log(`LANDING-READS-HELD-CHUNKS\n${report}`);

  // The landings driven are asserted first, and by name: "on each landing" is true of no landings
  // at all, so a landing dropped or never run fails the row rather than leaving the lists below
  // empty for want of it.
  expect(
    compared.map(({ landing }) => landing.name),
    "the row drives each cold landing PAGES names"
  ).toEqual([...PAGES]);
  expect(
    compared.flatMap((comparison) => faultsOf(comparison, entry)).join("\n"),
    `what each landing sent with its lazy chunks free and held:\n\n${report}`
  ).toBe("");
});

/**
 * A thread's subject is the first line of its root. A root that starts with U+FEFF and a key is
 * read whole, its mark a byte order mark, so its key names the issue; a root that starts with a
 * blank line is cut after it, and the replies read says so beside the subject's tree
 * (`subject_piece`, #9400), so its U+FEFF is a character and the key after it names nothing. The
 * row's early reader (`InboxThreadRowReads`) and its title (`ThreadTitle`) read each subject by
 * the extent its row names, and the landing's cited part, read here from the server's own answer,
 * cites each the same way (dispatch://INFRA-6276/comment/200d3b6c, Part 2): the whole subject's
 * key and not the piece's. The Inbox is loaded free and with every lazy chunk held (`freeLoad`,
 * `heldLoad`), and each summary read is printed with its wave.
 */
// SLOW(>=2s): a seed, then two cold loads of the Inbox, each in a context of its own and each on
// the screen until its network has been quiet for `QUIET_MS`.
test("an Inbox subject cut after a blank line reads no issue name its landing left out", async ({
  browser,
}) => {
  await createProject({ key: "SUBJ", name: "Subject extents" });
  const host = await createIssue({ project: "SUBJ", title: "Schedule the database maintenance" });
  const whole = await createIssue({ project: "SUBJ", title: "Shorten the nightly backup window" });
  const piece = await createIssue({ project: "SUBJ", title: "Rotate the archive encryption keys" });
  const thread = async (target: NamedIssue, body: string) => {
    const root = await createComment(host.key, { body });
    await createComment(host.key, { body: "Noted.", reply_to: root.id }, { login: "bob" });
    return { body, root: root.id, target };
  };
  const wholeThread = await thread(whole, `\uFEFF${whole.key}`);
  const pieceThread = await thread(piece, `\n\uFEFF${piece.key}`);
  const threads = [wholeThread, pieceThread];
  const stored = await listComments(host.key);
  expect(
    threads.map(({ root }) => stored.find((comment) => comment.id === root)?.body),
    "each root as stored: the whole one starts with the mark, the piece one with a blank line"
  ).toEqual(threads.map(({ body }) => body));

  const answers: (() => Promise<LandingResponse[]>)[] = [];
  const landing: Landing<string> = {
    address: "/",
    // Both rows' readers ask for the names their subjects cite as the rows mount, before the
    // engine paints, so the window closes once the paint has drawn both titles: the whole
    // subject's key by the name its summary gives it, and the cut subject's words.
    content: (page) =>
      page
        .locator("body")
        .filter({
          has: inboxRow(page, replyRowId(wholeThread.root)).locator(
            `a[data-inbox-owner] [data-dispatch-ref="dispatch://${whole.key}"]` +
              `[aria-label=${JSON.stringify(issueReferenceName(whole))}]`
          ),
        })
        .locator(
          inboxRow(page, replyRowId(pieceThread.root)).locator(
            "a[data-inbox-owner] [data-markdown-preview]"
          ),
          { hasText: piece.key }
        ),
    name: "inbox with a subject cut after a blank line",
    opens:
      `the rows of ${wholeThread.root} and ${pieceThread.root}, the first naming ` +
      `${whole.key} and the second drawing ${piece.key}`,
    ownData: (read) =>
      isLanding(new URL(read.path, baseUrl)) &&
      new URLSearchParams(read.search).get("page") === "inbox" &&
      read.status === 200,
    // Each load opens its tab in a context of its own, so the answers the page is given are
    // watched from the tab's opening.
    prepare: async (context) => {
      context.on("page", (tab) => {
        answers.push(watchLandings(tab));
      });
    },
    // Below the reading column's width the Inbox draws its rows alone, so each subject is read
    // by its row's early reader and its title, and by no pane.
    viewport: { height: 800, width: 1024 },
  };
  const entry = await entryOf(browser, baseUrl);
  const free = await freeLoad(browser, landing);
  const held = await heldLoad(browser, landing, entry);
  const comparison = compare(landing, free, held);
  const [freeAnswers = [], heldAnswers = []] = await Promise.all(answers.map((read) => read()));

  const summaries = new Set(threads.map(({ target }) => `/api/v1/issues/${target.key}/summary`));
  const [earlyNames, pageNames] = [held.sent, free.sent].map((reads) => [
    ...new Set(reads.filter((read) => summaries.has(read.pathname)).map(identity)),
  ]);
  const normalWaves = wavesOf(free.contentReads);
  const [normalReads = [], earlyReads = []] = [free.sent, held.sent].map((reads) =>
    wavesOf(reads).flatMap((wave, index) =>
      wave
        .filter((read) => summaries.has(read.pathname))
        .map((read) => `wave ${index + 1} ${identity(read)}`)
    )
  );
  const report = [
    reportOf(comparison),
    `normal load to its content: ${normalWaves.flat().length} reads in ${normalWaves.length} ` +
      "wave(s)",
    waterfall(normalWaves),
    `  subject summary reads: ${normalReads.join(", ") || "none"}`,
    `held load before any lazy chunk: subject summary reads ${earlyReads.join(", ") || "none"}`,
    "cited issues of each landing answer, normal then held: " +
      JSON.stringify(
        [...freeAnswers, ...heldAnswers].map(
          (answer) => answer.page.inbox?.cited?.issues?.map(({ key }) => key) ?? null
        )
      ),
  ].join("\n");
  console.log(`LANDING-READS-SUBJECT\n${report}`);

  for (const [load, answered] of [
    ["normal", freeAnswers],
    ["held", heldAnswers],
  ] as const) {
    expect(answered, `the ${load} load's landing answers\n${report}`).toHaveLength(1);
    const rows = answered[0]?.page.inbox?.threads?.rows ?? [];
    expect(
      threads.map(({ root }) => rows.find((row) => row.thread_id === root)?.subject),
      `the ${load} load's landing carries both subjects in the one form a reader sees`
    ).toEqual(threads.map(({ target }) => `\uFEFF${target.key}`));
  }
  expect(
    earlyNames,
    `the readers that run before any lazy chunk name what the whole page names\n${report}`
  ).toEqual(pageNames);
  const faults = faultsOf(comparison, entry);
  if (normalReads.length > 0) {
    faults.push(
      "the normal load read a subject's issue summary its landing left out: " +
        normalReads.join(", ")
    );
  }
  if (earlyReads.length > 0) {
    faults.push(
      "before any lazy chunk, the held load read a subject's issue summary its landing left " +
        `out: ${earlyReads.join(", ")}`
    );
  }
  if (normalWaves.length > WAVE_BOUND) {
    faults.push(
      `the normal load took ${normalWaves.length} waves to its content, over the ${WAVE_BOUND} ` +
        "R9 of dispatch://INFRA-6276/spec allows"
    );
  }
  expect(faults.join("\n"), report).toBe("");
  for (const answered of [freeAnswers, heldAnswers]) {
    const cited = answered[0]?.page.inbox?.cited?.issues?.map(({ key }) => key) ?? [];
    expect(cited, `the landing's cited part names the whole subject's key\n${report}`).toContain(
      whole.key
    );
    expect(
      cited,
      `the landing's cited part leaves out the key the piece subject draws as text\n${report}`
    ).not.toContain(piece.key);
  }
});
