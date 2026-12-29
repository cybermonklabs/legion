/** @stack real the search bar's Filter panel lists the projects the server holds, and the Inbox
 *  draws its empty state once the server has answered for the reader's asks */
import { CONTROL } from "../web/src/components/control-names";
import { createProject } from "./api";
import { control, controlRow } from "./filters";
import { describeFocus, holdsFocus } from "./focus";
import { nextFrames, withAnimationFramesHeld } from "./frames";
import { modKey } from "./keyboard-palette";
import { REMOVE_CHIP } from "./table-controls";
import { expect, test } from "./test";

// SLOW(>=2s): a fresh database, a whole page load and the Inbox's first server read come before
test("the search bar's frame, run after a pick in its Filter panel, leaves the focus on the panel's last chip", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await page.goto("/");
  await expect(page.getByText("Nothing needs you", { exact: true })).toBeVisible();
  const mod = await modKey(page);
  const palette = page.getByRole("dialog", { name: "Search" });
  const filters = page.getByRole("dialog", { name: "Filter" });
  const lastChip = filters.getByRole("button", { name: REMOVE_CHIP }).last();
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
      {
        menu: "Status",
        option: "Todo",
        next: filters.getByRole("button", { exact: true, name: "Author" }),
        nextName: "the Author menu",
      },
      { menu: "Author", option: "alice", next: lastChip, nextName: "the panel's last chip" },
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
      "the focused chip is off the page, or inside the search bar's element"
    ).toEqual({ connected: true, insideBar: false });
    expect(await framesHeld(), "the hold holds no frame the page asked for").toBeGreaterThan(0);
  });
  await nextFrames(page);
  expect(
    await holdsFocus(lastChip),
    `the search bar's frame took the focus from the Filter panel's last chip to ${await describeFocus(page)}`
  ).toBe(true);
});
