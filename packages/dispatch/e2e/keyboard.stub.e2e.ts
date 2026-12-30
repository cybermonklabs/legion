/** @stack stub
 *  The global keyboard as the page draws it: the chord indicator and its expiry, the shortcut
 *  help's own listing and filter, the Inbox selection the keys walk, and the board's roving.
 *
 *  Each reads what the browser does over one fixed answer, so each runs against a recording
 *  rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *  The row that creates an issue and the one that moves a card between statuses stayed in
 *  `keyboard.e2e.ts`: both are writes read back from the server.
 */
import { expect } from "@playwright/test";

import { openAgents } from "./agents";
import { recordClipboard } from "./clipboard";
import { openBoard, openInbox, seedBoard, seedInbox } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //stub/api/v1/issues?open=true&project=CORE",
    row: "board focus roves with j/k/h/l over cards, empty columns and the Done rail, and ? lists the Board and Project scopes",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/asks/d62e19a3-d1d2-4ef5-a18d-f04224563edc",
    row: "j/k move the reading column's selection, digits pick its options, Enter and Escape move between row and answer, y copies the ask's reference, o opens the issue",
  },
  {
    project: "stub",
    request:
      "GET //stub/api/v1/issues/CORE-1?artifacts=documents&referenced_by_count=none&versions=latest",
    row: "j/k move the reading column's selection, digits pick its options, Enter and Escape move between row and answer, y copies the ask's reference, o opens the issue",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/me/state",
    row: "j/k move the reading column's selection, digits pick its options, Enter and Escape move between row and answer, y copies the ask's reference, o opens the issue",
  }
);

const chordTest = stubbed(async () => ({ agents: "/agents", inbox: "/" }));

chordTest.use({ abortsUnanswered });

const inboxTest = stubbed(seedInbox);

const boardTest = stubbed(seedBoard);

chordTest(
  "g then i goes to the Inbox, showing the pending chord until it completes",
  async ({ page, scene }, testInfo) => {
    await openAgents(page);

    const indicator = page.getByTestId("chord-indicator");
    await page.keyboard.press("g");
    await expect(indicator).toBeVisible();
    await expect(indicator).toHaveText(/g/);
    await page.keyboard.press("i");
    await expect(page).toHaveURL(new RegExp(`${scene.inbox}$`));
    await expect(indicator).toHaveCount(0);
    await page.screenshot({
      path: testInfo.outputPath(`chord-g-i-${testInfo.project.name}.png`),
    });
  }
);

chordTest(
  "an unfinished chord expires after a second and the next key stands alone",
  async ({ page, scene }) => {
    await openAgents(page);

    const indicator = page.getByTestId("chord-indicator");
    await page.keyboard.press("g");
    await expect(indicator).toBeVisible();
    await expect(indicator).toHaveCount(0, { timeout: 2000 });
    await page.keyboard.press("i");
    await expect(page).toHaveURL(new RegExp(`${scene.agents}$`));
  }
);

chordTest(
  "while the list of keys is open a screen reader reaches only it, and the page again once Escape closes it",
  async ({ page, scene }) => {
    await openAgents(page);
    const settings = page.getByRole("link", { exact: true, name: "Settings" }).first();
    await expect(settings).toHaveCount(1);

    await page.keyboard.press("?");
    const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(dialog.getByRole("searchbox", { name: "Filter shortcuts" })).toBeFocused();
    await expect(settings).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(settings).toHaveCount(1);
    await expect(page).toHaveURL(new RegExp(`${scene.agents}$`));
  }
);

inboxTest(
  "? lists the registry with unavailable rows greyed, filters live, and Escape returns to the row",
  async ({ page, scene }, testInfo) => {
    await openInbox(page, scene.rows);
    const rows = page.locator("[data-inbox-row]");

    await page.keyboard.press("?");
    const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(dialog).toBeVisible();
    const backRow = dialog
      .getByRole("listitem")
      .filter({ hasText: "Back to the row, then clear the focused row" });
    await expect(backRow).toHaveAttribute("data-enabled", "false");
    await expect(backRow.locator("kbd")).toHaveText(["Esc"]);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);

    await page.keyboard.press("Enter");
    await page.keyboard.press("Escape");
    await expect(rows.nth(0)).toBeFocused();
    await page.keyboard.press("?");
    await expect(dialog).toBeVisible();
    const filter = dialog.getByRole("searchbox", { name: "Filter shortcuts" });
    await expect(filter).toBeFocused();

    const goToInbox = dialog.getByRole("listitem").filter({ hasText: "Go to Inbox" });
    await expect(goToInbox.locator("kbd")).toHaveText(["g", "i"]);
    await expect(goToInbox).toHaveAttribute("data-enabled", "true");
    await expect(backRow).toHaveAttribute("data-enabled", "true");
    await expect(dialog.getByRole("region", { name: "Global" })).toBeVisible();
    await expect(dialog.getByRole("region", { name: "Inbox" })).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath(`shortcut-help-${testInfo.project.name}.png`),
    });

    await filter.fill("go to agents");
    await expect(dialog.getByRole("listitem")).toHaveCount(1);
    await expect(dialog.getByRole("listitem")).toContainText("Go to Agents");

    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(rows.nth(0)).toBeFocused();
  }
);

inboxTest(
  "j/k move the reading column's selection, digits pick its options, Enter and Escape move between row and answer, y copies the ask's reference, o opens the issue",
  async ({ page, scene }, testInfo) => {
    const copied = await recordClipboard(page);
    await openInbox(page, scene.rows);
    const rows = page.locator("[data-inbox-row]");
    const first = rows.nth(0);
    const pane = page.getByTestId("inbox-pane");

    await expect(first).toHaveAttribute("data-inbox-selected", "true");
    await page.keyboard.press("j");
    await expect(rows.nth(1)).toHaveAttribute("data-inbox-selected", "true");
    await page.keyboard.press("k");
    await expect(first).toHaveAttribute("data-inbox-selected", "true");

    const firstAskId = await first.getAttribute("data-inbox-row");
    await page.keyboard.press("y");
    await expect(pane.getByText("Copied", { exact: true })).toBeVisible();
    await expect.poll(copied).toEqual([`dispatch://${scene.issueKey}/ask/${firstAskId}`]);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`inbox-selected-row-${testInfo.project.name}.png`),
    });

    await page.keyboard.press("2");
    await expect(pane.getByRole("radio", { name: "Hold" })).toBeChecked();
    await expect(pane.getByRole("radio", { name: "Ship" })).not.toBeChecked();

    await page.keyboard.press("Enter");
    const answer = pane.getByRole("textbox", { name: "Your answer" });
    await expect(answer).toBeFocused();
    await page.keyboard.type("j?");
    await expect(answer).toHaveValue("j?");
    await expect(page).toHaveURL(`/?item=${firstAskId}`);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    await page.keyboard.press(`${await modKey(page)}+k`);
    const search = page.getByRole("dialog", { name: "Search" });
    await expect(search).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(search).toHaveCount(0);
    await expect(answer).toBeFocused();

    await page.keyboard.press("Escape");
    await expect(first).toBeFocused();
    await expect(answer).toHaveValue("j?");

    await page.keyboard.press("o");
    await expect(page).toHaveURL(new RegExp(`/issues/${scene.issueKey}`));
  }
);

boardTest(
  "board focus roves with j/k/h/l over cards, empty columns and the Done rail, and ? lists the Board and Project scopes",
  async ({ page, scene }, testInfo) => {
    const { alpha, bravo, delta } = scene;
    const copied = await recordClipboard(page);
    await page.setViewportSize({ width: 1280, height: 900 });
    await openBoard(page);
    const card = (issue: { key: string }, title: string) =>
      page.getByRole("article", { name: `${issue.key} ${title}` });
    const alphaCard = card(alpha, "Alpha");
    const deltaCard = card(delta, "Delta");

    await page.keyboard.press("j");
    await expect(alphaCard).toBeFocused();
    await page.keyboard.press("y");
    await expect(page.getByRole("status", { name: "Board announcements" })).toHaveText(
      `Copied dispatch://${alpha.key}`
    );
    await page.keyboard.press("Shift+Y");
    await expect(page.getByRole("status", { name: "Board announcements" })).toHaveText(
      `Copied ${alpha.key}`
    );
    await expect.poll(copied).toEqual([`dispatch://${alpha.key}`, alpha.key]);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => page.evaluate(() => document.activeElement === document.body))
      .toBe(true);

    await page.keyboard.press("j");
    await expect(alphaCard).toBeFocused();
    await page.keyboard.press("j");
    await expect(card(bravo, "Bravo")).toBeFocused();
    await page.keyboard.press("k");
    await expect(alphaCard).toBeFocused();
    await page.keyboard.press("k");
    await expect(alphaCard).toBeFocused();

    await page.keyboard.press("l");
    await expect(deltaCard).toBeFocused();
    await page.keyboard.press("l");
    await expect(page.getByRole("region", { name: "Testing" })).toBeFocused();
    await page.keyboard.press("h");
    await expect(deltaCard).toBeFocused();
    await page.keyboard.press("h");
    await expect(alphaCard).toBeFocused();

    for (const _ of ["in_progress", "testing", "needs_review", "retro", "done"]) {
      await page.keyboard.press("l");
    }
    const doneRail = page.getByRole("region", { name: "Done (collapsed)" });
    await expect(doneRail).toBeFocused();
    await page.keyboard.press("l");
    await expect(doneRail).toBeFocused();

    await page.keyboard.press("Escape");
    await expect
      .poll(() => page.evaluate(() => document.activeElement === document.body))
      .toBe(true);
    await page.keyboard.press("k");
    const foxtrotCard = page.getByRole("article", { name: /Foxtrot/ });
    await expect(foxtrotCard).toBeFocused();

    await page.keyboard.press("?");
    const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(dialog).toBeVisible();
    const boardSection = dialog.getByRole("region", { name: "Board", exact: true });
    await expect(boardSection).toBeVisible();
    await expect(boardSection).toContainText("Move card down");
    await expect(
      boardSection.getByRole("listitem").filter({ hasText: "Move card down" }).locator("kbd")
    ).toHaveText(["Shift+J"]);
    await expect(dialog.getByRole("region", { name: "Project", exact: true })).toContainText(
      "Toggle List / Board"
    );
    await page.screenshot({
      path: testInfo.outputPath(`board-shortcut-help-${testInfo.project.name}.png`),
    });
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(foxtrotCard).toBeFocused();

    await page.reload();
    await expect(page.getByRole("region", { name: "Todo" }).getByRole("article")).toHaveCount(3);
    await page.locator("body").focus();
    await page.keyboard.press("?");
    await expect(dialog.getByRole("heading", { level: 3 })).toHaveText([
      "Global",
      "Project",
      "Board",
      "Writing",
    ]);
    const writing = dialog.getByRole("region", { exact: true, name: "Writing" });
    await expect(writing.getByRole("listitem")).toHaveCount(15);
    await expect(writing.locator("kbd")).toHaveText([
      "Ctrl+Enter",
      "Enter",
      "Enter",
      "Shift+Enter",
      "/",
      "!",
      "@",
      "#",
      "[[",
      "Enter",
      "Shift+Enter",
      "Enter",
      "Shift+Enter",
      "Tab",
      "Shift+Tab",
      "Control+M",
      "Tab",
      "Control+M",
      "Shift+Tab",
    ]);
    await expect(writing.locator('li[data-enabled="true"]')).toHaveCount(15);
    for (const [label, keys] of [
      [
        "With the cursor in or after a list item's words, end the line there and start the next item with the line's indent and quote marks, its outer markers written as spaces of their width, and its last marker: a number counts on, and a task gets an empty box. Shift+Enter in the live view's box and the new issue page's bottom box",
        ["Enter", "Shift+Enter"],
      ],
      [
        "With the cursor at the end of a list item that holds only its marker, end the list: the line keeps only its quote marks, and the cursor goes to a new line below that starts with them. Shift+Enter in the live view's box and the new issue page's bottom box",
        ["Enter", "Shift+Enter"],
      ],
      ["Indent a list item", ["Tab"]],
      ["Outdent a list item", ["Shift+Tab"]],
      ["Leave a list to the next control", ["Control+M", "Tab"]],
      ["Leave a list to the previous control", ["Control+M", "Shift+Tab"]],
    ] as const) {
      const row = writing.getByRole("listitem").filter({ hasText: label });
      await expect(row.locator("kbd"), label).toHaveText([...keys]);
      await expect(row, label).toHaveAttribute("data-enabled", "true");
    }
  }
);
