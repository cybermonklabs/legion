/** @stack real the panels' script is a file of the served build, and the pages under test are the
 *  Inbox drawer over a project's issues, whose rows and asks the server holds, and Settings, whose
 *  buttons open the dialogs of that script */
import type { Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject } from "./api";
import { control, controlRow } from "./filters";
import { paneScroller, selectRow } from "./inbox-pane";
import { agentRowId, holdReadMarks, seedAgentThread, THREAD_SESSION } from "./inbox-threads";
import { issueRead, presetChooser, presetMenu } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

const PANELS = /\/assets\/panel-parts-[\w-]+\.js$/;
const INBOX = /\/assets\/inbox-surface-[\w-]+\.js$/;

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

async function settingsDrawn(page: Page): Promise<Locator> {
  await expect(page.getByRole("button", { exact: true, name: "New project" })).toBeVisible();
  const account = page.getByRole("region", { name: "GitHub account" });
  await expect(account.getByRole("link", { name: "Sign in again" })).toBeVisible();
  const list = page.getByText("No agent tokens yet.");
  await expect(list).toBeVisible();
  return list;
}

async function settingsWithoutDialogs(page: Page) {
  const panels = await holdPanels(page);
  await page.goto("/settings");
  const list = await settingsDrawn(page);
  await panels.asked;
  const dialog = page.getByRole("dialog", { exact: true, name: "New token" });
  return {
    dialog,
    label: dialog.getByLabel("Label", { exact: true }),
    list,
    opener: page.getByRole("button", { exact: true, name: "New token" }),
    panels,
    waiting: page.getByRole("status").filter({ hasText: "Loading “New token”…" }),
  };
}

for (const { by, hasTouch, press } of presses) {
  // SLOW(>=2s): the script is held until the wait has said so, then the dialog is opened and closed.
  test(`a press by ${by} of a button that opens a dialog, before the panels' script has come, opens the dialog as it comes @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await context.newPage();
      const { dialog, label, list, opener, panels, waiting } = await settingsWithoutDialogs(page);
      const before = [await place(opener), await place(list)];
      await press(page, opener);
      await expect(waiting).toHaveCount(1);
      await expect(dialog).toHaveCount(0);
      expect([await place(opener), await place(list)], "the wait moved the page").toEqual(before);

      panels.release();
      await expect(dialog).toBeVisible();
      await expect(waiting).toHaveCount(0);
      await expect(label).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(opener).toBeFocused();
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the script is held while the reader goes on in a field, and then comes.
test("a dialog whose script comes after the reader has gone on to type opens nothing and leaves the focus in the field @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { dialog, opener, panels, waiting } = await settingsWithoutDialogs(page);
    await opener.click();
    await expect(waiting).toHaveCount(1);
    const field = page
      .locator("form")
      .filter({ has: page.getByRole("button", { name: "New project" }) })
      .getByLabel("Name", { exact: true });
    await field.focus();
    await expect(waiting).toHaveCount(0);
    await page.keyboard.type("Ab");
    const came = page.waitForResponse((response) => PANELS.test(response.url()));
    panels.release();
    await (await came).finished();
    await page.keyboard.type("cd");
    await expect(field).toHaveValue("Abcd");
    await expect(field).toBeFocused();
    await expect(dialog).toHaveCount(0);

    await opener.click();
    await expect(dialog, "UNKNOWN: the script never came").toBeVisible();
  } finally {
    await context.close();
  }
});

for (const first of ["the dialog's", "the Inbox's"] as const) {
  // SLOW(>=2s): two scripts are held, and each comes after a key that needs it has been pressed.
  test(`i while New token waits for its script opens the Inbox alone, also when ${first} script is the first to come @webkit @firefox`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    try {
      const page = await context.newPage();
      const inbox = await holdPanels(page, INBOX);
      const { dialog, opener, panels, waiting } = await settingsWithoutDialogs(page);
      await opener.focus();
      await page.keyboard.press("Enter");
      await expect(waiting).toHaveCount(1);
      await page.keyboard.press("i");
      await expect(waiting).toHaveCount(0);
      await inbox.asked;

      const drawer = page.getByTestId("inbox-drawer");
      const row = drawer.getByText("Ship the panels?").filter({ visible: true });
      const arrivals = [
        async () => {
          const came = page.waitForResponse((response) => PANELS.test(response.url()));
          panels.release();
          await (await came).finished();
        },
        async () => {
          inbox.release();
          await expect(row.first()).toBeVisible();
        },
      ];
      if (first === "the Inbox's") arrivals.reverse();
      for (const arrive of arrivals) await arrive();

      expect(await focusWithin(drawer), "the Inbox came without the focus").toBe(true);
      await expect(dialog).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(drawer).toHaveCount(0);
      await expect(opener).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(dialog, "UNKNOWN: the dialog's script never came").toBeVisible();
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): an issue is read, and its tabs are gone through with a held script.
test("Name this version whose script comes after Back opens with its tab, and its close gives the focus beside the button that was pressed @webkit @firefox", async ({
  browser,
}) => {
  const issue = await createIssue({ project: "CORE", spec: "## Plan", title: "A held name" });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto(`/issues/${issue.key}/activity`, { waitUntil: "commit" });
    await page.getByRole("tab", { name: "Spec" }).click();
    await page.getByRole("button", { name: "Name version" }).focus();
    await page.keyboard.press("Enter");
    const waiting = page.getByRole("status").filter({ hasText: "Loading “Name this version”…" });
    await expect(waiting).toHaveCount(1);

    await page.goBack();
    await expect(waiting).toHaveCount(0);
    const activity = page.getByRole("tab", { name: "Activity" });
    await activity.focus();
    const came = page.waitForResponse((response) => PANELS.test(response.url()));
    panels.release();
    await (await came).finished();
    const dialog = page.getByRole("dialog", { name: "Name this version" });
    await expect(dialog).toHaveCount(0);
    await expect(activity).toBeFocused();

    await page.goForward();
    await expect(dialog.getByLabel("What changed?")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(page.locator(":focus")).toHaveText("Current version");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page is loaded, refused its script, and loaded again.
test("a dialog whose script is refused says so in a dialog of the same place and width, whose Close gives the focus back and whose Reload to retry brings it @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", { viewport: { height: 800, width: 1000 } });
  try {
    const page = await context.newPage();
    await page.route(PANELS, (route) => route.fulfill({ status: 404 }));
    await page.goto("/settings");
    await settingsDrawn(page);
    const opener = page.getByRole("button", { exact: true, name: "New token" });
    const dialog = page.getByRole("dialog", { exact: true, name: "New token" });
    await opener.click();
    await expect(dialog.getByRole("alert")).toContainText("Could not load this dialog.");
    expect(await focusWithin(dialog), "the words came without the focus").toBe(true);
    await dialog.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(dialog).toHaveCount(0);
    await expect(opener).toBeFocused();

    await page.keyboard.press("Enter");
    const reload = dialog.getByRole("button", { name: "Reload to retry" });
    await expect(reload).toBeVisible();
    const refused = await dialog.boundingBox();
    await page.unroute(PANELS);
    await Promise.all([page.waitForEvent("load"), reload.click()]);
    await settingsDrawn(page);
    await opener.click();
    await expect(dialog.getByLabel("Label", { exact: true })).toBeFocused();
    const { width, x } = (await dialog.boundingBox()) ?? {};
    expect(refused, "the refused dialog's place and width").toMatchObject({ width, x });
  } finally {
    await context.close();
  }
});
