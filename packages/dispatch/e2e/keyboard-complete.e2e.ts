/** @stack real The keyboard preferences take effect across two signed-in browser tabs. */
import { mkdirSync, writeFileSync } from "node:fs";

import type { Locator, Page } from "@playwright/test";

import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  editArtifact,
  patchIssue,
} from "./api";
import { selectEditorText } from "./editor";
import { barAction } from "./filters";
import { tabTo } from "./focus";
import { inboxRow, paneScroller, readingView, selectRow } from "./inbox-pane";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { refPicker } from "./ref-picker";
import { tabStopFor, walkTabStops } from "./scroll-box-stops";
import { expect, test } from "./test";

// SLOW(>=2s): create a project document, then make and check a stored change from another tab.
test("c-remap-settings: a second Inbox key works in another tab until reset", async ({ context, page }) => {
  await createProject({ key: "KEYS", name: "Keyboard controls" });
  const { artifact } = await createProjectDocument("KEYS", {
    content: "# Runbook\n\nThe mirror replays the ledger at noon.\n",
    name: "Runbook",
  });
  const docPath = `/projects/KEYS/documents/${artifact.slug}`;
  const document = await context.newPage();
  try {
    await document.goto(docPath);
    await page.goto("/settings#keyboard-shortcuts");
    const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
    await expect(shortcuts).toBeVisible();
    await expect(shortcuts.getByRole("heading", { exact: true, name: "Inbox" })).toBeVisible();
    await expect(shortcuts.getByRole("heading", { exact: true, name: "Board" })).toBeVisible();
    await expect(shortcuts.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();

    await shortcuts.getByRole("searchbox", { name: "Filter actions" }).fill("Go to Inbox");
    const alternate = "Alt+Shift+I";
    const add = shortcuts.getByRole("button", { name: "Add key" });
    const removeAlternate = shortcuts.getByRole("button", {
      exact: true,
      name: "Remove Alt+Shift+I",
    });
    await add.click();
    await page.keyboard.press(alternate);
    await shortcuts.getByRole("searchbox", { name: "Filter actions" }).focus();
    await expect(removeAlternate).toBeVisible();

    await document.locator("main").focus();
    await document.keyboard.press(alternate);
    await expect(document).toHaveURL(/\/$/);
    await document.keyboard.press("?");
    const help = document.getByRole("dialog", { name: "Keyboard shortcuts" });
    const inboxHelp = help.getByText("Go to Inbox", { exact: true });
    await expect(inboxHelp).toBeVisible();
    await expect(help.getByText(/Alt\+Shift\+I/i)).toBeVisible();
    await document.keyboard.press("Escape");
    await document.goto(docPath);
    await document.locator("main").focus();
    await document.keyboard.press("g");
    await document.keyboard.press("i");
    await expect(document).toHaveURL(/\/$/);

    for (const [key, text] of [
      ["c", /Create issue/],
      ["g", /first press of g i, both keys of Go to Inbox/],
    ] as const) {
      await add.click();
      await page.keyboard.press(key);
      await expect(shortcuts.getByRole("alert")).toHaveText(text);
      await page.keyboard.press("Escape");
      await expect(shortcuts.getByRole("alert")).toHaveCount(0);
    }
    await document.goto(docPath);
    await document.locator("main").focus();
    await document.keyboard.press("?");
    await expect(inboxHelp).toBeVisible();
    await shortcuts.getByRole("button", { name: "Remove g then i" }).click();
    await removeAlternate.click();
    await expect(inboxHelp).toHaveCount(0);
    await document.keyboard.press("Escape");
    await expect(help).toHaveCount(0);
    await document.getByRole("main").focus();
    const drawer = document.getByRole("dialog", { name: "Inbox" });
    await document.keyboard.press(alternate);
    await expect(document).toHaveURL(new RegExp(`${docPath}$`));
    await expect(drawer).toHaveCount(0);

    await document.keyboard.press("g");
    await document.keyboard.press("i");
    await expect(document).toHaveURL(new RegExp(`${docPath}$`));
    await expect(drawer).toBeVisible();
    await drawer.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(drawer).toHaveCount(0);

    await document.keyboard.press("?");
    await expect(help).toBeVisible();
    await expect(inboxHelp).toHaveCount(0);
    await shortcuts.getByRole("button", { name: "Reset all" }).click();
    await expect(inboxHelp).toBeVisible();
    await expect(help.getByText(/Alt\+Shift\+I/i)).toHaveCount(0);
    await document.keyboard.press("Escape");
    await expect(help).toHaveCount(0);
    const main = document.getByRole("main");
    await main.focus();
    await expect(main).toBeFocused();
    await document.keyboard.press("g");
    await document.keyboard.press("i");
    await expect(document).toHaveURL(/\/$/);
    await document.goto(docPath);
    await document.locator("main").focus();
    await document.keyboard.press(alternate);
    await expect(drawer).toHaveCount(0);
    await expect(document).toHaveURL(new RegExp(`${docPath}$`));
  } finally {
    await document.close();
  }
});

// SLOW(>=2s): a separate tab opens the modal Inbox before testing the persisted key.
test("a saved Inbox search key also applies to the drawer", async ({ context, page }) => {
  await page.goto("/settings#keyboard-shortcuts");
  const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
  const filter = shortcuts.getByRole("searchbox", { name: "Filter actions" });
  await filter.fill("Search asks");
  await shortcuts.getByRole("button", { exact: true, name: "Change f" }).click();
  await page.keyboard.press("Alt+F7");
  await filter.focus();
  await expect(shortcuts.getByRole("button", { exact: true, name: "Change Alt+F7" })).toBeVisible();

  const other = await context.newPage();
  try {
    await other.goto("/agents");
    await pressOnceTheShellListens(other, "i");
    const drawer = other.getByRole("dialog", { name: "Inbox" });
    const close = drawer.getByRole("button", { exact: true, name: "Close" });
    const search = drawer.getByRole("searchbox", { name: "Search asks" });
    await expect(close).toBeFocused();
    await other.keyboard.press("f");
    await expect(close).toBeFocused();
    await other.keyboard.press("Alt+F7");
    await expect(search).toBeFocused();
    await other.keyboard.type("mirror");
    await expect(search).toHaveValue("mirror");
  } finally {
    await other.close();
  }
});

// SLOW(>=2s): save a new search key, then open and close the search palette with it.
test("the rail and search palette follow a replaced search shortcut", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/settings#keyboard-shortcuts");
  const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
  const filter = shortcuts.getByRole("searchbox", { name: "Filter actions" });
  await filter.fill("Search and actions");
  const action = shortcuts.getByRole("listitem", { name: "Search and actions" });
  await action.getByRole("button", { name: /^Change / }).click();
  await page.keyboard.press("Alt+F8");
  await filter.focus();
  await expect(action.getByRole("button", { exact: true, name: "Change Alt+F8" })).toBeVisible();

  const rail = page.getByRole("complementary", { name: "Navigation" });
  const search = rail.getByRole("button", { name: /^Search/ });
  await expect(search).toHaveAttribute("aria-keyshortcuts", "Alt+F8");
  await expect(search.locator("kbd")).toHaveText("Alt F8");
  await page.getByRole("main").focus();
  await page.keyboard.press("Alt+F8");
  const palette = page.getByRole("dialog", { name: "Search" });
  await expect(palette).toBeVisible();
  await page.keyboard.press("Alt+F8");
  await expect(palette).toHaveCount(0);
});

interface HeldKey {
  altKey?: boolean;
  altGraph?: boolean;
  code: string;
  ctrlKey?: boolean;
  key: string;
}

function heldPressOf(page: Page, keys: readonly HeldKey[]) {
  return page.evaluate((rows) => {
    const target = document.activeElement ?? document.body;
    return rows.map(({ altGraph, ...key }) => {
      const init = { bubbles: true, cancelable: true, composed: true, ...key };
      Object.assign(init, { modifierAltGraph: altGraph === true });
      const first = new KeyboardEvent("keydown", init);
      target.dispatchEvent(first);
      const repeat = new KeyboardEvent("keydown", { ...init, repeat: true });
      target.dispatchEvent(repeat);
      target.dispatchEvent(new KeyboardEvent("keyup", init));
      return [first.defaultPrevented, repeat.defaultPrevented];
    });
  }, keys);
}

test("k-default-keys: in the Inbox's search box the repeat of a character typed with AltGr, which Windows reports as Ctrl+Alt, is left to the field as a plain character's is", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  const search = page.getByRole("searchbox", { name: "Search asks" });
  await search.focus();
  await expect(search).toBeFocused();
  expect(await heldPressOf(page, [
    { code: "KeyA", key: "a" },
    { altGraph: true, altKey: true, code: "KeyQ", ctrlKey: true, key: "@" },
  ])).toEqual([[false, false], [false, false]]);
});

test("k-default-keys: on the Inbox page the repeats of Ctrl+- and Ctrl+=, which no control of the page names, are left to the browser's zoom", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  await expect(page.getByRole("searchbox", { name: "Search asks" })).toBeVisible();
  await page.getByRole("main").focus();
  expect(await heldPressOf(page, [
    { code: "ArrowDown", key: "ArrowDown" },
    { code: "Minus", ctrlKey: true, key: "-" },
    { code: "Equal", ctrlKey: true, key: "=" },
  ])).toEqual([[false, false], [false, false], [false, false]]);
});

async function heldEscape(page: Page): Promise<void> {
  for (let press = 0; press < 11; press++) await page.keyboard.down("Escape");
  await page.keyboard.up("Escape");
}

// SLOW(>=2s): seed an issue and open the live composer’s picker before holding Escape.
test("k-comment-focus: on today's issue page an Escape held down in the comment composer's open mention list closes the list alone, asks no Discard draft? and keeps the draft @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`/issues/${issue.key}/conversation`);
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  const picker = refPicker(page);
  const discard = page.getByText("Discard draft?", { exact: true });
  await field.fill("Ship it now @");
  await expect(picker).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(picker).toHaveCount(0);
  await expect(discard).toHaveCount(0);
  await field.fill("Ship it later @");
  await expect(picker).toBeVisible();
  await heldEscape(page);
  await expect(picker).toHaveCount(0);
  await expect(discard).toHaveCount(0);
  await expect(field).toHaveValue("Ship it later @");
  await expect(field).toBeFocused();
});

// SLOW(>=2s): seed an editable spec, select its words, and open a real margin composer.
test("k-comment-focus: on today's issue page an Escape held down in the margin's comment box over a typed draft asks Discard draft? once, and the box and its draft stay @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Ledger rollout\n\nThe mirror replays at noon.\n",
    title: "Ledger rollout",
  });
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`/issues/${issue.key}`);
  await selectEditorText(page, "mirror");
  await (await barAction(page, "Comment")).click();
  const form = page.getByRole("form", { name: "Comment composer" });
  const field = form.getByLabel("Comment");
  await expect(field).toBeFocused();
  const draft = "Why does the mirror start at noon?";
  await page.keyboard.type(draft);
  const discard = page.getByText("Discard draft?", { exact: true });
  await page.keyboard.press("Escape");
  await expect(discard).toBeVisible();
  await form.getByRole("button", { exact: true, name: "Keep" }).click();
  await expect(discard).toHaveCount(0);
  await expect(field).toBeFocused();
  await heldEscape(page);
  await expect(discard).toHaveCount(1);
  await expect(discard).toBeVisible();
  await expect(field).toHaveValue(draft);
});

// SLOW(>=2s): record a key in Settings and use it on a live Inbox question in a second tab.
test("k-remap: a key pressed in Settings and left by a click on the page before the second press's second ends is the new key, as R14 makes the next key press", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  const ask = await createAsk(issue.key, { question: "Ship the ledger rollout?" }, asSession());
  await page.goto("/settings#keyboard-shortcuts");
  const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
  const filter = shortcuts.getByRole("searchbox", { name: "Filter actions" });
  await filter.fill("Open the snooze menu");
  const snooze = shortcuts.getByRole("listitem", { name: "Open the snooze menu" });
  await snooze.getByRole("button", { name: "Change b" }).click();
  const pressedAt = performance.now();
  await page.keyboard.press("Shift+B");
  await filter.click();
  expect(performance.now() - pressedAt).toBeLessThan(1000);
  await expect(snooze.getByRole("button", { name: "Change Shift+B" })).toBeVisible();
  await expect(snooze.getByRole("button", { name: "Change h" })).toBeVisible();

  const inbox = await context.newPage();
  try {
    await inbox.setViewportSize({ width: 390, height: 844 });
    await inbox.goto("/");
    const row = inboxRow(inbox, ask.id);
    await row.focus();
    await expect(row).toBeFocused();
    await inbox.keyboard.press("b");
    await expect(row).toBeFocused();
    await inbox.keyboard.press("Shift+B");
    const control = readingView(inbox).locator("[data-inbox-snooze]");
    await expect(control).toHaveAttribute("aria-expanded", "true");
    await expect(inbox.getByRole("option", { name: "Tomorrow", exact: true })).toBeVisible();
    await expect(row).not.toBeVisible();
    await inbox.keyboard.press("Escape");
    await expect(control).toHaveAttribute("aria-expanded", "false");
    await expect(readingView(inbox).getByTestId("inbox-pane-scroller")).toBeFocused();

    const writes: string[] = [];
    inbox.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (
        (request.method() === "PUT" && path === `/api/v1/me/asks/${ask.id}/snooze`) ||
        (request.method() === "POST" && path === `/api/v1/issues/${issue.key}/comments`)
      ) {
        writes.push(path);
      }
    });
    await inbox.goto("/");
    await row.focus();
    await expect(row).toBeFocused();
    await inbox.keyboard.press("Shift+B");
    await expect(row).not.toBeVisible();
    const search = inbox.getByRole("combobox", { name: "Search snooze times" });
    await expect(search).toBeFocused();
    await inbox.keyboard.press("Tab");
    await expect(control).toHaveAttribute("aria-expanded", "false");
    expect(writes).toHaveLength(0);
    await expect(
      readingView(inbox).getByTestId("inbox-pane-scroller"),
      "Tab from compact Snooze"
    ).toBeFocused();
  } finally {
    await inbox.close();
  }
});

for (const surface of ["split pane", "drawer"] as const) {
  // SLOW(>=2s): open a real question and send the saved draft from its card.
  test(`k-snooze: b and h on a row open Snooze and b from its option asks back in the ${surface}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the ledger rollout?" },
      asSession()
    );
    if (surface === "drawer") {
      await page.goto("/agents");
      await pressOnceTheShellListens(page, "i");
      await expect(page.getByRole("dialog", { name: "Inbox" })).toBeVisible();
    } else {
      await page.goto(`/?item=${encodeURIComponent(ask.id)}`);
    }
    const card = page.locator(`[data-ask-card="${ask.id}"]`);
    const option = card.getByRole("radio", { name: "Ship" });
    await option.check();
    const draft = "Which ledger goes first?";
    const answer = card.locator("[data-ask-answer]");
    await answer.fill(draft);

    const commentPath = `/api/v1/issues/${issue.key}/comments`;
    const commentRequests: unknown[] = [];
    let snoozeWrites = 0;
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path === `/api/v1/me/asks/${ask.id}/snooze` && request.method() === "PUT") {
        snoozeWrites += 1;
      }
      if (request.method() === "POST" && path === commentPath) {
        commentRequests.push(request.postDataJSON());
      }
    });
    const row = inboxRow(page, ask.id);
    const choices = page.getByRole("listbox", { name: /^Snooze .* options$/ });
    for (const key of ["b", "h"]) {
      await row.focus();
      await expect(row).toBeFocused();
      await page.keyboard.press(key);
      await expect(choices.getByRole("option", { name: "Tomorrow", exact: true })).toBeVisible();
      await page.keyboard.down("Escape");
      await page.keyboard.down("Escape");
      await page.keyboard.up("Escape");
      await expect(choices).toHaveCount(0);
      if (surface === "drawer") {
        await expect(page.getByRole("dialog", { name: "Inbox" })).toBeVisible();
      }
      await expect.soft(row).toBeFocused();
      expect(snoozeWrites).toBe(0);
      expect(commentRequests).toHaveLength(0);
      await expect(answer).toHaveValue(draft);
    }

    const search = page.getByRole("combobox", { name: "Search snooze times" });
    await row.focus();
    await expect(row).toBeFocused();
    await page.keyboard.press("b");
    await expect(search).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(choices).toHaveCount(0);
    expect(snoozeWrites).toBe(0);
    expect(commentRequests).toHaveLength(0);
    await expect.soft(row, `Tab from single Snooze in the ${surface}`).toBeFocused();

    await row.focus();
    await page.keyboard.press("x");
    await row.focus();
    await page.keyboard.press("h");
    const markedChoices = page.getByRole("listbox", { name: "Snooze selected asks options" });
    await expect(markedChoices.getByRole("option", { name: "Tomorrow" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(markedChoices).toHaveCount(0);
    await expect(row).toBeFocused();
    expect(snoozeWrites).toBe(0);
    await page.keyboard.press("h");
    await expect(markedChoices).toBeVisible();
    await expect(search).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(markedChoices).toHaveCount(0);
    expect(snoozeWrites).toBe(0);
    expect(commentRequests).toHaveLength(0);
    await expect.soft(row, `Tab from marked Snooze in the ${surface}`).toBeFocused();

    const mark = row.getByRole("checkbox", { name: /^Select / });
    await expect(mark).toBeChecked();
    for (const key of ["Tab", "Escape"]) {
      await mark.focus();
      await expect(mark).toBeFocused();
      await page.keyboard.press("h");
      await expect(markedChoices).toBeVisible();
      await expect(search).toBeFocused();
      await page.keyboard.press(key);
      await expect(markedChoices).toHaveCount(0);
      expect(snoozeWrites).toBe(0);
      expect(commentRequests).toHaveLength(0);
      await expect
        .soft(mark, `${key} returns to the marked checkbox in the ${surface}`)
        .toBeFocused();
    }

    if (surface === "drawer") {
      await expect(page.getByRole("dialog", { name: "Inbox" })).toBeVisible();
    }
    await row.focus();
    await page.keyboard.press("x");

    await option.focus();
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === commentPath
    );
    await page.keyboard.press("b");
    expect((await sent).ok()).toBe(true);
    expect(commentRequests).toHaveLength(1);
    await expect(card.getByText(draft, { exact: true })).toBeVisible();
  });
}

test("k-remap: a saved Ask back key replaces b and the card menu hint", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the ledger rollout?" },
    asSession()
  );
  await page.goto("/settings#keyboard-shortcuts");
  const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
  const filter = shortcuts.getByRole("searchbox", { name: "Filter actions" });
  await filter.fill("Ask back");
  const action = shortcuts.getByRole("listitem", { name: "Ask back", exact: true });
  const change = action.getByRole("button", { name: "Change b", exact: true });
  if (await change.count() === 0) await action.getByRole("button", { name: "Add key" }).click();
  else await change.click();
  await page.keyboard.press("Alt+F7");
  await filter.click();
  await expect(action.getByRole("button", { name: "Change Alt+F7", exact: true })).toBeVisible();

  await page.goto(`/?item=${encodeURIComponent(ask.id)}`);
  const card = page.locator(`[data-ask-card="${ask.id}"]`);
  const option = card.getByRole("radio", { name: "Ship" });
  const draft = "Which ledger should ship?";
  await option.check();
  await card.locator("[data-ask-answer]").fill(draft);
  await card.getByRole("button", { name: "More actions" }).click();
  const menu = page.getByRole("menu", { name: "More actions" });
  await expect.soft(menu.getByRole("menuitem", { name: "Ask back" })).toHaveAttribute(
    "aria-keyshortcuts",
    "Alt+F7"
  );
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await option.focus();
  const isComment = (method: string, url: string) =>
    method === "POST" && new URL(url).pathname === `/api/v1/issues/${issue.key}/comments`;
  const requests: unknown[] = [];
  page.on("request", (request) => {
    if (isComment(request.method(), request.url())) requests.push(request.postDataJSON());
  });
  await page.keyboard.press("b");
  expect(requests).toHaveLength(0);
  await expect(card.locator("[data-ask-answer]")).toHaveValue(draft);
  await card.getByRole("button", { name: "More actions" }).click();
  await expect(menu).toBeVisible();
  await page.keyboard.press("b");
  expect(requests).toHaveLength(0);
  const sent = page.waitForResponse((response) =>
    isComment(response.request().method(), response.url())
  );
  await page.keyboard.press("Alt+F7");
  expect((await sent).ok()).toBe(true);
  expect(requests).toHaveLength(1);
  await expect(card.getByText(draft, { exact: true })).toBeVisible();
});

test("k-link-copy: y copies the short Inbox reply, Shift+O opens it separately, and r focuses its reply", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize({ width: 1023, height: 900 });
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  const id = await seedCommentThread(issue.key, "Check the ledger?", "The ledger is ready.");
  await page.goto("/");
  const row = inboxRow(page, replyRowId(id));
  await row.focus();
  await expectCopiedLink(page, row, `dispatch://${issue.key}/comment/${id}`);
  await expect(row).toBeFocused();
  await expect(page).toHaveURL(/\/$/);
  const opened = context.waitForEvent("page");
  await page.keyboard.press("Shift+O");
  const tab = await opened;
  try {
    await expect(tab).toHaveURL(new RegExp(`/issues/${issue.key}/comments/${id}$`));
    await expect(page).toHaveURL(/\/$/);
  } finally {
    await tab.close();
  }
  await row.focus();
  await page.keyboard.press("r");
  await expect(readingView(page).getByRole("textbox", { name: "Reply", exact: true })).toBeFocused();
});

// SLOW(>=2s): filter two real Inbox rows and operate the View menu on each host.
test("k-filter-keys: the Inbox page, drawer and phone return focus after keyboard-opened panels", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await patchIssue(issue.key, { priority: 2 });
  const ask = await createAsk(issue.key, { question: "Ship the ledger rollout?" }, asSession());
  const other = await createIssue({ project: "CORE", title: "Mirror rollout" });
  await patchIssue(other.key, { priority: 1 });
  const remaining = await createAsk(other.key, { question: "Ship the mirror rollout?" }, asSession());
  // The Inbox keeps the view a reader chooses (`web/src/features/inbox/remembered-view.ts`), so
  // each host would open narrowed and sorted by the host before it. Each host here starts from the
  // plain view: every page load first forgets the remembered one.
  await page.addInitScript(
    (prefix) => {
      for (const key of Object.keys(window.localStorage)) {
        if (key.startsWith(prefix)) window.localStorage.removeItem(key);
      }
    },
    userPreferenceStorageKey("", "inbox.view")
  );
  for (const host of ["page", "drawer", "phone", "folded band"]) {
    await test.step(host, async () => {
      await page.setViewportSize({ width: host === "phone" ? 390 : 1440, height: 900 });
      await page.goto(host === "drawer" ? "/agents" : "/");
      if (host === "drawer") await pressOnceTheShellListens(page, "i");
      const row = inboxRow(page, ask.id);
      const next = inboxRow(page, remaining.id);
      const folded = host === "folded band";
      const remainingBand = page.getByRole("button", { name: "P1 (1)", exact: true });
      if (folded) {
        await remainingBand.click();
        await expect(remainingBand).toHaveAttribute("aria-expanded", "false");
        await expect(next).toHaveCount(0);
      }
      await expect(row).toBeVisible();
      await row.focus();
      await page.keyboard.press("Shift+F");
      const filter = page.getByRole("dialog", { name: "Filter", exact: true });
      await expect(filter).toBeVisible();
      const priority = filter.getByRole("button", { name: "Filter by priority" });
      await expect(priority).toBeFocused();
      await page.keyboard.press("Enter");
      await page.getByRole("option", { name: /^P1(?:,|$)/ }).click();
      await expect(row).toHaveCount(0);
      if (folded) await expect(next).toHaveCount(0);
      else await expect(next).toBeVisible();
      if ((await priority.getAttribute("aria-expanded")) === "true") {
        await page.keyboard.press("Escape");
      }
      await expect(filter).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(filter).toHaveCount(0);
      if (folded) {
        await expect(remainingBand).toHaveAttribute("aria-expanded", "false");
        await expect(page.getByTestId("inbox-list")).toBeFocused();
        return;
      }
      await expect(next).toBeFocused();
      await page.keyboard.press("Shift+V");
      const view = page.getByRole("dialog", { name: "View", exact: true });
      await expect(
        view.getByRole("radiogroup", { name: "Sort by" }).getByRole("radio").first()
      ).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await expect(
        view.getByRole("radiogroup", { name: "Sort by" }).getByRole("radio").nth(1)
      ).toBeChecked();
      await page.keyboard.press("Escape");
      await expect(view).toHaveCount(0);
      await expect(next).toBeFocused();
      await page.keyboard.press("?");
      const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      await expect(help).toBeVisible();
      await expect(help).toContainText("Open the filter panel");
      await expect(help).toContainText("Snooze the focused ask");
      await page.keyboard.press("Escape");
      await expect(help).toHaveCount(0);
    });
  }
});

// SLOW(>=2s): dismiss the only served Inbox reply and test the actual empty-list focus: the list
// region, as dismiss.test.tsx's `e` on the last focused thread row holds.
test("k-row-focus: dismissing the last reply hands focus to the Inbox list", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  const reply = await seedCommentThread(issue.key, "Ledger check", "The ledger is ready.");
  await page.goto("/");
  const row = inboxRow(page, replyRowId(reply));
  await row.focus();
  await page.keyboard.press("e");
  await expect(row).toHaveCount(0);
  await expect(page.getByRole("region", { name: "Inbox list" })).toBeFocused();
  await page.keyboard.press("?");
  await expect(page.getByRole("dialog", { name: "Keyboard shortcuts" })).toBeVisible();
});

const AWAY = "https://example.com/a";

async function seedLinkCopy(origin: string) {
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({ project: "CORE", title: "Ledger handover" });
  const reference = `dispatch://${other.key}`;
  const links = `Read [a page elsewhere](${AWAY}), [the other issue](${reference}), its key ${other.key} and [the other issue's page](${origin}/issues/${other.key}).`;
  const host = await createIssue({
    project: "CORE",
    spec: `# Mirror replay\n\n${links}\n\nThe anchor of a review comment.\n`,
    title: "Mirror replay",
  });
  const comment = await createComment(host.key, {
    anchor: { artifact: "spec", quote: "The anchor of a review comment." },
    body: links,
  });
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: "A later line.", op: "insert" }] },
    asSession()
  );
  const ask = await createAsk(host.key, { question: `Which page? ${links}` }, asSession());
  return { askId: ask.id, commentId: comment.id, hostKey: host.key, reference };
}

async function expectCopiedLink(page: Page, link: Locator, expected: string): Promise<void> {
  await expect(link).toBeFocused();
  await page.evaluate(() => navigator.clipboard.writeText("clipboard control"));
  await page.keyboard.press("y");
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(expected);
}

// FOCUS PROBE v2: keep a full trace (with DOM snapshots) for this one case, pass or fail.
test.describe("focus probe", () => {
  test.use({ trace: { mode: "on", screenshots: true, snapshots: true, sources: true } });
// SLOW(>=2s): walk real reference links in the reading pane and open the drawer over a project.
test("k-link-copy: y on a focused link copies its address in the Inbox's reading pane and in the drawer, before the Inbox's own y", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/agents");
  const seed = await seedLinkCopy(new URL(page.url()).origin);
  await page.goto("/");
  await selectRow(page, seed.askId);
  await page.keyboard.press("l");
  const pane = paneScroller(page);
  await expect(pane).toBeFocused();
  const outside = pane.getByRole("link", { exact: true, name: "a page elsewhere" });
  const references = pane.locator(`a[data-dispatch-ref="${seed.reference}"]`);
  await expect(references).toHaveCount(3);
  await tabTo(page, outside, "the external link in the Inbox reading pane", 64);
  await expectCopiedLink(page, outside, AWAY);
  for (const index of [0, 1, 2]) {
    const link = references.nth(index);
    await tabTo(page, link, `issue reference ${index + 1} in the Inbox reading pane`, 64);
    await expectCopiedLink(page, link, seed.reference);
  }

  await page.goto("/projects/CORE");
  // FOCUS PROBE (scratch commit only, never for the row): record every focus change, every
  // focus() call in the page and every insertion/removal of a node that holds the
  // "a page elsewhere" link, from before `i` opens the drawer.
  await page.evaluate(() => {
    const w = window as unknown as Record<string, unknown>;
    const lines: string[] = [];
    w.__probe = lines;
    const t0 = performance.now();
    const describe = (n: unknown): string => {
      if (n === null || n === undefined) return "null";
      if (!(n instanceof Element)) return n instanceof Node ? n.nodeName : String(n);
      const data = Array.from(n.attributes)
        .filter((a) => a.name.startsWith("data-") || a.name === "id" || a.name === "tabindex")
        .map((a) => `${a.name}=${a.value.slice(0, 48)}`)
        .join(" ");
      const name = (n.getAttribute("aria-label") ?? n.textContent ?? "")
        .trim()
        .replace(/\s+/g, " ")
        .slice(0, 48);
      return `<${n.tagName.toLowerCase()} role=${n.getAttribute("role") ?? ""} name="${name}" ${data} connected=${n.isConnected}>`;
    };
    w.__describe = describe;
    const log = (s: string) => lines.push(`${(performance.now() - t0).toFixed(1)}ms ${s}`);
    w.__log = log;
    for (const type of ["focusin", "focusout"]) {
      document.addEventListener(
        type,
        (e) => {
          log(`${type} target=${describe(e.target)} related=${describe((e as FocusEvent).relatedTarget)}`);
          queueMicrotask(() => log(`  after ${type}: active=${describe(document.activeElement)}`));
        },
        true
      );
    }
    const original = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
      const stack = (new Error().stack ?? "").split("\n").slice(2, 7).map((l) => l.trim()).join(" | ");
      log(`focus() called on ${describe(this)} from ${stack}`);
      return original.call(this, options);
    };
    const holdsLink = (n: Node) =>
      n instanceof Element &&
      (n.matches("a") ? [n] : Array.from(n.querySelectorAll("a"))).some(
        (a) => a.textContent?.trim() === "a page elsewhere"
      );
    new MutationObserver((records) => {
      for (const r of records) {
        for (const n of r.removedNodes) if (holdsLink(n)) log(`REMOVED ${describe(n)} from ${describe(r.target)}`);
        for (const n of r.addedNodes) if (holdsLink(n)) log(`ADDED ${describe(n)} to ${describe(r.target)}`);
      }
    }).observe(document.body, { childList: true, subtree: true });
    new PerformanceObserver((list) => {
      for (const e of list.getEntries()) {
        const timing = e as PerformanceResourceTiming;
        log(
          `RESOURCE ${timing.initiatorType} ${timing.name.slice(0, 160)} start=${(timing.startTime - t0).toFixed(1)}ms end=${(timing.responseEnd - t0).toFixed(1)}ms`
        );
      }
    }).observe({ type: "resource" });
    log(`recorder on; active=${describe(document.activeElement)}`);
  });
  const net: string[] = [];
  const netStart = Date.now();
  page.on("request", (r) => net.push(`+${Date.now() - netStart}ms request ${r.method()} ${r.resourceType()} ${r.url().slice(0, 160)}`));
  page.on("requestfinished", (r) => net.push(`+${Date.now() - netStart}ms finished ${r.method()} ${r.resourceType()} ${r.url().slice(0, 160)}`));
  page.on("requestfailed", (r) => net.push(`+${Date.now() - netStart}ms FAILED ${r.method()} ${r.resourceType()} ${r.url().slice(0, 160)} ${r.failure()?.errorText ?? ""}`));
  net.push(`+${Date.now() - netStart}ms TEST pressing i`);
  await pressOnceTheShellListens(page, "i");
  const drawer = page.getByRole("dialog", { name: "Inbox" });
  const question = drawer.locator(`[data-inbox-row="${seed.askId}"]`);
  const drawerLink = question.getByRole("link", { exact: true, name: "a page elsewhere" });
  const handle = await drawerLink.elementHandle();
  await page.evaluate(() => {
    const probeLog = (window as unknown as { __log: (s: string) => void }).__log;
    probeLog("TEST: handle taken, calling locator.focus()");
  });
  net.push(`+${Date.now() - netStart}ms TEST calling locator.focus()`);
  await drawerLink.focus();
  net.push(`+${Date.now() - netStart}ms TEST locator.focus() returned`);
  await page.evaluate(() => {
    const probeLog = (window as unknown as { __log: (s: string) => void }).__log;
    probeLog("TEST: locator.focus() returned");
  });
  const polls: string[] = [];
  const pollStart = Date.now();
  while (Date.now() - pollStart < 2000) {
    const active = await page.evaluate(() => {
      const describeNode = (window as unknown as { __describe: (n: unknown) => string }).__describe;
      return describeNode(document.activeElement);
    });
    const connected = await handle
      ?.evaluate((n) => n.isConnected)
      .catch((e: Error) => `error ${e.message.slice(0, 80)}`);
    const same = await drawerLink
      .evaluate((n, old) => n === old, handle, { timeout: 1000 })
      .catch((e: Error) => `error ${e.message.slice(0, 80)}`);
    polls.push(`+${Date.now() - pollStart}ms active=${active} handleConnected=${connected} locatorNodeIsHandle=${same}`);
    await page.waitForTimeout(20);
  }
  const probe = await page.evaluate(() => {
    const recorded = (window as unknown as { __probe: string[] }).__probe;
    return recorded;
  });
  net.push(`+${Date.now() - netStart}ms TEST polls done`);
  const dump = [
    `FOCUSPROBE pid=${process.pid} at=${new Date().toISOString()}`,
    ...probe,
    "POLLS",
    ...polls,
    "NETWORK (node side, ms after the recorder)",
    ...net,
  ].join("\n");
  console.log(dump);
  const outDir = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (outDir) {
    mkdirSync(`${outDir}/focusprobe`, { recursive: true });
    writeFileSync(`${outDir}/focusprobe/probe-${process.pid}-${Date.now()}.txt`, dump);
  }
  await expectCopiedLink(page, drawerLink, AWAY);
});
});

// SLOW(>=2s): create an earlier spec and a real quoted comment, then visit all three surfaces.
test("k-link-copy: y on a focused link copies its address on the Conversation tab, in a past version and in the margin's sheet", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/agents");
  const seed = await seedLinkCopy(new URL(page.url()).origin);
  await page.goto(`/issues/${seed.hostKey}/conversation`);
  const turn = page.locator(`[data-turn="comment:${seed.commentId}"]`);
  const link = turn.getByRole("link", { exact: true, name: "a page elsewhere" });
  await link.focus();
  await expectCopiedLink(page, link, AWAY);

  await page.goto(`/issues/${seed.hostKey}/artifact/spec?v=1`);
  const version = page.getByRole("region", { name: "Document version 1" });
  const pastLinks = [
    [version.getByRole("link", { exact: true, name: "a page elsewhere" }), AWAY],
    [version.getByRole("link", { exact: true, name: "the other issue" }), seed.reference],
    [
      version.locator("a.dispatch-reference").and(version.getByRole("link", { name: /Ledger handover/ })),
      seed.reference,
    ],
    [version.getByRole("link", { exact: true, name: "the other issue's page" }), seed.reference],
  ] as const;
  for (const [pastLink] of pastLinks) await expect(pastLink).toBeVisible();
  for (const [index, [pastLink, address]] of pastLinks.entries()) {
    await tabTo(page, pastLink, `link ${index + 1} in the past version of the spec`, 96);
    await expectCopiedLink(page, pastLink, address);
  }

  await page.setViewportSize({ width: 1024, height: 768 });
  await page.goto(`/issues/${seed.hostKey}/spec`);
  await page.getByRole("button", { name: /Open review panel/ }).click();
  const sheet = page.getByTestId("margin-sheet");
  await expect(sheet).toHaveAttribute("data-expanded", "true");
  const sheetLink = sheet
    .locator(`[data-margin-item="${seed.commentId}"]`)
    .getByRole("link", { exact: true, name: "a page elsewhere" });
  await sheetLink.focus();
  await expectCopiedLink(page, sheetLink, AWAY);
});

async function expectDocumentControlsReachable(page: Page): Promise<void> {
  const groupSelector = '[role="tablist"], [role="radiogroup"]';
  const memberSelector = '[role="tab"], [role="radio"], input[type="radio"]';
  const controls = page.locator(
    'a[href], button, input, select, textarea, [role="button"], [role="radio"], [role="tab"], [role="checkbox"], [role="combobox"]'
  );
  const shown = await controls.evaluateAll((elements, selector) => {
    const groups = Array.from(document.querySelectorAll(selector));
    return elements.flatMap((element, index) => {
      const box = element.getBoundingClientRect();
      if (
        box.width === 0 ||
        box.height === 0 ||
        box.bottom <= 0 ||
        box.top >= window.innerHeight ||
        box.right <= 0 ||
        box.left >= window.innerWidth ||
        getComputedStyle(element).visibility !== "visible" ||
        element.matches(":disabled") ||
        element.closest("[inert]") !== null ||
        (element.matches("a") && element.closest('[contenteditable="true"]') !== null)
      ) {
        return [];
      }
      const roving = element.matches('[role="tab"], [role="radio"], input[type="radio"]');
      const group = roving ? element.closest(selector) : null;
      return [{ group: group === null ? -1 : groups.indexOf(group), index }];
    });
  }, groupSelector);
  expect(shown.length).toBeGreaterThan(0);
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  const stops = await walkTabStops(page, { bound: shown.length * 2 + 32 });
  expect(stops.length).toBeGreaterThan(0);
  const groups = page.locator(groupSelector);
  const visitedGroups = new Set<number>();
  const sequentialStops = (members: Locator) =>
    members.evaluateAll((elements) =>
      elements.flatMap((element, index) =>
        element instanceof HTMLElement && element.tabIndex === 0 ? [index] : []
      )
    );
  const rovingGroups = new Set<number>();
  for (const { group, index } of shown) {
    if (group < 0) {
      await tabStopFor(stops, controls.nth(index), `visible document control ${index + 1}`);
    } else if (!visitedGroups.has(group)) {
      const members = groups.nth(group).locator(memberSelector);
      const initial = await sequentialStops(members);
      expect(initial.length, `sequential Tab stops in group ${group + 1}`).toBeGreaterThan(0);
      if (initial.length < (await members.count())) {
        expect(initial, `roving Tab stop in group ${group + 1}`).toHaveLength(1);
        rovingGroups.add(group);
      }
      for (const member of initial) {
        await tabStopFor(stops, members.nth(member), `member ${member + 1} of group ${group + 1}`);
      }
      visitedGroups.add(group);
    }
  }
  for (const index of [...rovingGroups].reverse()) {
    const members = groups.nth(index).locator(memberSelector);
    const [first] = await sequentialStops(members);
    if (first === undefined) throw new Error(`Roving group ${index + 1} lost its Tab stop`);
    await members.nth(first).focus();
    const count = await members.count();
    const reached = new Set<number>();
    for (let step = 0; step < count; step++) {
      const focused = await members.evaluateAll((elements) =>
        elements.findIndex((element) => element === document.activeElement)
      );
      expect(focused, `roving group ${index + 1} step ${step + 1}`).toBeGreaterThanOrEqual(0);
      reached.add(focused);
      if (step + 1 < count) await page.keyboard.press("ArrowRight");
    }
    expect(reached.size, `members reached in roving group ${index + 1}`).toBe(count);
  }
}

// SLOW(>=2s): seed an editable project document and an older spec and walk both by Tab.
test("k-keyboard-reach: on a project document page and on a past version of a spec, Tab reaches every control, the title drawn for a bare key included", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/agents");
  const seed = await seedLinkCopy(new URL(page.url()).origin);
  const document = await createProjectDocument("CORE", {
    content: `# Replay runbook\n\nRead [a page elsewhere](${AWAY}) and review ${seed.reference.slice("dispatch://".length)}.\n`,
    name: "replay-runbook.md",
  });
  await page.goto(`/projects/CORE/documents/${document.artifact.slug}`);
  await expect(page.getByRole("textbox", { name: "Document editor" })).toBeVisible();
  await expectDocumentControlsReachable(page);
  await page.goto(`/issues/${seed.hostKey}/artifact/spec?v=1`);
  const version = page.getByRole("region", { name: "Document version 1" });
  await expect(version.getByRole("link", { name: /Ledger handover/ })).toBeVisible();
  await expectDocumentControlsReachable(page);
});
