import { expect, test } from "@playwright/test";
import { measureTargets, openControls, pointers } from "./rows";

// Review Focus 3 of INFRA-8370's plan: a laptop with a fine primary pointer and a touch screen.
// `hasTouch` makes the primary pointer coarse in both engines, so this file launches Chromium
// with Blink's pointer settings instead. Launch options force a worker of their own, so the row
// has a file of its own.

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

test("fine pointer with touch keeps 28 px faces and 44 px targets", async ({ page }) => {
  await openControls(page, 1440);
  const media = await pointers(page);
  expect(media.fine, "UNKNOWN: (pointer: fine) does not match").toBe(true);
  expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
  await measureTargets(page);
});

test("fine pointer with touch keeps narrow reading actions' 44 px targets separate", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await page.goto("/#card-header");
  const media = await pointers(page);
  expect(media.fine, "UNKNOWN: (pointer: fine) does not match").toBe(true);
  expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
  const card = page.getByRole("article", { name: "Example ask" });
  await expect(card.getByRole("navigation", { name: "Inbox reading navigation" })).toBeVisible();
  const head = card.locator("[data-card-head-line]");
  await expect(head).toHaveCSS("height", "36px");
  const actions = head.locator('[data-place="actions"]').getByRole("button");
  await expect(actions).toHaveCount(4);
  const targets = await actions.evaluateAll((buttons) =>
    buttons.map((button) => {
      const face = button.getBoundingClientRect();
      const before = getComputedStyle(button, "::before");
      const width = Number.parseFloat(before.width);
      const height = Number.parseFloat(before.height);
      const x = face.x + face.width / 2;
      const y = face.y + face.height / 2;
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
    expect(target.face, `${target.name} face height`).toBe(36);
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
