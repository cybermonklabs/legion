/** @stack real a new project's default assignee and owner are the server's own rows, and the list
 *  that the page and the sidebar draw is the server's */
import { createIssue, createProject } from "./api";
import { barAction, pickFromList } from "./filters";
import { expectClearPresses } from "./press-areas";
import { settingsOf, settingValue } from "./project-settings";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const PROJECTS = [
  { key: "CORE", name: "Core platform" },
  { key: "ZETA", name: "Accounting" },
  { key: "OPS", name: "Operations with a name that is long enough to take two lines on a phone" },
];

async function seed(): Promise<void> {
  for (const project of PROJECTS) await createProject(project);
}

const table = (page: Page) => page.getByRole("table", { name: "Projects table" });
const names = (page: Page) => table(page).getByRole("link");
const linesOf = (page: Page) =>
  table(page)
    .locator("[data-project-row]")
    .evaluateAll((rows) =>
      rows.map((row) => {
        const words = (node: Element | null | undefined) => {
          if (node == null) return undefined;
          const range = document.createRange();
          range.selectNodeContents(node);
          return range.getBoundingClientRect();
        };
        const key = words(row.querySelector("td"));
        const [name, facts] = [...(row.querySelector("a")?.children ?? [])].map(words);
        if (key === undefined || name === undefined) return "no key or no name";
        if (Math.abs(key.top - name.top) > 1)
          return `the name starts ${name.top - key.top} px lower`;
        if (facts === undefined) return "one line";
        return facts.top >= name.bottom && Math.abs(facts.left - name.left) <= 1
          ? "the facts under the name"
          : "the facts beside the name";
      })
    );
const sidebar = (page: Page) =>
  page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("region", { name: "Projects", exact: true });

// SLOW(>=2s): three projects made, then the page opened and the list folded by mouse and by keyboard.
test("the word Projects opens the page and the arrow beside it only folds the list", async ({
  page,
}) => {
  await seed();
  await page.goto("/agents");
  const section = sidebar(page);
  const word = section.getByRole("link", { name: "Projects", exact: true });
  const first = section.getByRole("link", { name: "Accounting" });
  for (const press of ["mouse", "keyboard"] as const) {
    await page.goto("/agents");
    await expect(first).toBeVisible();
    for (const [name, shown] of [
      ["Hide projects", false],
      ["Show projects", true],
    ] as const) {
      const arrow = section.getByRole("button", { name, exact: true });
      await (press === "mouse" ? arrow.click() : arrow.press("Enter"));
      await expect(first).toBeVisible({ visible: shown });
      await expect(page, `${name} by ${press} leaves the page`).toHaveURL("/agents");
    }
    await expect(word).not.toHaveAttribute("aria-current", "page");
    await (press === "mouse" ? word.click() : word.press("Enter"));
    await expect(page).toHaveURL("/projects");
    await expect(page.getByRole("heading", { level: 1, name: "Projects" })).toBeVisible();
    await expect(word).toHaveAttribute("aria-current", "page");
    await expect(first, `the word by ${press} keeps the list open`).toBeVisible();
    await expect(names(page)).toHaveCount(3);
  }
});

// SLOW(>=2s): a sign-in of its own by touch, and the menu opened twice.
test("on a phone the word closes the menu and opens the page, and the arrow folds the list in the menu", async ({
  browser,
}) => {
  await seed();
  const phone = await asUser(browser, "alice", {
    hasTouch: true,
    isMobile: true,
    viewport: { height: 844, width: 390 },
  });
  try {
    const page = await phone.newPage();
    await page.goto("/agents");
    await page.getByRole("button", { name: "Open navigation" }).tap();
    const menu = page.getByRole("dialog", { name: "Navigation" });
    await expect(menu).toBeVisible();
    const section = sidebar(page);
    const word = section.getByRole("link", { name: "Projects", exact: true });
    const fold = section.getByRole("button", { name: "Hide projects" });
    await expect(section.getByRole("link", { name: "Accounting" })).toBeVisible();
    await expectClearPresses(word, "in the menu");
    await expectClearPresses(fold, "in the menu");
    await fold.tap();
    await expect(section.getByRole("link", { name: "Accounting" })).toHaveCount(0);
    await expect(menu).toBeVisible();
    await expect(page).toHaveURL("/agents");
    await word.tap();
    await expect(page).toHaveURL("/projects");
    await expect(menu).toBeHidden();
    await expect(names(page)).toHaveCount(3);
  } finally {
    await phone.close();
  }
});

// SLOW(>=2s): three projects made, two sorts and a project page opened.
test("the heads Key and Name sort the projects, a word leaves the ones that hold it, and a name opens its project", async ({
  page,
}) => {
  await seed();
  await page.goto("/projects");
  const keys = () =>
    table(page)
      .locator("[data-project-row]")
      .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-project-row")));
  await expect.poll(keys, "the names in order").toEqual(["ZETA", "CORE", "OPS"]);
  await table(page).getByRole("button", { name: "Key", exact: true }).click();
  await expect.poll(keys, "the keys in order").toEqual(["CORE", "OPS", "ZETA"]);
  const name = table(page).getByRole("columnheader", { name: /^Name/ });
  await name.getByRole("button", { name: /^Name/ }).click();
  await expect(name).toHaveAttribute("aria-sort", "ascending");
  await name.getByRole("button", { name: /^Name/ }).click();
  await expect.poll(keys, "the names from the last").toEqual(["OPS", "CORE", "ZETA"]);

  await page.keyboard.press("f");
  const search = page.getByRole("searchbox", { name: "Search projects" });
  await expect(search).toBeFocused();
  await search.fill("zeta");
  await expect.poll(keys).toEqual(["ZETA"]);
  await expect(page.getByTestId("projects-table-pager")).toContainText("1 of 3 projects");
  await names(page).click();
  await expect(page).toHaveURL(/\/projects\/ZETA(\/|$)/);
  await expect(page.getByRole("heading", { level: 1, name: "Accounting" })).toBeVisible();
});

// SLOW(>=2s): a project made through the dialog, then its tab Settings and its first issue.
test("a project made on the page stands in the table and the sidebar, its default assignee owns it, and it takes an issue at once", async ({
  browser,
}) => {
  await seed();
  const bob = await asUser(browser, "bob");
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  try {
    const page = await alice.newPage();
    await page.goto("/projects");
    await expect(names(page)).toHaveCount(3);
    const open = await barAction(page, "New project");
    await open.click();
    const dialog = page.getByRole("dialog", { name: "New project" });
    await expect(dialog.getByLabel("Key")).toBeFocused();
    await dialog.getByLabel("Key").fill("data");
    await dialog.getByLabel("Name").fill("Data pipeline");
    const assignee = dialog.getByRole("button", { name: "Default assignee" });
    await expect(assignee).toHaveText("alice");
    await pickFromList(assignee, "bob");
    await dialog.getByRole("button", { name: "Create project" }).click();
    await expect(dialog).toBeHidden();
    await expect(open).toBeFocused();
    const row = table(page).locator('[data-project-row="DATA"]');
    await expect(row.getByRole("cell")).toHaveText(["DATA", "Data pipeline", "bob", "None"]);
    await expect(sidebar(page).getByRole("link", { name: "Data pipeline" })).toBeVisible();
    await page.goto(settingsOf("DATA"));
    for (const setting of ["Owner", "Default assignee"]) {
      await expect(settingValue(page, setting), setting).toContainText("bob");
    }
    const issue = await createIssue({ project: "DATA", title: "Name the first table" });
    expect(issue.key).toBe("DATA-1");
    await page.goto(`/issues/${issue.key}`);
    await expect(page).toHaveTitle(`${issue.key} · ${issue.title} · Dispatch`);
  } finally {
    await alice.close();
    await bob.close();
  }
});

for (const width of [390, 820, 1280]) {
  // SLOW(>=2s): a sign-in of its own by touch, and each press area of three rows measured.
  test(`by touch at ${width} px the name of a project stands level with its key and takes a clear 44 px press`, async ({
    browser,
  }) => {
    await seed();
    const touch = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await touch.newPage();
      await page.goto("/projects");
      await expect(names(page)).toHaveCount(3);
      await expectClearPresses(names(page), `at ${width} px`);
      expect(await linesOf(page), "where the words of each row stand").toEqual(
        PROJECTS.map(() => (width === 390 ? "the facts under the name" : "one line"))
      );
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth - innerWidth),
        "the page is no wider than the screen"
      ).toBeLessThanOrEqual(0);
      await names(page).last().tap();
      await expect(page).toHaveURL(/\/projects\/OPS(\/|$)/);
    } finally {
      await touch.close();
    }
  });
}

// SLOW(>=2s): the read's own retries run out before the line stands.
test("a list that cannot be read says so in the table, and Retry brings the projects", async ({
  page,
}) => {
  await seed();
  let fails = true;
  await page.route("**/api/v1/projects", async (route) => {
    if (fails) await route.fulfill({ json: { error: "The store is away." }, status: 500 });
    else await route.continue();
  });
  await page.goto("/projects");
  const box = page.getByTestId("projects-table-scroll");
  await expect(box.getByText("Could not load projects.")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("searchbox", { name: "Search projects" })).toBeVisible();
  fails = false;
  await box.getByRole("button", { name: "Retry loading projects" }).click();
  await expect(names(page)).toHaveCount(3);
  await expect(page.getByText("Could not load projects.")).toHaveCount(0);
});

// SLOW(>=2s): fifty-two projects made before the page is read.
test("fifty projects stand on a page, and Next brings the rest", async ({ page }) => {
  const many = Array.from({ length: 52 }, (_, at) => {
    const number = String(at + 1).padStart(2, "0");
    return createProject({ key: `P${number}`, name: `Project ${number}` });
  });
  await Promise.all(many);
  await page.goto("/projects");
  const pager = page.getByTestId("projects-table-pager");
  await expect(pager).toContainText("Rows 1–50 of 52");
  await expect(pager).toContainText("Page 1 of 2");
  await pager.getByRole("button", { name: "Next ›" }).click();
  await expect(names(page)).toHaveText(["Project 51", "Project 52"]);
  await expect(page).toHaveURL("/projects?page=2");
  await pager.getByRole("button", { name: "‹ Previous" }).click();
  await expect(pager).toContainText("Rows 1–50 of 52");
});
