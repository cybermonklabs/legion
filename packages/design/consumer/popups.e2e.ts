import { expect, type Locator, type Page, test } from "@playwright/test";
import { openPage, SCHEMES, seriousAxeFindings } from "./rows";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "popups", heading: "Popups", width, scheme });

function button(page: Page | Locator, name: string) {
  return page.getByRole("button", { name, exact: true });
}

async function nextFrames(page: Page) {
  await page.evaluate(() => {
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    return frames.promise;
  });
}

async function activate(trigger: Locator) {
  await trigger.focus();
  await trigger.press("Enter");
}

async function expectNoSeriousAxeFindingOpen(
  page: Page,
  popups: readonly (readonly ["button" | "combobox", string, Locator])[]
) {
  for (const [role, name, openPopup] of popups) {
    const trigger = page.getByRole(role, { name, exact: true });
    if (name.startsWith("Search ")) await trigger.press("ArrowDown");
    else await activate(trigger);
    await expect(openPopup, name).toBeVisible();
    expect(await seriousAxeFindings(page), `${name} open`).toEqual([]);
    await page.keyboard.press("Escape");
    await expect(openPopup, name).toBeHidden();
  }
}

async function expectActiveOption(input: Locator, option: Locator) {
  await expect(option).toBeVisible();
  await expect(option).toHaveAttribute("id", /.+/);
  await expect(input).toHaveAttribute(
    "aria-activedescendant",
    (await option.getAttribute("id")) ?? ""
  );
  await expect(input).toBeFocused();
}

function zIndex(node: Locator) {
  return node.evaluate((element) => Number(getComputedStyle(element).zIndex));
}

async function expectTooltipLink(trigger: Locator, tooltip: Locator) {
  await expect(tooltip).toHaveAttribute("id", /.+/);
  await expect(trigger).toHaveAttribute(
    "aria-describedby",
    (await tooltip.getAttribute("id")) ?? ""
  );
}

for (const key of ["Space", "Enter"]) {
  test(`${key} held down on a menu item acts once and leaves the menu shut`, async ({ page }) => {
    await open(page, 1440);
    const trigger = button(page, "Actions");
    const menu = page.getByRole("menu", { name: "Actions" });
    await activate(trigger);
    await expect(menu.getByRole("menuitem", { name: "Assign" })).toBeFocused();
    await page.keyboard.down(key);
    await expect(page.getByLabel("Last action")).toHaveText("Assign");
    await expect(trigger).toBeFocused();
    await page.keyboard.down(key);
    await page.keyboard.down("Shift");
    await page.keyboard.down(key);
    await page.keyboard.up("Shift");
    await page.keyboard.down(key);
    await page.keyboard.up(key);
    await nextFrames(page);
    await expect(menu).toBeHidden();
    await page.keyboard.press(key);
    await expect(menu, "a new press opens it").toBeVisible();
  });
}

test("the row of a menu with the focus is the highlighted row after the rows change", async ({
  page,
}) => {
  await open(page, 1440);
  const menu = page.getByRole("menu", { name: "Rows" });
  const change = async (...rows: string[]) => {
    await page.evaluate(
      (detail) => window.dispatchEvent(new CustomEvent("menu-rows", { detail })),
      rows
    );
    await nextFrames(page);
  };
  const expectRow = async (name: string) => {
    await expect(menu.getByRole("menuitem", { exact: true, name })).toBeFocused();
    await expect(menu.locator("[data-highlighted]")).toHaveText([name]);
  };
  await activate(button(page, "Rows"));
  await expectRow("Read");
  await change("View", "Done", "Read", "Mute", "Last");
  await expectRow("Read");
  await page.keyboard.press("ArrowDown");
  await expectRow("Mute");
  await change("Mute", "Last");
  await expectRow("Mute");
  await page.keyboard.press("ArrowDown");
  await expectRow("Last");
  await change("View", "Last", "Done");
  await expectRow("Last");
  await page.keyboard.press("Home");
  await expectRow("View");
});

for (const width of [1440, 390]) {
  test.describe(`${width} px`, () => {
    test("menu keys", async ({ page }) => {
      await open(page, width);
      const trigger = button(page, "Actions");
      const menu = page.getByRole("menu", { name: "Actions" });
      const item = (name: string) => menu.getByRole("menuitem", { name, exact: true });
      await activate(trigger);
      await expect(menu).toBeVisible();
      await expect(item("Assign")).toBeFocused();
      for (const [key, name] of [
        ["ArrowDown", "Close issue"],
        ["ArrowUp", "Assign"],
        ["ArrowUp", "Snooze"],
        ["Home", "Assign"],
        ["End", "Snooze"],
        ["c", "Close issue"],
      ] as const) {
        await page.keyboard.press(key);
        await nextFrames(page);
        await expect(item(name), `${key} moves focus to ${name}`).toBeFocused();
      }
      await page.keyboard.press("Escape");
      await expect(menu).toBeHidden();
      await expect(trigger).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(menu).toBeVisible();
      await page.keyboard.press("Tab");
      await expect(menu, "Tab closes the menu").toBeHidden();
    });

    for (const key of ["Tab", "Shift+Tab"] as const) {
      test(`${key} leaves an opening menu`, async ({ page }) => {
        await page.clock.install();
        await open(page, width);
        const trigger = button(page, "Actions");
        const menu = page.getByRole("menu", { name: "Actions" });
        await activate(trigger);
        await expect(menu.getByRole("menuitem", { name: "Assign" })).toBeFocused();
        await page.keyboard.press("Escape");
        await expect(menu).toBeHidden();
        await expect(trigger).toBeFocused();

        const now = await page.evaluate(() => Date.now());
        await page.clock.pauseAt(now + 1000);
        try {
          await page.keyboard.press("Enter");
          await expect(menu).toBeVisible();
          await page.keyboard.press(key);
          const destination = key === "Tab" ? button(page, "Page target") : trigger;
          await expect(
            destination,
            `${key} leaves the menu in the expected direction`
          ).toBeFocused();
          await expect(trigger).toHaveAttribute("aria-expanded", "false");
        } finally {
          await page.clock.resume();
        }
        await expect(menu).toBeHidden();
      });
    }

    for (const surface of ["Menu", "Select", "Combobox", "AlertDialog"]) {
      test(`a letter in an open popup runs no page shortcut: ${surface}`, async ({ page }) => {
        await open(page, width);
        const presses = page.getByTestId("page-shortcuts");
        await button(page, "Page target").focus();
        await page.keyboard.press("j");
        await expect(presses, "the document listener hears j outside a popup").toHaveText("1");

        if (surface === "Menu") {
          await activate(button(page, "Actions"));
          await expect(page.getByRole("menuitem", { name: "Assign" })).toBeFocused();
        } else if (surface === "Select") {
          await activate(page.getByRole("combobox", { name: "Priority" }));
          await nextFrames(page);
          await expect(page.getByRole("option", { name: "Normal" })).toBeFocused();
        } else if (surface === "Combobox") {
          const input = page.getByRole("combobox", { name: "Search labels" });
          await input.press("ArrowDown");
          await expect(page.getByRole("listbox")).toBeVisible();
          await expect(input).toBeFocused();
        } else {
          await activate(button(page, "Remove project"));
          const alert = page.getByRole("alertdialog", { name: "Remove project?" });
          await nextFrames(page);
          await expect(button(alert, "Cancel")).toBeFocused();
        }
        await page.keyboard.press("j");
        await expect(presses, `${surface} leaked j to the document shortcut`).toHaveText("1");
        if (surface === "Combobox") {
          await expect(page.getByRole("combobox", { name: "Search labels" })).toHaveValue("j");
        }
        await page.keyboard.press("Escape");
        await button(page, "Page target").focus();
        await page.keyboard.press("j");
        await expect(presses, "the shortcut resumes after dismissal").toHaveText("2");
      });
    }

    test("a dialog holds focus and gives it back; an AlertDialog opens on Cancel", async ({
      page,
    }) => {
      await open(page, width);
      const trigger = button(page, "Open dialog");
      await activate(trigger);
      const dialog = page.getByRole("dialog", { name: "Preferences" });
      const details = button(dialog, "More details");
      const close = button(dialog, "Close preferences");
      await expect(dialog).toBeVisible();
      await nextFrames(page);
      await expect(details).toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await nextFrames(page);
      await expect(close, "backward Tab stays inside the modal").toBeFocused();
      await page.keyboard.press("Tab");
      await nextFrames(page);
      await expect(details, "forward Tab stays inside the modal").toBeFocused();
      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
      await expect(trigger).toBeFocused();

      const remove = button(page, "Remove project");
      await activate(remove);
      const alert = page.getByRole("alertdialog", { name: "Remove project?" });
      await expect(alert).toBeVisible();
      await nextFrames(page);
      await expect(button(alert, "Cancel"), "the irreversible act opens on Cancel").toBeFocused();
      await page.keyboard.press("Enter");
      await expect(alert).toBeHidden();
      await expect(remove).toBeFocused();
      await expect(page.getByTestId("project-state")).toHaveText("Project kept");
    });

    // If this test fails because it is brittle, delete it.
    test("a popover inside a dialog draws above it", async ({ page }) => {
      await open(page, width);
      const ordinaryTrigger = button(page, "Open popover");
      await activate(ordinaryTrigger);
      const ordinary = page.getByRole("dialog", { name: "Popover example" });
      await expect(ordinary).toBeVisible();
      expect(await zIndex(ordinary)).toBe(400);
      await page.keyboard.press("Escape");
      await expect(ordinary).toBeHidden();
      await expect(ordinaryTrigger).toBeFocused();

      await activate(button(page, "Open dialog"));
      const modal = page.getByRole("dialog", { name: "Preferences" });
      await activate(button(modal, "More details"));
      const popup = page.getByRole("dialog", { name: "Preference details" });
      await expect(popup).toBeVisible();
      expect(await zIndex(modal), "the modal layer").toBe(500);
      expect(await zIndex(popup), "the popup-in-modal layer").toBe(600);
      await expect
        .poll(
          () =>
            popup.evaluate((node) => {
              const dialog = document.querySelector('[aria-labelledby][aria-modal="true"]');
              if (dialog === null) return "modal not found";
              const a = node.getBoundingClientRect();
              const b = dialog.getBoundingClientRect();
              const left = Math.max(a.left, b.left);
              const right = Math.min(a.right, b.right);
              const top = Math.max(a.top, b.top);
              const bottom = Math.min(a.bottom, b.bottom);
              if (right <= left || bottom <= top) return "no overlap";
              const topmost = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
              return node.contains(topmost) ? "popover" : "covered";
            }),
          { message: "the popover owns the overlap with the modal" }
        )
        .toBe("popover");
      await page.keyboard.press("Escape");
      await expect(popup).toBeHidden();
      await expect(modal).toBeVisible();
      await expect(button(modal, "More details")).toBeFocused();
    });

    // If this test fails because it is brittle, delete it.
    test("a tooltip inside a dialog draws above it", async ({ page }) => {
      await open(page, width);

      await test.step("the ordinary tooltip keeps its layer and portal", async () => {
        const trigger = button(page, "Project help");
        const outside = page.getByRole("tooltip", {
          name: "Preferences apply to this project",
          exact: true,
        });
        await button(page, "Page target").focus();
        await page.keyboard.press("Tab");
        await expect(trigger).toBeFocused();
        await expect(outside).toBeVisible();
        expect(await zIndex(outside.locator("..")), "the ordinary tooltip Positioner layer").toBe(
          400
        );
        expect(
          await outside.evaluate(
            (node) => node.closest("[data-base-ui-portal]")?.parentElement === document.body
          ),
          "the ordinary tooltip portal is attached to the body"
        ).toBe(true);
        await expectTooltipLink(trigger, outside);
        await page.keyboard.press("Tab");
        await expect(trigger).not.toHaveAttribute("aria-describedby");
        await nextFrames(page);
        await expect(outside).toBeHidden();
      });

      await activate(button(page, "Open dialog"));
      await nextFrames(page);
      const modal = page.getByRole("dialog", { name: "Preferences" });
      await expect(button(modal, "More details")).toBeFocused();
      await page.keyboard.press("Tab");
      const trigger = button(modal, "Label help");
      await expect(trigger).toBeFocused();
      const tooltip = page.getByRole("tooltip", {
        name: "Refresh shows the latest project labels",
        exact: true,
      });
      await expect(tooltip).toBeVisible();

      await expect
        .poll(
          () =>
            page.evaluate(() => {
              const tooltip = document.querySelector('[role="tooltip"][data-open]');
              const modal = document.querySelector('[aria-labelledby][aria-modal="true"]');
              if (tooltip === null) return "UNKNOWN: open tooltip missing";
              if (modal === null) return "UNKNOWN: modal missing";
              const a = tooltip.getBoundingClientRect();
              const b = modal.getBoundingClientRect();
              const left = Math.max(a.left, b.left);
              const right = Math.min(a.right, b.right);
              const top = Math.max(a.top, b.top);
              const bottom = Math.min(a.bottom, b.bottom);
              if (right - left < 2 || bottom - top < 2) return "UNKNOWN: no overlap";
              const hits = document.elementsFromPoint((left + right) / 2, (top + bottom) / 2);
              const modalHit = hits.findIndex((node) => modal.contains(node));
              const tooltipHit = hits.findIndex((node) => tooltip.contains(node));
              if (modalHit === -1) return "UNKNOWN: modal not under the probe";
              if (tooltipHit === -1) return "UNKNOWN: tooltip not hit-testable";
              return tooltipHit < modalHit ? "tooltip" : "covered";
            }),
          { message: "the tooltip owns the overlap with the modal" }
        )
        .toBe("tooltip");

      expect(await zIndex(tooltip.locator("..")), "the in-modal tooltip Positioner layer").toBe(
        600
      );
      expect(
        await tooltip.evaluate((node) => {
          const modalPortal =
            document
              .querySelector('[aria-labelledby][aria-modal="true"]')
              ?.closest("[data-base-ui-portal]") ?? null;
          const tooltipPortal = node.closest("[data-base-ui-portal]");
          return modalPortal !== null && tooltipPortal?.parentElement === modalPortal;
        }),
        "the tooltip portal is a child of the modal portal, outside the modal popup"
      ).toBe(true);
      await expectTooltipLink(trigger, tooltip);
    });

    test("the multiple combobox picks, removes and keeps the active option through a result change", async ({
      page,
    }) => {
      await open(page, width);
      const input = page.getByRole("combobox", { name: "Search labels" });
      const option = (name: string) => page.getByRole("option", { name, exact: true });
      await input.fill("lime");
      await expect(option("Lime")).toBeVisible();
      await input.press("ArrowDown");
      await input.press("Enter");
      const remove = button(page, "Remove Lime");
      await expect(remove).toBeVisible();
      await remove.click();
      await expect(remove).toBeHidden();

      await input.fill("re");
      await expect(option("Red")).toBeVisible();
      await input.press("ArrowDown");
      await expectActiveOption(input, option("Red"));
      await input.press("ArrowDown");
      await expectActiveOption(input, option("Green"));
      await button(page, "Refresh results").click();
      await expect(option("Brick red")).toBeVisible();
      await expect(page.getByRole("option").first()).toHaveText("Green");
      await expect(input).toHaveValue("re");
      await expectActiveOption(input, option("Green"));
      await input.press("Enter");
      await expect(button(page, "Remove Green")).toBeVisible();
      await expect(button(page, "Remove Red")).toBeHidden();
    });

    test("Select matches the first typed key; an arrow moves the focus between tabs, a press selects, and tabs link to the caller's panel ids", async ({
      page,
    }) => {
      await open(page, width);
      const select = page.getByRole("combobox", { name: "Priority" });
      await select.press("u");
      await expect(select).toHaveText("Urgent");
      const overview = page.getByRole("tab", { name: "Overview" });
      const notes = page.getByRole("tab", { name: "Notes" });
      await expect(overview).toHaveAttribute("aria-controls", "example-overview");
      await expect(page.getByRole("tabpanel", { name: "Overview" })).toHaveAttribute(
        "id",
        "example-overview"
      );
      await overview.press("ArrowRight");
      await expect(notes).toBeFocused();
      await expect(notes).toHaveAttribute("aria-selected", "false");
      await expect(overview).toHaveAttribute("aria-selected", "true");
      await notes.press("Enter");
      await expect(notes).toHaveAttribute("aria-selected", "true");
      await expect(notes).toHaveAttribute("aria-controls", "example-notes");
      await expect(page.getByRole("tabpanel", { name: "Notes" })).toHaveAttribute(
        "id",
        "example-notes"
      );
      await overview.evaluate((tab) => {
        tab.addEventListener("click", () => {
          tab.setAttribute("data-presses", `${tab.getAttribute("data-presses") ?? ""}|`);
        });
      });
      await notes.press("ArrowLeft");
      await expect(overview).toBeFocused();
      await page.keyboard.down("Space");
      await expect(overview, "Space selects as it goes down").toHaveAttribute(
        "aria-selected",
        "true"
      );
      await page.keyboard.down("Space");
      await page.keyboard.up("Space");
      await expect(overview, "a held Space is one press").toHaveAttribute("data-presses", "|");

      const stays = async (refused: string) => {
        for (const [how, press] of [
          ["a press", () => notes.click({ force: true })],
          ["Enter", () => notes.press("Enter")],
          ["Space", () => notes.press("Space")],
        ] as const) {
          await overview.click();
          await press();
          await expect
            .soft(overview, `${how} on a tab ${refused}`)
            .toHaveAttribute("aria-selected", "true");
        }
      };
      await notes.evaluate((button) => button.setAttribute("aria-disabled", "true"));
      await stays("with aria-disabled");
      await notes.evaluate((button) => {
        button.removeAttribute("aria-disabled");
        button.addEventListener("click", (event) => event.preventDefault());
      });
      await stays("whose press is prevented");
    });

    test("an open typeable combobox leaves outside controls exposed and tabbable", async ({
      page,
    }) => {
      await open(page, width);
      const labels = page.getByRole("combobox", { name: "Search labels" });
      const list = page.getByRole("listbox", { name: "Labels" });
      const priority = page.getByRole("combobox", { name: "Priority" });
      await expect(priority).toBeVisible();
      await labels.press("ArrowDown");
      await expect(list).toBeVisible();
      await expect(labels).toBeFocused();
      expect(
        await page
          .locator('[aria-label="Priority"]')
          .evaluate((node) => node.closest('[aria-hidden="true"]') === null),
        "Priority has no aria-hidden ancestor while Search labels is open"
      ).toBe(true);
      await expect(priority).toBeVisible();
      await page.keyboard.press("Shift+Tab");
      await expect(priority).toBeFocused();
      await expect(list).toBeHidden();
    });

    test("the single combobox fills its input and closes after a choice", async ({ page }) => {
      await open(page, width);
      const single = page.getByRole("combobox", { name: "Search assignee" });
      await single.press("ArrowDown");
      const list = page.getByRole("listbox", { name: "Assignees" });
      await expect(list).toBeVisible();
      await list.getByRole("option", { name: "Jo" }).click();
      await expect(single).toHaveValue("Jo");
      await expect(list).toBeHidden();
      await expect(single).toBeFocused();
    });

    for (const scheme of SCHEMES) {
      test(`no serious or critical axe finding in ${scheme}: closed, menu and listboxes`, async ({
        page,
      }) => {
        await open(page, width, scheme);
        expect(await seriousAxeFindings(page), "closed popups").toEqual([]);
        await expectNoSeriousAxeFindingOpen(page, [
          ["button", "Actions", page.getByRole("menu", { name: "Actions" })],
          ["combobox", "Priority", page.getByRole("listbox")],
          ["combobox", "Search labels", page.getByRole("listbox")],
          ["combobox", "Search assignee", page.getByRole("listbox")],
        ]);
        expect(await seriousAxeFindings(page), "after the listboxes").toEqual([]);
      });

      test(`no serious or critical axe finding in ${scheme}: popover and dialogs`, async ({
        page,
      }) => {
        await open(page, width, scheme);
        await expectNoSeriousAxeFindingOpen(page, [
          ["button", "Open popover", page.getByRole("dialog", { name: "Popover example" })],
          ["button", "Open dialog", page.getByRole("dialog", { name: "Preferences" })],
          ["button", "Remove project", page.getByRole("alertdialog", { name: "Remove project?" })],
        ]);
      });
    }
  });
}

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [1440, 1024, 390]) {
    test(`at ${width} px each row of a Menu, a Select and a Combobox is 44 px high`, async ({
      page,
    }) => {
      await open(page, width);
      const heights = (rows: Locator) =>
        rows.evaluateAll((all) =>
          all.map((row) => (row instanceof HTMLElement ? row.offsetHeight : 0))
        );
      const expectTall = async (rows: Locator, surface: string) => {
        await expect(rows.first(), surface).toBeVisible();
        const read = await heights(rows);
        expect(read, surface).toEqual(read.map(() => 44));
        await page.keyboard.press("Escape");
        await expect(rows, surface).toHaveCount(0);
      };
      await activate(button(page, "Actions"));
      await expectTall(page.getByRole("menuitem"), "Menu");
      await activate(page.getByRole("combobox", { name: "Priority" }));
      await expectTall(page.getByRole("option"), "Select");
      await page.getByRole("combobox", { name: "Search labels" }).press("ArrowDown");
      await expectTall(page.getByRole("option"), "Combobox");
    });
  }

  test("a menu row whose words take several lines keeps its height in a low window", async ({
    page,
  }) => {
    await open(page, 390);
    await activate(button(page, "Actions"));
    const menu = page.getByRole("menu", { name: "Actions" });
    const row = menu.getByRole("menuitem").first();
    await row.evaluate((entry) => {
      entry.textContent = "Assign this issue ".repeat(12);
    });
    const height = () => row.evaluate((entry) => entry.getBoundingClientRect().height);
    const whole = await height();
    expect(whole, "the words fit in one row of 44 px").toBeGreaterThan(44);
    await page.setViewportSize({ height: 140, width: 390 });
    await expect
      .poll(() => menu.evaluate((list) => list.scrollHeight > list.clientHeight), {
        message: "the menu does not scroll",
      })
      .toBe(true);
    expect(await height(), "the row lost height to the low window").toBe(whole);
  });
});

for (const [pointer, hasTouch] of [
  ["mouse", false],
  ["touch screen", true],
] as const) {
  test.describe(`the closed box of a list beside a ${pointer}`, () => {
    test.use({ hasTouch });

    for (const [width, height] of [
      [1440, 28],
      [390, 36],
    ] as const) {
      test(`at ${width} px is ${height} px high for a Select and a PickerTrigger, and a long value ends before the arrow`, async ({
        page,
      }) => {
        await open(page, width);
        const value = "Version 2 - the plan after the second review";
        const plan = button(page, `Plan: ${value}`);
        const boxes = { plan, priority: page.getByRole("combobox", { name: "Priority" }) };
        const look = (trigger: Locator) =>
          trigger.evaluate((box) => {
            const { backgroundColor, borderColor, borderRadius, fontSize, paddingLeft } =
              getComputedStyle(box);
            return {
              backgroundColor,
              borderColor,
              borderRadius,
              fontSize,
              height: box.getBoundingClientRect().height,
              paddingLeft,
            };
          });
        const drawn = await look(boxes.plan);
        expect(drawn.height).toBe(height);
        expect(await look(boxes.priority), "the Select's box").toEqual(drawn);
        for (const [name, trigger] of Object.entries(boxes)) {
          await trigger.scrollIntoViewIfNeeded();
          const pressedAbove = await trigger.evaluate((box) => {
            const { left, top, width, height } = box.getBoundingClientRect();
            const hit = document.elementFromPoint(left + width / 2, top + height / 2 - 21);
            return box.contains(hit);
          });
          expect(pressedAbove, `${name}: a press 21 px above its middle`).toBe(hasTouch);
        }
        const cut = await plan.getByTitle(value).evaluate((words) => ({
          arrow: words.nextElementSibling?.getBoundingClientRect().left ?? 0,
          cut: words.scrollWidth > words.clientWidth,
          end: words.getBoundingClientRect().right,
        }));
        expect(cut.cut, "the value fits, so nothing is measured").toBe(true);
        expect(cut.end).toBeLessThanOrEqual(cut.arrow);

        const head = button(page, "Snooze");
        await head.scrollIntoViewIfNeeded();
        const press = await head.evaluate((box) => {
          const { height, left, top, width } = box.getBoundingClientRect();
          const middle = { x: left + width / 2, y: top + height / 2 };
          return {
            height,
            takes: [-21, 21].map((by) =>
              box.contains(document.elementFromPoint(middle.x, middle.y + by))
            ),
          };
        });
        expect(press, "the trigger in a card's head, and a press 21 px from its middle").toEqual({
          height: hasTouch ? 36 : 28,
          takes: [hasTouch, hasTouch],
        });
      });
    }
  });
}
