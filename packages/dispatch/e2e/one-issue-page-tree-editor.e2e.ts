/** @stack real on the one issue page a row's editor opens in place: e on the reader's own post, the
 *  long last one at the foot of a long tree and one above it in the window, puts the caret in the
 *  row's field, and neither the row nor the page moves */
import { createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-store";

const LONG = Array.from(
  { length: 6 },
  (_, at) =>
    `Paragraph ${at + 1} of the last post: the reader wrote it long, so that its words run over more than one line of the row.`
).join("\n\n");

function rowOf(page: Page, id: string): Locator {
  return page.getByRole("tree", { name: "Conversation tree" }).locator(`[data-tree-row="${id}"]`);
}

async function expectOpensInPlace(page: Page, id: string, where: string): Promise<void> {
  const row = rowOf(page, id);
  await expect(row, `${where}: the row does not hold the focus`).toBeFocused();
  await nextFrames(page);
  const standing = () =>
    row.evaluate((element) => ({
      scroll: window.scrollY,
      top: element.getBoundingClientRect().top,
    }));
  const before = await standing();
  await page.keyboard.press("e");
  await expect(
    row.locator(`[data-tree-editor="${id}"]`),
    `${where}: e did not put the caret in the row's field`
  ).toBeFocused();
  await nextFrames(page);
  const after = await standing();
  expect(
    Math.abs(after.scroll - before.scroll),
    `${where}: the page scrolled from ${before.scroll} to ${after.scroll} when the row's editor opened at 1440x900`
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(after.top - before.top),
    `${where}: the row moved from ${before.top} to ${after.top} when its editor opened at 1440x900`
  ).toBeLessThanOrEqual(1);
}

// SLOW(>=2s): eighty posts seeded, a load at 1440 px, and two editors opened by key.
test("e opens the editor of the reader's own post in place: the caret is in the row's field and neither the row nor the page moves, at the tree's foot and above it", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "INPLACE", name: "Editors that open in place" });
  const key = (await createIssue({ project: "INPLACE", title: "A long log of the reader's posts" }))
    .key;
  const posts: string[] = [];
  for (let line = 1; line <= 80; line += 1) {
    const words = line === 80 ? LONG : `Line ${line} of the log.`;
    posts.push(`comment/${await comment(key, `dispatch://${key}`, words, "alice")}`);
  }
  const last = posts.at(-1) ?? "";
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  await expect(rowOf(page, last), "the tree does not draw its last row").toBeAttached();
  await expect
    .poll(
      () =>
        page.evaluate(
          () => document.activeElement?.closest('[role="tree"] [data-tree-row]') != null
        ),
      { message: "the page opened with the focus on no row" }
    )
    .toBe(true);

  await page.keyboard.press("End");
  await expectOpensInPlace(page, last, "the long last post at the tree's foot");
  await page.keyboard.press("Escape");
  await expect(rowOf(page, last).locator("[data-tree-editor]")).toHaveCount(0);
  await rowOf(page, last).focus();
  for (let step = 0; step < 5; step += 1) await page.keyboard.press("k");
  await expectOpensInPlace(page, posts.at(-6) ?? "", "a post five rows above it");
});
