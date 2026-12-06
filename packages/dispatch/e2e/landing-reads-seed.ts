import type { Browser, BrowserContext, Locator, Page } from "@playwright/test";

import type { LandingResponse } from "../web/src/api/types";
import { documentEditor } from "./editor";
import { inboxList, inboxPane } from "./inbox-pane";
import { nodeRow, rowWords } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { LANDING_PATH } from "./landing";
import { type InboxThread, ISSUE_TITLE, type World } from "./landing-reads-world";
import { issueReferenceName } from "./reference-surfaces";
import { asUser } from "./users";

/**
 * What `e2e/landing-reads.e2e.ts` and `e2e/landing-reads-held-chunks.e2e.ts` land on: the
 * landings that open the world `e2e/landing-reads-world.ts` seeds, and the one way a landing's
 * context is opened (`openLanding`). The checks that read each part of that world back before
 * anything is measured are `e2e/landing-reads-seed-checks.ts`'s. Each row file holds its
 * measurement and its test; these three files hold what they measure.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The bound on each issue landing, the outline reader's included: at most this many reads. */
const ISSUE_READ_BOUND = 12;

/** The landings, in the order the row drives them. The assertion names the same list, so a
 *  landing dropped from here fails the row rather than quietly shrinking what "every page"
 *  covers. */
export const PAGES = [
  "issue page",
  "board",
  "inbox",
  "document page",
  "issue page of an outline reader",
  "issue page of an outline reader with Dashboard's chunk held",
  "inbox opened on a comment thread",
  "inbox opened on an issue message thread",
  "inbox opened on an agent's direct reply",
  "document page holding an open ask",
  "document page holding a comment that cites an issue",
  "issue page opened on its Plan tab",
  "issue page opened on its Conversation tab",
  "issue page of an outline reader opened on its children",
  "inbox below the reading column's width",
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
export interface Read {
  readonly pathname: string;
  readonly search: string;
  readonly startedAt: number;
  respondedAt: number;
  status?: number;
}

/** One page this row lands on cold. */
export interface Landing {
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
  /** Sets up the reader's state in the landing's own context before its navigation: the landing
   *  of a reader who turned the new issue page on stores that choice here (`withIssuePage`),
   *  since each landing is a context of its own. It holds no chunk; `hold` does. */
  readonly prepare?: (context: BrowserContext) => Promise<void>;
  /** Holds a chunk in the landing's own context before its navigation, where the landing is one
   *  that holds a chunk. It stands apart from `prepare` so that a row which holds chunks of its
   *  own (`e2e/landing-reads-held-chunks.e2e.ts`) can set up the reader's state without it. */
  readonly hold?: (context: BrowserContext) => Promise<void>;
  /** Who the landing is signed in as, alice where it names nobody. Each Inbox opened on a thread
   *  has a reader of its own, since the Inbox opens on its reader's top row and each reader has
   *  one. */
  readonly reader?: string;
  /** The bound on the landing's reads, at most `ISSUE_READ_BOUND`, where there is one: each
   *  issue page has one, the default page's on any tab and the outline reader's. Every landing,
   *  whatever it reads, is held to at most `WAVE_BOUND` waves. */
  readonly readBound?: number;
  /** What the page opens to draw its own content, where that is one item of several the page
   *  could open - an Inbox's question or thread, a document's ask or comment, a tab's plan or
   *  ask, an outline's task - which its failure names where it never draws it. */
  readonly opens?: string;
  /** The viewport the tab opens at before its navigation, where the landing measures a width
   *  other than the project's default - an Inbox below `READING_PANE_QUERY` (1280 px), which
   *  draws no reading column and sends no `column=1`. */
  readonly viewport?: { readonly height: number; readonly width: number };
}

/** The issue page's route chunk, which `/issues/<key>` renders for every reader, whatever issue
 *  page they chose (`web/src/features/issue-page/IssuePage.tsx`). */
const ISSUE_PAGE_CHUNK = /\/assets\/IssuePage-[^/]+\.js$/u;

/** The document page's route chunk (`web/src/app.tsx`). */
const DOCUMENT_PAGE_CHUNK = /\/assets\/DocumentPage-[^/]+\.js$/u;

/** Dashboard's chunk, the one chunk today's page and the new page both load Dashboard from,
 *  named after the module they import (`web/src/features/dashboard/DashboardTab.tsx`). */
const DASHBOARD_CHUNK = "**/assets/DashboardTab-*.js";

/** How long Dashboard's chunk is held after the page asks for it, as
 *  `e2e/landing-reads-held-engine.e2e.ts` holds the Markdown engine's. */
const DASHBOARD_HOLD_MS = 400;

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

export function landingsOf(world: World): Landing[] {
  // A reader who turned the new issue page on: the landing is a context of its own, so it stores
  // that choice, and its route chunk is the issue page's, which the entry starts for every issue
  // address.
  const outlineReader: Pick<Landing, "prepare" | "routeChunk"> = {
    prepare: (context) => withIssuePage(context, "alice"),
    routeChunk: ISSUE_PAGE_CHUNK,
  };
  // An issue page's own data: its issue, read from its own route or carried by the landing of its
  // page. The default issue page lands on `World.issue`; every other issue landing lands on an
  // issue of its own, and its own data is that issue's.
  const issueDataOf =
    (key: string) =>
    (read: Read): boolean =>
      read.pathname === `/api/v1/issues/${key}` || landingFor(read, "issue");
  // The Inbox's own data, whichever row it opens on: its rows' route, or the landing of its page.
  const inboxData = (read: Read): boolean =>
    read.pathname === "/api/v1/inbox" || landingFor(read, "inbox");
  // The read a document page gates on: `DocumentPage` holds everything else until
  // `["artifact-ref", "CORE/<slug>"]` answers with the document's id
  // (`web/src/features/document/DocumentPage.tsx`,
  // `web/src/features/document/useProjectArtifact.ts`), and the subscribers, text, blocks and
  // asks reads all name that id.
  const documentDataOf =
    (slug: string) =>
    (read: Read): boolean =>
      read.pathname === `/api/v1/projects/CORE/artifacts/${slug}` || landingFor(read, "document");
  // A document page's first block, the document page's own content below, and beside it `item`,
  // what the page draws in its margin: a body that has the block, and the item in its margin, so
  // the window closes only once both are on the screen.
  const documentWith = (page: Page, item: Locator): Locator =>
    page
      .locator("body")
      .filter({ has: documentEditor(page).locator("[data-block-id]") })
      .getByTestId("margin-sheet")
      .locator(item);
  // The accessible name of a reference to `World.issue` once the page has read the issue: its
  // key, its status's words and its title (`issueReferenceName`, `e2e/reference-surfaces.ts`).
  // The reference draws the status mark and the key, and its title only in that name, so the
  // name is what the window waits for: until the read that names the issue answers, the
  // reference stands as the words written, with no name of its own.
  const issueName = issueReferenceName({
    key: world.issue,
    status: world.issueStatus,
    title: ISSUE_TITLE,
  });
  // A link a rendered body draws for `World.issue`, named as above: the link is
  // `e2e/reference-titles.e2e.ts`'s, which reads a rendered comment's reference to an issue, and
  // its reply where the Inbox draws it, by that name (`expectIssueReference`).
  const namedIssue = (scope: Locator): Locator =>
    scope.getByRole("link", { exact: true, name: issueName });
  // An Inbox opened on a thread (`InboxThread`), the one row of its reader's Inbox, which the
  // Inbox's column opens as it lands at the reading column's width, as the question's Inbox does.
  // Its own content is the thread's newest reply drawn in the pane with the issue it cites named:
  // the turn is `e2e/reading-inbox-threads.e2e.ts`'s inbox-thread-turn row's, which reads
  // `inboxPane(page).locator('[data-inbox-thread-turn="…"]')` once the Inbox opens the thread,
  // and the name in it is `namedIssue`'s. It has no route chunk: the entry draws the Inbox itself.
  const inboxThread = (name: Landing["name"], shape: InboxThread): Landing => ({
    address: "/",
    content: (page) =>
      namedIssue(inboxPane(page).locator(`[data-inbox-thread-turn="${shape.reply}"]`)),
    opens:
      `${shape.reader}'s ${shape.kind} thread ${shape.thread} in its pane, its reply ` +
      `${shape.reply} naming ${world.issue}`,
    name,
    ownData: inboxData,
    reader: shape.reader,
  });
  // The outline reader's issue, for a reader whose stored choice is the new issue page: the new
  // page draws there, and opens on Dashboard. Its own content is Dashboard's items, each drawn
  // with the name of what it cites: the open question and the three threads that `OutlineIssue`
  // lists, each linking the first issue by its name (`issueName`). Every reference any of them
  // cites comes from the one names read Dashboard makes, so the window closes only once that read
  // has answered and the threads' own reads have drawn their entries; a window that closed at the
  // page's column (`issueRead`'s locator, `e2e/issue-page.ts`) closed before Dashboard's reads
  // were sent at all. The item ids are `e2e/dashboard-support.ts`'s (`testIdOf`). It is held to
  // the default issue page's bound of reads.
  const outlineIssue: Landing = {
    address: `/issues/${world.outline.key}`,
    content: (page) =>
      world.outline.items.reduce(
        (dashboard, item) =>
          dashboard.filter({
            has: page
              .getByTestId(item)
              .locator(
                `a[data-row-reference="dispatch://${world.issue}"][aria-label=${JSON.stringify(issueName)}]`
              ),
          }),
        page.locator("[data-dashboard]")
      ),
    readBound: ISSUE_READ_BOUND,
    name: "issue page of an outline reader",
    ...outlineReader,
    ownData: issueDataOf(world.outline.key),
  };
  const issueData = issueDataOf(world.issue);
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
      ownData: inboxData,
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
      routeChunk: DOCUMENT_PAGE_CHUNK,
      ownData: documentDataOf(world.document),
    },
    outlineIssue,
    {
      // The outline reader's issue again, with Dashboard's chunk held `DASHBOARD_HOLD_MS` after
      // the page asks for it, so that it arrives after the landing has answered, as it does on a
      // slow link. R9 of dispatch://INFRA-6276/spec holds the bound of two waves there too: where
      // a chunk the page draws with arrives after the landing's answer, a read that needs no other
      // read's answer still goes out in the same draw as the reads beside it, so the late chunk
      // delays a wave and adds none. The new page's slots draw around Dashboard, and a page that
      // drew them while Dashboard's chunk was still coming sent their names read without
      // Dashboard's reads, which went out only once the chunk arrived, after that read had
      // answered: the handoffs, each thread's own read and Dashboard's own names read, a third
      // wave. The landing above draws that way only where its timing falls so; held, the chunk
      // comes after the landing's answer on every run, and the landing measures whether
      // Dashboard's reads still add no wave though nothing holds the page for that chunk:
      // Dashboard's view asks for it only as it mounts
      // (`web/src/features/issue-page/slots/view-dashboard.tsx`). Of those reads, the landing now
      // carries each thread's own read and what Dashboard's own names read asks for
      // (`page.issue.thread_reads` and `page.issue.reference_targets`, which `seedIssuePage` in
      // `web/src/api/queries.ts` seeds for Dashboard to take in place of asking), and the shell
      // starts the handoffs read ahead of the page's code
      // (`web/src/features/issue-page/OutlinePageReads.tsx`), beside the slots' own. Its content,
      // its own data, its bound of reads and its reader's state (`prepare`) are the outline
      // reader's landing's; the hold is its own.
      ...outlineIssue,
      name: "issue page of an outline reader with Dashboard's chunk held",
      hold: async (context) => {
        await context.route(DASHBOARD_CHUNK, async (route) => {
          const held = Promise.withResolvers<void>();
          setTimeout(held.resolve, DASHBOARD_HOLD_MS);
          await held.promise;
          await route.continue();
        });
      },
    },
    inboxThread("inbox opened on a comment thread", world.inboxComment),
    inboxThread("inbox opened on an issue message thread", world.inboxMessage),
    inboxThread("inbox opened on an agent's direct reply", world.inboxAgent),
    {
      address: `/projects/CORE/documents/${world.documentAsk.slug}`,
      // A document page whose document holds an open ask that cites nothing (`DocumentAsk`), so
      // what the page waits on beyond its text is the ask. Its own content is the document's
      // first block, as on the document page above, and the ask's card in the margin with its
      // question: the card is `e2e/prefix-links.e2e.ts`'s, which finds an ask of a project
      // document at `page.getByTestId("margin-sheet").locator('[data-margin-item="…"]')`, and
      // the margin stands beside the document at the width every project that runs this row has.
      content: (page) =>
        documentWith(
          page,
          page.locator(`[data-margin-item="${world.documentAsk.ask}"]`, {
            hasText: world.documentAsk.question,
          })
        ),
      opens: `the open ask ${world.documentAsk.ask} in its margin`,
      name: "document page holding an open ask",
      routeChunk: DOCUMENT_PAGE_CHUNK,
      ownData: documentDataOf(world.documentAsk.slug),
    },
    {
      address: `/projects/CORE/documents/${world.documentComment.slug}`,
      // A document page whose document holds a comment that cites the first issue
      // (`DocumentComment`). Its own content is the document's first block, as on the document
      // page above, and the comment's card in the margin with the issue it cites named: the card
      // is `e2e/deep-links.e2e.ts`'s, which reads a project document's unanchored comment at
      // `page.getByTestId("margin-sheet").locator('[data-margin-item="…"]')`, and the name in it
      // is `namedIssue`'s, which `e2e/reference-titles.e2e.ts` reads in a margin thread's card.
      content: (page) =>
        documentWith(
          page,
          namedIssue(page.locator(`[data-margin-item="${world.documentComment.comment}"]`))
        ),
      opens: `the comment ${world.documentComment.comment} in its margin, naming ${world.issue}`,
      name: "document page holding a comment that cites an issue",
      routeChunk: DOCUMENT_PAGE_CHUNK,
      ownData: documentDataOf(world.documentComment.slug),
    },
    {
      address: `/issues/${world.planTab.key}/plan`,
      // The Plan tab, for a reader with no stored issue-page choice (`PlanTab`): the tab draws
      // the plan whole in its editor, which names each project document a task cites before it
      // draws the text. Its own content is that editor with both names drawn: a name in the
      // editor is `e2e/reference-titles.e2e.ts`'s `expectDrawnNames`, which reads
      // `a.dispatch-reference` carrying the reference in `data-dispatch-href` inside
      // `documentEditor(page)` as its target's name. Until a name is read the editor draws the
      // reference as written, whose slug is no document's name. It is held to the default issue
      // page's bound of reads.
      content: (page) =>
        world.planTab.cited.reduce(
          (editor, { name, reference }) =>
            editor.filter({
              has: page.locator(`a.dispatch-reference[data-dispatch-href="${reference}"]`, {
                hasText: name,
              }),
            }),
          documentEditor(page)
        ),
      opens:
        `the plan ${world.planTab.plan}, naming ` +
        world.planTab.cited.map(({ name }) => name).join(" and "),
      readBound: ISSUE_READ_BOUND,
      name: "issue page opened on its Plan tab",
      routeChunk: ISSUE_PAGE_CHUNK,
      ownData: issueDataOf(world.planTab.key),
    },
    {
      address: `/issues/${world.conversationTab.key}/conversation`,
      // The Conversation tab, for a reader with no stored issue-page choice (`ConversationTab`).
      // Its own content is the answered ask's card with the issue its answer cites named: the
      // card is `e2e/ask-answer-area.e2e.ts`'s, which reads an answered ask at
      // `page.locator("#issue-conversation-panel").getByTestId("ask-…")` once it lands on
      // `/conversation`, and the name in its answer is `namedIssue`'s. It is held to the default
      // issue page's bound of reads.
      content: (page) =>
        namedIssue(
          page.locator("#issue-conversation-panel").getByTestId(`ask-${world.conversationTab.ask}`)
        ),
      opens: `the answered ask ${world.conversationTab.ask}, its answer naming ${world.issue}`,
      readBound: ISSUE_READ_BOUND,
      name: "issue page opened on its Conversation tab",
      routeChunk: ISSUE_PAGE_CHUNK,
      ownData: issueDataOf(world.conversationTab.key),
    },
    {
      address: `/issues/${world.outlineTab.key}/children`,
      // The outline reader's page opened on its children, an address other than its own and
      // Dashboard's (`OutlineTab`): the outline draws its rows and puts the focus on the child.
      // Its own content is the plan task's row with the issue its words cite by a dashboard URL
      // named as `issueName` says: the row's words and the link are
      // `e2e/reading-conversation.e2e.ts`'s node-row-words row's, which reads
      // `rowWords(nodeRow(page, …))` and, in it, the link a dashboard URL draws by its exact
      // name. The name comes from the outline's one names read, so the window closes only once
      // that read has answered. It is held to the default issue page's bound of reads.
      content: (page) =>
        rowWords(nodeRow(page, world.outlineTab.task)).getByRole("link", {
          exact: true,
          name: issueName,
        }),
      opens: `the plan task ${world.outlineTab.task}, naming ${world.issue} by its dashboard URL`,
      readBound: ISSUE_READ_BOUND,
      name: "issue page of an outline reader opened on its children",
      ...outlineReader,
      ownData: issueDataOf(world.outlineTab.key),
    },
    {
      address: "/",
      // The Inbox below `READING_PANE_QUERY` (1280 px, `web/src/features/shell/useDialog.ts`)
      // with no `?item=`: it draws its list of short rows and no reading column, and its landing
      // read carries no `column` parameter (`web/src/api/queries.ts`, `inboxLandingRead`). Its
      // own content is the seed's question row in the list with the question's words drawn: the
      // list and row locators are `e2e/inbox-pane.ts`'s (`inboxList`) and
      // `e2e/inbox-reading-pane.e2e.ts`'s (`inboxList(page).locator('[data-inbox-row="…"]')`),
      // and at 1024 px `AskShortRow` (`web/src/features/inbox/Inbox.tsx`) draws `ask.question`
      // on the row's title line. It has no route chunk: the entry draws the Inbox itself.
      content: (page) =>
        inboxList(page).locator(`[data-inbox-row="${world.inboxAsk.id}"]`, {
          hasText: world.inboxAsk.question,
        }),
      opens: `the question row ${world.inboxAsk.id} of ${world.inboxAsk.issue} in the list without the reading column`,
      name: "inbox below the reading column's width",
      ownData: inboxData,
      viewport: { height: 800, width: 1024 },
    },
  ];
}

/**
 * Opens `landing`'s own context and its tab, as each row that lands on it does. The context is
 * signed in afresh as the landing's reader, so it holds no query cache, no HTTP cache and no
 * parsed chunk of a page an earlier landing opened, which is what makes the landing cold. It
 * holds the reader's state `prepare` sets up, and the chunk `hold` holds where `withHold` asks for
 * it; the tab opens at the landing's viewport. The caller closes the context, which is closed
 * here only where opening it failed.
 */
export async function openLanding(
  browser: Browser,
  landing: Landing,
  { withHold }: { readonly withHold: boolean }
): Promise<{ readonly context: BrowserContext; readonly tab: Page }> {
  const context = await asUser(browser, landing.reader ?? "alice");
  try {
    if (withHold) await landing.hold?.(context);
    await landing.prepare?.(context);
    const tab = await context.newPage();
    if (landing.viewport !== undefined) {
      await tab.setViewportSize(landing.viewport);
    }
    return { context, tab };
  } catch (error) {
    await context.close();
    throw error;
  }
}
