/**
 * The dashboard's landing waterfall, measured on cold landings of the Inbox, the board, the
 * document page and the issue page, today's and the new one a reader turned on.
 *
 * Why this row exists. A cold page is a chain of dependent round trips before anything the reader
 * asked for is drawn, unless something holds it flat: the page's own first reads wait for its
 * lazy chunk, the reads that name what those answered wait for them, and so on. A person pays
 * that chain on every page they open, and so does every browser row of this suite, which is why
 * it costs twice - once as a slow page and once as runner minutes. Nothing else in the suite
 * measures it, so nothing else stops it growing. This row is that measurement. How long the chain
 * is on the day you read this is in the run's own output and not in this comment: the row prints
 * every landing's whole waterfall, passing or failing, so a later change cannot quietly deepen it
 * again.
 *
 * What a READ is. A GET whose path begins `/api/` or `/auth/`, and nothing else. A write (POST,
 * PUT, PATCH, DELETE) is no read, because it is not what a landing waits for; the document, the
 * scripts, the styles, the fonts and the pictures are no reads either, because they are the
 * build's cost and not the server's answer about this page. The live stream is not a read and
 * cannot be counted here even by accident: it is a WebSocket upgrade to `/ws/live`
 * (`web/src/api/live-socket.ts`, `liveSocketUrl`), which is no GET of those two prefixes, and
 * Playwright reports it as a websocket rather than as a request.
 *
 * What a WAVE is. A group of reads of which none starts after the first response of the next
 * group arrives. Read over the recorded times that is one grouping and only one:
 * reads that were all in flight together - every one of them started before any of them was
 * answered - are one wave, and the next wave opens at the first read that starts once the
 * current wave's earliest response has come back, because that read could have been waiting for
 * it. `wavesOf` below is that rule and nothing else, written as a pure function over the
 * (start, response) pairs so that a reader can check it against the printed waterfall by hand.
 * A page drawn from one wave asks for everything at once; a page drawn from five asks four
 * questions whose answers it already had the means to ask for.
 *
 * What the row drives. Fifteen cold landings, each named in `PAGES` and seeded in
 * `e2e/landing-reads-seed.ts`:
 *
 * - an issue page, the board, the inbox opened on an open question written as a decision block of
 *   an issue's spec (`InboxAsk`), and the same inbox below the reading column's width
 *   (`READING_PANE_QUERY`, 1280 px) with no `?item=`, where it draws its list of short rows and no
 *   reading column;
 * - the inbox of each of three readers of their own, opened on a thread of theirs whose newest
 *   reply, somebody else's, cites an issue by its key: a comment thread, an issue message thread
 *   and an agent's direct reply (`InboxThread`);
 * - a document page whose Referenced by panel lists a block that cites two other project
 *   documents (`World.document`), one whose document holds an open ask whose words cite nothing
 *   (`DocumentAsk`), and one whose document holds a comment that cites an issue
 *   (`DocumentComment`);
 * - for a reader with no stored issue-page choice, an issue page opened on its Plan tab, whose
 *   plan's tasks cite two project documents (`PlanTab`), and one opened on its Conversation tab,
 *   whose answered ask's answer cites an issue (`ConversationTab`);
 * - for a reader whose stored issue-page choice is `outline`, the new issue page, the issue page
 *   of an issue of its own that holds a plan, a Verification document with a result, a decisions
 *   document and Dashboard items that cite references (`OutlineIssue`), the same page with
 *   Dashboard's chunk held until after the landing has answered, and the issue page of another
 *   opened on its children rather than at its own address, whose plan's task cites an issue by
 *   its dashboard URL (`OutlineTab`).
 *
 * Each landing is a browser context of its own, so no query cache, no HTTP cache and no warmed
 * chunk of an earlier landing can answer a read this one should have sent. Each landing is
 * measured from its own navigation until that page's OWN content is on the screen. "On the
 * screen" has no observable of its own, so each page names the locator the suite already waits
 * for when it lands there, and each comment beside a locator names the row it was taken from, so
 * that the two cannot drift apart: a locator that stopped meaning "this page is drawn" would
 * otherwise leave this row measuring a window that ends somewhere else. Where a page's text
 * cites something, the page draws the citation by the name a read answers, so its content is that
 * name drawn: a window that closed at the text would close before that read had answered.
 *
 * What the row holds besides the waves. The route chunk of each page that has one - the issue
 * page's, the board's and the document page's - is asked for before the landing read is sent.
 * The Inbox has none: the entry itself draws it (`InboxPage`, `web/src/app.tsx`). The entry
 * starts each route chunk beside that read, before React renders anything (`web/src/app.tsx`,
 * `preloadRouteChunk`, called from `web/src/main.tsx`), and React's first render is what sends
 * the read; without that start, `AuthGate` draws its skeleton until the landing read answers and
 * the router asks for the chunk only then, so the page's own reads wait on a chunk as well as on
 * the landing. Start against start, and not against the read's answer: on a server that answers
 * the landing read in a few dozen milliseconds, a chunk asked for after some round trip of its
 * own lands after that answer whatever the entry does, and the row would then hold the entry to
 * a race. A chunk is no read, so the waves alone would not see that start go.
 *
 * A reader who turned the new issue page on in Settings lands on the issue page's own route and
 * chunk: `/issues/<key>` renders that chunk for every reader, and the chunk draws the new page or
 * today's by the stored choice (`web/src/features/issue-page/IssuePage.tsx`), so the entry's
 * start serves that reader too.
 *
 * The bounds. Every landing is held to at most `WAVE_BOUND` waves, to the shell's one wave before
 * its own data can start (`SHELL_WAVE_BOUND`) and, where it has a route chunk, to the start of
 * that chunk. Each issue page, the outline reader's included, is held to at most
 * `ISSUE_READ_BOUND` reads as well. Any landing read sent by the inbox below the reading column's
 * width carries no `column` parameter (`web/src/api/queries.ts`, `inboxLandingRead`).
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */
import { once } from "node:events";

import { LANDING_PATH } from "./landing";
import {
  conversationTabSeed,
  documentAskSeed,
  documentCommentSeed,
  documentSeed,
  inboxSeed,
  inboxThreadSeed,
  type Landing,
  landingsOf,
  outlineSeed,
  outlineTabSeed,
  PAGES,
  planTabSeed,
  type Read,
  seedWorld,
} from "./landing-reads-seed";
import { type Browser, expect, type Page, type Request, test } from "./test";
import { asUser } from "./users";

/** The bound on every landing: at most this many waves. */
const WAVE_BOUND = 2;

/** The bound on every one of the landings: the reads the shell sends before the page's own
 *  data can start are one wave, never a chain of them. */
const SHELL_WAVE_BOUND = 1;

/** How long a read that was still in flight when the page's content appeared is given to come
 *  back, so the printed waterfall says when it was answered rather than leaving a gap. It changes
 *  no wave: every read of the window started before the window closed, so a response that arrives
 *  after that can have caused none of them. */
const ANSWER_SETTLE_MS = 2_000;

/** What one landing cost: its reads in start order, and those reads grouped into waves. */
interface Measurement {
  readonly landing: Landing;
  readonly reads: readonly Read[];
  readonly waves: readonly (readonly Read[])[];
  /** When the page's own route chunk was first asked for, in milliseconds from the navigation,
   *  and the path it was asked at, so the report names the chunk's file; undefined when it never
   *  was before the landing ended, and for a page that has none. */
  readonly routeChunk: { readonly at: number; readonly path: string } | undefined;
}

/**
 * Groups `reads` into waves - what a WAVE is, at the top of this file - and nothing more.
 *
 * Walking the reads in start order, a wave collects reads while each of them started before the
 * earliest response the wave has seen so far; the first read that starts at or after that
 * response opens the next wave, since it is the first one that could have been sent because of an
 * answer. The earliest response of a wave only ever falls as the wave grows, and a read is only
 * ever added while it starts before the earliest response so far, so every read of a wave did
 * start before the wave's own first response - which is the property a wave is defined by.
 *
 * It is pure, and it is the only place the definition lives, so a reader can take the waterfall
 * this row prints and redo the grouping with a pencil.
 */
function wavesOf(reads: readonly Read[]): Read[][] {
  const ordered = [...reads].sort((left, right) => left.startedAt - right.startedAt);
  const waves: Read[][] = [];
  let wave: Read[] = [];
  let firstAnswer = Number.POSITIVE_INFINITY;
  for (const read of ordered) {
    if (wave.length > 0 && read.startedAt >= firstAnswer) {
      waves.push(wave);
      wave = [];
      firstAnswer = Number.POSITIVE_INFINITY;
    }
    wave.push(read);
    firstAnswer = Math.min(firstAnswer, read.respondedAt);
  }
  if (wave.length > 0) waves.push(wave);
  return waves;
}

/**
 * How many waves the shell spends before this page's own data can start: the waves that are over
 * and done before the wave the page's first own-data read stands in.
 *
 * A read of the shell's that went out in the same wave as the page's own data held nothing up -
 * the page could ask for what it shows at that moment, and did - so it is not a read made
 * "before that page's own data can start" and is not counted. Counting it would also make the
 * bound unreachable: a landing that asks for everything it needs in one wave after the viewer is
 * known would still be read as two, and whether it passed would turn on which read of that wave
 * the browser happened to send first.
 *
 * A landing read stands for the page's own data only where it answered 200 (`landingFor`): a
 * landing answered anything else carries no data, and the page then reads as it reads without
 * the route - the viewer from `/auth/whoami`, then the shell's reads and the page's own - so the
 * waves this counts are that chain's before the page's own reads: two at least, over the bound.
 *
 * `undefined` where the landing read no data of its own at all, which is no measurement: it is
 * reported as a fault of its own rather than passing as zero.
 */
function shellWavesBeforeOwnData({ landing, reads, waves }: Measurement): number | undefined {
  const own = reads.find((read) => landing.ownData(read));
  if (own === undefined) return undefined;
  return waves.findIndex((wave) => wave.includes(own));
}

/** Collects every read `page` sends from now on, stamped against `from` (a `performance.now()`
 *  reading taken just before the navigation), and for each read a promise that settles once it
 *  has ended: its response has arrived, or its request has failed. */
function recordReads(
  page: Page,
  from: number
): { readonly ended: ReadonlyMap<Read, Promise<void>>; readonly reads: Read[] } {
  const reads: Read[] = [];
  const ended = new Map<Read, Promise<void>>();
  const pending = new Map<Request, { readonly end: () => void; readonly read: Read }>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET") return;
    if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/auth/")) return;
    const read: Read = {
      pathname: url.pathname,
      respondedAt: Number.POSITIVE_INFINITY,
      search: url.search,
      startedAt: performance.now() - from,
    };
    const end = Promise.withResolvers<void>();
    reads.push(read);
    ended.set(read, end.promise);
    pending.set(request, { end: end.resolve, read });
  });
  page.on("response", (response) => {
    const out = pending.get(response.request());
    if (out === undefined) return;
    out.read.respondedAt = performance.now() - from;
    out.read.status = response.status();
    pending.delete(response.request());
    out.end();
  });
  // A read whose request fails before any response is never answered: it keeps no response
  // time, and nothing is left to wait for.
  page.on("requestfailed", (request) => {
    const out = pending.get(request);
    if (out === undefined) return;
    pending.delete(request);
    out.end();
  });
  return { ended, reads };
}

/** A time as the waterfall prints it: tenths of a millisecond, right-aligned, so a reader reads
 *  the column as a column and can still see which of two reads in one millisecond came first. */
function stamp(ms: number): string {
  return Number.isFinite(ms) ? `${ms.toFixed(1).padStart(7)} ms` : "     no answer";
}

/** One landing's whole waterfall: a heading, then every read in start order with its wave, then
 *  when the page's route chunk was asked for, where the page has one. */
function waterfallOf({ landing, reads, routeChunk, waves }: Measurement): string {
  const lines = [
    `${landing.name} (${landing.address}): ${reads.length} reads in ${waves.length} wave(s)`,
  ];
  for (const [index, wave] of waves.entries()) {
    for (const read of wave) {
      lines.push(
        `  wave ${index + 1}  started ${stamp(read.startedAt)}  answered ${stamp(
          read.respondedAt
        )}  ${read.status ?? "---"}  GET ${read.pathname}${read.search}`
      );
    }
  }
  if (landing.routeChunk !== undefined) {
    const routeChunkAsked =
      routeChunk === undefined ? "    never" : `${stamp(routeChunk.at)}  ${routeChunk.path}`;
    lines.push(`  route chunk  asked ${routeChunkAsked}`);
  }
  return lines.join("\n");
}

/**
 * Drives one cold landing and measures it.
 *
 * The context is this landing's own: a context signed in afresh as the landing's reader holds no
 * query cache, no HTTP cache and no parsed chunk of a page an earlier landing opened, which is
 * what makes the landing cold. The window runs from the navigation until the page's own content
 * is visible; a read that started inside it is counted whether or not its answer had come back
 * by then.
 */
async function land(browser: Browser, landing: Landing): Promise<Measurement> {
  const context = await asUser(browser, landing.reader ?? "alice");
  try {
    await landing.prepare?.(context);
    const tab = await context.newPage();
    if (landing.viewport !== undefined) {
      await tab.setViewportSize(landing.viewport);
    }
    const from = performance.now();
    const { ended, reads } = recordReads(tab, from);
    let routeChunk: Measurement["routeChunk"];
    tab.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (routeChunk === undefined && landing.routeChunk?.test(pathname)) {
        routeChunk = { at: performance.now() - from, path: pathname };
      }
    });
    await tab.goto(landing.address);
    const never = `${landing.name} never drew its own content`;
    await expect(
      landing.content(tab),
      landing.opens === undefined ? never : `${never}: ${landing.opens}`
    ).toBeVisible();
    const until = performance.now() - from;
    // The reads of the window are these objects and no others from here on: a read that starts
    // after the window closed is not one of them, and a response still to come is written into
    // the object this already holds.
    const measured = reads
      .filter((read) => read.startedAt <= until)
      .sort((left, right) => left.startedAt - right.startedAt);
    // Each read still out is waited on through its own end - its response, or its failure - and
    // for no longer than the settle window above: nothing on the page changes when one of them
    // answers, so there is no state to make a web-first assertion against, and the request's own
    // events are what says it is over.
    await Promise.race([
      Promise.all(measured.map((read) => ended.get(read))),
      once(AbortSignal.timeout(ANSWER_SETTLE_MS), "abort"),
    ]);
    return {
      landing,
      reads: measured,
      routeChunk,
      waves: wavesOf(measured),
    };
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): fifteen cold landings, each in a context of its own - a fresh Chromium context, the
// cold parse of the dashboard bundle it cannot cache, and the landing's own reads, fifteen times
// over. The cost is the measurement: a warm context would answer reads from its query cache and
// count waves that a person opening the page never pays.
// No `@pr` tag: the pull-request lane's real-stack budget is full. It runs on the full lane at the
// merge queue.
test("a cold landing draws each page from at most two waves of reads", async ({ browser }) => {
  const world = await seedWorld();
  // What the seed must hold for the pages that draw it: the outline reader's issue holds a plan, a
  // Verification document with a result, a decisions document and Dashboard references, the
  // words of the document page's Referenced by rows cite two project documents besides the
  // page's own, and the reader's Inbox opens on an open question written as a decision block;
  // each of the three other readers' Inbox opens on their thread, whose newest reply cites the
  // first issue; one document holds an open ask that cites nothing and another a comment that
  // cites the first issue; the Plan tab's plan has tasks citing two project documents, the
  // Conversation tab's answered ask has an answer citing the first issue, and the outline
  // reader's issue opened on its children has a child and a plan task citing the first issue by
  // its dashboard URL. The row says what the seed holds before it measures, so a seed that lost
  // one fails here rather than leaving its page measuring less than the row says.
  const seeds = await Promise.all([
    outlineSeed(world.outline),
    documentSeed(world.document),
    inboxSeed(world.inboxAsk),
    inboxThreadSeed(world.inboxComment, world.issue),
    inboxThreadSeed(world.inboxMessage, world.issue),
    inboxThreadSeed(world.inboxAgent, world.issue),
    documentAskSeed(world.documentAsk),
    documentCommentSeed(world.documentComment, world.issue),
    planTabSeed(world.planTab),
    conversationTabSeed(world.conversationTab, world.issue),
    outlineTabSeed(world.outlineTab, world.issue),
  ]);
  const seedLines = seeds.flatMap((seed) => seed.lines).join("\n");
  console.log(`LANDING-READS-SEED\n${seedLines}`);
  expect(
    seeds.flatMap((seed) => seed.faults),
    seedLines
  ).toEqual([]);

  const measured: Measurement[] = [];
  for (const landing of landingsOf(world)) {
    measured.push(await land(browser, landing));
  }

  const waterfall = measured.map(waterfallOf).join("\n\n");
  console.log(`LANDING-READS\n${waterfall}`);

  // The count of landings driven is asserted first, and by name: "on each landing" is true of no
  // landings at all, so a landing that was dropped or never ran has to fail the row rather than
  // make the bounds below vacuous.
  expect(
    measured.map(({ landing }) => landing.name),
    "the row drives each cold landing PAGES names"
  ).toEqual([...PAGES]);

  const faults: string[] = [];
  for (const measurement of measured) {
    const { landing, reads, waves } = measurement;
    if (landing.readBound !== undefined && reads.length > landing.readBound) {
      faults.push(
        `the ${landing.name} sent ${reads.length} reads, over the ${landing.readBound} ` +
          "R9 of dispatch://INFRA-6276/spec allows"
      );
    }
    if (waves.length > WAVE_BOUND) {
      faults.push(
        `the ${landing.name} took ${waves.length} waves, over the ${WAVE_BOUND} ` +
          "R9 of dispatch://INFRA-6276/spec allows"
      );
    }
    const shell = shellWavesBeforeOwnData(measurement);
    if (shell === undefined) {
      faults.push(`the ${landing.name} read no data of its own, so its shell waves cannot be read`);
    } else if (shell > SHELL_WAVE_BOUND) {
      faults.push(
        `the ${landing.name} spent ${shell} waves on shell reads before its own data could ` +
          `start, over the ${SHELL_WAVE_BOUND} R9 of dispatch://INFRA-6276/spec allows`
      );
    }
    // The landing read is `AuthGate`'s `whoAmI` (`web/src/api/queries.ts`), which every cold
    // landing sends whatever its page. A page with no route chunk of its own, the Inbox, has
    // nothing to time against it.
    const landingRead = reads.find((read) => read.pathname === LANDING_PATH);
    if (landingRead === undefined) {
      faults.push(`the ${landing.name} sent no landing read`);
    } else if (landing.routeChunk !== undefined) {
      if (measurement.routeChunk === undefined) {
        faults.push(`the ${landing.name} never asked for its route chunk`);
      } else if (measurement.routeChunk.at >= landingRead.startedAt) {
        faults.push(
          `the ${landing.name} asked for its route chunk ${measurement.routeChunk.path} at ` +
            `${stamp(measurement.routeChunk.at)}, after the landing read was sent at ` +
            `${stamp(landingRead.startedAt)}: the entry no longer starts it beside that read ` +
            "(web/src/app.tsx, preloadRouteChunk)"
        );
      }
    }
    if (landing.name === "inbox below the reading column's width") {
      for (const read of reads) {
        if (read.pathname === LANDING_PATH && new URLSearchParams(read.search).has("column")) {
          faults.push(
            `the ${landing.name} sent a landing read with column (` +
              `${read.pathname}${read.search}): below READING_PANE_QUERY with no ?item= ` +
              "the Inbox draws no reading column and must not ask for one " +
              "(web/src/api/queries.ts, inboxLandingRead)"
          );
        }
      }
    }
  }

  expect(
    faults.join("\n"),
    `the landing waterfall of each page, in start order:\n\n${waterfall}`
  ).toBe("");
});
