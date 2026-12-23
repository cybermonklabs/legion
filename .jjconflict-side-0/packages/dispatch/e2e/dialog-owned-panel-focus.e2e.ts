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

// The search bar's frame, held late as WebKit holds a busy page's, leaves the focus in its panel.
// SLOW(>=2s): a fresh database, a whole page load and the Inbox's first server read come before
// the keyboard flow, which takes about 0.5 s: 1.7 s in all in a build Job, 2.2 s on a CI shard.
test("the search bar's frame, run after a pick in its Filter panel, leaves the focus on the panel's last chip", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await page.goto("/");
  // The Inbox heading can draw before KeymapProvider binds window keydown in a passive effect.
  // This seed has no Inbox rows, so the key waits for the empty state the Inbox draws once read.
  await expect(page.getByText("Nothing needs you", { exact: true })).toBeVisible();
  const mod = await modKey(page);
  const palette = page.getByRole("dialog", { name: "Search" });
  const filters = page.getByRole("dialog", { name: "Filter" });
  const lastChip = filters.getByRole("button", { name: REMOVE_CHIP }).last();
  await page.locator("body").focus();
  await withAnimationFramesHeld(page, async (framesHeld) => {
    await page.keyboard.press(`${mod}+k`);
    await expect(palette, "Control+K opened no search bar").toBeVisible();
    // The bar's field takes the focus in the commit that opens the bar: it is the text field the
    // bar names (`initialFocusRef`), so the held frames leave the focus where the opening put it.
    await expect(
      palette.getByRole("combobox", { name: "Search" }),
      "the search bar's field did not take the focus as the bar opened"
    ).toBeFocused();
    await control(controlRow(palette), CONTROL.panelTrigger).focus();
    await page.keyboard.press("Enter");
    await expect(filters, "Enter on Filter opened no panel").toBeVisible();
    // A pick from the Project menu, then one from the Status menu, each takes its own control
    // away, and the panel hands the focus on: from Status past the Author box, which takes typed
    // text, to the last of the chips the panel lists at its top, the status just picked.
    for (const { menu, option, next, nextName } of [
      {
        menu: "Project",
        option: "CORE",
        next: filters.getByRole("button", { exact: true, name: "Status" }),
        nextName: "the Status menu",
      },
      { menu: "Status", option: "Todo", next: lastChip, nextName: "the panel's last chip" },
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
    // The panel is portalled to the body: the chip is on the page, outside the bar's element.
    expect(
      await palette.evaluate((bar) => {
        const focused = document.activeElement;
        return { connected: focused?.isConnected === true, insideBar: bar.contains(focused) };
      }),
      "the focused chip is off the page, or inside the search bar's element"
    ).toEqual({ connected: true, insideBar: false });
    expect(await framesHeld(), "the hold holds no frame the page asked for").toBeGreaterThan(0);
  });
  // The frames let go of run in the page's next frame, before the two this waits for.
  await nextFrames(page);
  expect(
    await holdsFocus(lastChip),
    `the search bar's frame took the focus from the Filter panel's last chip to ${await describeFocus(page)}`
  ).toBe(true);
});
