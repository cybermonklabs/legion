/** @stack real the search bar's Filter panel lists the projects the server holds, the Inbox draws
 *  its empty state once the server has answered for the reader's asks, and the other dialogs open
 *  over a project's issues, whose rows the server holds */
import { CONTROL } from "../web/src/components/control-names";
import { createIssue, createProject } from "./api";
import { control, controlRow } from "./filters";
import { describeFocus, holdsFocus } from "./focus";
import { nextFrames, withAnimationFramesHeld } from "./frames";
import { modKey } from "./keyboard-palette";
import { expect, test } from "./test";

test("the search bar's frame, run after a pick in its Filter panel, leaves the focus on the panel's next control", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await page.goto("/");
  await expect(page.getByText("Nothing is waiting on you", { exact: true })).toBeVisible();
  const mod = await modKey(page);
  const palette = page.getByRole("dialog", { name: "Search" });
  const filters = page.getByRole("dialog", { name: "Filter" });
  const authorMenu = filters.getByRole("button", { exact: true, name: "Author" });
  await page.locator("body").focus();
  await withAnimationFramesHeld(page, async (framesHeld) => {
    await page.keyboard.press(`${mod}+k`);
    await expect(palette, "Control+K opened no search bar").toBeVisible();
    await expect(
      palette.getByRole("combobox", { name: "Search" }),
      "the search bar's field did not take the focus as the bar opened"
    ).toBeFocused();
    await control(controlRow(palette), CONTROL.panelTrigger).focus();
    await page.keyboard.press("Enter");
    await expect(filters, "Enter on Filter opened no panel").toBeVisible();
    for (const { menu, option, next, nextName } of [
      {
        menu: "Project",
        option: "CORE",
        next: filters.getByRole("button", { exact: true, name: "Status" }),
        nextName: "the Status menu",
      },
      { menu: "Status", option: "Todo", next: authorMenu, nextName: "the Author menu" },
    ]) {
      const opener = filters.getByRole("button", { exact: true, name: menu });
      await opener.focus();
      await page.keyboard.press("Enter");
      const pick = page
        .getByRole("listbox", { name: `${menu} options` })
        .getByRole("option", { exact: true, name: option });
      await pick.focus();
      await page.keyboard.press("Enter");
      await expect(
        opener,
        `Enter on the ${menu} menu's ${option} left the ${menu} menu drawn`
      ).toHaveCount(0);
      await expect(
        next,
        `after Enter on the ${menu} menu's ${option} the focus is not on ${nextName}`
      ).toBeFocused();
    }
    expect(
      await palette.evaluate((bar) => {
        const focused = document.activeElement;
        return { connected: focused?.isConnected === true, insideBar: bar.contains(focused) };
      }),
      "the focused control is off the page, or inside the search bar's element"
    ).toEqual({ connected: true, insideBar: false });
    expect(await framesHeld(), "the hold holds no frame the page asked for").toBeGreaterThan(0);
  });
  await nextFrames(page);
  expect(
    await holdsFocus(authorMenu),
    `the search bar's frame took the focus from the Filter panel's next control to ${await describeFocus(page)}`
  ).toBe(true);
});

for (const { first, key, last, name } of [
  {
    first: ["combobox", "Search"],
    key: "/",
    last: ["button", "Filter"],
    name: "Search",
  },
  {
    first: ["button", /^Project/],
    key: "c",
    last: ["button", "Create"],
    name: "Create issue",
  },
  {
    first: ["searchbox", "Filter shortcuts"],
    key: "?",
    last: ["button", "Close"],
    name: "Keyboard shortcuts",
  },
] as const) {
  test(`after a press on the words of ${name} Tab goes to its first control and Shift+Tab to its last`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    await createIssue({ project: "CORE", title: "A row behind the dialog" });
    await page.goto("/projects/CORE/issues");
    await expect(page.getByText("A row behind the dialog", { exact: true }).first()).toBeVisible();
    await page.keyboard.press(key);
    const dialog = page.getByRole("dialog", { name, exact: true });
    const words =
      name === "Search"
        ? dialog.getByText("Type at least 2 characters", { exact: true })
        : dialog.getByRole("heading", { name, exact: true });
    const inHand = dialog.locator(":focus");
    await expect(inHand).toHaveCount(1);
    for (const [tab, [role, control]] of [
      ["Tab", first],
      ["Shift+Tab", last],
    ] as const) {
      await words.click({ position: { x: 3, y: 3 } });
      await expect(inHand).toHaveCount(0);
      await page.keyboard.press(tab);
      await expect
        .soft(
          dialog.getByRole(role, { exact: true, name: control }),
          `${tab} after a press on the dialog's words`
        )
        .toBeFocused();
    }
  });
}

test("on a narrow window the filter of the keyboard shortcuts has room for words", async ({
  page,
}) => {
  await page.goto("/");
  await expect(page.getByText("Nothing is waiting on you", { exact: true })).toBeVisible();
  await page.keyboard.press("?");
  const filter = page
    .getByRole("dialog", { name: "Keyboard shortcuts" })
    .getByRole("searchbox", { name: "Filter shortcuts" });
  await expect(filter).toBeFocused();
  for (const width of [320, 390]) {
    await page.setViewportSize({ height: 800, width });
    await expect
      .poll(async () => (await filter.boundingBox())?.width, `the filter's width at ${width} px`)
      .toBeGreaterThan(200);
  }
});

test("a search for one long word without a hit breaks it and does not widen Search", async ({
  page,
}) => {
  await page.setViewportSize({ height: 800, width: 390 });
  await page.goto("/");
  await expect(page.getByText("Nothing is waiting on you", { exact: true })).toBeVisible();
  await page.keyboard.press("/");
  const dialog = page.getByRole("dialog", { name: "Search" });
  await dialog
    .getByRole("combobox", { name: "Search" })
    .fill(`https://example.com/${"q".repeat(90)}`);
  await expect(dialog.getByText(/^No results for/)).toBeVisible();
  expect(await dialog.evaluate((box) => box.scrollWidth - box.clientWidth)).toBe(0);
});
