/** @stack real the panels' script is a file of the served build, and the pages under test are
 *  those whose buttons open a dialog or a form that comes with it */
import type { Locator, Page } from "@playwright/test";

import { createIssue, requestApproval } from "./api";
import { controlRow } from "./filters";
import { nextFrames } from "./frames";
import { withIssuePage } from "./issue-page-option";
import { pressChord } from "./keyboard";
import {
  bringPanels,
  focusWithin,
  holdPanels,
  PANELS,
  presses,
  seedFirstOpening,
} from "./panel-script";
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";

test.beforeEach(seedFirstOpening);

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
