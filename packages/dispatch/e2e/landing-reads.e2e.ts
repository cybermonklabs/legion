/**
 * The dashboard's landing waterfall, measured on four cold pages and on the issue page of a
 * reader who turned the new issue page on (INFRA-1109, R3).
 *
 * Why this row exists. Opening a page of Dispatch before dispatch://INFRA-1109 cost a chain of
 * dependent round trips before anything the reader asked for was drawn: `AuthGate`
 * (`web/src/app.tsx`) held every read until `/auth/whoami` answered; the shell's reads and the
 * lazy chunk of the page then started together; the page's own first reads waited for that chunk;
 * the reads that named what those answered waited for them; and a last set waited again. A person
 * paid that chain on every page they opened, and so did every browser row of this suite, which is
 * why it cost twice - once as
 * a slow page and once as runner minutes. Nothing in the suite measured it, so nothing stopped
 * it growing. This row is that measurement. How long the chain is on the day you read this is in
 * the run's own output and not in this comment: the row prints every landing's whole waterfall,
 * passing or failing, so the work that flattens the chain has a red run to turn green and a
 * later change cannot quietly deepen it again.
 *
 * What a READ is. A GET whose path begins `/api/` or `/auth/`, and nothing else. A write (POST,
 * PUT, PATCH, DELETE) is no read, because it is not what a landing waits for; the document, the
 * scripts, the styles, the fonts and the pictures are no reads either, because they are the
 * build's cost and not the server's answer about this page. The live stream is not a read and
 * cannot be counted here even by accident: it is a WebSocket upgrade to `/ws/live`
 * (`web/src/api/live-socket.ts`, `liveSocketUrl`), which is no GET of those two prefixes, and
 * Playwright reports it as a websocket rather than as a request.
 *
 * What a WAVE is. R3's words are "a group of reads of which none starts after the first response
 * of the next group arrives". Read over the recorded times that is one grouping and only one:
 * reads that were all in flight together - every one of them started before any of them was
 * answered - are one wave, and the next wave opens at the first read that starts once the
 * current wave's earliest response has come back, because that read could have been waiting for
 * it. `wavesOf` below is that rule and nothing else, written as a pure function over the
 * (start, response) pairs so that a reader can check it against the printed waterfall by hand.
 * A page drawn from one wave asks for everything at once; a page drawn from five asks four
 * questions whose answers it already had the means to ask for.
 *
 * What the row drives. Five cold landings - an issue page, the board, the inbox, a document
 * page, and the issue page again for a reader whose stored issue-page choice is `outline`, the
 * new issue page - each in a browser context of its own, so no query cache, no HTTP cache and no
 * warmed chunk of an earlier landing can answer a read this one should have sent. Each landing is
 * measured from its own navigation until that page's OWN content is on the screen. "On the
 * screen" has no observable of its own, so each page names the locator the suite already waits
 * for when it lands there, and each comment beside a locator names the row it was taken from, so
 * that the two cannot drift apart: a locator that stopped meaning "this page is drawn" would
 * otherwise leave this row measuring a window that ends somewhere else.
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
 * A reader who turned the new issue page on in Settings (dispatch://INFRA-1196) lands on the
 * issue page's own route and chunk: `/issues/<key>` renders that chunk for every reader, and the
 * chunk draws the new page or today's by the stored choice
 * (`web/src/features/issue-page/IssuePage.tsx`), so the entry's start serves that reader too. R3
 * bounds every issue page, that reader's included, so that landing is held to the bound of the
 * default issue page - at most `ISSUE_READ_BOUND` reads in at most `WAVE_BOUND` waves - as well
 * as to the shell's one wave and to the start of its route chunk.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */
import { once } from "node:events";

import type { LandingResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, createProjectDocument } from "./api";
import { documentEditor } from "./editor";
import { inboxPane } from "./inbox-pane";
import { seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { LANDING_PATH } from "./landing";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Request,
  test,
} from "./test";
import { asUser } from "./users";

/** R3's bound on one issue landing: at most this many reads, in at most `WAVE_BOUND` waves. */
const ISSUE_READ_BOUND = 12;
const WAVE_BOUND = 2;

/** R3's bound on every one of the landings: the reads the shell sends before the page's own
 *  data can start are one wave, never a chain of them. */
const SHELL_WAVE_BOUND = 1;

/** How long a read that was still in flight when the page's content appeared is given to come
 *  back, so the printed waterfall says when it was answered rather than leaving a gap. It changes
 *  no wave: every read of the window started before the window closed, so a response that arrives
 *  after that can have caused none of them. */
const ANSWER_SETTLE_MS = 2_000;

/** The landings, in the order this row drives them. The assertion names the same five, so a
 *  landing dropped from here fails the row rather than quietly shrinking what "every page"
 *  covers. */
const PAGES = [
  "issue page",
  "board",
  "inbox",
  "document page",
  "issue page of an outline reader",
] as const;

/**
 * One read of one landing: a GET under `/api/` or `/auth/`, with the time it started, the time
 * its response arrived, both in milliseconds from the navigation that began the landing, and the
 * status it was answered with.
 *
 * The two times are `performance.now()` readings taken as Playwright hands over the request and
 * the response, and they are fractions rather than whole milliseconds on purpose. Two events of
 * one landing can fall in the same millisecond - a cached answer, or a read the browser sends the
 * instant one lands - and read at whole-millisecond resolution a response and a request that did
 * not wait for it compare equal, which the grouping below would read as the start of a new wave.
 * The clock is monotonic and the events arrive in the order the browser raised them, so the
 * fractions keep that order and a wave is cut only where the browser really did wait.
 *
 * `respondedAt` and `status` are the fields written after the fact, by the response listener.
 * `respondedAt` stands at `Number.POSITIVE_INFINITY` while no response has come back, which is
 * the honest reading for the grouping - a read that was never answered inside the window started
 * nothing inside it - and `status` stays undefined.
 */
interface Read {
  readonly pathname: string;
  readonly search: string;
  readonly startedAt: number;
  respondedAt: number;
  status?: number;
}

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

/** One page this row lands on cold. */
interface Landing {
  /** What the report calls it; one of `PAGES`. */
  readonly name: (typeof PAGES)[number];
  /** The address the cold navigation opens. */
  readonly address: string;
  /** This page's own content, which is what the measurement window ends at. */
  readonly content: (page: Page) => Locator;
  /** Whether `read` is this page's own data, as against the shell's. The reads before the first
   *  such read are the ones the shell makes before the page can even ask for what it shows. */
  readonly ownData: (read: Read) => boolean;
  /** The page's own route chunk, which the entry starts beside the landing read
   *  (`web/src/app.tsx`, `preloadRouteChunk`). The Inbox has none: the entry itself draws it, so
   *  there is no chunk of its own to start. */
  readonly routeChunk?: RegExp;
  /** Prepares the landing's own context before its navigation: the landing of a reader who
   *  turned the new issue page on stores that choice here (`withIssuePage`), since each landing
   *  is a context of its own. */
  readonly prepare?: (context: BrowserContext) => Promise<void>;
  /** R3's bound on the whole landing, where it sets one. It sets one for each issue page: the
   *  default one and the outline reader's. */
  readonly bounds?: { readonly reads: number; readonly waves: number };
}

/** What the seed left behind for the five landings to open. */
interface World {
  readonly issue: string;
  /** The slug of the project document the document landing opens. It is a document of the
   *  project and not of the issue, because `/issues/:key/*` is the issue page's own route: an
   *  issue artifact drawn there is the issue page again with another document in it, while
   *  `/projects/:key/documents/:slug` is `DocumentPage`'s own chunk and its own read chain. */
  readonly document: string;
}

/**
 * Groups `reads` into waves, which is R3's definition and nothing more.
 *
 * Walking the reads in start order, a wave collects reads while each of them started before the
 * earliest response the wave has seen so far; the first read that starts at or after that
 * response opens the next wave, since it is the first one that could have been sent because of an
 * answer. The earliest response of a wave only ever falls as the wave grows, and a read is only
 * ever added while it starts before the earliest response so far, so every read of a wave did
 * start before the wave's own first response - which is the property R3 states.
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
 * The context is this landing's own: a context signed in afresh holds no query cache, no HTTP
 * cache and no parsed chunk of a page an earlier landing opened, which is what makes the landing
 * cold. The window runs from the navigation until the page's own content is visible; a read that
 * started inside it is counted whether or not its answer had come back by then.
 */
async function land(browser: Browser, landing: Landing): Promise<Measurement> {
  const context = await asUser(browser, "alice");
  try {
    await landing.prepare?.(context);
    const tab = await context.newPage();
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
    await expect(landing.content(tab), `${landing.name} never drew its own content`).toBeVisible();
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

/** The world the five landings open: one project with a document of its own, one issue with a
 *  spec and no plan, and one comment thread, so the inbox has a thread card to draw. */
async function seedWorld(): Promise<World> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The landing this row measures.\n",
    title: "Measure the landing waterfall",
  });
  const rollout = await createProjectDocument("CORE", {
    content: "# Rollout\n\nHow the landing is cut to two waves.\n",
    name: "rollout.md",
  });
  await seedCommentThread(
    issue.key,
    "How many waves does a cold landing take?",
    "Whatever the run prints: this row measures it rather than guessing."
  );
  return { document: rollout.artifact.slug, issue: issue.key };
}

/** The issue page's route chunk, which `/issues/<key>` renders for every reader, whatever issue
 *  page they chose (`web/src/features/issue-page/IssuePage.tsx`). */
const ISSUE_PAGE_CHUNK = /\/assets\/IssuePage-[^/]+\.js$/u;

/** Whether `read` is the landing read that carries `page`'s own data: the landing of `page`
 *  (`?page=`, `e2e/landing.ts`), answered 200.
 *
 *  A page's own data is whatever answers what that page shows, whichever route answers it: the
 *  landing route or the per-resource read it stands in for. Each `ownData` below accepts either,
 *  so this row measures the waves before a page can draw whether its rows come from the one
 *  route or from the many. A landing answered anything else - the 404 of a Dispatch without the
 *  route, a failure - carries nothing the page draws, so it is no read of the page's own data,
 *  and the page's own reads that follow it are (`shellWavesBeforeOwnData`).
 */
function landingFor(read: Read, page: keyof LandingResponse["page"]): boolean {
  return (
    read.pathname === LANDING_PATH &&
    new URLSearchParams(read.search).get("page") === page &&
    read.status === 200
  );
}

function landingsOf(world: World): Landing[] {
  // A reader who turned the new issue page on: the landing is a context of its own, so it stores
  // that choice, and its route chunk is the issue page's, which the entry starts for every issue
  // address.
  const outlineReader: Pick<Landing, "prepare" | "routeChunk"> = {
    prepare: (context) => withIssuePage(context, "alice"),
    routeChunk: ISSUE_PAGE_CHUNK,
  };
  // The issue's own data, which the issue page and the outline reader's issue page each read.
  const issueData = (read: Read): boolean =>
    read.pathname === `/api/v1/issues/${world.issue}` || landingFor(read, "issue");
  return [
    {
      address: `/issues/${world.issue}`,
      // The issue page's own content is the first block of its primary document: the Spec tab is
      // what `/issues/<key>` opens on. The locator is `e2e/prefix-links.e2e.ts`'s, which waits for
      // `documentEditor(page).locator('[data-block-id="…"]')` when it lands on an issue's spec.
      content: (page) => documentEditor(page).locator("[data-block-id]").first(),
      bounds: { reads: ISSUE_READ_BOUND, waves: WAVE_BOUND },
      name: "issue page",
      routeChunk: ISSUE_PAGE_CHUNK,
      ownData: issueData,
    },
    {
      address: "/projects/CORE/issues",
      // The board's own content is the first row of the issues table, read inside the table's
      // scroller. The row is the one `e2e/issues-table.e2e.ts` reads once it lands on
      // `/projects/CORE/issues` (`page.locator("[data-issue-row]").first()`), and the scroller is
      // the one it measures (`page.getByTestId("issues-table-scroll")`).
      content: (page) =>
        page.getByTestId("issues-table-scroll").locator("[data-issue-row]").first(),
      name: "board",
      routeChunk: /\/assets\/ProjectPage-[^/]+\.js$/u,
      ownData: (read) =>
        (read.pathname === "/api/v1/issues" &&
          new URLSearchParams(read.search).get("project") === "CORE") ||
        landingFor(read, "board"),
    },
    {
      address: "/",
      // The inbox's own content is the first thread card. The locator is
      // `e2e/inbox-threads.e2e.ts`'s, which lands on `/` and reads
      // `inboxPane(page).locator("[data-inbox-thread-body]")` at the reading column's width - the
      // width every project that runs this row has, and where the Inbox selects its first row as
      // it opens, so the card is drawn by the landing itself and by no click of this row's. It
      // has no route chunk: the entry draws the Inbox itself.
      content: (page) => inboxPane(page).locator("[data-inbox-thread-body]").first(),
      name: "inbox",
      ownData: (read) => read.pathname === "/api/v1/inbox" || landingFor(read, "inbox"),
    },
    {
      address: `/projects/CORE/documents/${world.document}`,
      // The project's own document page, which is `DocumentPage`'s route and chunk
      // (`web/src/app.tsx`); an issue artifact at `/issues/<key>/artifacts/<slug>` is the issue
      // page's route again and would measure that page twice. The address is
      // `e2e/document.e2e.ts`'s, which lands on `/projects/CORE/documents/<slug>` and waits for
      // `documentEditor(page)`; the block locator inside it is `e2e/prefix-links.e2e.ts`'s, as
      // on the issue page above.
      content: (page) => documentEditor(page).locator("[data-block-id]").first(),
      name: "document page",
      routeChunk: /\/assets\/DocumentPage-[^/]+\.js$/u,
      // The read this page gates on: `DocumentPage` holds everything else until
      // `["artifact-ref", "CORE/<slug>"]` answers with the document's id
      // (`web/src/features/document/DocumentPage.tsx`,
      // `web/src/features/document/useProjectArtifact.ts`), and the subscribers, text, blocks
      // and asks reads all name that id.
      ownData: (read) =>
        read.pathname === `/api/v1/projects/CORE/artifacts/${world.document}` ||
        landingFor(read, "document"),
    },
    {
      address: `/issues/${world.issue}`,
      // The first landing's address, for a reader whose stored choice is the new issue page:
      // the new page draws there. Its own content is the page's column, which the new page
      // draws once its read of the issue has answered. The locator is `issueRead`'s
      // (`e2e/issue-page.ts`), which every row of `e2e/issue-page-d.e2e.ts` waits for once it
      // has landed on the new page. It is held to the default issue page's bound.
      content: (page) => page.getByTestId("issue-column"),
      bounds: { reads: ISSUE_READ_BOUND, waves: WAVE_BOUND },
      name: "issue page of an outline reader",
      ...outlineReader,
      ownData: issueData,
    },
  ];
}

// SLOW(>=2s): five cold landings, each in a context of its own - a fresh Chromium context, the
// cold parse of the dashboard bundle it cannot cache, and the landing's own reads, five times
// over. The cost is the measurement: a warm context would answer reads from its query cache and
// count waves that a person opening the page never pays.
// No `@pr` tag: the pull-request lane's real-stack budget is full. It runs on the full lane at the
// merge queue.
test("a cold landing draws each page from at most two waves of reads", async ({ browser }) => {
  const world = await seedWorld();

  const measured: Measurement[] = [];
  for (const landing of landingsOf(world)) {
    measured.push(await land(browser, landing));
  }

  const waterfall = measured.map(waterfallOf).join("\n\n");
  console.log(`LANDING-READS\n${waterfall}`);

  // The count of landings driven is asserted first, and by name: "on each of the five landings"
  // is true of no landings at all, so a landing that was dropped or never ran has to fail the row
  // rather than make the bounds below vacuous.
  expect(
    measured.map(({ landing }) => landing.name),
    "the row drives five cold landings"
  ).toEqual([...PAGES]);

  const faults: string[] = [];
  for (const measurement of measured) {
    const { landing, reads, waves } = measurement;
    if (landing.bounds !== undefined) {
      if (reads.length > landing.bounds.reads) {
        faults.push(
          `the ${landing.name} sent ${reads.length} reads, over the ${landing.bounds.reads} ` +
            "R9 of dispatch://INFRA-6276/spec allows"
        );
      }
      if (waves.length > landing.bounds.waves) {
        faults.push(
          `the ${landing.name} took ${waves.length} waves, over the ${landing.bounds.waves} ` +
            "R9 of dispatch://INFRA-6276/spec allows"
        );
      }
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
  }

  expect(
    faults.join("\n"),
    `the landing waterfall of each page, in start order:\n\n${waterfall}`
  ).toBe("");
});
