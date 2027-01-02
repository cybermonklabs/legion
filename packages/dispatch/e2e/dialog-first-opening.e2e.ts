/** @stack real the dialogs' script is a file of the served build, and Keyboard shortcuts, Create
 *  issue and Search open over the Inbox, a project's issues, an issue and a document, whose rows
 *  the server holds; Create issue writes an issue, and Search finds a project */
import type { Page } from "@playwright/test";

import { createIssue, createProject, createProjectDocument } from "./api";
import { documentEditor, placeCaretIn } from "./editor";
import {
  CREATE_ISSUE,
  holdPanels,
  SEARCH,
  SHORTCUTS,
  scriptComes,
  seedFirstOpening,
} from "./first-opening";
import { nextFrames } from "./frames";
import { seedCommentThread } from "./inbox-threads";
import { issueRead } from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { modKey } from "./keyboard-palette";
import { expect, test } from "./test";
import { asUser } from "./users";

test.beforeEach(seedFirstOpening);

for (const { field, key, name, script } of [
  { field: "Filter shortcuts", key: "?", name: "Keyboard shortcuts", script: SHORTCUTS },
  { field: "Title", key: "c", name: "Create issue", script: CREATE_ISSUE },
  { field: "Search", key: "/", name: "Search", script: SEARCH },
]) {
  // SLOW(>=2s): the script is held until the dialog has been typed in, then the dialog is closed.
  test(`${key} before the dialogs' script has come opens ${name} once, and keeps what is typed until then @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const dialogs = await holdPanels(page, script);
      await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
      await expect(page.getByText("First opening row")).toBeVisible();
      await dialogs.asked;
      await page.keyboard.press(key);
      await page.keyboard.type("spec c");
      const dialog = page.getByRole("dialog", { exact: true, name });
      const box = dialog.getByLabel(field, { exact: true });
      await expect(dialog.getByRole("status").filter({ hasText: "Loading…" })).toBeVisible();
      await expect(box).toHaveValue("spec c");

      dialogs.release();
      await expect(dialog.getByText("Loading…")).toHaveCount(0);
      await expect(box).toBeFocused();
      await page.keyboard.type("!");
      await expect(box).toHaveValue("spec c!");
      await expect(dialog).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the script is held until the dialog has been typed in, then it comes.
  test(`${name} keeps the caret where a person left it as the dialogs' script comes @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const dialogs = await holdPanels(page, script);
      await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
      await expect(page.getByText("First opening row")).toBeVisible();
      await dialogs.asked;
      await page.keyboard.press(key);
      await page.keyboard.type("abc def");
      for (let left = 0; left < 4; left += 1) await page.keyboard.press("ArrowLeft");
      dialogs.release();
      const dialog = page.getByRole("dialog", { exact: true, name });
      await expect(dialog.getByText("Loading…")).toHaveCount(0);
      const box = dialog.getByLabel(field, { exact: true });
      await expect(box).toBeFocused();
      await page.keyboard.type("X");
      await expect(box).toHaveValue("abcX def");
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the script is held until the dialog has been typed in, and then it fails.
  test(`${name} on an issue keeps what a person types while the dialogs' script fails, and no key reaches the issue @webkit @firefox`, async ({
    browser,
  }) => {
    const issue = await createIssue({ project: "CORE", title: "The issue under the dialog" });
    await seedCommentThread(issue.key, "A row for the page's focus.", "A reply.");
    const context = await asUser(browser, "alice");
    try {
      await withIssuePage(context, "alice");
      const page = await context.newPage();
      const asked = Promise.withResolvers<void>();
      const failed = Promise.withResolvers<void>();
      await page.route(script, async (route) => {
        asked.resolve();
        await failed.promise;
        await route.abort();
      });
      await page.goto(`/issues/${issue.key}/conversation`, { waitUntil: "commit" });
      await issueRead(page, `/issues/${issue.key}/conversation`);
      await expectOpeningLanded(page);
      await focusThePage(page);
      await asked.promise;
      const address = page.url();
      const changes: string[] = [];
      page.on("request", (request) => {
        const { pathname } = new URL(request.url());
        const makes = request.method() === "POST" && pathname === "/api/v1/issues";
        if (makes || request.method() === "PATCH") changes.push(`${request.method()} ${pathname}`);
      });
      await page.keyboard.press(key);
      await page.keyboard.type("fix the");
      const dialog = page.getByRole("dialog", { exact: true, name });
      const box = dialog.getByLabel(field, { exact: true });
      await expect(box).toHaveValue("fix the");
      failed.resolve();
      await expect(dialog.getByRole("alert")).toHaveText(`Could not open ${name}.`);
      await expect(box).toBeFocused();
      await page.keyboard.type(" e2e row 2");
      await expect(box).toHaveValue("fix the e2e row 2");
      await expect(dialog.getByText("Reload loses what you typed here.")).toBeVisible();
      await expect(dialog.getByRole("button", { exact: true, name: "Reload" })).toBeVisible();

      await dialog.getByRole("button", { exact: true, name: "Close" }).click();
      await expect(dialog).toHaveCount(0);
      expect(page.url(), "a key typed in the dialog moved the page").toBe(address);
      await focusThePage(page);
      await page.keyboard.press("2");
      await expect
        .poll(() => changes, "only the key pressed after the dialog had closed changes the issue")
        .toEqual([`PATCH /api/v1/issues/${issue.key}`]);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the script is held until the title has been sent with Enter, then the new issue's page is drawn.
test("Enter in the title before the dialogs' script has come creates one issue as it comes, though it is pressed twice @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const dialogs = await holdPanels(page, CREATE_ISSUE);
    const made: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v1/issues")
        made.push((request.postDataJSON() as { title: string }).title);
    });
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("First opening row")).toBeVisible();
    await dialogs.asked;
    await page.keyboard.press("c");
    await page.keyboard.type("Sent with Enter");
    await page.keyboard.press("Enter");
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { exact: true, name: "Create issue" });
    await expect(dialog.getByRole("status")).toHaveText(
      "Creates the issue as soon as the form has loaded…"
    );
    expect(made, "sent before the form was there").toEqual([]);
    dialogs.release();
    await expect(page).toHaveURL((url) => url.pathname.startsWith("/issues/CORE-"));
    await expect(dialog).toHaveCount(0);
    expect(made).toEqual(["Sent with Enter"]);
  } finally {
    await context.close();
  }
});

const bar = (page: Page) => page.getByRole("dialog", { exact: true, name: "Search" });
const barField = (page: Page) => bar(page).getByLabel("Search", { exact: true });

// SLOW(>=2s): the script is held until half of the words are typed, and comes while the rest are.
test("every letter typed at once after / reaches Search before, while and after its script comes, and none reaches the page @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const dialogs = await holdPanels(page, SEARCH);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("First opening row")).toBeVisible();
    await dialogs.asked;
    const address = page.url();
    await page.keyboard.press("/");
    await page.keyboard.type("cijk? gi x");
    await expect(bar(page).getByText("Loading…")).toBeVisible();
    const came = page.waitForResponse(SEARCH);
    dialogs.release();
    await page.keyboard.type("cijk? gp and the words that a person goes on with");
    await (await came).finished();
    await expect(bar(page).getByText("Loading…")).toHaveCount(0);
    await page.keyboard.type("!");
    await expect(barField(page)).toHaveValue(
      "cijk? gi xcijk? gp and the words that a person goes on with!"
    );
    await expect(page.getByRole("dialog")).toHaveCount(1);
    expect(page.url(), "a letter moved the page").toBe(address);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the script is held until Enter has been pressed twice, then a project's page is drawn.
test("Enter in Search before its script has come opens the first project of those words once as it comes @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "INFRA", name: "Infra" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const dialogs = await holdPanels(page, SEARCH);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("First opening row")).toBeVisible();
    await expect(page.getByRole("link", { name: /Infra/u }).first()).toBeVisible();
    await dialogs.asked;
    const address = page.url();
    const entries = await page.evaluate(() => history.length);
    await page.keyboard.press("/");
    await page.keyboard.type("infr");
    await page.keyboard.press("Enter");
    await page.keyboard.press("Enter");
    await expect(barField(page)).toHaveValue("infr");
    expect(page.url(), "opened before its script was there").toBe(address);

    dialogs.release();
    await expect(page).toHaveURL((url) => url.pathname.startsWith("/projects/INFRA"));
    await expect(bar(page)).toHaveCount(0);
    expect(await page.evaluate(() => history.length), "opened more than once").toBe(entries + 1);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an issue is opened from its list, and Search left with Back before its script comes.
test("Back after Enter in Search before its script has come closes it, and nothing opens as it comes @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "INFRA", name: "Infra" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const dialogs = await holdPanels(page, SEARCH);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await dialogs.asked;
    const list = page.url();
    await page.getByRole("link", { name: "First opening row" }).first().click();
    await expect(page).toHaveURL(/\/issues\/CORE-1/u);
    await focusThePage(page);
    await page.keyboard.press("/");
    await page.keyboard.type("infr");
    await page.keyboard.press("Enter");
    await expect(barField(page)).toHaveValue("infr");
    await page.goBack();
    await expect(page).toHaveURL(list);
    await expect(bar(page)).toHaveCount(0);

    await scriptComes(page, dialogs.release, SEARCH);
    await expect(bar(page), "Search opened by itself").toHaveCount(0);
    await page.keyboard.press("/");
    await expect(bar(page).getByRole("listbox", { name: "Search results" })).toBeVisible();
    await expect(barField(page), "Search opened by itself").toHaveValue("");
    expect(page.url(), "the Enter acted after Back").toBe(list);

    await page.keyboard.type("infr");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL((url) => url.pathname.startsWith("/projects/INFRA"));
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a comment is typed while the script is refused, and then Search is opened with it.
test("a refused script of Search leaves the page and the comment that a person types as they are, and the next press asks for it again @webkit @firefox", async ({
  browser,
}) => {
  const issue = await createIssue({ project: "CORE", title: "A comment in the making" });
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    let loads = 0;
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) loads += 1;
    });
    await page.addInitScript(() => {
      window.addEventListener("vite:preloadError", () => {
        document.documentElement.setAttribute("data-reload-asked", "true");
      });
    });
    const asked = Promise.withResolvers<void>();
    const refused = Promise.withResolvers<void>();
    await page.route(SEARCH, async (route) => {
      asked.resolve();
      await refused.promise;
      await route.abort();
    });
    await page.goto(`/issues/${issue.key}/conversation`, { waitUntil: "commit" });
    await issueRead(page, `/issues/${issue.key}/conversation`);
    const comment = composerField(page);
    await comment.click();
    await page.keyboard.type("A comment that ");
    await asked.promise;
    const failed = page.waitForEvent("requestfailed", (request) => SEARCH.test(request.url()));
    refused.resolve();
    await failed;
    await page.keyboard.type("no script takes away");
    await nextFrames(page);
    await expect(comment).toBeFocused();
    await expect(page.locator("html")).not.toHaveAttribute("data-reload-asked");

    await page.unroute(SEARCH);
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(bar(page).getByRole("listbox", { name: "Search results" })).toBeVisible();
    await expect(barField(page)).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(comment).toBeFocused();
    await expect(comment).toHaveValue("A comment that no script takes away");
    expect(loads, "the page loaded itself again").toBe(1);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an issue is read, and Search is opened on it before and after its script comes.
test("Search opened on an issue before its script has come lists the commands that the next opening lists @webkit @firefox", async ({
  browser,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Commands of an issue" });
  await seedCommentThread(issue.key, "A row for the page's focus.", "A reply.");
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    const dialogs = await holdPanels(page, SEARCH);
    await page.goto(`/issues/${issue.key}/conversation`, { waitUntil: "commit" });
    await issueRead(page, `/issues/${issue.key}/conversation`);
    await expectOpeningLanded(page);
    await focusThePage(page);
    await dialogs.asked;
    const commands = bar(page).getByRole("group", { name: "Actions" }).getByRole("option");
    await page.keyboard.press("/");
    await expect(bar(page).getByText("Loading…")).toBeVisible();
    dialogs.release();
    await expect(commands.filter({ hasText: "Pin or unpin the issue" })).toBeVisible();
    const first = await commands.allTextContents();
    await page.keyboard.press("Escape");
    await expect(bar(page)).toHaveCount(0);
    await page.keyboard.press("/");
    await expect(commands).toHaveText(first);
  } finally {
    await context.close();
  }
});

const BLOCK =
  "The harbour crew reads this paragraph aloud before the first ship of the day comes in.";

async function openDocument(page: Page): Promise<void> {
  const { artifact } = await createProjectDocument("CORE", {
    content: `# Harbour notes\n\n${BLOCK}\n`,
    name: "harbour-notes.md",
  });
  await page.goto(`/projects/CORE/documents/${artifact.slug}`, { waitUntil: "commit" });
  await expect(documentEditor(page)).toContainText(BLOCK);
}

async function openAt(page: Page, path: string): Promise<void> {
  await page.goto(path, { waitUntil: "commit" });
  await expect(page.getByText("First opening row").first()).toBeVisible();
}

for (const { open, says, where } of [
  { open: (page: Page) => openAt(page, "/"), says: [], where: "the Inbox" },
  {
    open: (page: Page) => openAt(page, "/projects/CORE/issues"),
    says: ["Acting on the project CORE"],
    where: "a project",
  },
  {
    open: async (page: Page) => {
      await createIssue({ project: "CORE", title: "Second opening row" });
      await createIssue({ project: "CORE", title: "Third opening row" });
      await openAt(page, "/projects/CORE/issues");
      for (const key of ["CORE-1", "CORE-2", "CORE-3"]) {
        await page.getByRole("checkbox", { exact: true, name: `Select ${key}` }).check();
      }
    },
    says: ["Acting on CORE-1, CORE-2 and CORE-3", "for the whole project"],
    where: "a project with three rows selected",
  },
  {
    open: (page: Page) => openAt(page, "/issues/CORE-1"),
    says: ["Acting on CORE-1", "for the whole project"],
    where: "an issue",
  },
  {
    open: openDocument,
    says: ["Acting on harbour-notes.md", "for the whole project"],
    where: "a document",
  },
  {
    open: async (page: Page) => {
      await openDocument(page);
      await placeCaretIn(documentEditor(page), "before", BLOCK);
    },
    says: [
      "Acting on harbour-notes.md",
      "for the block you are writing in",
      "for the whole project",
    ],
    where: "a document with the cursor in a block",
  },
]) {
  // SLOW(>=2s): the page is drawn, and Search is measured at two widths before and after its script comes.
  test(`the field of Search stays in its place on ${where} as its script comes @webkit @firefox`, async ({
    browser,
  }) => {
    const wide = { height: 900, width: 1440 };
    const narrow = { height: 900, width: 390 };
    const context = await asUser(browser, "alice", { viewport: wide });
    try {
      const page = await context.newPage();
      const dialogs = await holdPanels(page, SEARCH);
      await open(page);
      await dialogs.asked;
      await page.keyboard.press(`${await modKey(page)}+k`);
      await expect(barField(page)).toBeFocused();
      const line = bar(page).getByTestId("search-scope");
      await expect(line).toBeHidden();
      const places = async () => {
        await page.setViewportSize(narrow);
        const phone = await barField(page).boundingBox();
        await page.setViewportSize(wide);
        const desktop = await barField(page).boundingBox();
        return {
          desktop: { height: desktop?.height, x: desktop?.x, y: desktop?.y },
          phone: { x: phone?.x, y: phone?.y },
        };
      };
      const before = await places();
      await expect(bar(page).getByText("Loading…")).toBeVisible();
      await scriptComes(page, dialogs.release, SEARCH);
      await expect(bar(page).getByText("Loading…")).toHaveCount(0);
      await expect(line).toHaveCount(says.length === 0 ? 0 : 1);
      for (const words of says) await expect(line).toContainText(words);
      expect(await places()).toEqual(before);
    } finally {
      await context.close();
    }
  });
}
