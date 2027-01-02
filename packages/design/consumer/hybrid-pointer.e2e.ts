import { expect, type Page, test } from "@playwright/test";
import { tapListbox } from "./listbox-taps";
import { measureOwnLookTargets, measureTargets, openControls, openPage, pointers } from "./rows";

test.skip(
  ({ browserName }) => browserName !== "chromium",
  "only Chromium can report a fine primary pointer beside a coarse one"
);
test.use({
  launchOptions: {
    args: [
      "--blink-settings=primaryPointerType=4,availablePointerTypes=6,primaryHoverType=2,availableHoverTypes=3",
    ],
  },
});

async function expectMouseBesideTouch(page: Page) {
  const media = await pointers(page);
  expect(media.fine, "UNKNOWN: (pointer: fine) does not match").toBe(true);
  expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
}

test.describe("native touch input with a mouse", () => {
  test("the 28 px listbox retains its native caret and independent 44 px targets", async ({
    page,
  }) => {
    await tapListbox(page, 1024, true);
  });
});

test("fine pointer with touch keeps 28 px faces and 44 px targets", async ({ page }) => {
  await openControls(page, 1440);
  await expectMouseBesideTouch(page);
  await measureTargets(page);
  await measureOwnLookTargets(page);
});

test("fine pointer with touch keeps narrow reading actions' 44 px targets separate", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await page.goto("/?place=reading&issue=none&unmarked#card-header");
  await expectMouseBesideTouch(page);
  const card = page.getByRole("article", { name: "Example ask" });
  const head = card.locator("[data-card-head-line]");
  await expect(head).toHaveCSS("height", "36px");
  const actions = head
    .locator('[data-place="priority"], [data-place="snooze"], [data-place="more"]')
    .getByRole("button");
  await expect(actions).toHaveCount(3);
  const targets = await actions.evaluateAll((buttons) =>
    buttons.map((button) => {
      const face = button.getBoundingClientRect();
      const before = getComputedStyle(button, "::before");
      const width = Number.parseFloat(before.width);
      const height = Number.parseFloat(before.height);
      const top = Number.parseFloat(before.top);
      const x = face.x + face.width / 2;
      const y = face.y + (Number.isNaN(top) ? face.height / 2 : top);
      return {
        name: button.getAttribute("aria-label"),
        face: face.height,
        width,
        height,
        left: x - width / 2,
        right: x + width / 2,
        hits: button.contains(document.elementFromPoint(x, y - height / 2 + 1)),
      };
    })
  );
  let right = 0;
  for (const target of targets) {
    expect(target.face, `${target.name} face height`).toBe(28);
    expect(target.width, `${target.name} target width`).toBeGreaterThanOrEqual(44);
    expect(target.height, `${target.name} target height`).toBeGreaterThanOrEqual(44);
    expect(
      target.left - right,
      `${target.name} touch target clears the previous target`
    ).toBeGreaterThanOrEqual(0);
    expect(target.hits, `${target.name} receives input above the face`).toBe(true);
    right = target.right;
  }
});

test("fine pointer with touch finds the tooltip of a cut chip, and presses over and under its words still reach it", async ({
  page,
}) => {
  await openPage(page, { hash: "chips", heading: "Chips", scheme: "light", width: 1440 });
  await expectMouseBesideTouch(page);
  const words = "Project: a name too long for the room";
  let presses = 0;
  for (const size of ["comfortable", "compact", "toolbar"]) {
    const chip = page.getByRole("region", { name: size }).getByRole("button", { name: words });
    await chip.scrollIntoViewIfNeeded();
    const box = await chip.boundingBox();
    if (box === null) throw new Error(`the ${size} chip is not drawn`);
    const x = box.x + box.width / 2;
    const y = box.y + box.height / 2;
    const tooltip = await page.evaluate(
      ([left, top]) => document.elementFromPoint(left, top)?.closest<HTMLElement>("[title]")?.title,
      [x, y] as const
    );
    expect.soft(tooltip, `${size}: the title under the mouse`).toBe(words);
    for (const from of [-21, 0, 21]) {
      await page.mouse.click(x, y + from);
      presses += 1;
      await expect(page.getByRole("status")).toHaveText(`Presses: ${presses}`);
    }
  }
});

test("fine pointer with touch finds the tooltip of a chip whose words may take more lines", async ({
  page,
}) => {
  await openPage(page, { hash: "chips", heading: "Chips", scheme: "light", width: 1440 });
  await expectMouseBesideTouch(page);
  const own = page.getByRole("region", { exact: true, name: "page" });
  const chips = [
    ["Approved", "Reviews: Approved"],
    ["Awaiting approval", "Reviews: Awaiting approval"],
    ["Owner Ada", "Change the owner"],
  ] as const;
  for (const [name, tooltip] of chips) {
    const chip = own.getByRole("button", { exact: true, name });
    await chip.scrollIntoViewIfNeeded();
    const found = await chip.evaluate((button) => {
      const { height, left, top, width } = button.getBoundingClientRect();
      const met = document.elementFromPoint(left + width / 2, top + height / 2);
      return met?.closest<HTMLElement>("[title]")?.title;
    });
    expect.soft(found, `${name}: the title under the mouse`).toBe(tooltip);
  }
});
