import { expect, test } from "@playwright/test";
import { backdrop50 } from "../../dispatch/web/src/theme/shell-classes";
import { overviewFirstRead } from "../web/src/surfaces/overview/first-read";
import { expectPhone } from "./phone";

test("the phone drawer uses Dispatch's backdrop and bottom border", async ({ page }) => {
  await page.goto(overviewFirstRead.path);
  await expectPhone(page);
  await page.getByRole("banner").first().getByRole("button", { expanded: false }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();

  const probe = await page.evaluate((className) => {
    const element = document.createElement("span");
    element.className = className;
    document.body.append(element);
    const color = getComputedStyle(element).backgroundColor;
    element.remove();
    const canvas = document.createElement("canvas");
    const paint = canvas.getContext("2d");
    if (!paint) throw new Error("Cannot check the backdrop probe's alpha channel");
    paint.fillStyle = color;
    paint.fillRect(0, 0, 1, 1);
    return { color, alpha: paint.getImageData(0, 0, 1, 1).data[3] };
  }, backdrop50);
  expect(probe.alpha, "Dispatch's backdrop class paints a visible colour").toBeGreaterThan(0);
  const appearance = await dialog.evaluate((element) => {
    const outside = (element.getBoundingClientRect().right + innerWidth) / 2;
    const backdrop = document.elementFromPoint(outside, innerHeight / 2);
    if (!backdrop) throw new Error("No element covers the viewport beside the drawer");
    const style = getComputedStyle(element);
    return {
      backdrop: getComputedStyle(backdrop).backgroundColor,
      borders: {
        top: style.borderTopWidth,
        left: style.borderLeftWidth,
        right: style.borderRightWidth,
        bottom: style.borderBottomWidth,
      },
    };
  });
  expect
    .soft(appearance.backdrop, "the drawer backdrop matches Dispatch's probe")
    .toBe(probe.color);

  expect(appearance.borders, "the drawer has a one-pixel bottom border").toEqual({
    top: "0px",
    left: "0px",
    right: "0px",
    bottom: "1px",
  });
});
