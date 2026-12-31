/** @stack real the panels' script is a file of the served build, and the page under test is the
 *  Inbox drawer over a project's issues, whose rows and asks the server holds */
import type { Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject } from "./api";
import { control, controlRow } from "./filters";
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
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

const PANELS = /\/assets\/panel-parts-[\w-]+\.js$/;
const DIALOGS = /\/assets\/dialog-parts-[\w-]+\.js$/;

test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First opening row" });
  await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship the panels?" },
    { actor: { id: "e2e-panel-first-opening", kind: "session" }, as: "agent" }
  );
});

async function holdPanels(
  page: Page,
  script = PANELS
): Promise<{ asked: Promise<void>; release: () => void }> {
  const asked = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  await page.route(script, async (route) => {
    asked.resolve();
    await released.promise;
    await route.continue();
  });
  return { asked: asked.promise, release: released.resolve };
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

for (const { field, key, name } of [
  { field: "Filter shortcuts", key: "?", name: "Keyboard shortcuts" },
  { field: "Title", key: "c", name: "Create issue" },
]) {
  // SLOW(>=2s): the script is held until the dialog has been typed in, then the dialog is closed.
  test(`${key} before the dialogs' script has come opens ${name} once, and keeps what is typed until then @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const dialogs = await holdPanels(page, DIALOGS);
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
      const dialogs = await holdPanels(page, DIALOGS);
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
      await page.route(DIALOGS, async (route) => {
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
    const dialogs = await holdPanels(page, DIALOGS);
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

    const came = page.waitForResponse((response) => PANELS.test(response.url()));
    panels.release();
    await (await came).finished();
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
