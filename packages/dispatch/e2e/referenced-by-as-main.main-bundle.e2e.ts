// c-same: every surface of an issue's Referenced by, as this tree's dashboard draws it, against
// the same surface as `main`'s dashboard draws it, on one seed in one run, for alice, who wrote a
// block reserved for her, and for bob, who may not read it. `main`'s dashboard is the build of the
// merge base, served by e2e/main-bundle.ts beside this tree's and reading this tree's server: it
// reads an issue's list whole, through `GET /api/v1/references`, which the paging keeps as it
// was, so what it draws is what `main` draws of the same data.
//
// Only a run that names that build's web/dist in DISPATCH_E2E_MAIN_WEB_DIST collects this file
// (`*.main-bundle.e2e.ts`, e2e/playwright.config.ts): no CI lane builds `main`'s bundle, so no
// lane runs these rows, and a run of them without the variable finds no row. That is also why
// this file opens with no `/**` reason as every other real-stack spec does: the row map reads a
// reason from the header of every spec file (`headerReasons`, e2e/stub/real-stack-reasons.ts)
// and refuses one for a file the default listing names no row of (e2e/tools/row-map.ts). What the
// server decides for these rows is what it answers both dashboards: each surface's rows and
// their count, the paged read's to this tree's page and the whole read's to `main`'s.

import { fileURLToPath } from "node:url";

import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  sessionCookie,
} from "./api";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails, viewportAt } from "./issue-page";
import { blockNode } from "./issue-page-g";
import { marginSection } from "./issue-page-h";
import { primarySpec, rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { Supervisor } from "./local-instance-support";
import { conversationTurn } from "./reference-surfaces";
import {
  COUNT_ROUTE,
  LIST_PANELS,
  LIST_SHOW_MORE,
  type ListSurface,
  PAGE_ROUTE,
  PAGE_ROWS,
  READERS,
  type ReferencedBySeed,
  seedReferencedBy,
  surfaceRows,
  wholeList,
} from "./referenced-by-seed";
import { settledValue } from "./settled";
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

/** `main`'s dashboard, served on a loopback origin of its own. */
interface MainBundle {
  readonly origin: string;
}

/** Starts e2e/main-bundle.ts for this worker's Dispatch server and answers the origin it serves
 *  `main`'s dashboard on, once it says so; `supervisor` stops it. Its output is read to its end,
 *  so a full pipe never stops it, and a bundle that ends before it serves is refused with how it
 *  exited and its last lines: DISPATCH_E2E_MAIN_WEB_DIST naming no build is one. */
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

/** The rows' `test`, with `main`'s dashboard served for the worker's whole life. */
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

/** One reader's page of each dashboard: this tree's, from the row's Dispatch server, and
 *  `main`'s, from the main bundle, both signed in with the one cookie of the reader, which is
 *  host-only on 127.0.0.1 and so reaches both origins. */
interface BothBundles {
  readonly head: Page;
  readonly main: Page;
  readonly close: () => Promise<void>;
}

/** Answers `GET /api/v1/dashboard/builds` on `main`'s page from the build it loaded, as the
 *  stubbed layer answers it (e2e/stub/stub-test.ts's `answerTheBuildPoll`): the server names this
 *  tree's build as the one live, so `main`'s page would otherwise offer the reader a reload, a
 *  notice over the foot of the page that a phone's rows press through. */
async function answerTheBuildPoll(page: Page): Promise<void> {
  await page.route("**/api/v1/dashboard/builds", async (route) => {
    const entry = await page.evaluate(() => {
      const script = document.querySelector<HTMLScriptElement>('script[src^="/assets/"]');
      return script === null ? "" : new URL(script.src).pathname;
    });
    await route.fulfill({
      body: JSON.stringify({ live: [entry], serving: entry }),
      contentType: "application/json",
    });
  });
}

/** Opens both dashboards as `login` at the project's width, on the new issue page where
 *  `newPage` is true and on today's otherwise. */
async function bothBundles(
  browser: Browser,
  main: MainBundle,
  login: string,
  testInfo: TestInfo,
  newPage: boolean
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
    const viewport = viewportAt(testInfo.project.name === "iphone" ? 390 : 1440);
    const headPage = await head.newPage();
    const mainPage = await atMain.newPage();
    await headPage.setViewportSize(viewport);
    await mainPage.setViewportSize(viewport);
    await answerTheBuildPoll(mainPage);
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

/** What `main`'s page draws of a list once every reference in it is named and two reads a poll
 *  apart agree. */
async function settledAtMain(
  panel: Locator,
  more: string | undefined,
  what: string
): Promise<ListState> {
  await expect
    .poll(() => referencedByPanelState(panel, more).then((state) => state.unnamed), {
      message: `${what} still draws an address as written`,
    })
    .toBe(0);
  return settledValue(what, () => referencedByPanelState(panel, more));
}

/** Holds this tree's page to draw `panel` as `main`'s page drew it. */
async function expectAsAtMain(
  panel: Locator,
  more: string | undefined,
  atMain: ListState,
  what: string
): Promise<void> {
  await expect
    .poll(() => referencedByPanelState(panel, more), { message: `${what} is not drawn as at main` })
    .toEqual(atMain);
}

/** The rows a Referenced by panel draws, on either dashboard. */
function drawnRows(panel: Locator): Locator {
  return panel.locator(":scope > ul > li > ul > li");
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

/** Opens `surface`'s list of `seeded` on `page`: today's header's Details, or the new page's, and
 *  answers its panel. */
async function openList(
  page: Page,
  seeded: ReferencedBySeed,
  surface: ListSurface
): Promise<Locator> {
  const name = new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u");
  if (surface === "header") {
    await page.goto(`/issues/${seeded.issue}`);
    await openIssueDetails(page);
    await page.getByTestId("issue-header").getByRole("button", { name }).click();
  } else {
    await gotoIssue(page, `/issues/${seeded.issue}`);
    await openDetails(page);
    await marginSection(page, "references").getByRole("button", { name }).click();
  }
  const panel = page.locator(LIST_PANELS[surface]);
  await expect(panel, `${surface} opened no Referenced by`).toBeVisible();
  return panel;
}

// SLOW(>=2s): fifty links written through the API, then for each of two readers today's issue
// page loaded on both dashboards and its list opened to the end on this tree's.
test("today's header draws main's rows once every page is open, for each reader, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(240_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
    const rows = surfaceRows(await wholeList(seeded.reference, login), seeded.issue, "header");
    const both = await bothBundles(browser, mainBundle, login, testInfo, false);
    try {
      const atMainPanel = await openList(both.main, seeded, "header");
      // `main` draws every row of the header's list at once.
      await expect(drawnRows(atMainPanel)).toHaveCount(rows.length);
      const atMain = await settledAtMain(
        atMainPanel,
        LIST_SHOW_MORE.header,
        `main's header as ${login}`
      );
      expect(atMain.more, `main's header draws a control under its rows as ${login}`).toBeNull();

      const panel = await openList(both.head, seeded, "header");
      for (let drawn = PAGE_ROWS; drawn < rows.length; drawn += PAGE_ROWS) {
        await expect(drawnRows(panel), `the header as ${login} before a press`).toHaveCount(drawn);
        await panel.locator(LIST_SHOW_MORE.header).click();
      }
      await expect(drawnRows(panel)).toHaveCount(rows.length);
      await expectAsAtMain(
        panel,
        LIST_SHOW_MORE.header,
        atMain,
        `the header as ${login} with every page open`
      );
    } finally {
      await both.close();
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
// page loaded on both dashboards and its list pressed down to its end on both.
test("the new page's References draws main's rows page by page with main's count, for each reader, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(240_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
    const rows = surfaceRows(await wholeList(seeded.reference, login), seeded.issue, "details");
    const pages = Math.ceil(rows.length / PAGE_ROWS);
    const both = await bothBundles(browser, mainBundle, login, testInfo, true);
    try {
      const atMainPanel = await openList(both.main, seeded, "details");
      const panel = await openList(both.head, seeded, "details");
      for (let presses = 0; presses < pages; presses += 1) {
        const what = `the new page's References as ${login} after ${presses} presses`;
        await expect(drawnRows(atMainPanel)).toHaveCount(
          Math.min((presses + 1) * PAGE_ROWS, rows.length)
        );
        const atMain = await settledAtMain(atMainPanel, LIST_SHOW_MORE.details, `main's ${what}`);
        await expectAsAtMain(panel, LIST_SHOW_MORE.details, atMain, what);
        if (presses < pages - 1) {
          await atMainPanel.locator(LIST_SHOW_MORE.details).click();
          await panel.locator(LIST_SHOW_MORE.details).click();
        }
      }
      await expect(atMainPanel.locator(LIST_SHOW_MORE.details)).toHaveCount(0);
      await expect(panel.locator(LIST_SHOW_MORE.details)).toHaveCount(0);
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

/** The words of the requirement the other lists read, which find its card on the Spec tab. */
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

function otherSurfaces(seeded: OtherLists): readonly OtherSurface[] {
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
        await page.goto(`/issues/${seeded.issue}`);
        const requirement = page
          .getByTestId("spec-requirement")
          .filter({ hasText: CITED_REQUIREMENT });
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
        // there and the turn's above the phone breakpoint (as conversationThreadScope in
        // e2e/editor.ts says of a thread). This row runs at 390 px and at 1440 px.
        const holder =
          page.viewportSize()?.width === 390
            ? page.getByRole("dialog", { name: "Thread" })
            : conversationTurn(page, "comment", seeded.comment);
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
    for (const surface of otherSurfaces(seeded)) {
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
          ["main's", atMainReads],
          ["this tree's", reads],
        ] as const) {
          expect(
            sent.whole.filter(surface.reads),
            `${bundle} ${what} sent no GET /api/v1/references of its own`
          ).not.toEqual([]);
          expect(sent.paged, `${bundle} ${what} read an issue's list a page at a time`).toEqual([]);
        }
      } finally {
        await both.close();
      }
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
// page loaded on both dashboards, with this tree's count held while its list is pressed.
test("the new page's Show more takes a press while its count is out, and its number moves no row, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(240_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
    const rows = surfaceRows(await wholeList(seeded.reference, login), seeded.issue, "details");
    expect(rows.length, `${login}'s list holds no third page`).toBeGreaterThan(2 * PAGE_ROWS);
    const both = await bothBundles(browser, mainBundle, login, testInfo, true);
    try {
      const what = `the new page's References as ${login} after one press`;
      const atMainPanel = await openList(both.main, seeded, "details");
      await expect(drawnRows(atMainPanel)).toHaveCount(PAGE_ROWS);
      await atMainPanel.locator(LIST_SHOW_MORE.details).click();
      await expect(drawnRows(atMainPanel)).toHaveCount(2 * PAGE_ROWS);
      const atMain = await settledAtMain(atMainPanel, LIST_SHOW_MORE.details, `main's ${what}`);

      // This tree's count is held until the press has drawn its rows: the first page answers,
      // and the count's read waits here.
      const counted = Promise.withResolvers<void>();
      await both.head.route(`**${COUNT_ROUTE}?**`, async (route) => {
        await counted.promise;
        await route.continue();
      });
      const panel = await openList(both.head, seeded, "details");
      const more = panel.locator(LIST_SHOW_MORE.details);
      await expect(drawnRows(panel)).toHaveCount(PAGE_ROWS);
      await expect(more, "Show more names a number while its count is out").toHaveText(
        CONTROL_LABELS.show_more
      );
      await more.click();
      await expect(drawnRows(panel), "a press while the count is out drew no rows").toHaveCount(
        2 * PAGE_ROWS
      );
      await expect(more).toHaveText(CONTROL_LABELS.show_more);
      const boxes = () =>
        panel.evaluate((section) => {
          const box = (element: Element | null | undefined) => {
            if (element === null || element === undefined) return null;
            const { height, width, x, y } = element.getBoundingClientRect();
            return [x, y, width, height].map((value) => Math.round(value * 10) / 10);
          };
          const files = document
            .querySelector('[data-testid="issue-margin"] [data-testid="issue-files"]')
            ?.closest('[data-margin-section="references"] > div > div');
          return {
            files: box(files),
            rows: [...section.querySelectorAll(":scope > ul > li > ul > li")].map(box),
          };
        });
      const before = await settledValue(`${what}, before its count answers`, boxes);
      expect(before.files, "Details draws no Files row under References").not.toBeNull();
      counted.resolve();
      await expect(more, "Show more never named main's number").toHaveText(atMain.more ?? "");
      const after = await settledValue(`${what}, once its count answered`, boxes);
      expect(after, "the count's number moved a row or the Files row").toEqual(before);
      await expectAsAtMain(panel, LIST_SHOW_MORE.details, atMain, what);
    } finally {
      await both.close();
    }
  }
});
