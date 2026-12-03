/**
 * The dashboard's landing waterfall, measured on four cold pages and on the issue page of a
 * reader who turned the new issue page on.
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
 * What the row drives. Five cold landings - an issue page, the board, the inbox opened on an open
 * question written as a decision block of an issue's spec (`InboxAsk`), a document page whose
 * Referenced by panel lists a block that cites two other project documents (`World.document`),
 * and the issue page of a reader whose stored issue-page choice is `outline`, the new issue page,
 * on an issue of its own that holds a plan, a Verification document with a result, a decisions
 * document and Dashboard items that cite references (`OutlineIssue`) - each in a browser context
 * of its own, so no query cache, no HTTP cache and no warmed chunk of an earlier landing can
 * answer a read this one should have sent. Each landing is measured from its
 * own navigation until that page's OWN content is on the screen. "On the screen" has no
 * observable of its own, so each page names the locator the suite already waits for when it
 * lands there, and each comment beside a locator names the row it was taken from, so that the two
 * cannot drift apart: a locator that stopped meaning "this page is drawn" would otherwise leave
 * this row measuring a window that ends somewhere else.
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
 * `ISSUE_READ_BOUND` reads as well.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */
import { once } from "node:events";

import type { GraphReferences, InboxRow, LandingResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  getArtifactText,
  getInbox,
  getIssue,
  getIssueDecisions,
  getIssueResults,
  listIssueAsks,
  recordCheckResult,
} from "./api";
import { documentEditor } from "./editor";
import { inboxPane } from "./inbox-pane";
import {
  asSession,
  seedAskThread,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { specDocument } from "./issue-layout-seed-text";
import { referencesTo } from "./issue-page-m";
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

/** The bound on every landing: at most this many waves. */
const WAVE_BOUND = 2;

/** The bound on each issue landing, the outline reader's included: at most this many reads. */
const ISSUE_READ_BOUND = 12;

/** The bound on every one of the landings: the reads the shell sends before the page's own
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
  /** The bound on the landing's reads, at most `ISSUE_READ_BOUND`, where there is one: each
   *  issue page has one, the default one and the outline reader's. Every landing, whatever it
   *  reads, is held to at most `WAVE_BOUND` waves. */
  readonly readBound?: number;
  /** What the page opens to draw its own content, where that is one item of several the page
   *  could open: the Inbox's question, which its failure names where it never draws it. */
  readonly opens?: string;
}

/** What the seed left behind for the five landings to open. */
interface World {
  readonly inboxAsk: InboxAsk;
  readonly issue: string;
  /** The slug of the project document the document landing opens. It is a document of the
   *  project and not of the issue, because `/issues/:key/*` is the issue page's own route: an
   *  issue artifact drawn there is the issue page again with another document in it, while
   *  `/projects/:key/documents/:slug` is `DocumentPage`'s own chunk and its own read chain. The
   *  page's Referenced by panel lists the outline reader's plan task that cites it, whose words
   *  cite two other project documents beside it, budget.md and timing.md, and the page names each
   *  of the three it draws in that row (`documentSeed`). */
  readonly document: string;
  readonly outline: OutlineIssue;
}

/** The title of `World.issue`, which every Dashboard item of the outline reader's issue cites by
 *  its key, and which the item draws once the Dashboard's names read has answered. */
const ISSUE_TITLE = "Measure the landing waterfall";

/**
 * The Inbox's first row: an open question written as a decision block in an issue's spec, which
 * waits on the reader, so the Inbox opens its pane on it and draws it in that issue's document
 * (`DecisionBody` in `web/src/features/inbox/ReadingPane.tsx`). Its issue has a priority and no
 * other row of the reader's Inbox has one, so it stands first in the Inbox's default order, the
 * priority bands and then the newest row in each (`web/src/features/inbox/grouping.ts`).
 */
interface InboxAsk {
  readonly id: string;
  /** The decision block's id, which the pane draws the question in. */
  readonly block: string;
  readonly issue: string;
  readonly question: string;
}

/** The decision block of `InboxAsk`, and the words it asks. */
const INBOX_ASK_BLOCK = "count-waves";
const INBOX_ASK_QUESTION = "Which waves does the Inbox count?";

/**
 * The outline reader's issue: one whose outline draws a plan, a Verification document and a
 * decisions document, and whose Dashboard cites references, so the waits of the new page on what
 * an issue holds are all on this page. Each address one of its texts cites is named by that text
 * alone, so a names read that went out without it would have to be asked again:
 *
 * - its plan's first task cites three project documents, rollout.md, timing.md and budget.md, the
 *   last as a dashboard URL of this server (`OutlineIssue.budgetUrl`), which the page asks for in
 *   its `dispatch://` form; its second task's words run past the runes of a block's stored
 *   excerpt (`EXCERPT_RUNES`) and cite a fourth, waves.md, only there. No node of the tree holds
 *   any of the four, and the outline reads each one's name from the answer that gives the task
 *   its words;
 * - its Verification document's one check has one recorded result, whose observed words cite a
 *   comment of `World.issue` that only the result names;
 * - its decisions document holds one decision;
 * - its Dashboard lists an open question waiting on the reader and three unread threads, a
 *   comment's, a message's and an ask's, and each of those four cites `World.issue` by its key.
 */
interface OutlineIssue {
  readonly key: string;
  readonly plan: string;
  readonly verification: string;
  readonly decisions: string;
  /** The dashboard URL of budget.md the plan's first task writes. */
  readonly budgetUrl: string;
  /** The `dispatch://` reference of waves.md, which the plan's second task cites past its
   *  excerpt. */
  readonly wavesRef: string;
  /** The test id of each Dashboard item that cites `World.issue`: the open question, then the
   *  comment, the message and the ask thread. */
  readonly items: readonly string[];
}

/** The runes of a block's stored excerpt (`BlockExcerptRunes` in
 *  `packages/envoy/internal/dispatch/refs/heads.go`), which is the name a names read answers for a
 *  plan task: the plan's second task cites waves.md past them, so only its whole words cite it. */
const EXCERPT_RUNES = 480;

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

/** The world the five landings open: one project with a document of its own, one issue with a
 *  spec and no plan, one comment thread, the outline reader's issue (`OutlineIssue`) and the
 *  issue whose spec asks the question the Inbox opens on (`InboxAsk`). */
async function seedWorld(): Promise<World> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The landing this row measures.\n",
    title: ISSUE_TITLE,
  });
  const rollout = await createProjectDocument("CORE", {
    content: "# Rollout\n\nHow the landing is cut to two waves.\n",
    name: "rollout.md",
  });
  const budget = await createProjectDocument("CORE", {
    content: "# Budget\n\nHow many reads a landing may send.\n",
    name: "budget.md",
  });
  const waves = await createProjectDocument("CORE", {
    content: "# Waves\n\nHow the waves of a landing are counted.\n",
    name: "waves.md",
  });
  const timing = await createProjectDocument("CORE", {
    content: "# Timing\n\nHow each read of a landing is timed.\n",
    name: "timing.md",
  });
  const head = await seedCommentThread(
    issue.key,
    "How many waves does a cold landing take?",
    "Whatever the run prints: this row measures it rather than guessing."
  );

  // The outline reader's issue, assigned to the reader, so a question asked on it waits on her.
  const outline = await createIssue({
    assignee: "alice",
    project: "CORE",
    spec: specDocument({ openQuestion: false, requirements: 2, summary: false }),
    title: "Draw the outline reader's page",
  });
  const question = await createAsk(
    outline.key,
    { question: `Is ${issue.key} where the waves are counted?` },
    asSession()
  );
  // The plan's first task cites rollout.md and timing.md as `dispatch://` references and
  // budget.md as a dashboard URL of this server, so the document page's Referenced by row of that
  // task cites two documents besides the page's own; its second task cites waves.md only past its
  // stored excerpt.
  const budgetUrl = new URL(`/projects/CORE/documents/${budget.artifact.slug}`, baseUrl).href;
  const wavesRef = `dispatch://CORE/artifact/${waves.artifact.slug}`;
  const longWords = `Count ${"each wave as it lands on the outline reader's page, ".repeat(10)}`;
  const plan = await createIssueArtifact(outline.key, {
    content:
      `:::plan_task{#t1}\nDraw the outline as dispatch://CORE/artifact/${rollout.artifact.slug} ` +
      `cuts it, as ${budgetUrl} budgets it and as ` +
      `dispatch://CORE/artifact/${timing.artifact.slug} times it.\n:::\n\n` +
      `:::plan_task{#t2}\n${longWords}as ${wavesRef} counts them.\n:::\n`,
    name: "plan.md",
  });
  const verification = await createIssueArtifact(outline.key, {
    content:
      ':::check{#c1 surface="browser" run="bun run e2e -- e2e/landing-reads.e2e.ts"' +
      ' negative_control="Put a wait back and the row fails."}\n' +
      "The outline reader's page draws in two waves.\n:::\n",
    name: "verification.md",
  });
  await recordCheckResult(outline.key, {
    check: "c1",
    commit: "c".repeat(40),
    failed: 0,
    negative_control: "Put a wait back and the row failed.",
    observed: `Counted as dispatch://${issue.key}/comment/${head} asked.`,
    role: "tester",
    run: "bun run e2e -- e2e/landing-reads.e2e.ts",
    surface: "browser",
    verdict: "pass",
  });
  // One decision, which shapes the spec's first requirement and so waits for the reader's review,
  // and whose words cite the first issue's spec, which no other Dashboard text cites: Dashboard
  // draws it once the decisions document's comments have answered.
  const decisions = await createIssueArtifact(outline.key, {
    content:
      "## Count the waves on the outline reader's page\n\n" +
      `Chosen as dispatch://${issue.key}/spec measures it. ` +
      `Shapes dispatch://${outline.key}/spec#b-r1.\n`,
    name: "decisions.md",
  });
  const comment = await seedCommentThread(
    outline.key,
    "Where are the waves counted?",
    `Counted in ${issue.key}.`
  );
  const message = await seedMessageThread(
    outline.key,
    "Which issue measures the waves?",
    `It is ${issue.key}.`
  );
  const asked = await seedAskThread(
    outline.key,
    "Ship the outline reader's page?",
    `Shipped beside ${issue.key}.`
  );
  // Written last, so its block is indexed after every other row of the reader's Inbox is made;
  // its priority is what puts it first all the same.
  const decided = await createIssue({
    assignee: "alice",
    priority: 1,
    project: "CORE",
    spec:
      "# Counting\n\nThe Inbox is counted until its pane shows what it opened.\n\n" +
      `:::ask{#${INBOX_ASK_BLOCK} urgency="med" multiple="false" state="open"}\n` +
      `${INBOX_ASK_QUESTION}\n\n- Until the list shows\n- Until the pane shows\n:::\n`,
    title: "Count the Inbox's waves",
  });
  const inboxAsk = await indexedAsk(decided.key);
  return {
    inboxAsk: {
      block: INBOX_ASK_BLOCK,
      id: inboxAsk.id,
      issue: decided.key,
      question: INBOX_ASK_QUESTION,
    },
    document: rollout.artifact.slug,
    issue: issue.key,
    outline: {
      decisions: decisions.artifact.id,
      items: [
        `dashboard-item-question-${question.id}`,
        `dashboard-item-thread-${comment}`,
        `dashboard-item-thread-${message}`,
        `dashboard-item-thread-${asked}`,
      ],
      key: outline.key,
      budgetUrl,
      plan: plan.artifact.id,
      verification: verification.artifact.id,
      wavesRef,
    },
  };
}

/** The Inbox's row for the question `issue`'s spec asks in `INBOX_ASK_BLOCK`. A question written
 *  as a block is indexed a moment after the spec is written, and only then is it a row. */
async function indexedAsk(issue: string): Promise<InboxRow> {
  const found: { row?: InboxRow } = {};
  await expect
    .poll(
      async () => {
        found.row = (await getInbox()).find(
          (row) => row.issue_key === issue && row.block_id === INBOX_ASK_BLOCK
        );
        return found.row !== undefined;
      },
      { message: `the question of ${issue}'s block #${INBOX_ASK_BLOCK} never reached the Inbox` }
    )
    .toBe(true);
  if (found.row === undefined) throw new Error(`the question of ${issue} was never indexed`);
  return found.row;
}

/** What the Inbox opens on, read back from the Inbox's own route: one line naming the question,
 *  and a fault where it is not an open decision block waiting on the reader, or where another of
 *  the reader's questions has a priority too, since the priority is what makes it the row the
 *  Inbox opens. No thread of the seed is on an issue with a priority. */
async function inboxSeed(ask: InboxAsk): Promise<{ faults: string[]; lines: string[] }> {
  const rows = await getInbox();
  const row = rows.find((candidate) => candidate.id === ask.id);
  const faults: string[] = [];
  if (row === undefined || row.waiting_on_person !== "alice") {
    faults.push(`the Inbox's question ${ask.id} is no open question waiting on the reader`);
  } else if (row.block_id !== ask.block || row.block_artifact === undefined) {
    faults.push(`the Inbox's question ${ask.id} is no decision block of its issue's document`);
  }
  const prioritised = rows.filter(
    (candidate) =>
      candidate.waiting_on_person === "alice" &&
      candidate.id !== ask.id &&
      (candidate.priority ?? candidate.resolved_priority) !== null
  );
  if (prioritised.length > 0) {
    faults.push(
      `the reader's Inbox holds ${prioritised.length} other question(s) with a priority, so ` +
        `${ask.id} may not be the row it opens`
    );
  }
  return {
    faults,
    lines: [
      `the Inbox opens on question ${ask.id}, the decision block #${ask.block} of ` +
        `${ask.issue}'s spec (${row?.block_artifact?.id ?? "no document"}), waiting on ` +
        `${row?.waiting_on_person ?? "nobody"}`,
    ],
  };
}

/** What the outline reader's issue holds, read back from its own routes: each of the four the
 *  row must drive - its plan, its Verification document with a result, its decisions document
 *  and the references its Dashboard cites - one line naming it, and a fault for each it lacks. */
async function outlineSeed(outline: OutlineIssue): Promise<{ faults: string[]; lines: string[] }> {
  const issue = await getIssue(outline.key);
  const results = await getIssueResults(outline.key);
  const planText = (await getArtifactText(outline.plan)).markdown;
  // The plan's task that cites waves.md, and how many runes of its words stand before that
  // citation: more than a block's stored excerpt holds.
  const pastExcerpt = planText
    .split(":::plan_task")
    .filter((task) => task.includes(outline.wavesRef))
    .map((task) => [...task.slice(0, task.indexOf(outline.wavesRef))].length)
    .find((runes) => runes > EXCERPT_RUNES);
  const waiting = (await listIssueAsks(outline.key)).filter(
    (ask) => ask.state === "open" && ask.waiting_on_person === "alice"
  );
  // The decision's tie to the requirement it shapes is indexed a moment after the document is
  // written, and only then does it wait for review.
  await expect
    .poll(
      async () =>
        ((await getIssueDecisions(outline.key)).decisions ?? []).filter(
          (decision) => (decision.links ?? []).length > 0
        ).length,
      { message: "the outline reader's decision never shaped its requirement" }
    )
    .toBe(1);
  const recorded = (results.checks ?? []).flatMap((check) => check.results ?? []);
  const faults: string[] = [];
  if (issue.plan_artifact_id !== outline.plan)
    faults.push("the outline reader's issue holds no plan");
  if (issue.verification_artifact_id !== outline.verification || recorded.length === 0) {
    faults.push("the outline reader's issue holds no Verification document with a result");
  }
  if (issue.decisions_artifact_id !== outline.decisions) {
    faults.push("the outline reader's issue holds no decisions document");
  }
  if (waiting.length === 0 || outline.items.length < 4) {
    faults.push("the outline reader's Dashboard cites no references");
  }
  if (pastExcerpt === undefined) {
    faults.push(
      `the outline reader's plan holds no task citing an address past its ${EXCERPT_RUNES}-rune excerpt`
    );
  }
  if (!planText.includes(outline.budgetUrl)) {
    faults.push("the outline reader's plan holds no citation written as a dashboard URL");
  }
  return {
    faults,
    lines: [
      `the outline reader's issue ${outline.key} holds`,
      `  plan ${issue.plan_artifact_id}, whose tasks cite project documents no node holds`,
      `  a citation past the excerpt: ${outline.wavesRef}, ${pastExcerpt ?? "no"} runes into its task's words`,
      `  a citation written as a dashboard URL: ${outline.budgetUrl}`,
      `  Verification document ${issue.verification_artifact_id}, with ${recorded.length} result(s), whose words cite a comment only they name`,
      `  decisions document ${issue.decisions_artifact_id}`,
      `  Dashboard references: ${waiting.length} open question(s) waiting on the reader and the items ${outline.items.join(", ")}, each citing the first issue`,
    ],
  };
}

/** A project document of CORE as a text cites it - a `dispatch://` reference or the address of
 *  its page on the dashboard - with the slug it names. */
const CORE_DOCUMENT_CITATION =
  /(?:dispatch:\/\/CORE\/artifact\/|\/projects\/CORE\/documents\/)([a-z0-9]+(?:-[a-z0-9]+)*)/gu;

/** The slugs of the project documents of CORE other than `slug` that the words of `listed`'s rows
 *  cite, each once, in the order the rows first cite them. */
function citedDocuments(listed: GraphReferences, slug: string): string[] {
  const cited = new Set<string>();
  for (const edge of listed.edges ?? []) {
    for (const [, written] of (edge.excerpt?.text ?? "").matchAll(CORE_DOCUMENT_CITATION)) {
      if (written !== undefined && written !== slug) cited.add(written);
    }
  }
  return [...cited];
}

/**
 * What the document page's Referenced by panel lists, read back from the references route as the
 * panel reads it (`referencesTo`): each row, and the project documents besides the page's own
 * that the rows' words cite, which the page names as it draws those rows. Fewer than two is a
 * fault, since the page would then name less than this row says it measures.
 *
 * A document's mention is listed with its block's words only once the document's index has
 * placed it in that block, and with the document's name until then (`documentMentionExcerpts` in
 * `packages/envoy/internal/dispatch/api/references.go`), so the read is asked again until a row's
 * words cite the page's own document.
 */
async function documentSeed(slug: string): Promise<{ faults: string[]; lines: string[] }> {
  const reference = `dispatch://CORE/artifact/${slug}`;
  // The answer that met the poll's condition, which the rows below are read from.
  const last: { listed?: GraphReferences } = {};
  await expect
    .poll(
      async () => {
        const read = await referencesTo(reference);
        last.listed = read;
        return (read.edges ?? []).some((edge) => edge.excerpt?.text.includes(reference) === true);
      },
      { message: `what references ${reference} lists no block whose words cite it` }
    )
    .toBe(true);
  const listed = last.listed;
  if (listed === undefined) throw new Error(`the references of ${reference} were never read`);
  const cited = citedDocuments(listed, slug);
  const faults =
    cited.length < 2
      ? [
          `the document page's Referenced by rows cite ${cited.length} project document(s) ` +
            `besides ${reference}, fewer than the two the page must name`,
        ]
      : [];
  return {
    faults,
    lines: [
      `the document page's document ${reference} is cited by`,
      ...(listed.edges ?? []).map((edge) => `  ${edge.kind} ${edge.node.ref ?? edge.node.id}`),
      `  whose words cite these project documents besides it: ${cited.join(", ") || "none"}`,
    ],
  };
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
  // The default issue page's own data: `World.issue`, read from its own route or carried by the
  // landing of its page. The outline reader's page lands on an issue of its own, and its own data
  // is that issue's (its `ownData` below).
  const issueData = (read: Read): boolean =>
    read.pathname === `/api/v1/issues/${world.issue}` || landingFor(read, "issue");
  return [
    {
      address: `/issues/${world.issue}`,
      // The issue page's own content is the first block of its primary document: the Spec tab is
      // what `/issues/<key>` opens on. The locator is `e2e/prefix-links.e2e.ts`'s, which waits for
      // `documentEditor(page).locator('[data-block-id="…"]')` when it lands on an issue's spec.
      content: (page) => documentEditor(page).locator("[data-block-id]").first(),
      readBound: ISSUE_READ_BOUND,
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
      // The inbox's own content is the first item of its reading pane, here the seed's open
      // question (`InboxAsk`), drawn as a decision block in its issue's spec. The locator is
      // `e2e/inbox-reading-pane.e2e.ts`'s, which reads
      // `inboxPane(page).locator('[data-dispatch-ask-block="…"]')` with the question's words in
      // it at the reading column's width - the width every project that runs this row has, and
      // where the Inbox selects its first row as it opens, so the question is drawn by the
      // landing itself and by no click of this row's. Only the question's own document holds
      // the block, so the pane draws it only where the Inbox opened on that question. It has no
      // route chunk: the entry draws the Inbox itself.
      content: (page) =>
        inboxPane(page).locator(`[data-dispatch-ask-block="${world.inboxAsk.block}"]`, {
          hasText: world.inboxAsk.question,
        }),
      opens: `the question ${world.inboxAsk.id} of ${world.inboxAsk.issue} in its pane`,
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
      address: `/issues/${world.outline.key}`,
      // The outline reader's issue, for a reader whose stored choice is the new issue page: the
      // new page draws there, and opens on Dashboard. Its own content is Dashboard's items, each
      // drawn with the name of what it cites: the open question and the three threads that
      // `OutlineIssue` lists, each linking the first issue by its title. Every reference any of
      // them cites comes from the one names read Dashboard makes, so the window closes only once
      // that read has answered and the threads' own reads have drawn their entries; a window
      // that closed at the page's column (`issueRead`'s locator, `e2e/issue-page.ts`) closed
      // before Dashboard's reads were sent at all. The item ids are `e2e/dashboard-support.ts`'s
      // (`testIdOf`). It is held to the default issue page's bound of reads.
      content: (page) =>
        world.outline.items.reduce(
          (dashboard, item) =>
            dashboard.filter({
              has: page
                .getByTestId(item)
                .locator(`a[data-row-reference="dispatch://${world.issue}"]`, {
                  hasText: ISSUE_TITLE,
                }),
            }),
          page.locator("[data-dashboard]")
        ),
      readBound: ISSUE_READ_BOUND,
      name: "issue page of an outline reader",
      ...outlineReader,
      ownData: (read) =>
        read.pathname === `/api/v1/issues/${world.outline.key}` || landingFor(read, "issue"),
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
  // What the seed must hold for the pages that draw it: the outline reader's issue holds a plan, a
  // Verification document with a result, a decisions document and Dashboard references, the
  // words of the document page's Referenced by rows cite two project documents besides the
  // page's own, and the reader's Inbox opens on an open question written as a decision block.
  // The row says what the seed holds before it measures, so a seed that lost one fails here
  // rather than leaving its page measuring less than the row says.
  const seeds = await Promise.all([
    outlineSeed(world.outline),
    documentSeed(world.document),
    inboxSeed(world.inboxAsk),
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
  }

  expect(
    faults.join("\n"),
    `the landing waterfall of each page, in start order:\n\n${waterfall}`
  ).toBe("");
});
