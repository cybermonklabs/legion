/** @stack real the Contents list of the Conversation outline draws a node's first line cut at a
 *  word with an ellipsis, and writes an issue the words cite by its key alone */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, test } from "./test";

const PROJECT = "FIRST";

const LONG =
  "Each note of the release names the issue it closes, and the notes ship on the release day.";

const SAID = "sets the release day: do the notes ship on that day too?";

async function send(path: string, body: object): Promise<string> {
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(body),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `${path}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "First lines in the Contents list" });
});

// SLOW(>=2s): two issues, a post and an ask, a page load and a read of two entries.
test("tree-first-line at 1440 px: a Contents entry whose first line is longer than its room ends at a word with an ellipsis, and an entry that cites another issue writes it by its key alone", async ({
  page,
}) => {
  const cited = await createIssue({ project: PROJECT, title: "The release calendar" });
  const key = (await createIssue({ project: PROJECT, title: "Release notes" })).key;
  const post = await send(`/api/v2/issues/${key}/comments`, {
    body: LONG,
    under: `dispatch://${key}`,
  });
  const ask = await send(`/api/v2/issues/${key}/asks`, {
    options: [],
    question: `dispatch://${cited.key} ${SAID}`,
    under: `dispatch://${key}`,
  });

  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const tree = page.getByRole("tree", { name: "Conversation tree" });
  await expect(tree.locator(`[data-tree-row="comment/${post}"]`)).toBeVisible();
  await expect(tree.locator(`[data-tree-row="ask/${ask}"]`)).toBeVisible();
  const contents = page
    .getByTestId("tree-tab")
    .locator("aside")
    .getByRole("navigation", { name: "Contents" });

  const long = contents.locator(`[data-tree-map="comment/${post}"] [data-tree-map-words]`);
  await expect(long, "the long post's entry ends with no ellipsis").toHaveText(/…$/u);
  const drawn = ((await long.textContent()) ?? "").slice(0, -1);
  expect
    .soft(LONG.startsWith(drawn) && !/\s$/u.test(drawn), `the entry draws "${drawn}…"`)
    .toBe(true);
  expect
    .soft(
      /[\p{L}\p{N}]/u.test(LONG.charAt(drawn.length)),
      `the entry cuts the post inside a word: "${drawn}…"`
    )
    .toBe(false);

  await expect
    .soft(
      contents.locator(`[data-tree-map="ask/${ask}"] [data-tree-map-words]`),
      "the entry of the ask does not write the cited issue by its key alone"
    )
    .toHaveText(`${cited.key} ${SAID}`);
});

const ENDS = [
  ["prod/us-east/rollout", "prod/us-west/rollout"],
  ["prod/us-east/rollouts", "prod/us-west/rollouts"],
  ["/productionreadiness", "/acceptancereadiness"],
  ["数据库迁移完成以后所有的读取都会经过新的", "索引在下一次发布时删除而不影响任何查询也不"],
] as const;

// SLOW(>=2s): eight posts, two widths, a page load and a zoom for each post.
test("tree-first-line-apart: two posts whose long names differ near the limit keep what tells them apart above the row that is zoomed, at 1280 and 390 px", async ({
  page,
}) => {
  const key = (await createIssue({ project: PROJECT, title: "Names that look alike" })).key;
  const pairs: { readonly end: string; readonly id: string }[][] = [];
  for (const ends of ENDS) {
    const pair: { readonly end: string; readonly id: string }[] = [];
    for (const end of ends) {
      const body = `Deployment checklist ${end}`;
      const under = `dispatch://${key}`;
      pair.push({ end, id: await send(`/api/v2/issues/${key}/comments`, { body, under }) });
    }
    pairs.push(pair);
  }
  const tree = page.getByTestId("tree-tab");
  for (const size of [
    { height: 900, width: 1280 },
    { height: 844, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const pair of pairs) {
      const drawn: string[] = [];
      for (const { end, id } of pair) {
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        const row = tree.locator(`[data-tree-row="comment/${id}"]`);
        await expect(row).toBeVisible();
        await row.focus();
        await page.keyboard.press(".");
        await expect(tree.locator("[data-tree-row]")).toHaveCount(1);
        const here = page
          .getByRole("navigation", { name: "Where this zoom stands" })
          .locator("[data-tree-crumb-here]");
        await expect(here).toContainText("Deployment checklist");
        const seen = await here.evaluate((crumb) => {
          const range = document.createRange();
          const words = document.createTreeWalker(crumb, NodeFilter.SHOW_TEXT).nextNode();
          if (words === null) return "";
          const edge = crumb.getBoundingClientRect().right;
          const text = words.textContent ?? "";
          let end = 0;
          for (let at = 1; at <= text.length; at += 1) {
            range.setStart(words, at - 1);
            range.setEnd(words, at);
            if (range.getBoundingClientRect().right <= edge + 0.5) end = at;
          }
          return text.slice(0, end);
        });
        expect
          .soft(seen, `${size.width} px: the start of "${end}" is not drawn`)
          .toContain(end.slice(0, 7));
        drawn.push(seen);
      }
      expect.soft(drawn[0], `${size.width} px: both posts are drawn alike`).not.toBe(drawn[1]);
    }
  }
});
