/** Every surface of an issue's Referenced by, and every other list of what references a node, as
 *  this tree's dashboard draws it, against the same surface as the merge base's dashboard draws
 *  it, on one seed in one run, for alice, who reads every source, and for bob, who may read
 *  neither the block reserved for alice nor the private project. The merge base's dashboard is its
 *  build, served by e2e/main-bundle.ts beside this tree's and reading this tree's server: it reads
 *  an issue's list whole, through `GET /api/v1/references`, which the paging keeps as it was, so
 *  what it draws is what the merge base draws of the same data.
 *
 *  The reference each row holds this tree's drawing to is the merge base's whole drawing, every
 *  page open, in order, less the rows the access rule withholds from the reader, whether or not
 *  the merge base drew them: for bob, the private project's two sources, which the seed makes the
 *  sources of one link each, so leaving them out changes no other card.
 *
 *  Only e2e/main-bundle.config.ts lists this file, and its rows serve the build that
 *  DISPATCH_E2E_MAIN_WEB_DIST names: no CI lane builds the merge base's dashboard.
 *
 *  @stack real The server answers both dashboards from one database: each surface's rows and
 *  their count, the paged read's to this tree's page and the whole read's to the merge base's,
 *  each with the access rule applied for the reader, and the live events that refresh an open
 *  list. */

import { fileURLToPath } from "node:url";

import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";
import { showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  patchIssue,
  sessionCookie,
} from "./api";
import { conversationThreadScope } from "./editor";
import { viewportAt } from "./issue-page";
import { blockNode } from "./issue-page-g";
import { primarySpec, rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { Supervisor } from "./local-instance-support";
import { withoutScrollAnchoring } from "./mermaid-helpers";
import { conversationTurn } from "./reference-surfaces";
import {
  COUNT_ROUTE,
  LIST_PANELS,
  LIST_SHOW_MORE,
  type ListSurface,
  openList,
  PAGE_ROUTE,
  PAGE_ROWS,
  READERS,
  type Reader,
  type ReferencedBySeed,
  seedReferencedBy,
  widthOf,
} from "./referenced-by-seed";
import { settledValue } from "./settled";
import { answerTheBuildPoll } from "./stub/stub-test";
import {
  type Browser,
  type BrowserContext,
  test as dispatchTest,
  expect,
  type Locator,
  type Page,
  type TestInfo,
} from "./test";
import { asUser } from "./users";

/** The package every command of the suite runs from. */
const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));

/** How many lines of the main bundle's output a refusal names. */
const tailLines = 20;

/** The merge base's dashboard, served on a loopback origin of its own. */
interface MainBundle {
  readonly origin: string;
}

/** Starts e2e/main-bundle.ts for this worker's Dispatch server and answers the origin it serves
 *  the merge base's dashboard on, once it says so; `supervisor` stops it. Its output is read to
 *  its end, so a full pipe never stops it, and a bundle that ends before it serves is refused with
 *  how it exited and its last lines: DISPATCH_E2E_MAIN_WEB_DIST naming no build is one. */
async function startMainBundle(supervisor: Supervisor): Promise<MainBundle> {
  const running = supervisor.startPiped(
    "the main bundle",
    ["bun", fileURLToPath(new URL("./main-bundle.ts", import.meta.url))],
    dispatchPackage,
    { ...process.env, DISPATCH_E2E_MAIN_TARGET: new URL(baseUrl).origin }
  );
  const tail: string[] = [];
  const found = Promise.withResolvers<string>();
  const read = async (stream: NodeJS.ReadableStream) => {
    const decoder = new TextDecoder();
    let partial = "";
    for await (const chunk of stream as AsyncIterable<Uint8Array>) {
      const lines = (partial + decoder.decode(chunk, { stream: true })).split("\n");
      partial = lines.pop() ?? "";
      for (const line of lines) {
        tail.push(line);
        if (tail.length > tailLines) tail.shift();
        const served = /^main bundle on (http:\/\/127\.0\.0\.1:\d+) /u.exec(line);
        if (served?.[1] !== undefined) found.resolve(served[1]);
      }
    }
  };
  void Promise.allSettled([read(running.child.stdout), read(running.child.stderr)]).then(
    async () => {
      const code = await running.exited.catch((error: unknown) => String(error));
      found.reject(
        new Error(`the main bundle exited ${code ?? running.child.signalCode}:\n${tail.join("\n")}`)
      );
    }
  );
  return { origin: await found.promise };
}

/** The rows' `test`, with the merge base's dashboard served for the worker's whole life. */
const test = dispatchTest.extend<Record<never, never>, { mainBundle: MainBundle }>({
  mainBundle: [
    // Playwright refuses a first argument that is not a destructuring pattern.
    // biome-ignore lint/correctness/noEmptyPattern: the bundle takes no other fixture.
    async ({}, use) => {
      const supervisor = new Supervisor();
      try {
        await use(await startMainBundle(supervisor));
      } finally {
        await supervisor.stop();
      }
    },
    { scope: "worker", timeout: 60_000 },
  ],
});

/** One reader's page of each dashboard: this tree's, from the row's Dispatch server, and the merge
 *  base's, from the main bundle, both signed in with the one cookie of the reader, which is
 *  host-only on 127.0.0.1 and so reaches both origins. */
interface BothBundles {
  readonly head: Page;
  readonly main: Page;
  readonly close: () => Promise<void>;
}

/** Opens both dashboards as `login` at the project's width, with the new issue page turned on
 *  where `newPage` is true. `beforeLoad` runs on this tree's page before it loads anything, for a
 *  route the row holds a read with. */
async function bothBundles(
  browser: Browser,
  main: MainBundle,
  login: Reader,
  testInfo: TestInfo,
  newPage: boolean,
  beforeLoad?: (head: Page) => Promise<void>
): Promise<BothBundles> {
  const contexts: BrowserContext[] = [];
  try {
    const head = await asUser(browser, login);
    contexts.push(head);
    const atMain = await browser.newContext({ baseURL: main.origin });
    contexts.push(atMain);
    await atMain.addCookies([await sessionCookie(login)]);
    if (newPage) {
      await withIssuePage(head, login);
      await withIssuePage(atMain, login);
    }
    const viewport = viewportAt(widthOf(testInfo));
    const headPage = await head.newPage();
    const mainPage = await atMain.newPage();
    await headPage.setViewportSize(viewport);
    await mainPage.setViewportSize(viewport);
    // The merge base's page polls the server for the build it serves, which is this tree's, and
    // would offer a reload; it is answered with the merge base's own entry instead.
    await answerTheBuildPoll(mainPage);
    await beforeLoad?.(headPage);
    return {
      close: async () => {
        for (const context of contexts) await context.close();
      },
      head: headPage,
      main: mainPage,
    };
  } catch (error) {
    for (const context of contexts) await context.close();
    throw error;
  }
}

/** One row of a list as the reader sees it: its line (the row's label, its time as the instant it
 *  names, its edited mark and its block link's words), the address of each link of that line,
 *  and what stands under it (the excerpt's text, or the deletion line in its place). */
interface DrawnRow {
  readonly line: string;
  readonly links: readonly string[];
  readonly body: string;
}

/** One card of a list: the words of its source and where they link, and its rows. */
interface DrawnCard {
  readonly source: string;
  readonly link: string | null;
  readonly rows: readonly DrawnRow[];
}

/** A list as the reader sees it: its cards, the words of the control under its rows (none where
 *  it draws none), the words of the control that opened it, and how many addresses its words
 *  still draw as written, which a reference does until its target's read lands. */
interface ListState {
  readonly cards: readonly DrawnCard[];
  readonly more: string | null;
  readonly control: string | null;
  readonly unnamed: number;
}

/** What `panel`, a Referenced by panel, draws, with the words of the control `more` selects under
 *  its rows. Every time is read as the instant its `datetime` names, since its words ("4 minutes
 *  ago") move with the clock between two reads. */
function referencedByPanelState(panel: Locator, more: string | undefined): Promise<ListState> {
  return panel.evaluate((section, under) => {
    const words = (node: Element | null | undefined): string => {
      if (node === null || node === undefined) return "";
      const copy = node.cloneNode(true) as Element;
      for (const time of copy.querySelectorAll("time")) {
        time.textContent = `<${time.getAttribute("datetime") ?? time.textContent ?? ""}>`;
      }
      return (copy.textContent ?? "").replace(/\s+/gu, " ").trim();
    };
    const hrefs = (node: Element | null | undefined): string[] =>
      [...(node?.querySelectorAll("a") ?? [])].map((link) => link.getAttribute("href") ?? "");
    const cards = [...(section.querySelector(":scope > ul")?.children ?? [])].map((card) => {
      const head = card.firstElementChild;
      const rows = card.querySelector(":scope > ul")?.children ?? [];
      return {
        link: head?.querySelector("a")?.getAttribute("href") ?? null,
        rows: [...rows].map((row) => ({
          body: [...row.children].slice(1).map(words).join(" | "),
          line: words(row.firstElementChild),
          links: hrefs(row.firstElementChild),
        })),
        source: words(head),
      };
    });
    const control =
      section.id === ""
        ? null
        : document.querySelector(`[aria-controls="${CSS.escape(section.id)}"]`);
    const shown = under === null ? null : section.querySelector(under);
    return {
      cards,
      control: control === null ? null : (control.getAttribute("aria-label") ?? words(control)),
      more: shown === null ? null : words(shown),
      unnamed: (section.textContent ?? "").split("dispatch://").length - 1,
    };
  }, more ?? null);
}

/** What a page draws of a list once every reference in it is named and two reads a poll apart
 *  agree. */
async function settledState(panel: Locator, more: string | undefined, what: string) {
  await expect
    .poll(() => referencedByPanelState(panel, more).then((state) => state.unnamed), {
      message: `${what} still draws an address as written`,
    })
    .toBe(0);
  return settledValue(what, () => referencedByPanelState(panel, more));
}

/** The rows a Referenced by panel draws, on either dashboard. */
function drawnRows(panel: Locator): Locator {
  return panel.locator(":scope > ul > li > ul > li");
}

/** How many rows `cards` hold. */
function rowsOf(cards: readonly DrawnCard[]): number {
  return cards.reduce((total, card) => total + card.rows.length, 0);
}

/** The first `rows` rows of `cards`, each card with those of its rows among them and none whose
 *  rows all come after them, as a list draws its first pages. */
function firstRows(cards: readonly DrawnCard[], rows: number): DrawnCard[] {
  let left = rows;
  return cards.flatMap((card) => {
    const kept = card.rows.slice(0, left);
    left -= kept.length;
    return kept.length === 0 ? [] : [{ ...card, rows: kept }];
  });
}

/** The merge base's whole drawing of one surface for one reader, and what this tree owes of it. */
interface Reference {
  /** Every card the merge base drew, in order, with every page open. */
  readonly drawn: readonly DrawnCard[];
  /** Those cards less the ones the access rule withholds from the reader. */
  readonly cards: readonly DrawnCard[];
  /** How many rows the merge base drew that the access rule withholds from the reader. */
  readonly withheld: number;
  /** The words of the control that opened the merge base's list. */
  readonly control: string | null;
}

/** Whether `card`, as a list draws it, is one of the private project's sources: its source's
 *  words name the private project's issue (`sourceLabel`, `ReferencedBy.tsx`). */
function isHidden(card: DrawnCard, seeded: ReferencedBySeed): boolean {
  return card.source.endsWith(` · ${seeded.hidden}`);
}

/** The reference `state`, the merge base's drawing of a list with every page open, gives this
 *  tree's drawing for `login`. For alice it also holds the scope of the private project: the
 *  merge base draws its issue and its comment, one row each. */
function referenceFrom(
  state: ListState,
  seeded: ReferencedBySeed,
  login: Reader,
  what: string
): Reference {
  expect(state.more, `${what} draws a control under its rows with every page open`).toBeNull();
  const hidden = state.cards.filter((card) => isHidden(card, seeded));
  if (login === "alice") {
    expect(
      hidden.map((card) => card.rows.length),
      `${what} draws the private project's issue and comment as one row each`
    ).toEqual([1, 1]);
  }
  const withheld = login === "bob" ? hidden : [];
  return {
    cards: state.cards.filter((card) => !withheld.includes(card)),
    control: state.control,
    drawn: state.cards,
    withheld: rowsOf(withheld),
  };
}

/** Opens the merge base's `surface` list as `login`, every page of it, and answers the reference
 *  this tree's drawing is held to. */
async function referenceOf(
  page: Page,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  login: Reader
): Promise<Reference> {
  const what = `the merge base's ${surface} list as ${login}`;
  const panel = await openList(page, seeded, surface);
  await openEveryPage(panel, surface, what);
  return referenceFrom(
    await settledState(panel, LIST_SHOW_MORE[surface], what),
    seeded,
    login,
    what
  );
}

/** Presses the control under `panel`'s rows until it is gone, each press once the rows it drew
 *  before stand. A pending panel draws neither rows nor the control, so the list's first row must
 *  stand before the loop reads the control's absence as the list's end. */
async function openEveryPage(panel: Locator, surface: ListSurface, what: string): Promise<void> {
  await expect(drawnRows(panel).first(), `${what} draws no first row`).toBeVisible();
  const more = panel.locator(LIST_SHOW_MORE[surface]);
  for (let presses = 0; ; presses += 1) {
    const standing = await settledValue(`${what} before press ${presses + 1}`, async () => ({
      more: await more.count(),
      rows: await drawnRows(panel).count(),
    }));
    if (standing.more === 0) return;
    expect(presses, `${what} still draws its control after ${presses} presses`).toBeLessThan(10);
    await more.click();
    await expect(drawnRows(panel), `${what}: press ${presses + 1} drew no rows`).not.toHaveCount(
      standing.rows
    );
  }
}

/** The number a "Referenced by (N)" control names, or null for other words. */
function countIn(words: string | null): number | null {
  const named = new RegExp(`^${PROPERTY_LABELS.referenced_by} \\((\\d+)\\)$`, "u").exec(
    words ?? ""
  );
  return named === null ? null : Number(named[1]);
}

/** What this tree's new page owes once it draws `drawn` rows of `reference`: those rows in their
 *  cards, Show more with the rows left, and the margin's count of every row. */
function owedOnTheNewPage(reference: Reference, drawn: number): ListState {
  const total = rowsOf(reference.cards);
  return {
    cards: firstRows(reference.cards, drawn),
    control: `${PROPERTY_LABELS.referenced_by} (${total})`,
    more: drawn < total ? showMoreName(total - drawn) : null,
    unnamed: 0,
  };
}

/** Holds this tree's new page, drawing `drawn` rows, to what it owes of `reference`. */
async function expectOwed(
  panel: Locator,
  reference: Reference,
  drawn: number,
  what: string
): Promise<void> {
  await expect
    .poll(() => referencedByPanelState(panel, LIST_SHOW_MORE.details), {
      message: `${what} is not drawn as the merge base draws it, less the withheld rows`,
    })
    .toEqual(owedOnTheNewPage(reference, drawn));
}

/** The merge base's count, less the rows it drew that the reader may not read, is the count this
 *  tree's new page names. */
function expectCountAsAtMain(reference: Reference, what: string): void {
  const atMain = countIn(reference.control);
  expect(atMain, `${what}: the merge base names no count`).not.toBeNull();
  expect(
    (atMain ?? 0) - reference.withheld,
    `${what}: the merge base's count less its withheld rows is not the rows its list holds for the reader`
  ).toBe(rowsOf(reference.cards));
}

/** The reads of what references a node each page sends, from the moment this is called: the `to`
 *  of each `GET /api/v1/references`, and every read of an issue's list a page at a time or of its
 *  count. */
function watchReferenceReads(page: Page): { readonly whole: string[]; readonly paged: string[] } {
  const reads = { paged: [] as string[], whole: [] as string[] };
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === "/api/v1/references") reads.whole.push(url.searchParams.get("to") ?? "");
    if (url.pathname === PAGE_ROUTE || url.pathname === COUNT_ROUTE) reads.paged.push(url.href);
  });
  return reads;
}

// SLOW(>=2s): fifty links written through the API, then for each of two readers today's issue
// page loaded on both dashboards and its list opened to the end on each.
test("today's header draws main's rows once every page is open, for each reader, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
    const both = await bothBundles(browser, mainBundle, login, testInfo, false);
    try {
      const what = `the header as ${login} with every page open`;
      const reference = await referenceOf(both.main, seeded, "header", login);
      const panel = await openList(both.head, seeded, "header");
      await openEveryPage(panel, "header", what);
      await expect
        .poll(() => referencedByPanelState(panel, LIST_SHOW_MORE.header), {
          message: `${what} is not drawn as the merge base draws it, less the withheld rows`,
        })
        .toEqual({ cards: reference.cards, control: reference.control, more: null, unnamed: 0 });
    } finally {
      await both.close();
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
// page loaded on both dashboards, the merge base's list opened to its end and this tree's pressed
// down page by page.
test("the new page's References draws main's rows page by page with main's count, for each reader, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
    const both = await bothBundles(browser, mainBundle, login, testInfo, true);
    try {
      const reference = await referenceOf(both.main, seeded, "details", login);
      expectCountAsAtMain(reference, `the new page's References as ${login}`);
      const total = rowsOf(reference.cards);
      const panel = await openList(both.head, seeded, "details");
      for (let drawn = PAGE_ROWS; ; drawn += PAGE_ROWS) {
        const shown = Math.min(drawn, total);
        const what = `the new page's References as ${login} with ${shown} rows drawn`;
        await expect(drawnRows(panel), what).toHaveCount(shown);
        await expectOwed(panel, reference, shown, what);
        if (shown === total) break;
        await panel.locator(LIST_SHOW_MORE.details).click();
      }
      await expect(panel.locator(LIST_SHOW_MORE.details)).toHaveCount(0);
    } finally {
      await both.close();
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
// page loaded on both dashboards and each list opened to its end.
test("the new page's References leaves out a private project's issue and comment block for a reader who may not read it, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
    const both = await bothBundles(browser, mainBundle, login, testInfo, true);
    try {
      const what = `the new page's References as ${login}`;
      const reference = await referenceOf(both.main, seeded, "details", login);
      expectCountAsAtMain(reference, what);
      const panel = await openList(both.head, seeded, "details");
      const total = rowsOf(reference.cards);
      for (let drawn = PAGE_ROWS; ; drawn += PAGE_ROWS) {
        const shown = Math.min(drawn, total);
        await expect(drawnRows(panel)).toHaveCount(shown);
        const state = await settledState(panel, LIST_SHOW_MORE.details, `${what}, ${shown} rows`);
        const hidden = state.cards.filter((card) => isHidden(card, seeded));
        if (login === "bob") {
          expect(hidden, `${what} draws a card of the private project with ${shown} rows`).toEqual(
            []
          );
        }
        if (shown === total) break;
        await panel.locator(LIST_SHOW_MORE.details).click();
      }
      // Every page open: the cards are the merge base's, the private project's two where the merge
      // base draws them for alice (`referenceFrom` holds that it draws both) and neither for bob,
      // and the count is of the rows the list holds for the reader.
      await expectOwed(panel, reference, total, `${what} with every page open`);
    } finally {
      await both.close();
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
// page loaded on both dashboards, and this tree's loaded twice with its count held: once until the
// list stands at its top, and once until a press has drawn its second page.
test("the new page's Show more takes a press while its count is out, and its number moves no row, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
    // Each read of this tree's count waits until the case lets it go, and a new hold holds the
    // reads after it. The route stands before the page loads.
    let counted = Promise.withResolvers<void>();
    const both = await bothBundles(browser, mainBundle, login, testInfo, true, async (head) => {
      await head.route(`**${COUNT_ROUTE}?**`, async (route) => {
        await counted.promise;
        await route.continue();
      });
    });
    try {
      const what = `the new page's References as ${login}`;
      const reference = await referenceOf(both.main, seeded, "details", login);
      expectCountAsAtMain(reference, what);
      const total = rowsOf(reference.cards);
      expect(total, `${login}'s list holds no third page`).toBeGreaterThan(2 * PAGE_ROWS);

      const panel = both.head.locator(LIST_PANELS.details);
      const more = panel.locator(LIST_SHOW_MORE.details);
      // Where the list stands as the reader sees it: the box of each row it draws and of the Files
      // row under References, and the scroll of each box that holds the list. The page's scroll
      // anchoring is off (`withoutScrollAnchoring`), as in Safari, which has none: with it on,
      // Chromium scrolls by what is drawn above the row it anchors on, so the rows move down the
      // page while their boxes stand still on screen. A scroll the page makes itself to keep a row
      // in place shows in the scroll offsets.
      const place = () =>
        panel.evaluate((section) => {
          const box = (element: Element | null | undefined) => {
            if (element === null || element === undefined) return null;
            const { height, width, x, y } = element.getBoundingClientRect();
            return [x, y, width, height].map((value) => Math.round(value * 10) / 10);
          };
          const files = document
            .querySelector('[data-testid="issue-margin"] [data-testid="issue-files"]')
            ?.closest('[data-margin-section="references"] > div > div');
          const scrolls: number[][] = [];
          for (let up = section.parentElement; up !== null; up = up.parentElement) {
            scrolls.push([up.scrollLeft, up.scrollTop]);
          }
          return {
            files: box(files),
            rows: [...section.querySelectorAll(":scope > ul > li > ul > li")].map(box),
            scrolls,
          };
        });
      // With `drawn` rows drawn and the count still held, lets the count answer, and holds that
      // its number comes to Show more and moves no row and not the Files row.
      const countArrives = async (drawn: number, step: string) => {
        await expect(drawnRows(panel), step).toHaveCount(drawn);
        await expect(more, `${step}: Show more names a number while its count is out`).toHaveText(
          CONTROL_LABELS.show_more
        );
        await settledState(panel, LIST_SHOW_MORE.details, `${step}, before its count answers`);
        const before = await settledValue(`${step}, before its count answers`, place);
        expect(before.files, "Details draws no Files row under References").not.toBeNull();
        counted.resolve();
        await expect(
          more,
          `${step}: Show more never named the merge base's number less the withheld rows`
        ).toHaveText(showMoreName(total - drawn));
        const after = await settledValue(`${step}, once its count answered`, place);
        expect(after, `${step}: the count's number moved a row or the Files row`).toEqual(before);
        await expectOwed(panel, reference, drawn, step);
      };

      await openList(both.head, seeded, "details");
      await withoutScrollAnchoring(both.head);
      await countArrives(PAGE_ROWS, `${what}, at the list's top with no press`);

      counted = Promise.withResolvers<void>();
      await openList(both.head, seeded, "details");
      await withoutScrollAnchoring(both.head);
      await expect(drawnRows(panel)).toHaveCount(PAGE_ROWS);
      await expect(more, "Show more names a number while its count is out").toHaveText(
        CONTROL_LABELS.show_more
      );
      await more.click();
      await expect(drawnRows(panel), "a press while the count is out drew no rows").toHaveCount(
        2 * PAGE_ROWS
      );
      await countArrives(2 * PAGE_ROWS, `${what} after one press`);
    } finally {
      counted.resolve();
      await both.close();
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
// page loaded on both dashboards, and a link added to the issue and removed while its list stands
// open with its second page held.
test("the new page's open list shows a link added and removed while it is open, with its count, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedBy();
  const added = await createIssue({
    project: "CORE",
    title: "An issue linked while the list is open",
  });
  const addedCards = (state: ListState) =>
    state.cards.filter((card) => card.source.endsWith(` · ${added.key}`)).length;
  for (const login of READERS) {
    const both = await bothBundles(browser, mainBundle, login, testInfo, true);
    try {
      const what = `the new page's open References as ${login}`;
      // The merge base's list stands with every page open, and this tree's with two pages.
      const atStart = await referenceOf(both.main, seeded, "details", login);
      const atMainPanel = both.main.locator(LIST_PANELS.details);
      const panel = await openList(both.head, seeded, "details");
      await expect(drawnRows(panel)).toHaveCount(PAGE_ROWS);
      await panel.locator(LIST_SHOW_MORE.details).click();
      await expect(drawnRows(panel)).toHaveCount(2 * PAGE_ROWS);
      await expectOwed(panel, atStart, 2 * PAGE_ROWS, `${what}, before the link`);

      const steps = [
        {
          cards: 1,
          change: () => patchIssue(added.key, { needs_add: [seeded.issue] }),
          step: "added",
        },
        {
          cards: 0,
          change: () => patchIssue(added.key, { needs_remove: [seeded.issue] }),
          step: "removed",
        },
      ];
      for (const { cards, change, step } of steps) {
        await change();
        const onMain = `the merge base's list once the link was ${step}`;
        const rows = rowsOf(atStart.drawn) + cards;
        await expect(drawnRows(atMainPanel), onMain).toHaveCount(rows);
        const state = await settledState(atMainPanel, LIST_SHOW_MORE.details, onMain);
        expect(addedCards(state), onMain).toBe(cards);
        const reference = referenceFrom(state, seeded, login, onMain);
        const after = `${what} once the link was ${step}`;
        expectCountAsAtMain(reference, after);
        await expectOwed(panel, reference, 2 * PAGE_ROWS, after);
        const drawn = await settledState(panel, LIST_SHOW_MORE.details, after);
        const keys = drawn.cards.flatMap((card) =>
          card.rows.map((row) => JSON.stringify([card.source, row.line, row.links]))
        );
        expect(keys.length - new Set(keys).size, `${after}: rows drawn twice`).toBe(0);
        expect(addedCards(drawn), after).toBe(cards);
      }
    } finally {
      await both.close();
    }
  }
});

/** The records the other lists of a node and the other reads of what references one are read on:
 *  an issue whose spec's requirement a comment of another issue cites, and on that other issue an
 *  ask and a document each a message cites. */
interface OtherLists {
  /** The issue whose spec holds the requirement. */
  readonly issue: string;
  /** The issue of the citing comment, the ask, the document and the two messages. */
  readonly citing: string;
  /** The requirement's node, which the new page's outline focuses. */
  readonly statement: string;
  /** The comment whose body cites the requirement. */
  readonly comment: string;
  /** The ask a message cites. */
  readonly ask: string;
}

/** The words of the requirement the other lists read. */
const CITED_REQUIREMENT = "Every other list reads as it reads at main.";

/** How many characters of an id an address writes short: the fewest the server resolves
 *  (e2e/prefix-links.e2e.ts). */
const SHORT_ID = 8;

async function seedOtherLists(): Promise<OtherLists> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `:::requirement{#r-cited}\n${CITED_REQUIREMENT}\n:::\n`,
    title: "An issue whose requirement another issue cites",
  });
  const citing = await createIssue({ project: "CORE", title: "The issue that cites it" });
  const comment = await createComment(
    citing.key,
    { body: `Before the rollout, see dispatch://${issue.key}/spec#b-r-cited first.` },
    { login: "bob" }
  );
  const ask = await createAsk(citing.key, { question: "Which cache backs the rollout?" });
  await createMessage(citing.key, {
    body: `Waiting on dispatch://${citing.key}/ask/${ask.id} today.`,
  });
  await createIssueArtifact(citing.key, {
    content: "The runbook of the rollout.\n",
    name: "runbook.md",
  });
  await createMessage(citing.key, {
    body: `The runbook is dispatch://${citing.key}/artifact/runbook-md for now.`,
  });
  const spec = await primarySpec(issue.key);
  return {
    ask: ask.id,
    citing: citing.key,
    comment: comment.id,
    issue: issue.key,
    statement: blockNode(spec.slug, "r-cited"),
  };
}

/** The entries of a list that is no Referenced by panel, as the reader sees each: its words, every
 *  time as the instant it names, and the address of each of its links. */
function entriesOf(list: Locator): Promise<{ text: string; links: string[] }[]> {
  return list.evaluateAll((entries) =>
    entries.map((entry) => {
      const copy = entry.cloneNode(true) as Element;
      for (const time of copy.querySelectorAll("time")) {
        time.textContent = `<${time.getAttribute("datetime") ?? time.textContent ?? ""}>`;
      }
      return {
        links: [...entry.querySelectorAll("a")].map((link) => link.getAttribute("href") ?? ""),
        text: (copy.textContent ?? "").replace(/\s+/gu, " ").trim(),
      };
    })
  );
}

/** One of the other surfaces, as both dashboards open it: `open` opens it on a page and answers
 *  what the row compares, a list's entries or a reference's words, read once the page has drawn
 *  them; `reads` says which `to` the surface's own read of what references a node names. */
interface OtherSurface {
  readonly name: string;
  readonly newPage: boolean;
  readonly reads: (to: string) => boolean;
  readonly open: (page: Page) => Promise<() => Promise<unknown>>;
}

function otherSurfaces(seeded: OtherLists, project: string): readonly OtherSurface[] {
  const short = seeded.ask.slice(0, SHORT_ID);
  const panelOf = (scope: Locator | Page) => scope.getByRole("region", { name: "Referenced by" });
  return [
    {
      name: "the focused node's list",
      newPage: true,
      open: async (page) => {
        const facts = await rowFacts(page, seeded.issue, seeded.statement);
        const references = facts.locator("[data-node-references]");
        await references
          .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
          .click();
        await expect(references.locator("li").first()).toBeVisible();
        return () => entriesOf(references.locator("li"));
      },
      reads: (to) => to.endsWith("#b-r-cited"),
    },
    {
      name: "an ask's list",
      newPage: false,
      open: async (page) => {
        await page.goto(`/issues/${seeded.citing}/asks/${seeded.ask}`);
        const turn = conversationTurn(page, "ask", seeded.ask);
        await turn
          .getByRole("button", {
            name: new RegExp(`^${PROPERTY_LABELS.referenced_by} \\(1\\)$`, "u"),
          })
          .click();
        const panel = panelOf(turn);
        await expect(drawnRows(panel)).toHaveCount(1);
        return () => referencedByPanelState(panel, undefined);
      },
      reads: (to) => to.endsWith(`/ask/${seeded.ask}`),
    },
    {
      name: "a document's list",
      newPage: false,
      open: async (page) => {
        await page.goto(`/issues/${seeded.citing}/artifacts/runbook-md`);
        const panel = panelOf(page);
        await expect(drawnRows(panel)).toHaveCount(1);
        return () => referencedByPanelState(panel, undefined);
      },
      reads: (to) => to.endsWith("/artifact/runbook-md"),
    },
    {
      name: "a block's list",
      newPage: false,
      open: async (page) => {
        await page.goto(`/issues/${seeded.issue}/spec`);
        const requirement = page.locator(
          '[data-proof-block-type="requirement"][data-block-id="r-cited"]'
        );
        await requirement
          .getByRole("button", { exact: true, name: PROPERTY_LABELS.referenced_by })
          .click();
        const panel = panelOf(requirement);
        await expect(drawnRows(panel)).toHaveCount(1);
        return () => referencedByPanelState(panel, undefined);
      },
      reads: (to) => to.endsWith("#b-r-cited"),
    },
    {
      name: "a block reference's title and card",
      newPage: false,
      open: async (page) => {
        await page.goto(`/issues/${seeded.citing}/comments/${seeded.comment}`);
        // The phone layout opens a comment's address in the full-screen Thread dialog, which
        // draws the turn again over the page's own copy, so the reader's link is the dialog's
        // there and the turn's above the phone breakpoint.
        const holder = conversationThreadScope(
          page,
          project,
          conversationTurn(page, "comment", seeded.comment)
        );
        const link = holder.locator('a[data-dispatch-ref$="#b-r-cited"]').first();
        await expect(link).toBeVisible();
        await expect(link).not.toContainText("dispatch://");
        // The card opens under the pointer, as e2e/reading-references.e2e.ts opens it: a touch
        // opens none, and Playwright's pointer is a mouse at either width.
        await link.hover();
        const card = page.locator("#ref-preview");
        await expect(card).toBeVisible();
        return async () => ({
          card: (await entriesOf(card))[0],
          title: (await entriesOf(link))[0],
        });
      },
      reads: (to) => to.endsWith("#b-r-cited"),
    },
    {
      name: "a short id's address",
      newPage: false,
      open: async (page) => {
        await page.goto(`/issues/${seeded.citing}/asks/${short}`);
        await expect(page).toHaveURL(`/issues/${seeded.citing}/asks/${seeded.ask}`);
        const turn = conversationTurn(page, "ask", seeded.ask);
        await expect(turn).toContainText("Which cache backs the rollout?");
        return async () => ({ opened: new URL(page.url()).pathname });
      },
      reads: (to) => to.endsWith(`/ask/${short}`),
    },
  ];
}

// SLOW(>=2s): an issue, a requirement and five citing records written, then for each of two
// readers six surfaces loaded on both dashboards.
test("the focused node's, an ask's, a document's and a block's lists, a block's card and a short id read and draw as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedOtherLists();
  for (const login of READERS) {
    for (const surface of otherSurfaces(seeded, testInfo.project.name)) {
      const what = `${surface.name} as ${login}`;
      const both = await bothBundles(browser, mainBundle, login, testInfo, surface.newPage);
      try {
        const atMainReads = watchReferenceReads(both.main);
        const atMainRead = await surface.open(both.main);
        const atMain = await settledValue(`main's ${what}`, atMainRead);
        const reads = watchReferenceReads(both.head);
        const read = await surface.open(both.head);
        await expect.poll(read, { message: `${what} is not drawn as at main` }).toEqual(atMain);
        for (const [bundle, sent] of [
          ["the merge base's", atMainReads],
          ["this tree's", reads],
        ] as const) {
          expect(
            sent.whole.filter(surface.reads),
            `${bundle} ${what} sent no GET /api/v1/references of its own`
          ).not.toEqual([]);
          expect(sent.paged, `${bundle} ${what} read a list a page at a time`).toEqual([]);
        }
      } finally {
        await both.close();
      }
    }
  }
});
