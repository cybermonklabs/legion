/** @stack real the panels' script is a file of the served build, and the pages under test are the
 *  Inbox drawer over a project's issues, whose rows and asks the server holds, and the pages whose
 *  buttons open a dialog or a form */
import type { Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { assigneeControlName } from "../web/src/features/issue/AssigneeControl";
import { issueOption, issueSearchIn, setLiveSessions, shownAgentRows } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  patchIssue,
  requestApproval,
  userHeaders,
} from "./api";
import { defineRule, selectWords } from "./ask-card";
import { documentEditor, openSpec, placeCaretIn } from "./editor";
import { setModelRules } from "./fake-model-helpers";
import { control, controlRow, filterPicker } from "./filters";
import { nextFrames } from "./frames";
import { paneScroller, selectRow } from "./inbox-pane";
import {
  agentRowId,
  holdReadMarks,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { issueRead, presetChooser, presetMenu } from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { pressChord } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";

const PANELS = /\/assets\/panel-parts-[\w-]+\.js$/;
const SEARCH = /\/assets\/SearchPalette-[\w-]+\.js$/;
const CREATE_ISSUE = /\/assets\/CreateIssueDialog-[\w-]+\.js$/;
const SHORTCUTS = /\/assets\/ShortcutHelp-[\w-]+\.js$/;

test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First opening row" });
  await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship the panels?" },
    { actor: { id: "e2e-panel-first-opening", kind: "session" }, as: "agent" }
  );
});

interface HeldScript {
  asked: Promise<void>;
  release: () => void;
}

async function holdPanels(page: Page, script = PANELS): Promise<HeldScript> {
  const asked = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  await page.route(script, async (route) => {
    asked.resolve();
    await released.promise;
    await route.continue();
  });
  return { asked: asked.promise, release: released.resolve };
}

async function bringPanels(page: Page, panels: HeldScript): Promise<void> {
  const came = page.waitForResponse((response) => PANELS.test(response.url()));
  panels.release();
  await page.evaluate(async (url) => {
    await import(url);
  }, (await came).url());
  await nextFrames(page);
}

const place = (trigger: Locator) =>
  trigger.evaluate((node) => {
    const { left, top } = node.getBoundingClientRect();
    return { left, scrolled: window.scrollY, top };
  });

const focusWithin = (panel: Locator) =>
  panel.evaluate((node) => node.contains(document.activeElement));

const presses: readonly {
  readonly by: string;
  readonly hasTouch: boolean;
  readonly press: (page: Page, trigger: Locator) => Promise<void>;
}[] = [
  { by: "a mouse", hasTouch: false, press: (_page, trigger) => trigger.click() },
  {
    by: "the keyboard",
    hasTouch: false,
    press: async (page, trigger) => {
      await trigger.focus();
      await page.keyboard.press("Enter");
    },
  },
  {
    by: "the Space key",
    hasTouch: false,
    press: async (page, trigger) => {
      await trigger.focus();
      await page.keyboard.press("Space");
    },
  },
  { by: "a finger", hasTouch: true, press: (_page, trigger) => trigger.tap() },
];

for (const { by, hasTouch, press } of presses) {
  // SLOW(>=2s): the script is held until the wait has said so, then the panel is opened and closed.
  test(`a press by ${by} before the panels' script has come opens the panel as it comes @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await context.newPage();
      const panels = await holdPanels(page);
      await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
      const trigger = control(controlRow(page), CONTROL.panelTrigger);
      await expect(trigger).toBeVisible();
      await expect(page.getByText("in Legion's queue")).toBeVisible();
      await expect(page.getByText("First opening row")).toBeVisible();
      await panels.asked;
      const before = await place(trigger);

      await press(page, trigger);
      await expect(trigger).toHaveAttribute("aria-expanded", "true");
      await expect(page.getByRole("status").filter({ hasText: "Loading…" })).toBeVisible();
      const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
      await expect(panel).toHaveCount(0);
      expect(await place(trigger), "the wait moved the page").toEqual(before);

      panels.release();
      await expect(panel).toBeVisible();
      await expect(page.getByText("Loading…")).toHaveCount(0);
      expect(await focusWithin(panel), "the panel came without the focus").toBe(true);
      expect(await place(trigger), "the panel moved the page").toEqual(before);
      await page.keyboard.press("Escape");
      await expect(panel).toHaveCount(0);
      await expect(trigger).toBeFocused();
    } finally {
      await context.close();
    }
  });
}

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

// SLOW(>=2s): an issue is drawn in a window of one column, and its menu opened before its script.
test("ArrowDown on the view chooser of an issue before the panels' script has come opens the menu as it comes, with the focus on the chosen view @webkit @firefox", async ({
  browser,
}) => {
  const issue = await createIssue({ project: "CORE", title: "View chooser row" });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1000 } });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto(`/issues/${issue.key}/spec`, { waitUntil: "commit" });
    await issueRead(page, `/issues/${issue.key}/spec`);
    const chooser = presetChooser(page);
    await expect(chooser).toBeVisible();
    await panels.asked;
    await chooser.focus();
    await page.keyboard.press("ArrowDown");
    await expect(chooser).toHaveAttribute("aria-expanded", "true");
    await expect(presetMenu(page)).toHaveCount(0);

    panels.release();
    await expect(presetMenu(page)).toBeVisible();
    await expect(presetMenu(page).getByRole("radio", { checked: true })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(presetMenu(page)).toHaveCount(0);
    await expect(chooser).toBeFocused();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a thread is read in the Inbox, and its key pressed before and after the script comes.
test("the Inbox's own keys wait while its Filter panel waits for the panels' script @webkit @firefox", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const body = "What is the rollout status?";
  const thread = agentRowId(await seedAgentThread({ body, replies: ["Green."] }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await holdReadMarks(page);
    let dismissed = 0;
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === "/api/v1/me/inbox/dismiss") dismissed += 1;
    });
    await page.goto("/", { waitUntil: "commit" });
    await selectRow(page, thread);
    const row = controlRow(page.getByTestId("main-content"));
    const trigger = control(row, CONTROL.panelTrigger);
    await trigger.click();
    await expect(trigger).toHaveAttribute("aria-expanded", "true");
    await page.keyboard.press("e");

    panels.release();
    const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
    await expect(panel).toBeVisible();
    expect(dismissed, "the key dismissed the thread behind the waiting panel").toBe(0);
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
    await paneScroller(page).focus();
    await page.keyboard.press("e");
    await expect.poll(() => dismissed, "UNKNOWN: the key dismisses nothing here").toBe(1);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the project page and the Inbox drawer over it, each drawn before the held press.
test("Escape while the panels' script is on its way closes the panel and not the drawer around it @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("First opening row")).toBeVisible();
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    const trigger = control(controlRow(drawer), CONTROL.panelTrigger);
    await trigger.focus();
    await page.keyboard.press("Enter");
    await expect(trigger).toHaveAttribute("aria-expanded", "true");

    await page.keyboard.press("Escape");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    await expect(drawer).toBeVisible();
    await expect(trigger).toBeFocused();

    await bringPanels(page, panels);
    await trigger.press("Enter");
    const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
    await expect(panel).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
    await expect(drawer).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page and its reads settle before the browser goes offline.
test("the panels' script comes before the reader acts, so a panel opens in the frame of its press, also with no network @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const came = page.waitForResponse((response) => PANELS.test(response.url()) && response.ok());
    await page.goto("/projects/CORE/issues");
    await (await came).finished();
    const trigger = control(controlRow(page), CONTROL.panelTrigger);
    await expect(trigger).toBeVisible();
    await page.waitForLoadState("networkidle");
    await context.setOffline(true);
    const opened = await trigger.evaluate(async (node: HTMLElement) => {
      node.click();
      const frame = Promise.withResolvers<number>();
      requestAnimationFrame(frame.resolve);
      await frame.promise;
      return document.querySelector('[role="dialog"][aria-label="Filter"]') !== null;
    });
    expect(opened, "the panel was not on the page in the frame after the press").toBe(true);
  } finally {
    await context.close();
  }
});

const statusFunnel = (page: Page) => page.getByRole("button", { name: /^Filter Status/u });
const statusSearch = (page: Page) => page.getByRole("combobox", { name: "Search Status" });
const statusList = (page: Page) => page.getByRole("listbox", { name: "Status options" });

const LABELS = Array.from({ length: 18 }, (_, at) => `label-${String(at + 1).padStart(2, "0")}`);

const labelsSearch = (page: Page) => page.getByRole("combobox", { name: "Search Labels" });

const activeRow = (search: Locator) =>
  search.evaluate((node) => {
    const input = node as HTMLInputElement;
    const row = document.getElementById(input.getAttribute("aria-activedescendant") ?? "");
    const box = input.closest("[data-anchored-panel]");
    if (row === null || box === null) return null;
    const [drawn, sight] = [row.getBoundingClientRect(), box.getBoundingClientRect()];
    return {
      caret: [input.selectionStart, input.selectionEnd],
      row: row.getAttribute("aria-label"),
      scrolled: box.scrollTop,
      whole: drawn.top >= sight.top && drawn.bottom <= sight.bottom,
    };
  });

async function scriptComes(page: Page, release: () => void, script = PANELS): Promise<void> {
  const came = page.waitForResponse(script);
  release();
  await (await came).finished();
  await nextFrames(page);
}

for (const [by, open] of [
  ["its first letter", (page: Page) => statusFunnel(page).focus()],
  ["a press", (page: Page) => statusFunnel(page).click()],
] as const) {
  // SLOW(>=2s): the page is drawn, then a list is opened, searched and picked from with its script held.
  test(`a list opened by ${by} before the panels' script has come shows the row that Enter picks, and stays open with its words and the focus as the script comes @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const panels = await holdPanels(page);
      await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
      await expect(page.getByText("First opening row")).toBeVisible();
      await panels.asked;
      const search = statusSearch(page);
      await open(page);
      await page.keyboard.type("in x");
      await page.keyboard.press("Backspace");
      await page.keyboard.type("pr");
      await expect(search).toHaveValue("in pr");
      const option = statusList(page).getByRole("option");
      await expect(option).toHaveText([/In progress/u]);
      await expect(option).toBeInViewport({ ratio: 1 });
      expect(await activeRow(search)).toMatchObject({ whole: true });
      await expect(option).toHaveAttribute("aria-selected", "true");
      await page.keyboard.press("Enter");
      await expect(option).toHaveAttribute("aria-selected", "false");

      await scriptComes(page, panels.release);
      await expect(option).toHaveText([/In progress/u]);
      await expect(search).toBeFocused();
      await page.keyboard.press("o");
      await expect(search).toHaveValue("in pro");
      await page.keyboard.press("Escape");
      await expect(search).toHaveCount(0);
      await expect(statusFunnel(page)).toBeFocused();
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the page is drawn, and a list is opened and moved in while its script is held.
test("a list opened before the panels' script has come keeps the row that an arrow went to as the script comes @webkit @firefox", async ({
  browser,
}) => {
  const labelled = await createIssue({ project: "CORE", title: "Many labels" });
  await patchIssue(labelled.key, { labels: LABELS });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("Many labels")).toBeVisible();
    await panels.asked;
    await filterPicker(page, "Labels").click();
    const search = labelsSearch(page);
    await expect(search).toBeFocused();
    await page.keyboard.press("ArrowUp");
    const before = await activeRow(search);

    await scriptComes(page, panels.release);
    await expect(search).toBeFocused();
    expect.soft(await activeRow(search)).toEqual(before);
    expect(before).toMatchObject({ whole: true });
    await page.keyboard.press("Enter");
    await expect(page.getByRole("option", { selected: true })).toHaveText([/label-18/u]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page is drawn, and a column's filter is typed into before and after its script comes.
test("the Title filter takes words before the panels' script has come, and keeps them, the focus and its place as the script comes @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    const row = page.getByText("First opening row");
    await expect(row).toBeVisible();
    await panels.asked;
    const funnel = page.getByRole("button", { name: /^Filter Title/u });
    const words = page.getByRole("textbox", { name: "Filter Title" });
    await funnel.click();
    await page.keyboard.type("first op");
    await expect(words).toHaveValue("first op");
    const early = await place(words);

    await scriptComes(page, panels.release);
    await expect(words).toBeFocused();
    await page.keyboard.type("x");
    await expect(words).toHaveValue("first opx");
    await expect(row).toHaveCount(0);
    await page.keyboard.press("Backspace");
    await expect(row).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(words).toHaveCount(0);
    await expect(funnel).toBeFocused();

    await page.keyboard.press("Enter");
    await expect(words).toBeFocused();
    await expect(words).toHaveValue("first op");
    const { left, top } = await place(words);
    expect(top).toBe(early.top);
    expect(Math.abs(left - early.left)).toBeLessThan(1);
  } finally {
    await context.close();
  }
});

const PEOPLE = Array.from({ length: 16 }, (_, at) => `person-${String(at + 1).padStart(2, "0")}`);

// SLOW(>=2s): sixteen people sign in, and a list of them is opened on the new issue page before and after its script comes.
test("on the new issue page a list longer than its box shows the row that an arrow goes to, and opens on its picked row, before and after the panels' script comes @webkit @firefox", async ({
  browser,
}) => {
  for (const login of PEOPLE) await userHeaders(login);
  const issue = await createIssue({ project: "CORE", title: "Many people" });
  await patchIssue(issue.key, { assignee: null });
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto(`/issues/${issue.key}`, { waitUntil: "commit" });
    await issueRead(page, `/issues/${issue.key}`);
    await panels.asked;
    const assignee = page.getByRole("button", { name: assigneeControlName(issue.key) });
    const search = page.getByRole("combobox", { name: "Search people" });
    const last = page.getByRole("option", { name: PEOPLE.at(-1) });
    for (const when of ["before", "after"]) {
      if (when === "after") await scriptComes(page, panels.release);
      await assignee.click();
      await expect(last, when).toBeAttached();
      await expect(search, when).toBeFocused();
      if (when === "before") {
        expect(await activeRow(search), when).toMatchObject({ scrolled: 0, whole: true });
        await page.keyboard.press("ArrowUp");
      }
      await expect(last, when).toBeInViewport({ ratio: 1 });
      const at = await activeRow(search);
      expect(at, when).toMatchObject({ whole: true });
      expect(at?.scrolled, `${when}: UNKNOWN, the list fits its box`).toBeGreaterThan(0);
      await page.keyboard.press("Enter");
      await expect(search, when).toHaveCount(0);
      await expect(assignee, when).toContainText(String(PEOPLE.at(-1)));
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the Agents page is drawn, and its issue list opened while its issues and script are held.
test("the issue list of a message to an agent keeps the focus that the reader puts into its search before its issues and the panels' script have come @webkit @firefox", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    const issues = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === "/api/v1/issues" && url.searchParams.has("open"),
      async (route) => {
        await issues.promise;
        await route.continue();
      }
    );
    await page.goto("/agents", { waitUntil: "commit" });
    const row = shownAgentRows(page).nth(0);
    await expect(row).toBeVisible();
    await panels.asked;
    await row.locator("[data-agent-toggle]").click();
    await row.getByRole("button", { name: "Choose issue" }).click();
    const search = issueSearchIn(row);
    await search.click();
    await expect(search).toBeFocused();

    await scriptComes(page, panels.release);
    await expect(search).toBeFocused();
    await page.keyboard.type("CORE-1");
    issues.resolve();
    await expect(issueOption(row, "CORE-1")).toBeVisible();
    await expect(search).toHaveValue("CORE-1");
    await expect(search).toBeFocused();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the Agents page is drawn, and its issue list opened and picked from while its script is held.
test("the issue list of a message to an agent opens twice before the panels' script has come, each time with the focus in its search, and stays open as it comes @webkit @firefox", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto("/agents", { waitUntil: "commit" });
    const row = shownAgentRows(page).nth(0);
    await row.locator("[data-agent-toggle]").click();
    await panels.asked;
    const toggle = row.getByRole("button", { name: "Choose issue" });
    const search = issueSearchIn(row);
    for (const time of ["first", "second"]) {
      if (time === "second") await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await toggle.click();
      await expect(issueOption(row, "CORE-1"), `the ${time} time`).toBeVisible();
      await expect(search, `the ${time} time`).toBeFocused();
    }

    await scriptComes(page, panels.release);
    await expect(search).toBeFocused();
    await page.keyboard.type("CORE-1");
    await page.keyboard.press("Enter");
    await expect(search).toHaveCount(0);
    await expect(row.getByRole("button", { name: /CORE-1/u }).first()).toBeVisible();
  } finally {
    await context.close();
  }
});

const MEANING = "A lease is a claim that ends by itself unless its holder renews it. ".repeat(4);

// SLOW(>=2s): a document is opened, and words of it are defined in a window of 200 px.
test("the Define card stays inside a low window before and after the panels' script comes @webkit @firefox", async ({
  browser,
}) => {
  await setModelRules([defineRule("lease", MEANING, [])]);
  const issue = await createIssue({
    project: "CORE",
    spec: "The worker takes a lease on the queue.",
    title: "Low window",
  });
  await patchIssue(issue.key, { status: "done" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await openSpec(page, issue.key, "takes a lease", { waitUntil: "commit" });
    const words = documentEditor(page).getByText("takes a lease");
    await page.setViewportSize({ height: 200, width: 1440 });
    await words.scrollIntoViewIfNeeded();
    await words.click();
    await selectWords(words, "lease");
    await page.keyboard.press("d");
    const card = page.locator("[data-define-popover]");
    await expect(card).toContainText("A lease is a claim");
    await expect(card).toBeInViewport({ ratio: 1 });
    await scriptComes(page, panels.release);
    await expect(card).toBeInViewport({ ratio: 1 });
  } finally {
    await context.close();
  }
});

async function refusePanels(page: Page): Promise<{ loads: () => number; trigger: Locator }> {
  let loads = 0;
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) loads += 1;
  });
  await page.route(PANELS, (route) => route.fulfill({ status: 404 }));
  await page.goto("/projects/CORE/issues");
  return { loads: () => loads, trigger: control(controlRow(page), CONTROL.panelTrigger) };
}

const refusal = (page: Page) => page.getByRole("alert").filter({ hasText: "the Filter panel" });

// SLOW(>=2s): the page is refused the script at its start and at two presses, then given it.
test("a refused panels' script leaves words at the button, and the next press asks for it again @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { loads, trigger } = await refusePanels(page);
    await trigger.click();
    await expect(refusal(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(refusal(page)).toHaveCount(0);
    await expect(trigger).toBeFocused();

    await page.evaluate(() => {
      const watch = new MutationObserver(() => {
        if (document.querySelector("[role=alert]") === null) return;
        watch.disconnect();
        const at = document.activeElement ?? document.body;
        at.dispatchEvent(
          new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Escape" })
        );
      });
      watch.observe(document.body, { childList: true, subtree: true });
    });
    await trigger.click();
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    await expect(refusal(page)).toHaveCount(0);
    await expect(trigger, "Escape as the words came lost the focus").toBeFocused();

    await page.unroute(PANELS);
    await trigger.click();
    const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
    await expect(panel).toBeVisible();
    expect(await focusWithin(panel), "the panel came without the focus").toBe(true);
    expect(loads(), "the page loaded itself again").toBe(1);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page is loaded, refused its script, and loaded again.
test("Reload Dispatch at a refused panel brings the panels' script @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { loads, trigger } = await refusePanels(page);
    await trigger.click();
    const reload = refusal(page).getByRole("button", { name: "Reload Dispatch" });
    await expect(reload).toBeVisible();
    await page.unroute(PANELS);
    await Promise.all([page.waitForEvent("load"), reload.click()]);
    await trigger.click();
    await expect(page.getByRole("dialog", { exact: true, name: "Filter" })).toBeVisible();
    expect(loads()).toBe(2);
  } finally {
    await context.close();
  }
});

interface PageDialog {
  readonly field: string;
  readonly first?: string;
  readonly name: string;
  readonly newIssuePage?: boolean;
  readonly opener: (page: Page) => Promise<Locator>;
  readonly path: () => Promise<string>;
}

const PAGE_DIALOGS: readonly PageDialog[] = [
  {
    field: "Label",
    name: "New token",
    opener: async (page) => {
      await expect(page.getByText("No agent tokens yet.")).toBeVisible();
      return page.getByRole("button", { exact: true, name: "New token" });
    },
    path: async () => "/settings",
  },
  {
    field: "What changed?",
    name: "Name this version",
    opener: async (page) => page.getByRole("button", { name: "Name version" }),
    path: async () => {
      const { key } = await createIssue({ project: "CORE", spec: "## Plan", title: "A named one" });
      return `/issues/${key}/spec`;
    },
  },
  {
    field: "Reason",
    name: "Request changes",
    newIssuePage: true,
    opener: async (page) => page.getByRole("button", { exact: true, name: "Request changes" }),
    path: async () => {
      const issue = await createIssue({
        project: "CORE",
        spec: "## Plan",
        title: "A reviewed one",
      });
      await requestApproval(issue.primary_artifact_id, {}, { as: "agent" });
      return `/issues/${issue.key}`;
    },
  },
  {
    field: "Search agents",
    first: "Recipients",
    name: "New message",
    opener: async (page) =>
      controlRow(page).getByRole("button", { exact: true, name: "New message" }),
    path: async () => "/",
  },
];

const lookOf = (dialog: Locator) =>
  dialog.evaluate((node) => {
    const dark = document.elementFromPoint(1, innerHeight - 1);
    return [node, dark].map((part) => {
      if (part === null) return null;
      const { height, width, x, y } = part.getBoundingClientRect();
      const style = getComputedStyle(part);
      return {
        box: [x, y, width, height],
        style: Object.fromEntries(
          [...style]
            .filter((name) => !name.startsWith("--"))
            .map((name) => [name, style.getPropertyValue(name)])
        ),
      };
    });
  });

for (const { field, first, name, newIssuePage, opener: openerOf, path } of PAGE_DIALOGS) {
  for (const end of ["comes", "is refused"] as const) {
    // SLOW(>=2s): a page is drawn with a held script, and its dialog opened, typed in and opened again.
    test(`${name} opened before the panels' script has come takes each letter in ${field}, and stays as it is when the script ${end} @webkit @firefox`, async ({
      browser,
    }) => {
      const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
      try {
        if (newIssuePage === true) await withIssuePage(context, "alice");
        const page = await context.newPage();
        let loads = 0;
        page.on("request", (request) => {
          if (request.isNavigationRequest() && request.frame() === page.mainFrame()) loads += 1;
        });
        const asked = Promise.withResolvers<string>();
        const ended = Promise.withResolvers<void>();
        await page.route(PANELS, async (route) => {
          asked.resolve(route.request().url());
          await ended.promise;
          await (end === "comes" ? route.continue() : route.fulfill({ status: 404 }));
        });
        await page.goto(await path(), { waitUntil: "commit" });
        const opener = await openerOf(page);
        await asked.promise;
        const dialog = page.getByRole("dialog", { exact: true, name });
        const start = first === undefined ? null : dialog.getByRole("button", { name: first });
        await opener.focus();
        await page.keyboard.press("Enter");
        if (start !== null) await expect(start).toBeFocused();
        await page.keyboard.type("2nd nme");
        const box = (first === undefined ? dialog : page).getByLabel(field, { exact: true });
        await expect(box).toHaveValue("2nd nme");
        await page.keyboard.press("ArrowLeft");
        await page.keyboard.press("ArrowLeft");
        const drawn = await dialog.elementHandle();
        const before = await dialog.boundingBox();

        ended.resolve();
        await page.evaluate(
          (url) =>
            import(url).then(
              () => undefined,
              () => undefined
            ),
          await asked.promise
        );
        await nextFrames(page);
        expect(await drawn?.evaluate((node) => node.isConnected), "the dialog was drawn anew").toBe(
          true
        );
        expect(await dialog.boundingBox(), "the dialog moved").toEqual(before);
        await expect(box).toBeFocused();
        await page.keyboard.type("a");
        await expect(box).toHaveValue("2nd name");
        await box.fill("");
        for (let stop = 0; stop < 12; stop += 1) {
          await page.keyboard.press("Tab");
          expect(await focusWithin(dialog), `Tab ${stop + 1} left the dialog`).toBe(true);
        }
        const look = await lookOf(dialog);
        await page.keyboard.press("Escape");
        await expect(dialog).toHaveCount(0);
        await expect(opener).toBeFocused();

        await page.keyboard.press("Enter");
        await expect(start ?? box).toBeFocused();
        expect(await lookOf(dialog), "a later dialog looks otherwise").toEqual(look);
        await page.keyboard.press("Escape");
        await expect(dialog).toHaveCount(0);
        expect(loads, "the page loaded itself again").toBe(1);
      } finally {
        await context.close();
      }
    });
  }
}

for (const { field, first, name, newIssuePage, opener: openerOf, path } of PAGE_DIALOGS) {
  // SLOW(>=2s): two pages are drawn with a held script, and a dialog typed in is left with Back.
  test(`${name} opened before the panels' script has come is gone with Back, and the script opens nothing @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    try {
      if (newIssuePage === true) await withIssuePage(context, "alice");
      const page = await context.newPage();
      const panels = await holdPanels(page);
      await page.goto("/priorities", { waitUntil: "commit" });
      const before = page.getByRole("heading", { level: 1, name: "Priorities" });
      await expect(before).toBeVisible();
      await panels.asked;
      await navigateInApp(page, await path());
      const opener = await openerOf(page);
      const dialog = page.getByRole("dialog", { exact: true, name });
      await opener.focus();
      await page.keyboard.press("Enter");
      if (first !== undefined) {
        await expect(dialog.getByRole("button", { name: first })).toBeFocused();
      }
      await page.keyboard.type("2nd nme");
      await expect(
        (first === undefined ? dialog : page).getByLabel(field, { exact: true })
      ).toHaveValue("2nd nme");

      await page.goBack();
      await expect(before).toBeVisible();
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await bringPanels(page, panels);
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await page.keyboard.press("?");
      await expect(page.getByRole("dialog", { name: "Keyboard shortcuts" })).toBeVisible();
    } finally {
      await context.close();
    }
  });
}

for (const end of ["comes", "is refused once", "comes after Back"] as const) {
  // SLOW(>=2s): the bar's More waits for a held script, and the form that its item opens is typed in.
  test(`New document, whose item comes in the bar's More with the panels' script, takes each letter from the key that opens it, when the script ${end} @webkit @firefox`, async ({
    browser,
  }) => {
    const issue = await createIssue({ project: "CORE", title: "A document to name" });
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
    try {
      const page = await context.newPage();
      const asked = Promise.withResolvers<void>();
      const ended = Promise.withResolvers<void>();
      let refuse = end === "is refused once";
      await page.route(PANELS, async (route) => {
        asked.resolve();
        await ended.promise;
        await (refuse ? route.fulfill({ status: 404 }) : route.continue());
      });
      await page.goto("/priorities", { waitUntil: "commit" });
      await asked.promise;
      const before = page.getByRole("heading", { level: 1, name: "Priorities" });
      await expect(before).toBeVisible();
      await navigateInApp(page, `/issues/${issue.key}/artifacts`);
      const more = page.getByRole("button", { exact: true, name: "More" });
      await more.focus();
      await page.keyboard.press("Enter");
      await expect(more).toHaveAttribute("aria-expanded", "true");
      await page.keyboard.type("cn2");
      await expect(page.getByRole("dialog"), "a letter typed in the wait opened one").toHaveCount(
        0
      );

      const menu = page.getByRole("menu", { exact: true, name: "More" });
      if (end === "comes after Back") {
        await page.goBack();
        await expect(before).toBeVisible();
        await bringPanels(page, { asked: asked.promise, release: ended.resolve });
        await expect(menu).toHaveCount(0);
        await page.goForward();
        await more.focus();
        await page.keyboard.press("Enter");
      } else {
        ended.resolve();
      }
      const form = page.getByRole("form", { exact: true, name: "New document" });
      if (end === "is refused once") {
        const alert = page.getByRole("alert").filter({ hasText: "the More panel" });
        await expect(alert).toBeVisible();
        await expect(form).toHaveCount(0);
        refuse = false;
        await page.keyboard.press("Escape");
        await expect(alert).toHaveCount(0);
        await page.keyboard.press("Enter");
      }
      await expect(menu).toBeVisible();
      await menu.getByRole("menuitem", { name: "New document" }).focus();
      await page.keyboard.press("Enter");
      await page.keyboard.type("2nd nme");
      const box = form.getByRole("textbox", { exact: true, name: "Title" });
      await expect(box).toHaveValue("2nd nme");
      await expect(box).toBeFocused();
      await expect(menu).toHaveCount(0);
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await form.getByRole("button", { exact: true, name: "Cancel" }).press("Enter");
      await expect(form).toHaveCount(0);
      await expect(more).toBeFocused();
    } finally {
      await context.close();
    }
  });
}

for (const { by, hasTouch, press } of presses) {
  // SLOW(>=2s): the script is held until the dialog has been opened and closed.
  test(`a press by ${by} of New token before the panels' script has come opens it at once, and a press beside it closes it @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await context.newPage();
      const panels = await holdPanels(page);
      await page.goto("/settings", { waitUntil: "commit" });
      const list = page.getByText("No agent tokens yet.");
      await expect(list).toBeVisible();
      await panels.asked;
      const opener = page.getByRole("button", { exact: true, name: "New token" });
      const dialog = page.getByRole("dialog", { exact: true, name: "New token" });
      await press(page, opener);
      await expect(dialog.getByLabel("Label", { exact: true })).toBeFocused();
      await expect(opener, "a screen reader still reads the page behind").toHaveCount(0);
      const { height } = page.viewportSize() ?? { height: 0 };
      await (hasTouch ? page.touchscreen.tap(4, height - 4) : page.mouse.click(4, height - 4));
      await expect(dialog).toHaveCount(0);
      await expect(opener).toBeFocused();
      panels.release();
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): a document is read, and words are typed while the dialog's script is held.
test("words typed in Name this version before the panels' script has come change nothing on the issue, whose keys answer again once the dialog is closed @webkit @firefox", async ({
  browser,
}) => {
  const issue = await createIssue({ project: "CORE", spec: "## Plan", title: "A typed name" });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const writes: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH") writes.push(request.postData() ?? "");
    });
    const panels = await holdPanels(page);
    await page.goto(`/issues/${issue.key}/spec`, { waitUntil: "commit" });
    await panels.asked;
    const opener = page.getByRole("button", { name: "Name version" });
    await opener.focus();
    await page.keyboard.press("Enter");
    await page.keyboard.type("2nd draft, every note i");
    const dialog = page.getByRole("dialog", { name: "Name this version" });
    await expect(dialog.getByLabel("What changed?")).toHaveValue("2nd draft, every note i");
    await expect(page.getByRole("dialog")).toHaveCount(1);
    await page.keyboard.press("Tab");
    await page.keyboard.type("2ei");
    await expect(page.getByRole("dialog")).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(opener).toBeFocused();
    expect(writes).toEqual([]);

    await page.keyboard.press("2");
    await expect.poll(() => writes).toEqual([JSON.stringify({ priority: 2 })]);
    panels.release();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an issue is read, and its Activity tab and Spec view are gone through with a held script.
test("Name this version opened before the panels' script has come leaves with its view on Back, and Forward brings it back with its words, its caret and the focus @webkit @firefox", async ({
  browser,
}) => {
  const issue = await createIssue({ project: "CORE", spec: "## Plan", title: "A held name" });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto(`/issues/${issue.key}/activity`, { waitUntil: "commit" });
    await panels.asked;
    await expect(page.getByRole("tab", { exact: true, name: "Conversation" })).toBeVisible();
    await pressChord(page, "t", "s");
    await page.getByRole("button", { name: "Name version" }).focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Name this version" });
    const box = dialog.getByLabel("What changed?");
    await page.keyboard.type("Half tped");
    for (let left = 0; left < 3; left += 1) await page.keyboard.press("ArrowLeft");

    await page.goBack();
    await expect(dialog).toHaveCount(0);
    const activity = page.getByRole("tab", { name: "Activity" });
    await activity.focus();
    await bringPanels(page, panels);
    await expect(dialog).toHaveCount(0);
    await expect(activity).toBeFocused();

    await page.goForward();
    await expect(box).toBeFocused();
    await page.keyboard.type("y");
    await expect(box).toHaveValue("Half typed");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Name version" })).toBeFocused();
  } finally {
    await context.close();
  }
});
