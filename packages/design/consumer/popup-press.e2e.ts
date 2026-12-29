import { expect, type Locator, type Page, test } from "@playwright/test";
import { openPage } from "./rows";

type Press = "mouse" | "touch";

const notes = (page: Page) =>
  page.getByRole("textbox", { name: "Notes", exact: true, includeHidden: true });

const POPUPS = {
  Menu: {
    trigger: (page: Page) => page.getByRole("button", { name: "Actions", exact: true }),
    popup: (page: Page) => page.getByRole("menu", { name: "Actions" }),
  },
  Popover: {
    trigger: (page: Page) => page.getByRole("button", { name: "Open popover", exact: true }),
    popup: (page: Page) => page.getByRole("dialog", { name: "Popover example" }),
  },
  Combobox: {
    trigger: (page: Page) => page.getByRole("combobox", { name: "Search assignee" }),
    popup: (page: Page) => page.getByRole("listbox", { name: "Assignees" }),
  },
  Select: {
    trigger: (page: Page) => page.getByRole("combobox", { name: "Priority" }),
    popup: (page: Page) => page.getByRole("listbox"),
  },
  Dialog: {
    trigger: (page: Page) => page.getByRole("button", { name: "Open dialog", exact: true }),
    popup: (page: Page) => page.getByRole("dialog", { name: "Preferences" }),
  },
} as const;

async function where(target: Locator) {
  const box = await target.boundingBox();
  if (box === null) throw new Error("the press target has no box");
  return { x: box.x + Math.min(box.width / 2, 24), y: box.y + box.height / 2 };
}

async function press(page: Page, how: Press, { x, y }: { x: number; y: number }) {
  if (how === "mouse") await page.mouse.click(x, y);
  else await page.touchscreen.tap(x, y);
}

async function load(page: Page, how: Press, width = how === "mouse" ? 1440 : 390) {
  await openPage(page, {
    hash: "popup-press",
    heading: "Popup presses",
    height: 1200,
    scheme: "light",
    width,
  });
}

async function show(page: Page, how: Press, name: keyof typeof POPUPS) {
  const { trigger, popup } = POPUPS[name];
  await press(page, how, await where(trigger(page)));
  await expect(popup(page)).toBeVisible();
  return { trigger: trigger(page), popup: popup(page) };
}

async function nextFrames(page: Page) {
  await page.evaluate(() => {
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    return frames.promise;
  });
}

async function closedBy(page: Page, how: Press, popup: Locator, at: { x: number; y: number }) {
  await press(page, how, at);
  await expect(popup).toBeHidden();
  await nextFrames(page);
}

for (const how of ["mouse", "touch"] as const) {
  test.describe(`${how} press`, () => {
    test.use({ hasTouch: how === "touch" });

    for (const name of ["Menu", "Popover", "Combobox"] as const) {
      test(`a press on a text box beside an open ${name} leaves the focus there for the next letter`, async ({
        page,
      }) => {
        await load(page, how);
        const at = await where(notes(page));
        const { popup } = await show(page, how, name);
        await closedBy(page, how, popup, at);
        await expect(notes(page)).toBeFocused();
        await page.keyboard.type("q");
        await expect(notes(page), "the letter typed after the press").toHaveValue("q");
      });

      test(`a press on a button beside an open ${name} leaves the focus on that button`, async ({
        page,
      }) => {
        await load(page, how);
        const target = page.getByRole("button", { name: "Page target", exact: true });
        const at = await where(target);
        const { popup } = await show(page, how, name);
        await closedBy(page, how, popup, at);
        await expect(target).toBeFocused();
      });

      test(`a press on plain words beside an open ${name} gives the focus back to its trigger`, async ({
        page,
      }) => {
        await load(page, how);
        const at = await where(page.getByText("Plain words beside the popups."));
        const { trigger, popup } = await show(page, how, name);
        await closedBy(page, how, popup, at);
        await expect(trigger).toBeFocused();
      });
    }

    test("a modal Select takes a press beside it and gives the focus back to its trigger", async ({
      page,
    }) => {
      await load(page, how);
      const at = await where(notes(page));
      const { trigger, popup } = await show(page, how, "Select");
      await closedBy(page, how, popup, at);
      await expect(trigger).toBeFocused();
      await page.keyboard.type("q");
      await expect(notes(page), "the press did not reach the text box").toHaveValue("");
    });

    test("a modal Dialog keeps a press beside it from the text box under its backdrop", async ({
      page,
    }) => {
      await load(page, how, 1440);
      const at = await where(notes(page));
      const { popup } = await show(page, how, "Dialog");
      expect(
        await popup.evaluate(
          (dialog, { x, y }) => dialog.contains(document.elementFromPoint(x, y)),
          at
        ),
        "the press lands beside the dialog"
      ).toBe(false);
      await press(page, how, at);
      await nextFrames(page);
      await page.keyboard.type("q");
      await expect(notes(page), "the press did not reach the text box").toHaveValue("");
    });

    test("a Menu choice gives the focus back to the trigger", async ({ page }) => {
      await load(page, how);
      const { trigger, popup } = await show(page, how, "Menu");
      await closedBy(page, how, popup, await where(page.getByRole("menuitem", { name: "Assign" })));
      await expect(trigger).toBeFocused();
    });

    test("a press back on the text box that kept the focus under a keepSelection Menu leaves the focus there", async ({
      page,
    }) => {
      await load(page, how);
      const at = await where(notes(page));
      await press(page, how, at);
      await expect(notes(page)).toBeFocused();
      const trigger = page.getByRole("button", { name: "Format", exact: true });
      const popup = page.getByRole("menu", { name: "Format" });
      await press(page, how, await where(trigger));
      await expect(popup).toBeVisible();
      await closedBy(page, how, popup, at);
      await expect(notes(page)).toBeFocused();
      await page.keyboard.type("q");
      await expect(notes(page), "the letter typed after the press").toHaveValue("q");
    });
  });
}

for (const [name, key, next, after] of [
  ["Menu", "Tab", "Popover", "closes"],
  ["Menu", "Shift+Tab", "Menu", "closes"],
  ["Popover", "Tab", "Select", "closes"],
  ["Popover", "Shift+Tab", "Popover", "stays open"],
] as const) {
  test(`${key} from an open ${name} passes Base UI's focus guards to the ${next} trigger, and the ${name} ${after}`, async ({
    page,
  }) => {
    await load(page, "mouse");
    const trigger = POPUPS[name].trigger(page);
    await trigger.focus();
    await trigger.press("Enter");
    const popup = POPUPS[name].popup(page);
    await expect(popup).toBeVisible();
    await expect(trigger).not.toBeFocused();
    await page.keyboard.press(key);
    await expect(POPUPS[next].trigger(page)).toBeFocused();
    await nextFrames(page);
    if (after === "closes") await expect(popup).toBeHidden();
    else await expect(popup).toBeVisible();
    await expect(POPUPS[next].trigger(page)).toBeFocused();
  });
}

test("a popover that Tab leaves to its trigger closes at either end with the focus on the trigger, and the next Tab goes on from there", async ({
  page,
}) => {
  await load(page, "mouse");
  const trigger = page.getByRole("button", { name: "Open filters", exact: true });
  const popup = page.getByRole("dialog", { name: "Filters" });
  const first = popup.getByRole("button", { name: "Project" });
  for (const keys of [["Tab", "Tab"], ["Shift+Tab"]]) {
    await trigger.focus();
    await trigger.press("Enter");
    await expect(first).toBeFocused();
    for (const key of keys) await page.keyboard.press(key);
    await expect(trigger, keys.join(", ")).toBeFocused();
    await expect(popup, keys.join(", ")).toHaveCount(0);
    await nextFrames(page);
    await expect(trigger, keys.join(", ")).toBeFocused();
  }
  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: "After the filters" })).toBeFocused();
});
