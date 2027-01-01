/** @stack real each row reads a conversation tree or a document's versions that the server seeded, and
 *  one row opens two tabs of one browser, which share the stored choice of page */
import {
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  getArtifactBlocks,
} from "./api";
import { detailsControl, issuePage, viewportAt } from "./issue-page";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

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
  return (await treeTab(page).innerText()).replace(/\n\s*\n/g, "\n");
}

async function tabRow(page: Page): Promise<{ beyond: number; lines: number; names: string[] }> {
  return page
    .getByTestId("issue-tabs")
    .getByRole("tablist")
    .evaluate((list) => {
      const tabs = [...list.querySelectorAll('[role="tab"]')];
      return {
        beyond: list.scrollWidth - list.clientWidth,
        lines: new Set(tabs.map((tab) => Math.round(tab.getBoundingClientRect().top))).size,
        names: tabs.map((tab) => (tab.textContent ?? "").replace(/\s*\d+$/, "").trim()),
      };
    });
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
    expect((await tabRow(page)).names).toEqual(TABS);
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
    const tabs = await tabRow(page);
    expect(tabs.names).toEqual(TABS);
    if (width < 768) expect(tabs.lines, "a phone's tabs stand on one line").toBe(1);
    else expect(tabs.beyond, "from 768 px no tab stands beyond the row").toBe(0);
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
    // Below 761 px the head scrolls away with the page, so the reader goes up to it first.
    await control.scrollIntoViewIfNeeded();
    const before = await topOf(middle);
    await control.click();
    await expect(details).toBeVisible();
    await page.getByTestId("details-close").click();
    await expect(details).toBeHidden();
    expect(Math.abs((await topOf(middle)) - before)).toBeLessThanOrEqual(1);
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

  const settings = await page.context().newPage();
  await settings.goto("/settings");
  const choice = settings.getByRole("checkbox", { name: "New issue page" });
  await choice.click();
  await expect(choice).toBeChecked();

  await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
  const kept = treeTab(page).locator("[data-same-field]");
  await expect(kept).toHaveText("Half a line");
  await expect(kept).toBeFocused();
  expect(Math.abs((await topOf(kept)) - before)).toBeLessThanOrEqual(1);

  await choice.click();
  await expect(choice).not.toBeChecked();
  await expect(issuePage(page)).toHaveCount(0);
  await expect(kept).toHaveText("Half a line");
  await settings.close();
});

const PARAGRAPHS = 60;
const ADDRESSED = 40;

async function seedDocument(): Promise<{ key: string; paragraph: string; path: string }> {
  await createProject({ key: "ONE", name: "One issue page" });
  const { key } = await createIssue({ project: "ONE", title: "An issue with a plan" });
  const name = "plan.md";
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

for (const font of [20, 32]) {
  test(`with a root font of ${font} px at 1280 px no tab of the trial address stands beyond its row, the page scrolls no way but down, and the selected tab is in sight`, async ({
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
    await page.goto(`/issues/${key}/collaborators?issue_page=new`);
    await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
    const selected = page.getByTestId("issue-tabs").getByRole("tab", { selected: true });
    await expect(selected).toHaveText("Collaborators");
    await expect(selected).toBeInViewport({ ratio: 1 });
    expect((await tabRow(page)).beyond).toBe(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth
      )
    ).toBe(0);
  });
}
