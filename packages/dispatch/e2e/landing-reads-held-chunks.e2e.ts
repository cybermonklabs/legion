/**
 * No read of a cold landing waits on a lazy chunk: each page and shape the landing row drives
 * (`e2e/landing-reads.e2e.ts`, `PAGES` of `e2e/landing-reads-seed.ts`) sends every read of its
 * first two waves before any lazy chunk has arrived. It measures the reads of cold landings
 * against the real server, whose answers decide when each read can start, which a recording
 * cannot answer for.
 *
 * Why this row exists. R9 of dispatch://INFRA-6276 holds every page to two waves of reads, and a
 * read that waits on a lazy chunk breaks that wherever the chunk arrives after the landing has
 * answered, as it does on a slow link: the read goes out only once the chunk's code runs, a wave
 * after the reads beside it. The rows that hold one chunk each - the Markdown engine's
 * (`e2e/landing-reads-held-engine.e2e.ts`), the margin's (`e2e/landing-reads-held-margin.e2e.ts`)
 * and Dashboard's (a landing of the landing row) - catch a read that waits on that one chunk.
 * This row holds every lazy chunk of every landing at once, so a read that waits on any of them is
 * named, whichever chunk it is. It is the structural check `3376056c` of dispatch://INFRA-6276.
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
 * load did not send, a read that waits on a chunk, which R9 refuses; and each read the held load
 * sent that the free load never sent, which is waste. It fails where either list is not empty for
 * any landing, and first where it drove other landings than `PAGES` names. What a READ and a WAVE
 * are is what `e2e/landing-reads.e2e.ts` says they are (`e2e/landing-waves.ts`).
 */
import { once } from "node:events";

import { baseUrl } from "./api";
import { expectTimeout } from "./expect-timeout";
import { isLanding } from "./landing";
import { type Landing, landingsOf, openLanding, PAGES, seedWorld } from "./landing-reads-seed";
import { type Read, recordReads, stamp, waterfall, wavesOf } from "./landing-waves";
import { type Browser, type BrowserContext, expect, type Request, type Route, test } from "./test";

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

/** Whether `pathname` is the server's: under `/api/` or `/auth/`, the prefixes a read is a GET
 *  of. The route of `holdWrites` and `isWrite` both read it, so the route sees every write. */
function isServerPath(pathname: string): boolean {
  return pathname.startsWith("/api/") || pathname.startsWith("/auth/");
}

/** Whether `request` is a write: a request to the server that is no GET. */
function isWrite(request: Request): boolean {
  return request.method() !== "GET" && isServerPath(new URL(request.url()).pathname);
}

/** The writes a load holds (`holdWrites`): each by method and path, and the end of the hold. */
interface HeldWrites {
  /** Each write the page made, by method and path, in the order it made them. */
  readonly writes: readonly string[];
  /** Ends the hold: aborts every write still held and every write made after, so none reaches
   *  the server once the load's routes go. */
  readonly abort: () => Promise<void>;
}

/**
 * Holds every write `context`'s page makes from now on, so none reaches the server: each stays
 * stalled while the load runs, and `abort` ends every one of them before the load takes its routes
 * down.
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
 * refusal and could read again on it. Stalled, it would go on to the server once the load's routes
 * are taken down, so `abort` refuses each before that, and every write made after it at once,
 * when the page's reads are no longer recorded. A write made once the hold has ended is refused
 * by this route alone, so the route must stand until the page is gone: each load closes its page
 * before it takes its routes down. A page left open past `unrouteAll` wrote through: a thread's
 * dwell mark that came due between `unrouteAll` and the context's close met no route and reached
 * the server.
 */
async function holdWrites(context: BrowserContext): Promise<HeldWrites> {
  const writes: string[] = [];
  const stalled: Route[] = [];
  let ended = false;
  await context.route(
    (url) => isServerPath(url.pathname),
    async (route) => {
      const request = route.request();
      if (!isWrite(request)) {
        await route.continue();
        return;
      }
      // A write made once the hold has ended, while the load takes its routes down, is refused
      // at once: stalled, it would go on to the server with them.
      if (ended) {
        await route.abort().catch(() => undefined);
        return;
      }
      const { pathname, search } = new URL(request.url());
      writes.push(`${request.method()} ${pathname}${search}`);
      stalled.push(route);
    }
  );
  return {
    abort: async () => {
      ended = true;
      // A route the page's own close already ended has nothing left to abort.
      await Promise.all(stalled.map((route) => route.abort().catch(() => undefined)));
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
function neverDrew(landing: Landing): string {
  const never = `${landing.name} never drew its own content`;
  return landing.opens === undefined ? never : `${never}: ${landing.opens}`;
}

/** What the free load of one landing sent. */
interface FreeLoad {
  /** Its first two waves, each in start order. */
  readonly waves: readonly (readonly Read[])[];
  /** Every read it sent, until its network was quiet after its content showed. */
  readonly sent: readonly Read[];
  /** Whether its network went quiet after its content showed; where it did not, `sent` holds what
   *  it sent until the bound. */
  readonly quiet: boolean;
  /** The writes it held (`holdWrites`). */
  readonly writes: readonly string[];
}

/** Loads `landing` with every chunk free and records what it sends. */
async function freeLoad(browser: Browser, landing: Landing): Promise<FreeLoad> {
  const { context, tab } = await openLanding(browser, landing, { withHold: false });
  let held: HeldWrites | undefined;
  try {
    held = await holdWrites(context);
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
    const waves = wavesOf(reads.filter((read) => read.startedAt <= until)).slice(0, 2);
    return { quiet, sent: [...reads], waves, writes: [...held.writes] };
  } finally {
    await held?.abort();
    await tab.close();
    await context.unrouteAll({ behavior: "ignoreErrors" });
    await context.close();
  }
}

/** What the held load of one landing sent before it let its chunks go. */
interface HeldLoad {
  /** Every read it sent before it let any chunk go. */
  readonly sent: readonly Read[];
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
}

/** Loads `landing` with every lazy chunk held until its network is quiet after the landing has
 *  answered, and records what it sends before it lets them go. */
async function heldLoad(browser: Browser, landing: Landing, entry: Entry): Promise<HeldLoad> {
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
        await route.continue();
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
    // The navigation is over once its document answers: the `load` it waits for by default can
    // wait on a held chunk's preload, which only the quiet below lets go.
    await tab.goto(landing.address, { waitUntil: "commit" });
    const quiet = await network.quiet();
    // Nothing the page asks for has started for `QUIET_MS`, so these are every read it sent
    // before any chunk came, and no read its chunks start is among them.
    const sent = [...reads];
    const held = [...chunks];
    const releasedAt = performance.now() - from;
    release.resolve();
    await expect(
      landing.content(tab),
      `${neverDrew(landing)} once its held chunks were let go`
    ).toBeVisible();
    return { chunks: held, landedAt, quiet, releasedAt, sent, writes: [...holding.writes] };
  } finally {
    await holding?.abort();
    await tab.close();
    await context.unrouteAll({ behavior: "ignoreErrors" });
    await context.close();
  }
}

/** One landing's two loads, compared. */
interface Comparison {
  readonly landing: Landing;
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
function compare(landing: Landing, free: FreeLoad, held: HeldLoad): Comparison {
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
 *  the held load held and sent, and both lists. */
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

/** What fails one landing: either list not empty, a held load that never went quiet, and a hold
 *  that reached no route chunk of a page that has one, which would leave the check holding
 *  nothing that page draws with. */
function faultsOf({ held, landing, waits, waste }: Comparison, entry: Entry): string[] {
  const faults: string[] = [];
  if (waits.length > 0) {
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
  return faults;
}

// SLOW(>=2s): fifteen cold landings loaded twice, each load a fresh Chromium context of its own,
// and each held load quiet for a second before its chunks go. The cost is the measurement: a warm
// context would answer reads from its caches and parse chunks an earlier load fetched.
// No `@pr` tag: the pull-request lane's real-stack budget is full. It runs on the full lane at the
// merge queue, as the landing row does.
test("no read of a cold landing's first two waves waits on a lazy chunk", async ({ browser }) => {
  // Thirty cold loads: the landing row drives fifteen under the suite's 60 s row budget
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
