/** @stack real each row reads an issue that the server seeded with sixty requirements and a long one, in
 *  its conversation tree or in its written spec, and drives the Spec tab of the one issue page at
 *  1440 x 900 by keys and by a drag */
import { createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { settledScrollTop } from "./frames";
import { expect, type Locator, type Page, test } from "./test";
import { comment, operate } from "./tree-store";

const DESKTOP = { height: 900, width: 1440 };

const COUNT = 60;

const LONG_AFTER = 3;

function requirementWords(n: number): string {
  return `Write ${n} stays in the place it was written, and a reader reads it back in that order, whatever else a session writes beside it.`;
}

function longWords(count: number): string {
  return `${Array.from({ length: count }, (_unused, at) => `long${at + 1}`).join(" ")}.`;
}

async function open(page: Page, key: string, hash = ""): Promise<void> {
  await page.goto(`/issues/${key}/spec?conversation=tree&issue_page=new${hash}`);
  await expect(
    page.locator("[data-issue-page]"),
    `${key}'s Spec is not the one issue page`
  ).toHaveCount(1);
  await expect(page.getByTestId("issue-tabs"), `${key}'s Spec drew no row of tabs`).toBeVisible();
}

interface TreeSpec {
  readonly key: string;
  readonly long: string;
}

async function treeSpec(project: string, long: string): Promise<TreeSpec> {
  await createProject({ key: project, name: "A long Spec tab" });
  const { key } = await createIssue({ project, title: "The Spec tab draws more than one screen" });
  const post = await comment(key, `dispatch://${key}`, "Does the log keep every write?", "alice");
  const under = `dispatch://${key}/comment/${post}`;
  const texts = Array.from({ length: COUNT }, (_unused, at) => requirementWords(at + 1));
  texts.splice(LONG_AFTER, 0, long);
  const ids: string[] = [];
  for (const text of texts) {
    const { address } = await operate(key, { kind: "requirement", op: "create", text, under });
    ids.push(address.replace(/^dispatch:\/\//, ""));
  }
  return { key, long: ids[LONG_AFTER] ?? "" };
}

async function writtenSpec(project: string, long: string): Promise<string> {
  await createProject({ key: project, name: "A long written spec" });
  const blocks = Array.from(
    { length: COUNT },
    (_unused, at) => `:::requirement{#r-${at + 1}}\n${requirementWords(at + 1)}\n:::`
  );
  blocks.splice(LONG_AFTER, 0, `:::requirement{#r-long}\n${long}\n:::`);
  const issue = await createIssue({
    force: true,
    project,
    spec: `${blocks.join("\n\n")}\n`,
    title: "The written spec is longer than one screen",
  });
  return issue.key;
}

async function pageThrough(page: Page, what: string): Promise<void> {
  const held = await page.evaluateHandle(() => document.activeElement);
  expect(
    await held.evaluate(
      (element) =>
        element instanceof HTMLElement &&
        (element.isContentEditable || element.matches("input, textarea, select"))
    ),
    `${what}: the focus stands in a text box, where Space types`
  ).toBe(false);
  const half = DESKTOP.height / 2;
  for (const [key, down] of [
    ["PageDown", true],
    ["Space", true],
    ["PageUp", false],
  ] as const) {
    const before = await settledScrollTop(page);
    await page.keyboard.press(key);
    const moved = (await settledScrollTop(page)) - before;
    expect(
      down ? moved : -moved,
      `${what}: ${key} moves the page ${moved} px, not half a screen (${half} px) or more ${down ? "down" : "up"}`
    ).toBeGreaterThanOrEqual(half);
    expect(
      await held.evaluate((element) => document.activeElement === element),
      `${what}: ${key} moves the focus off the place it was pressed on`
    ).toBe(true);
  }
}

function stickyFloor(target: Locator): Promise<number> {
  return target.evaluate((element) => {
    const own = element.getBoundingClientRect();
    let floor = 0;
    for (const each of document.querySelectorAll<HTMLElement>("body *")) {
      if (each.contains(element)) continue;
      const style = getComputedStyle(each);
      if (style.position !== "sticky" && style.position !== "fixed") continue;
      const box = each.getBoundingClientRect();
      if (box.height === 0 || box.top > 1 || box.bottom <= 0) continue;
      if (box.height > window.innerHeight / 2) continue;
      if (box.right <= own.left || box.left >= own.right) continue;
      floor = Math.max(floor, box.bottom);
    }
    return floor;
  });
}

// SLOW(>=2s): sixty requirements and a long one seeded twice, and two loads of Spec, each paged by three keys
test("Page Down and Space scroll the Spec tab down and Page Up back up, and the focus stays where it was", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const tree = await treeSpec("PAGETREE", longWords(200));
  const written = await writtenSpec("PAGEDOC", longWords(200));
  await page.setViewportSize(DESKTOP);

  await open(page, tree.key);
  const view = page.locator('[data-tree-view="spec"]');
  await expect(
    view.locator("[data-view-requirement]"),
    "the tree's Spec view does not draw every requirement and the long one"
  ).toHaveCount(COUNT + 1);
  const bullet = view.locator("[data-view-requirement] [data-view-open]").first();
  await bullet.focus();
  await expect(bullet, "the first requirement's bullet does not take the focus").toBeFocused();
  await pageThrough(page, "the tree's Spec view");

  await open(page, written, `#b-r-${LONG_AFTER}`);
  await expect(
    documentEditor(page).getByText(requirementWords(COUNT), { exact: false }).first(),
    "the written spec does not draw its last requirement"
  ).toBeAttached();
  await expect(page.locator('[data-tree-view="spec"]')).toHaveCount(0);
  await expect(
    documentEditor(page).getByText(requirementWords(LONG_AFTER), { exact: false }).first(),
    "the address does not bring its requirement on screen"
  ).toBeInViewport();
  await settledScrollTop(page);
  await pageThrough(page, "the written spec");
});

// SLOW(>=2s): sixty requirements and one of 600 words seeded, a load of Spec, a wheel and a drag
test("a drag over a requirement's words in the Spec tab keeps the selection on screen and the reader's place, and opens no text box", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const tree = await treeSpec("DRAGTREE", longWords(600));
  await page.setViewportSize(DESKTOP);
  await open(page, tree.key);
  const view = page.locator('[data-tree-view="spec"]');
  const long = view.locator(`[data-view-requirement="${tree.long}"]`);
  await expect(long, "the Spec view does not draw the long requirement whole").toContainText(
    "long600"
  );
  const top = await long.evaluate((element) => element.getBoundingClientRect().top);
  const wheelAt = await settledScrollTop(page);
  await page.mouse.move(DESKTOP.width / 2, DESKTOP.height / 2);
  await page.mouse.wheel(0, top + 200);
  await expect
    .poll(() => settledScrollTop(page), { message: "the wheel does not scroll the page" })
    .not.toBe(wheelAt);
  await expect
    .poll(() => long.evaluate((element) => element.getBoundingClientRect().top), {
      message: "after the wheel the long requirement's top is not above the screen",
    })
    .toBeLessThan(0);

  const floor = await stickyFloor(long);
  const box = await long.evaluate((element) => {
    const { bottom, left, top: rowTop, width } = element.getBoundingClientRect();
    return { bottom, left, top: rowTop, width };
  });
  const y = Math.round((Math.max(box.top, floor) + Math.min(box.bottom, DESKTOP.height)) / 2);
  const from = { x: box.left + box.width / 4, y };
  const to = { x: box.left + (box.width * 2) / 3, y };
  for (const point of [from, to]) {
    expect(
      await long.evaluate((element, at) => {
        const hit = document.elementFromPoint(at.x, at.y);
        return element.contains(hit) && hit?.closest("a, button") === null;
      }, point),
      `the point (${point.x}, ${point.y}) is not on the long requirement's words`
    ).toBe(true);
  }

  const draggedAt = await settledScrollTop(page);
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(to.x, to.y, { steps: 8 });
  await page.mouse.up();
  const moved = (await settledScrollTop(page)) - draggedAt;
  const selection = await page.evaluate(() => {
    const selected = window.getSelection();
    const range = selected === null || selected.rangeCount === 0 ? null : selected.getRangeAt(0);
    const rect = range?.getBoundingClientRect();
    const focused = document.activeElement;
    return {
      bottom: rect?.bottom ?? 0,
      collapsed: selected?.isCollapsed ?? true,
      editing:
        focused instanceof HTMLElement &&
        (focused.isContentEditable || focused.matches("input, textarea, select")),
      text: selected?.toString() ?? "",
      top: rect?.top ?? 0,
    };
  });
  expect(selection.editing, "the drag over the long requirement's words opened a text box").toBe(
    false
  );
  await expect(view.getByRole("textbox"), "the drag drew a text box in the Spec view").toHaveCount(
    0
  );
  expect(selection.collapsed, "the drag over the long requirement's words kept no selection").toBe(
    false
  );
  expect(selection.text, "the drag selected no words of the long requirement").toMatch(
    /long\d+\s+long\d+/
  );
  expect(
    Math.abs(moved),
    `a drag over the long requirement's words, its top above the screen, moves the page ${moved} px`
  ).toBeLessThanOrEqual(1);
  expect(
    selection.top >= floor && selection.bottom <= DESKTOP.height,
    `after the drag the selected words stand from ${selection.top} to ${selection.bottom} px, off the screen below ${floor} px`
  ).toBe(true);
});
