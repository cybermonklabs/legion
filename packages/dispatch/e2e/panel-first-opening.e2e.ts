/** @stack real the panels' script is a file of the served build, and the page under test is the
 *  Inbox drawer over a project's issues, whose rows and asks the server holds */
import type { Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { createAsk, createIssue, createProject } from "./api";
import { control, controlRow } from "./filters";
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

// SLOW(>=2s): the page is loaded, refused its script at two presses, and loaded again.
test("a panels' script that never comes leaves words and a way to reload at the button @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.addInitScript(() => {
      const spent = Array.from({ length: 3 }, () => Date.now());
      window.sessionStorage.setItem("dispatch.chunk-reloads", JSON.stringify(spent));
    });
    await page.route(PANELS, (route) => route.fulfill({ status: 404 }));
    await page.goto("/projects/CORE/issues");
    const trigger = control(controlRow(page), CONTROL.panelTrigger);
    await trigger.click();
    const words = page.getByRole("alert").filter({ hasText: "the Filter panel" });
    await expect(words).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(words).toHaveCount(0);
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
    await expect(words).toHaveCount(0);
    await expect(trigger, "Escape as the words came lost the focus").toBeFocused();

    await trigger.click();
    await expect(words).toBeVisible();
    await page.unroute(PANELS);
    await Promise.all([
      page.waitForEvent("load"),
      words.getByRole("button", { name: "Reload Dispatch" }).click(),
    ]);
    await trigger.click();
    await expect(page.getByRole("dialog", { exact: true, name: "Filter" })).toBeVisible();
  } finally {
    await context.close();
  }
});
