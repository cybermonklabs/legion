/** @stack real scratch: the rows of both Columns menus, by touch and with a mouse. */
import { createIssue, createPriority, createProject, patchIssue } from "./api";
import { expect, type Locator, test } from "./test";

const READ = (root: Element) => {
  const round = (value: number) => Math.round(value * 10) / 10;
  const labels = [...root.querySelectorAll("label")].filter(
    (label) => label.getClientRects().length > 0 && label.querySelector("[role=checkbox]") !== null
  );
  const last = labels.at(-1);
  let list = labels[0]?.parentElement ?? null;
  while (list !== null && last !== undefined && !list.contains(last)) list = list.parentElement;
  const boxes = labels.map((label) => label.getBoundingClientRect());
  const first = boxes[0];
  return {
    apart: [
      ...new Set(boxes.slice(1).map((box, index) => round(box.top - (boxes[index]?.top ?? 0)))),
    ],
    coarse: matchMedia("(any-pointer: coarse)").matches,
    firstMiddle:
      first === undefined || list === null
        ? null
        : round(first.top + first.height / 2 - list.getBoundingClientRect().top),
    heights: [...new Set(boxes.map((box) => round(box.height)))],
    manyRead: labels.length > 3,
  };
};

for (const [touch, width, height] of [
  [true, 390, 44],
  [true, 1280, 44],
  [true, 1440, 44],
  [false, 390, 36],
  [false, 1280, 28],
  [false, 1440, 28],
] as const) {
  test.describe(`${touch ? "touch" : "mouse"} at ${width} px`, () => {
    test.use({ hasTouch: touch });

    test("the rows of both Columns menus", async ({ browserName, page }) => {
      test.skip(browserName !== "chromium", "measured in Chromium, as before the change");
      await page.setViewportSize({ height: 900, width });
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "A Columns measurement" });
      const item = await createPriority({ owner: "alice", title: "Ship the release" });
      await patchIssue(issue.key, { advances: [item.id], status: "in_progress" });
      const expected = {
        apart: [height],
        coarse: touch,
        firstMiddle: height / 2,
        heights: [height],
        manyRead: true,
      };
      const menu: Locator = page.getByRole("dialog", { name: "Columns" });

      await page.goto("/projects/CORE/issues");
      await page.getByRole("button", { exact: true, name: "Columns" }).click();
      await expect(menu).toBeVisible();
      expect.soft(await menu.evaluate(READ), "a project's issues").toEqual(expected);

      await page.goto(`/priorities/${item.id}`);
      await page
        .getByRole("region", { name: "Work advancing this priority" })
        .getByRole("button", { exact: true, name: "Columns" })
        .click();
      await expect(menu).toBeVisible();
      expect.soft(await menu.evaluate(READ), "the priorities").toEqual(expected);
    });
  });
}
