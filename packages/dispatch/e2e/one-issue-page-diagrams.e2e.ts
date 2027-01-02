/** @stack real each row reads a conversation tree whose one post the server seeded with a diagram
 *  between eighty paragraphs, on the one issue page at 1440 x 900 */
import { createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

const DESKTOP = { height: 900, width: 1440 };

function tallDiagramWords(): string {
  const [above, below] = ["above", "below"].map((where) =>
    Array.from({ length: 40 }, (_unused, at) => `Paragraph ${at + 1} ${where} the diagram.`).join(
      "\n\n"
    )
  );
  return [above, "```mermaid\ngraph TD\n  Start --> Finish\n```", below].join("\n\n");
}

interface TallRow {
  readonly line: Locator;
  readonly row: Locator;
  readonly source: Locator;
}

async function openTallRow(page: Page, project: string): Promise<TallRow> {
  await createProject({ key: project, name: "A tall row's source line" });
  const { key } = await createIssue({ project, title: "A diagram in the middle of a long text" });
  const post = await comment(key, `dispatch://${key}`, tallDiagramWords(), true);
  await page.setViewportSize(DESKTOP);
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  await expect(
    page.locator("[data-issue-page]"),
    "the address is not the one issue page"
  ).toHaveCount(1);
  const row = page.locator(`[data-tree-row="comment/${post}"]`);
  const line = row.locator("figure.dispatch-mermaid summary", { hasText: "Mermaid source" });
  await expect(line, "the post's row draws no diagram").toBeAttached();
  expect(
    (await row.boundingBox())?.height ?? 0,
    "the post's row is no taller than the window, so it proves nothing"
  ).toBeGreaterThan(DESKTOP.height);
  await line.evaluate((summary) => summary.scrollIntoView({ block: "center" }));
  await nextFrames(page);
  await expect(line, "the source line is not on screen before the press").toBeInViewport();
  return { line, row, source: row.locator("pre", { hasText: "Start --> Finish" }) };
}

// SLOW(>=2s): a post of eighty paragraphs and a diagram seeded, a load, and the source opened by a press
test("a row taller than the screen keeps the Mermaid source line a press opens on screen", async ({
  page,
}) => {
  const { line, row, source } = await openTallRow(page, "MST");
  const before = (await line.boundingBox())?.y ?? Number.NaN;
  await line.click();
  await expect(source, "a press on the source line does not open the source").toBeVisible();
  await nextFrames(page);
  await expect(line, "opening the source scrolls the row away from its line").toBeInViewport();
  const after = (await line.boundingBox())?.y ?? Number.NaN;
  expect(
    Math.abs(after - before),
    `opening the source moves its line from ${before} to ${after} px from the top of the window`
  ).toBeLessThanOrEqual(4);
  expect(
    await row.evaluate((element) => element.contains(document.activeElement)),
    "the press left the focus outside the row it was made in"
  ).toBe(true);
});

// SLOW(>=2s): a post of eighty paragraphs and a diagram seeded, a load, two presses, a wheel and a change of height
test("a row taller than the screen whose Mermaid source line the reader pressed and then scrolled away from neither takes the reader back to it nor moves the words in the window when it opens", async ({
  page,
}) => {
  const { line, row, source } = await openTallRow(page, "MSA");
  await line.click();
  await expect(source, "a press on the source line does not open the source").toBeVisible();
  await line.click();
  await expect(source, "a second press on the source line does not close the source").toBeHidden();
  expect(
    await row.evaluate((element) => element.contains(document.activeElement)),
    "the presses left the focus outside the row they were made in"
  ).toBe(true);
  const start = await line.boundingBox();
  if (start === null) throw new Error("the source line has no box");
  await page.mouse.move(DESKTOP.width / 2, DESKTOP.height / 2);
  await page.mouse.wheel(0, start.y + start.height + 50);
  await expect
    .poll(
      async () => {
        const box = await line.boundingBox();
        return box === null ? Number.NaN : box.y + box.height;
      },
      { message: "the wheel left part of the source line in the window" }
    )
    .toBeLessThan(0);
  await nextFrames(page);
  const before = await row.boundingBox();
  if (before === null) throw new Error("the row has no box before its source opens");
  const standing = await row.evaluate((element) => {
    for (const paragraph of element.querySelectorAll("p")) {
      const { bottom, top } = paragraph.getBoundingClientRect();
      if (top >= 0 && bottom <= window.innerHeight) return paragraph.textContent ?? "";
    }
    return "";
  });
  expect(standing, "no paragraph below the diagram stands whole in the window").toMatch(
    /^Paragraph \d+ below the diagram\.$/
  );
  const held = row.getByText(standing, { exact: true });
  const stood = (await held.boundingBox())?.y ?? Number.NaN;

  await line.evaluate((summary) => summary.parentElement?.setAttribute("open", ""));
  await expect(source).toBeAttached();
  await nextFrames(page);
  await nextFrames(page);
  const after = await row.boundingBox();
  if (after === null) throw new Error("the row has no box after its source opened");
  expect(after.height, "the open source did not make the row higher").toBeGreaterThan(
    before.height
  );
  await expect(
    line,
    "the row's change of height took the page back to the source line the reader scrolled away from"
  ).not.toBeInViewport();
  const stands = (await held.boundingBox())?.y ?? Number.NaN;
  expect(
    Math.abs(stands - stood),
    `the open source moved "${standing}" from ${stood} to ${stands} px from the top of the window`
  ).toBeLessThanOrEqual(4);
});
