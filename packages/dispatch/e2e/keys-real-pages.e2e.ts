/** @stack real Settings keeps a person's keys in this browser for every tab, and the project List
 *  and the Inbox draw the server's issues and open questions */

import { type CatalogueEntry, KEYMAP_CATALOGUE } from "../web/src/hooks/keymap-catalogue";
import { createIssue, createProject } from "./api";
import { inboxRow } from "./inbox-pane";
import { askIdOf, goToRow, openInbox, seedInbox } from "./keyboard-inbox";
import { expect, type Locator, type Page, test } from "./test";

const WIDE = { height: 900, width: 1440 };
const STORED_KEYS = "dispatch.shell.keymap:alice";
const UNKNOWN_ACTION = "synthetic.later-version-action";
const UNKNOWN_KEYS = ["Alt+Shift+Z"];
const FREE_KEYS = [
  "Alt+Shift+I",
  "Alt+Shift+U",
  "Alt+Shift+Y",
  "Alt+Shift+J",
  "Alt+Shift+O",
  "Alt+Shift+L",
];
const LIST_TITLE = "Synthetic ledger row";

function twoFreeKeys(): readonly [string, string] {
  const held = new Set(
    (Object.values(KEYMAP_CATALOGUE) as readonly CatalogueEntry[]).flatMap((entry) =>
      [...entry.keys, ...(entry.fixedKeys ?? [])].map((key) => key.toLowerCase())
    )
  );
  const [first, second] = FREE_KEYS.filter((key) => !held.has(key.toLowerCase()));
  if (first === undefined || second === undefined) {
    throw new Error("keys-stored: the catalogue holds all but one of the keys tried");
  }
  return [first, second];
}

async function shortcutsSection(page: Page): Promise<Locator> {
  await page.goto("/settings#keyboard-shortcuts");
  const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
  await expect(shortcuts, "Settings has a Keyboard shortcuts section").toBeVisible();
  await expect(shortcuts, "the address's #keyboard-shortcuts focuses the section").toBeFocused();
  return shortcuts;
}

async function actionRow(shortcuts: Locator, words: string, label: string): Promise<Locator> {
  await shortcuts.getByRole("searchbox", { name: "Filter actions" }).fill(words);
  const row = shortcuts.getByRole("listitem", { exact: true, name: label });
  await expect(row, `the filter "${words}" shows ${label}`).toBeVisible();
  return row;
}

async function pressOnPage(page: Page, keys: readonly string[]): Promise<void> {
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  for (const key of keys) await page.keyboard.press(key);
}

function storedKeys(page: Page): Promise<unknown> {
  return page.evaluate(
    (key) => JSON.parse(window.localStorage.getItem(key) ?? "null"),
    STORED_KEYS
  );
}

interface Refusal {
  readonly words: string;
  readonly label: string;
  readonly key: string;
  readonly spoken: string;
  readonly message: string;
}

async function refusedInSettings(page: Page, refusal: Refusal, step: string): Promise<void> {
  const shortcuts = await shortcutsSection(page);
  const row = await actionRow(shortcuts, refusal.words, refusal.label);
  await row.getByRole("button", { name: "Add key" }).click();
  await page.keyboard.press(refusal.key);
  await expect(
    row.getByRole("alert"),
    `${step}: Settings refuses ${refusal.spoken} for ${refusal.label}`
  ).toHaveText(`${refusal.message} Press another key.`);
  await page.keyboard.press("Escape");
  await expect(row.getByRole("alert")).toHaveCount(0);
  await expect(
    row.getByRole("button", { name: `Remove ${refusal.spoken}` }),
    `${step}: ${refusal.label} took no ${refusal.spoken}`
  ).toHaveCount(0);
}

async function watchFindKeys(page: Page): Promise<void> {
  await page.evaluate(() => {
    const seen: { key: string; prevented: boolean }[] = [];
    Reflect.set(window, "__keysSeen", seen);
    window.addEventListener("keydown", (event) => {
      if (event.ctrlKey && (event.key === "f" || event.key === "k")) {
        seen.push({ key: event.key, prevented: event.defaultPrevented });
      }
    });
  });
}

function seenKeys(page: Page): Promise<unknown> {
  return page.evaluate(() => [...(Reflect.get(window, "__keysSeen") as unknown[])]);
}

async function forgetKeys(page: Page): Promise<void> {
  await page.evaluate(() => {
    (Reflect.get(window, "__keysSeen") as unknown[]).length = 0;
  });
}

// SLOW(>=2s): two tabs loaded, two keys recorded in Settings after the recorder's one-second wait, and each key run in the other tab.
test("keys-stored: a key given in Settings runs at once in another tab, and a change of Search's key keeps the stored key of an action this version does not know", async ({
  context,
  page,
}) => {
  test.setTimeout(120_000);
  const [inboxKey, searchKey] = twoFreeKeys();
  const seeded = { [UNKNOWN_ACTION]: UNKNOWN_KEYS };
  await context.addInitScript(
    ({ key, stored }) => {
      try {
        if (window.localStorage.getItem(key) === null) window.localStorage.setItem(key, stored);
      } catch {}
    },
    { key: STORED_KEYS, stored: JSON.stringify(seeded) }
  );
  const other = await context.newPage();
  try {
    await page.setViewportSize(WIDE);
    await other.setViewportSize(WIDE);
    await other.goto("/agents");
    await expect(other.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();
    await other.evaluate(() => Reflect.set(window, "__keysTab", "never reloaded"));
    const unreloaded = async (step: string) =>
      expect(await other.evaluate(() => Reflect.get(window, "__keysTab")), step).toBe(
        "never reloaded"
      );

    const shortcuts = await shortcutsSection(page);
    expect(
      await storedKeys(page),
      "keys-stored: the stored keys hold the unknown action's key before any change"
    ).toEqual(seeded);

    const goToInbox = await actionRow(shortcuts, "Go to Inbox", "Go to Inbox");
    await goToInbox.getByRole("button", { name: "Add key" }).click();
    await page.keyboard.press(inboxKey);
    await expect(goToInbox.getByRole("button", { name: `Remove ${inboxKey}` })).toBeVisible();
    await expect.soft
      .poll(() => storedKeys(page), {
        message:
          "keys-stored: after Go to Inbox takes a key, the stored keys still hold the unknown action's key",
      })
      .toEqual({ ...seeded, "global.go-inbox": ["g i", inboxKey] });

    await pressOnPage(other, [inboxKey]);
    await expect(other, "keys-stored: the new key runs Go to Inbox in the other tab").toHaveURL(
      /\/$/
    );
    await unreloaded("keys-stored: the other tab took the new key without a reload");

    const search = await actionRow(shortcuts, "Search", "Search");
    await search.getByRole("button", { name: "Change /" }).click();
    await page.keyboard.press(searchKey);
    await expect(search.getByRole("button", { name: `Change ${searchKey}` })).toBeVisible();
    await expect(search.getByRole("button", { name: "Change /" })).toHaveCount(0);
    await expect.soft
      .poll(() => storedKeys(page), {
        message:
          "keys-stored: after Search's key changes, the stored keys still hold the unknown action's key",
      })
      .toEqual({
        ...seeded,
        "global.go-inbox": ["g i", inboxKey],
        "global.search-only": [searchKey],
      });

    const searchDialog = other.getByRole("dialog", { name: "Search" });
    await pressOnPage(other, [searchKey]);
    await expect(
      searchDialog,
      "keys-stored: Search's new key opens Search in the other tab"
    ).toBeVisible();
    await other.keyboard.press("Escape");
    await expect(searchDialog).toHaveCount(0);
    await pressOnPage(other, ["g", "a"]);
    await expect(other).toHaveURL(/\/agents$/);
    await pressOnPage(other, [inboxKey]);
    await expect(
      other,
      "keys-stored: after Search's change, Go to Inbox's key still runs in the other tab"
    ).toHaveURL(/\/$/);
    await unreloaded("keys-stored: the other tab took Search's new key without a reload");
  } finally {
    await other.close();
  }
});

// SLOW(>=2s): Settings loaded, a key refused after the recorder's one-second wait, and three presses read from the page.
test("keys-browser: Control+f in a Settings text input stays the browser's, Settings refuses it as the browser's own key, and after the refusal the input still leaves it to the browser", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize(WIDE);
  const shortcuts = await shortcutsSection(page);
  const filter = shortcuts.getByRole("searchbox", { name: "Filter actions" });
  const searchDialog = page.getByRole("dialog", { name: "Search" });
  await filter.click();
  await expect(filter).toBeFocused();
  await watchFindKeys(page);

  await page.keyboard.press("Control+k");
  await expect
    .poll(() => seenKeys(page), {
      message:
        "keys-browser: the probe sees a key the page takes: Control+k, Search and actions, is prevented in the filter",
    })
    .toEqual([{ key: "k", prevented: true }]);
  await expect(searchDialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(searchDialog).toHaveCount(0);

  await filter.click();
  await expect(filter).toBeFocused();
  await forgetKeys(page);
  await page.keyboard.press("Control+f");
  await expect
    .poll(() => seenKeys(page), {
      message: "keys-browser: before any change, Control+f in the filter is not prevented",
    })
    .toEqual([{ key: "f", prevented: false }]);

  const row = await actionRow(shortcuts, "Search and actions", "Search and actions");
  await row.getByRole("button", { name: "Add key" }).click();
  await page.keyboard.press("Control+f");
  await expect
    .soft(
      row.getByRole("alert"),
      "keys-browser: Settings refuses Control+f as the browser's own key"
    )
    .toHaveText("Ctrl+f is the browser's own key. Press another key.");
  await page.keyboard.press("Escape");
  await expect
    .soft(
      row.getByRole("button", { name: "Remove Ctrl+f" }),
      "keys-browser: Search and actions took no Control+f"
    )
    .toHaveCount(0);

  await filter.click();
  await expect(filter).toBeFocused();
  await forgetKeys(page);
  await page.keyboard.press("Control+f");
  await expect
    .poll(() => seenKeys(page), {
      message: "keys-browser: after the refusal, Control+f in the filter is still not prevented",
    })
    .toEqual([{ key: "f", prevented: false }]);
  await expect(searchDialog).toHaveCount(0);
});

async function openList(page: Page): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: new RegExp(LIST_TITLE) }).first()).toBeVisible();
  await page.locator("body").focus();
}

async function xStillMarks(page: Page, mark: Locator): Promise<void> {
  const board = page.getByRole("region", { exact: true, name: "Project board" });
  await openList(page);
  await expect(mark, "keys-list: the List opens with no issue marked").not.toBeChecked();
  await page.keyboard.press("j");
  await page.keyboard.press("x");
  await expect.soft(mark, "keys-list: back on the List, x marks the focused issue").toBeChecked();
  await expect(board, "keys-list: x leaves the List on the List").toHaveCount(0);
  await page.keyboard.press("v");
  await expect(
    board,
    "keys-list: the probe sees the Board: v, Toggle List / Board, switches to it"
  ).toBeVisible();
}

// SLOW(>=2s): an issue seeded, the List loaded twice, and a key refused in Settings after the recorder's one-second wait.
test("keys-list: x marks the focused issue on the project List, Settings refuses x for Toggle List / Board as the List's own key, and x then still marks and does not switch to the Board", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize(WIDE);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: LIST_TITLE });
  const mark = page.getByRole("checkbox", { name: `Select ${issue.key}` });

  await openList(page);
  await page.keyboard.press("j");
  await page.keyboard.press("x");
  await expect(mark, "keys-list: before any change, x marks the focused issue").toBeChecked();

  await refusedInSettings(
    page,
    {
      key: "x",
      label: "Toggle List / Board",
      message: "x is already the key of Select or deselect the focused issue.",
      spoken: "x",
      words: "Toggle List",
    },
    "keys-list"
  );
  await xStillMarks(page, mark);
});

async function jStillMovesOn(page: Page): Promise<void> {
  const rewrites: string[] = [];
  await page.route("**/api/v2/asks/*/rewrite", async (route) => {
    if (route.request().method() !== "PUT") {
      await route.fallback();
      return;
    }
    rewrites.push(new URL(route.request().url()).pathname);
    await route.abort();
  });
  await openInbox(page);
  const next = await askIdOf(page, 1);
  await goToRow(page, 0);
  await page.keyboard.press("j");
  await expect
    .soft(
      inboxRow(page, next),
      "keys-inbox: j on an open question's row moves the focus to the next row"
    )
    .toBeFocused();
  await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
  expect(rewrites, "keys-inbox: j on an open question's row asks for no rewrite").toEqual([]);
  await page.keyboard.press("r");
  await expect
    .poll(() => rewrites.length, {
      message: "keys-inbox: the probe sees a rewrite: r, Rewrite, asks for one",
    })
    .toBeGreaterThan(0);
}

// SLOW(>=2s): three open questions seeded, a key refused in Settings after the recorder's one-second wait, and the Inbox loaded.
test("keys-inbox: Settings refuses j for the ask card's Rewrite as the Inbox's Next row, and j on an open question's row moves to the next row and runs no Rewrite", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize(WIDE);
  await seedInbox();
  await refusedInSettings(
    page,
    {
      key: "j",
      label: "Rewrite",
      message: "j is already the key of Next row.",
      spoken: "j",
      words: "Rewrite",
    },
    "keys-inbox"
  );
  await jStillMovesOn(page);
});

async function storeKeys(
  page: Page,
  keys: Readonly<Record<string, readonly string[]>>
): Promise<void> {
  await page.addInitScript(
    ({ key, stored }) => {
      try {
        window.localStorage.setItem(key, stored);
      } catch {}
    },
    { key: STORED_KEYS, stored: JSON.stringify(keys) }
  );
}

test("keys-probe: with no key asked for, x on the List marks and v switches to the Board", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: LIST_TITLE });
  await xStillMarks(page, page.getByRole("checkbox", { name: `Select ${issue.key}` }));
});

test("keys-probe: with x stored for Toggle List / Board, the List's checks fail", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await storeKeys(page, { "project.toggle-view": ["v", "x"] });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: LIST_TITLE });
  await xStillMarks(page, page.getByRole("checkbox", { name: `Select ${issue.key}` }));
});

test("keys-probe: with no key asked for, j on the Inbox moves on and r asks for a rewrite", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await seedInbox();
  await jStillMovesOn(page);
});

test("keys-probe: with j stored for Rewrite, the Inbox's checks fail", async ({ page }) => {
  await page.setViewportSize(WIDE);
  await storeKeys(page, { "ask.rewrite": ["r", "j"] });
  await seedInbox();
  await jStillMovesOn(page);
});
