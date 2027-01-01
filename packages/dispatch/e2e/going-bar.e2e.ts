/** @stack real every row types into the bar and reads what the index and the recent-items list
 *  answer, and one writes in the live document editor */
import { createIssue, createProject, createProjectDocument } from "./api";
import { documentEditor, holdFirstRequest, placeCaret } from "./editor";
import { pressOnceTheShellListens } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const documentName = "Design notes";
const paragraph = "The sextant sights the horizon.";
const documentBody = `# ${documentName}\n\n${paragraph}\n`;

interface Fixture {
  readonly documentSlug: string;
  readonly firstKey: string;
  readonly secondKey: string;
}

async function seed(): Promise<Fixture> {
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "Openers" });
  const second = await createIssue({ project: "CORE", title: "Instruments" });
  const document = await createProjectDocument("CORE", {
    content: documentBody,
    name: documentName,
  });
  return { documentSlug: document.artifact.slug, firstKey: first.key, secondKey: second.key };
}

async function boxWords(page: Page): Promise<string> {
  const answer = await page.request.get("/api/v1/going/capability");
  const said = (await answer.json()) as {
    readonly answer?: { readonly configured?: boolean };
    readonly can_answer?: boolean;
    readonly can_change?: boolean;
  };
  const asks = said.can_answer === true && said.answer?.configured === true;
  const changes = said.can_change === true;
  if (asks) return "Search or ask…";
  return changes ? "Search or say what to change…" : "Search…";
}

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

function scope(page: Page): Locator {
  return bar(page).getByTestId("search-scope");
}

async function openBar(page: Page, keys: readonly string[]): Promise<void> {
  for (const key of keys) {
    await page.keyboard.press(key);
  }
  await expect(bar(page)).toBeVisible();
}

async function closeBar(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(bar(page)).toHaveCount(0);
}

async function openIssueList(page: Page): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Openers/ })).toBeVisible();
  await page.locator("body").focus();
}

async function openDocumentWithCaret(page: Page, slug: string): Promise<void> {
  await page.goto(`/projects/CORE/documents/${slug}`);
  await expect(documentEditor(page)).toContainText(paragraph);
  await placeCaret(page, "after", "sextant");
  await expect(documentEditor(page)).toBeFocused();
}

// SLOW(>=2s): four pages, one of them a document whose editor must connect before the caret
test("Ctrl+K (Cmd+K on a Mac) opens the bar from the issue list, an issue, a document being written in, and the agents page @phone", async ({
  browser,
}) => {
  const fixture = await seed();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();

    await openIssueList(page);
    await openBar(page, [`${await modKey(page)}+k`]);
    await closeBar(page);

    await page.goto(`/issues/${fixture.firstKey}`);
    await expect(page.getByRole("heading", { name: /Openers/ })).toBeVisible();
    await page.locator("body").focus();
    await openBar(page, [`${await modKey(page)}+k`]);
    await closeBar(page);

    await openDocumentWithCaret(page, fixture.documentSlug);
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect(page.getByRole("combobox", { name: "Search" })).toBeFocused();
    await closeBar(page);
    await expect(documentEditor(page)).toContainText(paragraph);

    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await openBar(page, [`${await modKey(page)}+k`]);
    await closeBar(page);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, then three keys, each opening the bar and reading its chip, its actions
test("slash and g p open the same bar as Ctrl+K (Cmd+K on a Mac) @phone", async ({ browser }) => {
  test.setTimeout(120_000);
  await seed();
  const context = await asUser(browser, "alice");

  async function expectTheOneBar(page: Page, keys: readonly string[]): Promise<void> {
    const opened = keys.join(" ");
    await expect
      .soft(scope(page), `${opened} opens the bar with its chip`)
      .toHaveText(/Acting on the project CORE/);
    await expect
      .soft(
        bar(page).getByRole("group", { name: "Actions" }),
        `${opened} opens the bar with this page's actions`
      )
      .toBeVisible();
    await expect
      .soft(
        page.getByRole("combobox", { name: "Search" }),
        `${opened} opens one box for everything, not a list of its own`
      )
      .toHaveAttribute("placeholder", await boxWords(page));
  }

  try {
    const page = await context.newPage();
    await openIssueList(page);

    for (const keys of [[`${await modKey(page)}+k`], ["/"], ["g", "p"]]) {
      await page.locator("body").focus();
      await openBar(page, keys);
      await expectTheOneBar(page, keys);
      await closeBar(page);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the chip is read on four pages, one of them a document.
test("the chip names what the bar will act on, and nothing where the page names nothing @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const fixture = await seed();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();

    await page.goto(`/issues/${fixture.firstKey}`);
    await expect(page.getByRole("heading", { name: /Openers/ })).toBeVisible();
    await page.locator("body").focus();
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect.soft(scope(page), "on an issue, that issue").toHaveText(/CORE-1/);
    await closeBar(page);

    await openDocumentWithCaret(page, fixture.documentSlug);
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect.soft(scope(page), "on a document, that document").toHaveText(/Design notes/);
    await closeBar(page);

    await openIssueList(page);
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect
      .soft(scope(page), "on the issue list with none selected, the project")
      .toHaveText(/Acting on the project CORE/);
    await closeBar(page);

    await page.keyboard.press("j");
    await page.keyboard.press("x");
    await page.keyboard.press("j");
    await page.keyboard.press("x");
    await expect(page.getByRole("checkbox", { name: `Select ${fixture.firstKey}` })).toBeChecked();
    await expect(page.getByRole("checkbox", { name: `Select ${fixture.secondKey}` })).toBeChecked();
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect
      .soft(scope(page), "with two issues selected, the project: a run cannot carry them")
      .toHaveText(/Acting on the project CORE/);
    await closeBar(page);

    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect.soft(scope(page), "elsewhere, nothing").toHaveCount(0);
    await closeBar(page);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three issues and a document seeded, then the bar's scope read with ticks on the table and on Board.
test("with issues ticked the bar names their project, and leaving the table clears the ticks @phone", async ({
  browser,
}) => {
  const fixture = await seed();
  const third = await createIssue({ project: "CORE", title: "Sextants" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openIssueList(page);

    await page.getByRole("checkbox", { name: `Select ${fixture.firstKey}` }).check();
    await page.getByRole("checkbox", { name: `Select ${fixture.secondKey}` }).check();
    await page.keyboard.press("j");
    await page.keyboard.press("x");
    await expect(page.getByRole("checkbox", { name: `Select ${third.key}` })).toBeChecked();

    await openBar(page, [`${await modKey(page)}+k`]);
    await expect(
      scope(page),
      "a run cannot carry ticked issues, so the bar names the project"
    ).toHaveText(/Acting on the project CORE/);
    await closeBar(page);

    await page.getByRole("button", { name: "Board", exact: true }).click();
    await expect(page.getByRole("region", { exact: true, name: "Project board" })).toBeVisible();
    await page.locator("body").focus();
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect(scope(page)).toHaveText(/Acting on the project CORE/);
    await closeBar(page);

    await page.getByRole("button", { name: "List", exact: true }).click();
    await expect(
      page.getByRole("checkbox", { name: `Select ${fixture.firstKey}` })
    ).not.toBeChecked();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a document opened and its editor connected before the caret goes in.
test("Tab narrows the chip to the block the cursor is in and Backspace widens it to the project @phone", async ({
  browser,
}) => {
  const fixture = await seed();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openDocumentWithCaret(page, fixture.documentSlug);
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect(scope(page)).toHaveText(/Design notes/);

    await expect(
      bar(page).getByRole("combobox", { name: "Search" }),
      "the bar's box took no focus"
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(scope(page)).toHaveText(new RegExp(paragraph));

    await page.keyboard.press("Backspace");
    await expect(scope(page)).toHaveText(/Acting on the project CORE/);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a document that draws a diagram is opened, and the bar is opened from two of its blocks.
test("Tab narrows the chip to the code the cursor is in, and to a diagram by its source alone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument("CORE", {
    content:
      "```js\nconst lantern = 1;\n```\n\n```mermaid\ngraph TD\n  Reader --> Writer\n```\n\nThe last paragraph.\n",
    name: documentName,
  });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/projects/CORE/documents/${document.artifact.slug}`);
    await expect(
      documentEditor(page).getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
    ).toBeVisible();
    for (const { caret, named } of [
      { caret: "const lantern", named: "Acting on the block “const lantern = 1;”" },
      { caret: "Reader -->", named: "Acting on the block “graph TD Reader --> Writer”" },
    ]) {
      await placeCaret(page, "after", caret);
      await expect(documentEditor(page)).toBeFocused();
      await openBar(page, [`${await modKey(page)}+k`]);
      const box = bar(page).getByRole("combobox", { name: "Search" });
      await expect(box).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(scope(page)).toContainText(named);
      await expect(box).toBeFocused();
      await closeBar(page);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two items are opened before the bar is, so the browser has recent items to list.
test("an empty input lists the person's recent items and the actions of that page @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const fixture = await seed();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();

    await page.goto(`/issues/${fixture.firstKey}`);
    await expect(page.getByRole("heading", { name: /Openers/ })).toBeVisible();
    await page.goto(`/projects/CORE/documents/${fixture.documentSlug}`);
    await expect(documentEditor(page)).toContainText(paragraph);

    await openIssueList(page);
    await page.keyboard.press("j");
    await openBar(page, [`${await modKey(page)}+k`]);
    await expect(page.getByRole("combobox", { name: "Search" })).toHaveValue("");

    const recent = bar(page).getByRole("group", { name: "Recent" });
    await expect.soft(recent.getByRole("option", { name: /Design notes/ })).toHaveCount(1);
    await expect
      .soft(recent.getByRole("option", { name: new RegExp(fixture.firstKey) }))
      .toHaveCount(1);
    const actions = bar(page).getByRole("group", { name: "Actions" });
    await expect.soft(actions.getByRole("option", { name: "Open issue" })).toHaveCount(1);
    await expect.soft(actions.getByRole("option", { name: "Create issue" })).toHaveCount(1);

    await recent.getByRole("option", { name: /Design notes/ }).click();
    await expect(page).toHaveURL(`/projects/CORE/documents/${fixture.documentSlug}`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed of a project, two issues and a document, then a page held mid-redirect.
test("the bar opened on a project page that has not settled survives that page's own redirect", async ({
  browser,
}) => {
  await seed();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const sources = await holdFirstRequest(
      page,
      /\/api\/v1\/projects\/[^/]+\/architecture-sources$/u
    );

    await page.goto("/projects/CORE");
    const heldSources = await sources.held;
    await pressOnceTheShellListens(page, "/");
    await expect(bar(page)).toBeVisible();
    const box = page.getByRole("combobox", { name: "Search" });
    await expect(box).toBeVisible();

    await heldSources.continue();
    await expect(page).toHaveURL(/\/projects\/CORE\/issues$/);

    await expect(bar(page)).toBeVisible();
    await box.fill("Instruments");
    await expect(box).toHaveValue("Instruments");
  } finally {
    await context.close();
  }
});
