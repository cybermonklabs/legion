/** @stack real the panels' script is a file of the served build, and the page under test is the
 *  Inbox drawer over a project's issues, whose rows and asks the server holds */
import type { Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { defineRule, selectWords } from "./ask-card";
import { documentEditor, openSpec } from "./editor";
import { setModelRules } from "./fake-model-helpers";
import { control, controlRow } from "./filters";
import { paneScroller, selectRow } from "./inbox-pane";
import { agentRowId, holdReadMarks, seedAgentThread, THREAD_SESSION } from "./inbox-threads";
import { gotoIssue, presetChooser, presetMenu } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

const PANELS = /\/assets\/panel-parts-[\w-]+\.js$/;

test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First opening row" });
  await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship the panels?" },
    { actor: { id: "e2e-panel-first-opening", kind: "session" }, as: "agent" }
  );
});

async function holdPanels(page: Page): Promise<{ asked: Promise<void>; release: () => void }> {
  const asked = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  await page.route(PANELS, async (route) => {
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
      await page.goto("/projects/CORE/issues");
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
    await gotoIssue(page, `/issues/${issue.key}/spec`);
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
    await page.goto("/");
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
    await page.goto("/projects/CORE/issues");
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

const statusFunnel = (page: Page) => page.getByRole("button", { name: /^Filter Status/u });
const statusSearch = (page: Page) => page.getByRole("combobox", { name: "Search Status" });
const statusList = (page: Page) => page.getByRole("listbox", { name: "Status options" });

const watchFirstDraw = (page: Page, field: string) =>
  page.evaluateHandle((field) => {
    const draws: { readonly loading: boolean; readonly seen: boolean }[] = [];
    const watch = new MutationObserver(() => {
      const box = document.querySelector(field);
      if (box === null) return;
      watch.disconnect();
      draws.push({
        loading: document.body.innerText.includes("Loading…"),
        seen: box.checkVisibility({ opacityProperty: true, visibilityProperty: true }),
      });
    });
    watch.observe(document.body, { childList: true, subtree: true });
    return draws;
  }, field);

for (const [by, open] of [
  ["its first letter", (page: Page) => statusFunnel(page).focus()],
  ["a press", (page: Page) => statusFunnel(page).click()],
] as const) {
  // SLOW(>=2s): the page is drawn, then words are typed and corrected while its script is held.
  test(`the search of a list opened by ${by} before the panels' script has come takes words, spaces and Backspace, and keeps them and the focus as it comes @webkit @firefox`, async ({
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
      const firstDraw = await watchFirstDraw(page, '[role="combobox"][aria-label="Search Status"]');
      await open(page);
      await page.keyboard.type("in x");
      await page.keyboard.press("Backspace");
      await page.keyboard.type("pr");
      await expect(search).toHaveValue("in pr");
      await expect(search).toBeFocused();
      expect(await firstDraw.jsonValue(), "what stands there as the search comes").toEqual([
        { loading: false, seen: true },
      ]);
      await expect(page.getByRole("status").filter({ hasText: "Loading…" })).toBeVisible();
      await expect(statusList(page)).toHaveCount(0);

      panels.release();
      await expect(statusList(page).getByRole("option")).toHaveText([/In progress/u]);
      await expect(search).toHaveValue("in pr");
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

// SLOW(>=2s): the page is drawn, and the script comes while an input method still writes.
test("words that an input method is writing as the panels' script comes are finished in the list's search", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("First opening row")).toBeVisible();
    await panels.asked;
    await statusFunnel(page).click();
    const cdp = await context.newCDPSession(page);
    const write = (text: string) =>
      cdp.send("Input.imeSetComposition", {
        selectionEnd: text.length,
        selectionStart: text.length,
        text,
      });
    await write("d");
    const came = page.waitForResponse(PANELS);
    panels.release();
    await (await came).finished();
    await write("do");
    await expect(statusList(page)).toHaveCount(0);
    await cdp.send("Input.insertText", { text: "do" });
    await expect(statusList(page)).toBeVisible();
    await expect(statusSearch(page)).toHaveValue("do");
    await expect(statusSearch(page)).toBeFocused();
  } finally {
    await context.close();
  }
});

const MEANING = "A lease is a claim that ends by itself unless its holder renews it. ".repeat(4);

for (const [how, answer] of [
  ["is on its way", async (page: Page) => void (await holdPanels(page))],
  ["is refused", (page: Page) => page.route(PANELS, (route) => route.fulfill({ status: 404 }))],
] as const) {
  // SLOW(>=2s): a document is opened, and words of it are defined in a window of 200 px.
  test(`the Define card stays inside a low window while the panels' script ${how} @webkit @firefox`, async ({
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
      await answer(page);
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
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the project page is drawn, and a filter typed into before and after its script.
test("the text box of the Title filter takes words before the panels' script has come, and the open panel keeps them at the same place @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("First opening row")).toBeVisible();
    await panels.asked;
    const firstDraw = await watchFirstDraw(page, "[data-anchored-panel] input");
    await page.getByRole("button", { name: /^Filter Title/u }).click();
    await page.keyboard.type("first op");
    const box = page.getByRole("textbox", { name: "Filter Title" });
    await expect(box).toHaveValue("first op");
    expect(await firstDraw.jsonValue(), "what stands there as the text box comes").toEqual([
      { loading: false, seen: true },
    ]);
    await expect(page.getByRole("dialog")).toHaveCount(0);
    const waiting = await place(box);

    panels.release();
    await expect(page.getByRole("dialog").getByRole("textbox")).toBeFocused();
    await expect(box).toHaveValue("first op");
    const { left, top } = await place(box);
    expect(top).toBe(waiting.top);
    expect(Math.abs(left - waiting.left)).toBeLessThan(1);
    await page.keyboard.type("x");
    await expect(box).toHaveValue("first opx");
    await expect(page.getByText("First opening row")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the project page is drawn, and a press lasts while the script comes.
test("a finger's press of the page that ends after the panels' script has come closes the panel", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    const panels = await holdPanels(page);
    await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
    await expect(page.getByText("First opening row")).toBeVisible();
    await panels.asked;
    const trigger = control(controlRow(page), CONTROL.panelTrigger);
    await trigger.tap();
    const words = await page.getByRole("heading", { level: 1 }).first().boundingBox();
    if (words === null) throw new Error("the page has no heading");
    const at = { x: words.x + 5, y: words.y + words.height / 2 };
    const came = page.waitForResponse(PANELS);
    const finger = await context.newCDPSession(page);
    await finger.send("Input.dispatchTouchEvent", { touchPoints: [at], type: "touchStart" });
    panels.release();
    await page.evaluate(async (script) => {
      await import(script);
    }, (await came).url());
    await expect(trigger).toHaveAttribute("aria-expanded", "true");
    await finger.send("Input.dispatchTouchEvent", { touchPoints: [], type: "touchEnd" });
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    await expect(page.getByRole("dialog")).toHaveCount(0);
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

// SLOW(>=2s): the project page and the Inbox drawer over it, refused the script.
test("Tab from the words of a refused panels' script goes to the button and stays in the drawer around it @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await refusePanels(page);
    await expect(page.getByText("First opening row")).toBeVisible();
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    const trigger = control(controlRow(drawer), CONTROL.panelTrigger);
    for (const key of ["Tab", "Shift+Tab"]) {
      await trigger.focus();
      await page.keyboard.press("Enter");
      await refusal(page).getByRole("button", { name: "Reload Dispatch" }).focus();
      await page.keyboard.press(key);
      await expect(trigger).toBeFocused();
      await expect(refusal(page)).toHaveCount(0);
      await expect(drawer).toBeVisible();
    }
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
