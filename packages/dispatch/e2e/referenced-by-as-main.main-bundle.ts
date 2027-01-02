import { fileURLToPath } from "node:url";
import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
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
import { keepTodaysConversation } from "./conversation-option";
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

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));

const tailLines = 20;

interface MainBundle {
  readonly origin: string;
}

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

const test = dispatchTest.extend<Record<never, never>, { mainBundle: MainBundle }>({
  mainBundle: [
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

interface BothBundles {
  readonly head: Page;
  readonly main: Page;
  readonly close: () => Promise<void>;
}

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
    await keepTodaysConversation(atMain, login);
    if (newPage) {
      await withIssuePage(head, login);
      await withIssuePage(atMain, login);
    }
    const viewport = viewportAt(widthOf(testInfo));
    const headPage = await head.newPage();
    const mainPage = await atMain.newPage();
    await headPage.setViewportSize(viewport);
    await mainPage.setViewportSize(viewport);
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

interface DrawnRow {
  readonly line: string;
  readonly links: readonly string[];
  readonly body: string;
}

interface DrawnCard {
  readonly source: string;
  readonly link: string | null;
  readonly rows: readonly DrawnRow[];
}

interface ListState {
  readonly cards: readonly DrawnCard[];
  readonly more: string | null;
  readonly control: string | null;
  readonly unnamed: number;
}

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
          links: hrefs(row),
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

async function settledState(panel: Locator, more: string | undefined, what: string) {
  await expect
    .poll(() => referencedByPanelState(panel, more).then((state) => state.unnamed), {
      message: `${what} still draws an address as written`,
    })
    .toBe(0);
  return settledValue(what, () => referencedByPanelState(panel, more));
}

function drawnRows(panel: Locator): Locator {
  return panel.locator(":scope > ul > li > ul > li");
}

function rowsOf(cards: readonly DrawnCard[]): number {
  return cards.reduce((total, card) => total + card.rows.length, 0);
}

function firstRows(cards: readonly DrawnCard[], rows: number): DrawnCard[] {
  let left = rows;
  return cards.flatMap((card) => {
    const kept = card.rows.slice(0, left);
    left -= kept.length;
    return kept.length === 0 ? [] : [{ ...card, rows: kept }];
  });
}

interface Reference {
  readonly drawn: readonly DrawnCard[];
  readonly cards: readonly DrawnCard[];
  readonly withheld: number;
  readonly control: string | null;
}

function isHidden(card: DrawnCard, seeded: ReferencedBySeed): boolean {
  return card.source.endsWith(` · ${seeded.hidden}`);
}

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

function countIn(words: string | null): number | null {
  const named = new RegExp(`^${PROPERTY_LABELS.referenced_by} \\((\\d+)\\)$`, "u").exec(
    words ?? ""
  );
  return named === null ? null : Number(named[1]);
}

function owedOnTheNewPage(reference: Reference, drawn: number): ListState {
  const total = rowsOf(reference.cards);
  return {
    cards: firstRows(reference.cards, drawn),
    control: `${PROPERTY_LABELS.referenced_by} (${total})`,
    more: drawn < total ? showMoreName(total - drawn) : null,
    unnamed: 0,
  };
}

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

function expectCountAsAtMain(reference: Reference, what: string): void {
  const atMain = countIn(reference.control);
  expect(atMain, `${what}: the merge base names no count`).not.toBeNull();
  expect(
    (atMain ?? 0) - reference.withheld,
    `${what}: the merge base's count less its withheld rows is not the rows its list holds for the reader`
  ).toBe(rowsOf(reference.cards));
}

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
      const atMain = { cards: reference.cards, control: reference.control, more: null, unnamed: 0 };
      await expect
        .poll(() => referencedByPanelState(panel, LIST_SHOW_MORE.header), {
          message: `${what} is not drawn as the merge base draws it, less the withheld rows`,
        })
        .toEqual(atMain);
      const excerptLink = drawnRows(panel).locator(":scope > :not(:first-child) a").first();
      await expect(excerptLink, `${what} draws no link in a row's excerpt`).toBeAttached();
      const href = (await excerptLink.getAttribute("href")) ?? "";
      const elsewhere = `${href}-elsewhere`;
      await excerptLink.evaluate((link, to) => link.setAttribute("href", to), elsewhere);
      const moved = await settledState(panel, LIST_SHOW_MORE.header, `${what}, one link moved`);
      const words = (state: ListState) =>
        state.cards.map((card) => [card.source, ...card.rows.map((row) => [row.line, row.body])]);
      expect(words(moved), `${what}: the moved link changed a row's words`).toEqual(words(atMain));
      expect(moved, `${what} reads as at main with one excerpt's link moved`).not.toEqual(atMain);
      expect(moved.cards.flatMap((card) => card.rows.flatMap((row) => row.links))).toContain(
        elsewhere
      );
      await excerptLink.evaluate((link, to) => link.setAttribute("href", to), href);
      expect(
        await settledState(panel, LIST_SHOW_MORE.header, `${what}, the link put back`),
        `${what} is not drawn as the merge base draws it once the link is put back`
      ).toEqual(atMain);
    } finally {
      await both.close();
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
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
      await expectOwed(panel, reference, total, `${what} with every page open`);
    } finally {
      await both.close();
    }
  }
});

// SLOW(>=2s): fifty links written through the API, then for each of two readers the new issue
test("the new page's Show more takes a press while its count is out, and its number moves no row, as at main @phone", async ({
  browser,
  mainBundle,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) {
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

interface OtherLists {
  readonly issue: string;
  readonly citing: string;
  readonly statement: string;
  readonly comment: string;
  readonly ask: string;
}

const CITED_REQUIREMENT = "Every other list reads as it reads at main.";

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
        const turn = conversationTurn(page, "comment", seeded.comment);
        const holder = project === "iphone" ? page.getByRole("dialog", { name: "Thread" }) : turn;
        const link = holder.locator('a[data-dispatch-ref$="#b-r-cited"]').first();
        await expect(link).toBeVisible();
        await expect(link).not.toContainText("dispatch://");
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
