/** @stack real each row reads a conversation tree or a document's versions that the server seeded, and
 *  one row opens two tabs of one browser, which share the stored choice of page */
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  documentBase,
  getArtifactBlocks,
  getAsk,
  patchIssue,
} from "./api";
import { pressFaults } from "./design-audits";
import { nextFrames } from "./frames";
import { asSession } from "./inbox-threads";
import { detailsControl, issuePage, marginShell, viewportAt } from "./issue-page";
import { historyPanel } from "./issue-page-m";
import { expectOpenTab, settledPlace } from "./issue-views";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";
import { withAlice } from "./users";

const TABS = [
  "Dashboard",
  "Conversation",
  "Spec",
  "Verification",
  "Decisions",
  "Plan",
  "Threads",
  "Artifacts",
  "Children",
  "Activity",
  "Collaborators",
];

const ON_THE_NEW_PAGE = TABS.slice(0, 8);

const LINES = 40;

async function seedTree(title: string): Promise<string> {
  await createProject({ key: "ONE", name: "One issue page" });
  const { key } = await createIssue({ project: "ONE", title });
  for (let line = 1; line <= LINES; line += 1) {
    await comment(key, `dispatch://${key}`, `Line ${line} of the log.`, false);
  }
  return key;
}

function treeTab(page: Page): Locator {
  return page.getByTestId("tree-tab");
}

function row(page: Page, line: number): Locator {
  return treeTab(page)
    .getByRole("treeitem")
    .filter({ hasText: new RegExp(`Line ${line} of the log\\.`) });
}

async function treeWords(page: Page): Promise<string> {
  await expect(row(page, LINES)).toHaveCount(1);
  return (await treeTab(page).getByRole("tree").innerText()).replace(/\n\s*\n/g, "\n");
}

const words = (drawn: readonly string[]) => drawn.map((name) => name.replace(/\s*\d+$/, "").trim());

async function rowAndMenu(
  page: Page
): Promise<{ beyond: number; lines: number; menu: string[]; row: string[] }> {
  const box = page.getByTestId("issue-tabs");
  const row = await box.getByRole("tab").allInnerTexts();
  const { beyond, lines } = await box.evaluate((all) => {
    const end = all.getBoundingClientRect().right;
    const drawn = [...all.querySelectorAll('[role="tab"], [data-tabs-menu]')].filter((each) =>
      each.checkVisibility({ visibilityProperty: true })
    );
    const boxes = drawn.map((each) => each.getBoundingClientRect());
    return {
      beyond: boxes.filter((each) => each.right > end + 0.5).length,
      lines: boxes.every((each) => each.top < boxes[0].bottom && each.bottom > boxes[0].top)
        ? 1
        : 2,
    };
  });
  if (!(await tabsMenu(page).isVisible())) return { beyond, lines, menu: [], row };
  await tabsMenu(page).click();
  await expect(page.getByRole("menuitemradio").first()).toBeVisible();
  const menu = await page.getByRole("menuitemradio").allInnerTexts();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menuitemradio")).toHaveCount(0);
  return { beyond, lines, menu, row };
}

function tabsMenu(page: Page): Locator {
  return page.getByTestId("issue-tabs").locator("[data-tabs-menu]");
}

function quietLine(page: Page): Locator {
  return page.getByText("Could not refresh this issue. Showing what was last loaded.");
}

async function failLaterReads(page: Page, key: string): Promise<() => Promise<void>> {
  const read = (url: URL) => url.pathname === `/api/v1/issues/${key}`;
  await page.route(read, (route) =>
    route.fulfill({ json: { code: "INTERNAL", error: "no answer" }, status: 500 })
  );
  return () => page.unroute(read);
}

async function topOf(target: Locator): Promise<number> {
  return target.evaluate((element) => element.getBoundingClientRect().top);
}

async function contentsAndWords(
  page: Page
): Promise<{ beside: boolean; pane: number; tab: number; words: number }> {
  return treeTab(page).evaluate((tab) => {
    const pane = tab.querySelector("aside")?.getBoundingClientRect();
    const tree = tab.querySelector('[role="tree"]')?.getBoundingClientRect();
    return {
      beside: pane !== undefined && tree !== undefined && pane.width > 0 && pane.right <= tree.left,
      pane: Math.round(pane?.width ?? 0),
      tab: Math.round(tab.getBoundingClientRect().width),
      words: Math.round(tree?.width ?? 0),
    };
  });
}

for (const width of [1440, 800, 390]) {
  test(`at ${width} px the trial address draws the plain address's tabs and tree under the new head, and Details opens and closes over a tree that keeps its place`, async ({
    page,
  }) => {
    const key = await seedTree("The one issue page");
    await page.setViewportSize(viewportAt(width));

    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const plainWords = await treeWords(page);
    expect(words(await page.getByTestId("issue-tabs").getByRole("tab").allInnerTexts())).toEqual(
      TABS
    );
    await expect(issuePage(page)).toHaveCount(0);
    await expect(page.locator("[data-identity-block]")).toHaveCount(0);

    await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
    await expect(
      issuePage(page).locator("[data-issue-header] [data-identity-block]")
    ).toBeVisible();
    await expect(issuePage(page).getByRole("heading", { level: 1 })).toHaveText(
      "The one issue page"
    );
    expect(await treeWords(page)).toBe(plainWords);
    const tabs = await rowAndMenu(page);
    expect(words([...tabs.row, ...tabs.menu])).toEqual(ON_THE_NEW_PAGE);
    expect(tabs).toMatchObject({ beyond: 0, lines: 1 });
    await expect(page.getByTestId("issue-presets")).toHaveCount(0);

    const middle = row(page, LINES / 2);
    await middle.evaluate((element) => element.scrollIntoView({ block: "center" }));
    const details = page.getByTestId("desktop-margin-shell");
    const control = detailsControl(page);
    const openAtFirst = (await control.getAttribute("aria-expanded")) === "true";
    expect(openAtFirst, "Details stands open beside the tabs where it has room").toBe(
      width >= 1280
    );
    if (openAtFirst) {
      await control.click();
      await expect(details).toBeHidden();
      await middle.evaluate((element) => element.scrollIntoView({ block: "center" }));
    }
    await control.scrollIntoViewIfNeeded();
    const before = await topOf(middle);
    await control.click();
    await expect(details).toBeVisible();
    await page.getByTestId("details-close").click();
    await expect(details).toBeHidden();
    expect(Math.abs((await topOf(middle)) - before)).toBeLessThanOrEqual(1);
  });
}

for (const width of [1023, 1024, 1025]) {
  const one = width <= 1024;
  test(`at ${width} px ${one ? "one control holds the eight tabs" : "the eight tabs stand in one line, with no menu"} with their counts, and t v and t o open Details over the open tab with the row in its place`, async ({
    page,
  }) => {
    const key = await seedTree("The row of tabs");
    for (const name of ["notes.md", "plan.md"]) {
      await createIssueArtifact(key, { content: `# ${name}\n`, name });
    }
    await page.setViewportSize({ height: 768, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
    await expect(row(page, LINES)).toHaveCount(1);
    const tabs = await rowAndMenu(page);
    expect(tabs).toMatchObject({ beyond: 0, lines: 1 });
    expect(words([...tabs.row, ...tabs.menu])).toEqual(ON_THE_NEW_PAGE);
    expect(
      [...tabs.row, ...tabs.menu].filter((name) => /^Artifacts\s*\d+$/.test(name))
    ).toHaveLength(1);
    expect(words(tabs.row)).toEqual(one ? [] : ON_THE_NEW_PAGE);
    if (one) await expect(tabsMenu(page)).toHaveText("Conversation");
    else await expect(tabsMenu(page), "a menu with nothing in it is drawn").toBeHidden();
    const tabRow = page.getByTestId("issue-tabs");
    await detailsControl(page).evaluate((control) => control.focus({ preventScroll: true }));
    const place = await tabRow.boundingBox();
    const openTab = one ? tabsMenu(page) : tabRow.getByRole("tab", { selected: true });

    await page.keyboard.press("t");
    await page.keyboard.press("v");
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/activity\\?`));
    await expect(marginShell(page), "t v opened no Details").toBeVisible();
    await expect(historyPanel(page), "t v did not focus the history").toBeFocused();
    await expect(openTab).toHaveText(/^Conversation/);
    expect(await tabRow.boundingBox(), "t v moved the row of tabs").toEqual(place);

    await page.keyboard.press("t");
    await page.keyboard.press("o");
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/collaborators\\?`));
    await expect(
      marginShell(page).locator('[data-details-row="collaborators"] button'),
      "t o did not focus the Collaborators control"
    ).toBeFocused();
    await expect(openTab).toHaveText(/^Conversation/);

    await page.goBack();
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation\\?`));
    await expect(marginShell(page), "Back left Details open").toBeHidden();
    await expect(openTab).toHaveText(/^Conversation/);
    expect(await tabRow.boundingBox(), "Details moved the row of tabs").toEqual(place);
  });
}

test("at 1024 px Contents stands beside the conversation under the new head, with Details shut and with Details open", async ({
  page,
}) => {
  const key = await seedTree("Contents beside the conversation");
  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  await expect(row(page, LINES)).toHaveCount(1);
  const details = page.getByTestId("desktop-margin-shell");
  await expect(details).toBeHidden();
  const shut = await contentsAndWords(page);
  await detailsControl(page).click();
  await expect(details).toBeVisible();
  const open = await contentsAndWords(page);
  for (const [stands, drawn] of Object.entries({ open, shut })) {
    const says = `Details ${stands}: ${JSON.stringify(drawn)}`;
    expect(drawn.pane, says).toBeGreaterThan(200);
    expect(drawn.beside, says).toBe(true);
    expect(drawn.words, says).toBeGreaterThan(drawn.pane);
  }
});

for (const width of [390, 1023]) {
  test(`at ${width} px Outline opens the conversation's list as a sheet from each view of it, and a pick brings its row under the head with the focus on it`, async ({
    page,
  }) => {
    const key = await seedTree("The list as a sheet");
    await page.setViewportSize({ height: 844, width });
    const outline = page.getByTestId("issue-tabs").getByRole("button", { name: "Outline" });
    const sheet = page.getByRole("dialog", { name: "Contents" });
    const last = row(page, LINES);
    for (const view of ["conversation", "spec"]) {
      await page.goto(`/issues/${key}/${view}?conversation=tree&issue_page=new`);
      await expect(outline).toBeVisible();
      await expect(
        page.getByTestId("tree-tab").getByRole("navigation", { name: "Contents" })
      ).toBeHidden();
      await outline.click();
      await expect(sheet.getByRole("link")).toHaveCount(LINES);
      await sheet.getByRole("link", { name: `Line ${LINES} of the log.` }).click();
      await expect(sheet).toHaveCount(0);
      await expect(last).toBeFocused();
      await expect(last).toBeInViewport({ ratio: 1 });
      await expect(issuePage(page).locator("[data-identity-block]")).toHaveCount(1);
    }

    await page.keyboard.press("Home");
    await expect(row(page, 1)).toBeInViewport();
    await expect(last).not.toBeInViewport();
    await outline.click();
    await sheet.getByRole("link", { name: `Line ${LINES} of the log.` }).click();
    await expect(last).toBeInViewport({ ratio: 1 });
    await expect(last).toBeFocused();
  });
}

for (const width of [1280, 390]) {
  test(`at ${width} px the questions, the comment and the message that nobody placed in the conversation stand in Threads, where a question is answered and replied to, and the tab counts those that wait`, async ({
    page,
  }) => {
    await createProject({ key: "ONE", name: "One issue page" });
    const { key } = await createIssue({ project: "ONE", title: "Nothing is placed" });
    const questions = ["Keep the log?", "Keep the index?", "Keep the cache?", "Keep the copy?"];
    const asks: string[] = [];
    for (const question of questions) {
      const ask = await createAsk(key, { options: [{ label: "Yes" }], question }, asSession());
      asks.push(ask.id);
    }
    await createComment(key, { body: "The comment that nobody placed." });
    await createMessage(key, { body: "The message that nobody placed." }, asSession());
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);

    await expect(treeTab(page).getByRole("treeitem")).toHaveCount(1);
    await expect(treeTab(page).getByRole("textbox", { name: "Row words" })).toBeVisible();
    await expect(treeTab(page).getByRole("tree")).toHaveText("");

    const row = page.getByTestId("issue-tabs");
    const count = async (waiting: number) => {
      if (width > 1024) {
        await expect(
          row.getByRole("tab", { exact: true, name: `Threads ${waiting}` })
        ).toBeVisible();
        return;
      }
      await tabsMenu(page).click();
      await expect(page.getByRole("menuitemradio", { name: "Threads" })).toHaveText(
        new RegExp(`^Threads\\s*${waiting}$`)
      );
      await page.keyboard.press("Escape");
      await expect(page.getByRole("menuitemradio")).toHaveCount(0);
    };
    await count(questions.length);

    await page.goto(`/issues/${key}/threads?issue_page=new`);
    const threads = page.getByRole("list", { name: "Threads" });
    for (const words of [...questions, "The comment that", "The message that"]) {
      await expect(threads.getByRole("listitem").filter({ hasText: words })).toBeVisible();
    }
    const open = async (question: string) => {
      await page.goto(`/issues/${key}/threads?issue_page=new`);
      await threads.getByRole("listitem").filter({ hasText: question }).locator("time").click();
      const pane = page.locator("#issue-threads-panel").getByTestId("inbox-pane");
      await expect(pane).toContainText(question);
      return pane;
    };
    const answered = await open(questions[0]);
    await answered.getByRole("radio", { name: "Yes" }).click();
    await answered.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect.poll(async () => (await getAsk(asks[0])).ask.state).toBe("answered");

    const repliedTo = await open(questions[1]);
    await repliedTo
      .getByRole("textbox", { name: "Ask a question back" })
      .fill("Which index do you mean?");
    await repliedTo.getByRole("button", { exact: true, name: "Ask back" }).click();
    await expect(repliedTo.getByText("Which index do you mean?")).toBeVisible();
    await expect
      .poll(async () => (await getAsk(asks[1])).replies?.map((reply) => reply.body))
      .toEqual(["Which index do you mean?"]);
  });
}

function watchTheRow(): void {
  const places = new Set<number>();
  Object.assign(window, { __rowPlaces: places });
  const read = () => {
    const row = document.querySelector("[data-testid=issue-tabs]");
    const top = row?.getBoundingClientRect().y;
    if (top !== undefined && top > 0) places.add(Math.round(top + window.scrollY));
    if (row === null && places.size > 0) places.add(-1);
    requestAnimationFrame(read);
  };
  requestAnimationFrame(read);
}

async function expectTheRowStill(page: Page): Promise<void> {
  const places = await page.evaluate(() => [
    ...(window as unknown as { __rowPlaces: Set<number> }).__rowPlaces,
  ]);
  expect(places, "the top of the row of tabs in each painted frame").toHaveLength(1);
}

for (const width of [1280, 390]) {
  test(`at ${width} px the row of tabs stays at its place while the last question that waits is answered`, async ({
    page,
  }) => {
    await createProject({ key: "ONE", name: "One issue page" });
    const { key } = await createIssue({ assignee: "alice", project: "ONE", title: "One question" });
    const ask = await createAsk(
      key,
      { options: [{ label: "Yes" }], question: "Keep the log?" },
      asSession()
    );
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${key}/threads/${ask.id}?issue_page=new`);
    const waits = issuePage(page).getByText(/^Waiting on you/);
    await expect(waits).toBeVisible();
    await settledPlace(page);
    await page.evaluate(watchTheRow);
    const pane = page.locator("#issue-threads-panel").getByTestId("inbox-pane");
    await pane.getByRole("radio", { name: "Yes" }).click();
    await pane.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect.poll(async () => (await getAsk(ask.id)).ask.state).toBe("answered");
    await expect(waits).toHaveCount(0);
    await page.evaluate(() => window.scrollTo(0, 0));
    await nextFrames(page);
    await expectTheRowStill(page);
  });
}

const COUNT_READS = [
  /\/api\/v1\/issues\/[^/]+\/asks$/,
  /\/api\/v1\/issues\/[^/]+\/decisions$/,
  /\/api\/v1\/issues\/[^/]+\/coverage$/,
  /\/api\/v1\/me\/replies$/,
];

async function seedCountStates() {
  await createProject({ key: "ONE", name: "One issue page" });
  const question = { options: [{ label: "Yes" }], question: "Keep the log?" };
  const mine = await createIssue({ assignee: "alice", project: "ONE", title: "On the reader" });
  await createAsk(mine.key, question, asSession());
  const replied = await createIssue({ assignee: "alice", project: "ONE", title: "A reply" });
  const mark = await createComment(replied.key, { body: "Which order do they keep?" });
  await createComment(
    replied.key,
    { body: "The order of writing.", reply_to: mark.id },
    asSession()
  );
  const theirs = await createIssue({ assignee: "bob", project: "ONE", title: "On another" });
  await createAsk(theirs.key, question, asSession());
  const quiet = await createIssue({ assignee: "alice", project: "ONE", title: "Nothing waits" });
  return [
    { counts: 1, key: mine.key, state: "a question on the reader" },
    { counts: 1, key: replied.key, state: "an unread reply alone" },
    { counts: 0, key: theirs.key, state: "a question on another person" },
    { counts: 0, key: quiet.key, state: "nothing" },
  ];
}

for (const { at, use } of [
  {
    at: "at 390 px by touch",
    use: { hasTouch: true, isMobile: true, viewport: { height: 844, width: 390 } },
  },
  { at: "at 800 px", use: { viewport: viewportAt(800) } },
  { at: "at 1440 px", use: { viewport: viewportAt(1440) } },
]) {
  test.describe(() => {
    test.use(use);

    // SLOW(>=2s): four page loads, each with four reads held until the page has drawn without them.
    test(`${at} the head's count of what waits comes late and moves nothing, and no line waits empty for it`, async ({
      page,
    }) => {
      const states = await seedCountStates();
      await page.addInitScript(watchTheRow);
      const turn = page.getByTestId("issue-whose-turn");
      for (const { counts, key, state } of states) {
        await test.step(state, async () => {
          const release = Promise.withResolvers<void>();
          const held = new Set<number>();
          await page.route(
            (url) => COUNT_READS.some((path) => path.test(url.pathname)),
            async (route) => {
              const { pathname } = new URL(route.request().url());
              held.add(COUNT_READS.findIndex((path) => path.test(pathname)));
              await release.promise;
              await route.continue();
            }
          );
          await page.goto(`/issues/${key}/artifacts?issue_page=new`);
          await expect.poll(() => held.size, "the reads of the count are held").toBe(4);
          await expect(page.getByTestId("issue-tabs")).toBeVisible();
          await expect(turn).toHaveCount(0);
          const line = page
            .getByTestId(/^issue-(head-state|state-actions)$/)
            .filter({ has: page.locator("[data-header-status]") });
          await expect(line.getByRole("button", { name: `Priority of ${key}` })).toBeVisible();
          await nextFrames(page);
          const tall = (await line.boundingBox())?.height;

          const answers = COUNT_READS.map((path) =>
            page.waitForResponse((response) => path.test(new URL(response.url()).pathname))
          );
          release.resolve();
          await Promise.all(answers);
          await expect(turn).toHaveCount(counts);
          await nextFrames(page);
          expect((await line.boundingBox())?.height, "the height of the count's line").toBe(tall);
          await expectTheRowStill(page);
          await page.unrouteAll({ behavior: "wait" });
        });
      }
    });
  });
}

test("a choice of page made in another tab of the browser leaves the line being written and the reader's place", async ({
  page,
}) => {
  const key = await seedTree("A choice while writing");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const middle = row(page, LINES / 2);
  await middle.getByText(`Line ${LINES / 2} of the log.`).click();
  await page.keyboard.press("Enter");
  const field = treeTab(page).getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  await page.keyboard.type("Half a line");
  await field.evaluate((element) => {
    element.setAttribute("data-same-field", "");
    element.scrollIntoView({ block: "center" });
  });
  const before = await topOf(field);
  const where = () =>
    page.evaluate(() => {
      const f = document.querySelector<HTMLElement>("[data-same-field]");
      if (f === null) return "no field";
      const boxes: string[] = [];
      for (let b = f.parentElement; b !== null; b = b.parentElement) {
        const o = getComputedStyle(b).overflowY;
        if ((o === "auto" || o === "scroll") && b.scrollHeight > b.clientHeight) {
          boxes.push(`${b.tagName}.${b.className.slice(0, 40)} st=${b.scrollTop} sh=${b.scrollHeight} ch=${b.clientHeight}`);
        }
      }
      return `top=${f.getBoundingClientRect().top} sy=${window.scrollY} dh=${document.documentElement.scrollHeight} boxes=${boxes.join(" | ")}`;
    });
  console.log("PROBE-492 before", await where());

  const settings = await page.context().newPage();
  await settings.goto("/settings");
  const choice = settings.getByRole("checkbox", { name: "New issue page" });
  await choice.click();
  await expect(choice).toBeChecked();

  await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
  const kept = treeTab(page).locator("[data-same-field]");
  await expect(kept).toHaveValue("Half a line");
  await expect(kept).toBeFocused();
  console.log("PROBE-492 after", await where());
  await page.waitForTimeout(1000);
  console.log("PROBE-492 later", await where());
  expect(Math.abs((await topOf(kept)) - before)).toBeLessThanOrEqual(1);

  await choice.click();
  await expect(choice).not.toBeChecked();
  await expect(issuePage(page)).toHaveCount(0);
  await expect(kept).toHaveValue("Half a line");
  await settings.close();
});

const PARAGRAPHS = 60;
const ADDRESSED = 40;

async function seedDocument(
  name = "plan.md"
): Promise<{ key: string; paragraph: string; path: string }> {
  await createProject({ key: "ONE", name: "One issue page" });
  const { key } = await createIssue({ project: "ONE", title: "An issue with a plan" });
  const { artifact } = await createIssueArtifact(key, {
    content: "# The plan\n\nThe words of the first version.\n",
    name,
  });
  const paragraphs = Array.from({ length: PARAGRAPHS }, (_, at) => `Plain paragraph ${at + 1}.`);
  await createIssueArtifact(key, {
    content: `# The plan\n\n${paragraphs.join("\n\n")}\n`,
    name,
    precondition: await documentBase(artifact.id),
  });
  const blocks = await getArtifactBlocks(artifact.id);
  const block = blocks.filter(({ type }) => type === "paragraph").at(ADDRESSED - 1);
  expect(block, "the document holds no block of the paragraph").toBeDefined();
  return {
    key,
    paragraph: `#b-${block?.id ?? ""}`,
    path: `/issues/${key}/artifacts/${artifact.slug}`,
  };
}

test("the bare address opens Dashboard under the new head and keeps its address, Back returns to it, and today's page opens the tree there", async ({
  page,
}) => {
  const key = await seedTree("The bare address");
  const tab = (name: string) =>
    page.getByTestId("issue-tabs").getByRole("tab", { name, selected: true });
  await page.setViewportSize({ height: 900, width: 1280 });
  await page.goto(`/issues/${key}?conversation=tree&issue_page=new`);
  await expect(page.getByRole("tabpanel", { name: "Dashboard" })).toBeVisible();
  await expect(tab("Dashboard")).toBeVisible();
  const bare = new RegExp(`/issues/${key}\\?conversation=tree&issue_page=new$`);
  await expect(page).toHaveURL(bare);

  await page.getByTestId("issue-tabs").getByRole("tab", { name: "Conversation" }).click();
  await expect(row(page, LINES)).toHaveCount(1);
  await page.goBack();
  await expect(page.getByRole("tabpanel", { name: "Dashboard" })).toBeVisible();
  await expect(page).toHaveURL(bare);

  await page.goto(`/issues/${key}?conversation=tree`);
  await expect(row(page, LINES)).toHaveCount(1);
  await expect(tab("Conversation")).toBeVisible();
});

test("a panel whose content has no space above it starts below the tabs, and does not touch them", async ({
  page,
}) => {
  const key = await seedTree("Space below the tabs");
  await createIssueArtifact(key, { content: "# The checks\n", name: "verification.md" });
  await page.setViewportSize({ height: 900, width: 1280 });
  for (const [tab, first] of [
    ["dashboard", page.locator("#issue-dashboard-panel > div")],
    ["verification", page.getByRole("heading", { name: "The checks" })],
    ["decisions", page.getByText("This issue has no decisions yet.")],
    ["artifacts", page.getByRole("tabpanel").getByRole("link", { name: "verification.md" })],
  ] as const) {
    await page.goto(`/issues/${key}/${tab}?issue_page=new`);
    await expect(first).toBeVisible();
    const below = await page
      .getByTestId("issue-tabs")
      .evaluate((row) => row.getBoundingClientRect().bottom);
    expect((await topOf(first)) - below, tab).toBeGreaterThanOrEqual(8);
  }
});

for (const conversation of ["today", "tree"] as const) {
  test(`with the conversation of ${conversation}, a plan in prose alone draws its words at its address and leaves the Plan tab with no count, and the tab counts a step that the plan gains`, async ({
    page,
  }) => {
    await createProject({ key: "ONE", name: "One issue page" });
    const { key } = await createIssue({
      project: "ONE",
      spec: ":::requirement{#walls}\nThe house has walls.\n:::\n",
      title: "A plan in prose",
    });
    const prose = "# The plan\n\nFirst the walls, then the roof.\n";
    const { artifact } = await createIssueArtifact(key, { content: prose, name: "plan.md" });
    const planTab = page.getByTestId("issue-tabs").getByRole("tab", { name: /^Plan\b/ });
    const words = page
      .getByRole("tabpanel", { name: /^Artifacts\b/ })
      .getByText("First the walls, then the roof.");
    const shows = async (name: string) => {
      await page.goto(`/issues/${key}/plan?conversation=${conversation}&issue_page=new`);
      await expect(planTab).toHaveAccessibleName(name);
      await page.goto(
        `/issues/${key}/artifacts/${artifact.slug}?conversation=${conversation}&issue_page=new`
      );
      await expect(words).toBeVisible();
      await expect(planTab).toHaveAccessibleName(name);
    };
    const counted = page.waitForResponse((answer) => {
      const { pathname, searchParams } = new URL(answer.url());
      return (
        pathname === `/api/v2/artifacts/${artifact.id}` && searchParams.get("include") === "blocks"
      );
    });
    await shows("Plan");
    expect((await counted).ok()).toBe(true);
    await expect(planTab).toHaveAccessibleName("Plan");

    await createIssueArtifact(key, {
      content: `${prose}\n:::plan_task{#raise serves="dispatch://${key}/spec#b-walls"}\nRaise the walls.\n:::\n`,
      name: "plan.md",
      precondition: await documentBase(artifact.id),
    });
    await shows("Plan 1");
  });
}

test("at the trial address a document draws its plain text, its older version and the paragraph the address names, and Back returns to the list", async ({
  page,
}) => {
  const { key, paragraph, path } = await seedDocument();
  const older = page.getByText("The words of the first version.");

  await page.goto(`${path}?issue_page=new&v=1`);
  await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
  await expect(older).toBeVisible();

  await page.goto(`${path}?issue_page=new${paragraph}`);
  await expect(page.getByText(`Plain paragraph ${ADDRESSED}.`)).toBeInViewport();
  await expect(page.getByText("Plain paragraph 1.", { exact: true })).not.toBeInViewport();

  await page.goto(`/issues/${key}/artifacts?issue_page=new`);
  await page
    .getByRole("tabpanel", { name: "Artifacts" })
    .getByRole("link", { name: "plan.md" })
    .click();
  await expect(page).toHaveURL(new RegExp(`${path}\\?issue_page=new$`));
  await expect(page.getByText("Plain paragraph 1.", { exact: true })).toBeVisible();
  await expect(older).toHaveCount(0);
  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/artifacts\\?issue_page=new$`));
  await expect(
    page.getByRole("tabpanel", { name: "Artifacts" }).getByRole("link", { name: "plan.md" })
  ).toBeVisible();
  await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
});

const KEYS = {
  Artifacts: "a",
  Conversation: "c",
  Dashboard: "w",
  Decisions: "d",
  Plan: "p",
  Spec: "s",
  Threads: "t",
  Verification: "k",
} as const;

for (const width of [1280, 390]) {
  // SLOW(>=2s): eight tabs, each opened by its chord and pressed again by pointer and by chord.
  test(`at ${width} px a press or the chord on the open tab changes nothing on each of the eight tabs, and an opened document stays open`, async ({
    page,
  }) => {
    const { key, path } = await seedDocument("notes.md");
    const press = async (name: string) => {
      if (width > 1024) {
        await page.getByTestId("issue-tabs").getByRole("tab", { name, selected: true }).click();
        return;
      }
      await tabsMenu(page).click();
      await page.getByRole("menuitemradio", { name }).click();
      await expect(page.getByRole("menuitemradio")).toHaveCount(0);
    };
    const chord = async (name: keyof typeof KEYS) => {
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.keyboard.press("t");
      await page.keyboard.press(KEYS[name]);
    };
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${key}?issue_page=new`);
    await expectOpenTab(page, "Dashboard");
    for (const name of Object.keys(KEYS) as (keyof typeof KEYS)[]) {
      await chord(name);
      await expectOpenTab(page, name);
      const before = await settledPlace(page);
      await press(name);
      expect(await settledPlace(page), `a press on the open ${name}`).toEqual(before);
      await chord(name);
      expect(await settledPlace(page), `the chord on the open ${name}`).toEqual(before);
      await expectOpenTab(page, name);
    }

    await page.goto(`${path}?issue_page=new`);
    await expect(page.getByText("Plain paragraph 1.", { exact: true })).toBeVisible();
    const opened = await settledPlace(page);
    await press("Artifacts");
    expect(await settledPlace(page), "a press on Artifacts with a document open").toEqual(opened);
    await expect(page.getByText("Plain paragraph 1.", { exact: true })).toBeVisible();
    await page.getByRole("link", { name: "All artifacts" }).click();
    await expect(
      page.getByRole("tabpanel", { name: "Artifacts" }).getByRole("link", { name: "notes.md" })
    ).toBeVisible();
  });
}

test("Escape shuts the menu that is open, then Details, then the opened document, then the view, and stays on the conversation", async ({
  page,
}) => {
  const { key, path } = await seedDocument("notes.md");
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto(`${path}?issue_page=new`);
  await expect(page.getByText("Plain paragraph 1.", { exact: true })).toBeVisible();
  await detailsControl(page).click();
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "true");
  await tabsMenu(page).click();
  await expect(page.getByRole("menuitemradio").first()).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menuitemradio")).toHaveCount(0);
  await expect(tabsMenu(page)).toBeFocused();
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "true");

  await page.keyboard.press("Escape");
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
  await expect(page).toHaveURL(new RegExp(path));

  await page.keyboard.press("Escape");
  await expect(
    page.getByRole("tabpanel", { name: "Artifacts" }).getByRole("link", { name: "notes.md" })
  ).toBeVisible();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/artifacts\\?issue_page=new$`));
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/artifacts\\?issue_page=new$`));

  await page.keyboard.press("t");
  await page.keyboard.press("k");
  await expectOpenTab(page, "Verification");
  await page.keyboard.press("Escape");
  await expectOpenTab(page, "Conversation");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation\\?issue_page=new$`));
  await page.keyboard.press("Escape");
  await expectOpenTab(page, "Conversation");
});

test("the new page has a Threads tab on a child issue whose conversation tree holds nothing, where today's page has none", async ({
  page,
}) => {
  await createProject({ key: "ONE", name: "One issue page" });
  const parent = await createIssue({ project: "ONE", title: "The parent" });
  const { key } = await createIssue({ parent: parent.key, project: "ONE", title: "The child" });
  await createComment(key, { body: "The comment on the child." });
  const threads = page.getByTestId("issue-tabs").getByRole("tab", { name: "Threads" });
  await page.goto(`/issues/${key}/conversation`);
  await expect(page.getByTestId("issue-tabs").getByRole("tab", { name: "Spec" })).toBeVisible();
  await expect(threads).toHaveCount(0);

  await page.goto(`/issues/${key}/conversation?issue_page=new`);
  await threads.click();
  await expect(page.getByRole("list", { name: "Threads" }).getByRole("listitem")).toContainText(
    "The comment on the child."
  );
});

test("on a touch screen the control of the tabs, Outline and the quiet line's Retry each hold a 44 px press square that covers no neighbour", async ({
  browser,
}) => {
  const key = await seedTree("Squares for a finger");
  await withAlice(
    browser,
    async (page) => {
      await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
      await expect(row(page, LINES)).toHaveCount(1);
      expect(
        await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
        "UNKNOWN: the window has no coarse pointer, so no press square stands"
      ).toBe(true);
      await failLaterReads(page, key);
      await patchIssue(key, { title: "A title nobody reads" });
      const retry = quietLine(page).locator("..").getByRole("button", { name: "Retry" });
      await expect(retry).toBeVisible();
      await page.evaluate(() => window.scrollTo(0, 0));
      await nextFrames(page);
      for (const [what, control] of [
        ["the tabs' control", tabsMenu(page)],
        ["Outline", page.getByTestId("issue-tabs").getByRole("button", { name: "Outline" })],
        ["Retry", retry],
      ] as const) {
        expect(
          await pressFaults(control, ":is(a, button, [role=treeitem]):not([inert] *)"),
          what
        ).toEqual([]);
      }
    },
    { hasTouch: true, viewport: { height: 844, width: 390 } }
  );
});

test("a later read of the issue that fails leaves the page as it stands under a quiet line, and Retry reads again and takes the line away", async ({
  page,
}) => {
  const key = await seedTree("A later read fails");
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  await expect(row(page, LINES)).toHaveCount(1);
  const line = quietLine(page);
  await expect(line).toHaveCount(0);

  const answerAgain = await failLaterReads(page, key);
  await patchIssue(key, { title: "The title after the failure" });
  await expect(line).toBeVisible();
  await expect(row(page, LINES)).toHaveCount(1);
  const heading = issuePage(page).getByRole("heading", { level: 1 });
  await expect(heading).toHaveText("A later read fails");

  await answerAgain();
  await line.locator("..").getByRole("button", { name: "Retry" }).click();
  await expect(line).toHaveCount(0);
  await expect(heading).toHaveText("The title after the failure");
});

for (const font of [20, 32]) {
  test(`with a root font of ${font} px at 1280 px no tab of the trial address stands beyond its row, the page scrolls no way but down, and the open tab is named in sight`, async ({
    page,
  }) => {
    await createProject({ key: "ONE", name: "One issue page" });
    const { key } = await createIssue({ project: "ONE", title: "Large letters" });
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.addInitScript((size) => {
      document.addEventListener("DOMContentLoaded", () => {
        document.documentElement.style.fontSize = `${size}px`;
      });
    }, font);
    await page.goto(`/issues/${key}/artifacts?issue_page=new`);
    await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
    const selected = page.getByTestId("issue-tabs").getByRole("tab", { selected: true });
    const named = (await selected.isVisible()) ? selected : tabsMenu(page);
    await expect(named).toHaveText(/^Artifacts/);
    await expect(named).toBeInViewport({ ratio: 1 });
    await expect(tabsMenu(page)).toBeInViewport({ ratio: 1 });
    expect(await rowAndMenu(page)).toMatchObject({ beyond: 0, lines: 1 });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth
      )
    ).toBe(0);
  });
}
