/** @stack real Pointer edits in a document table save to the artifact. */
import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor } from "./editor";
import { engineTables } from "./read-back";
import { expect, test } from "./test";

const DESKTOP = { height: 900, width: 1652 };

function markdownTable(headings: readonly string[], rows: readonly (readonly string[])[]): string {
  return [headings, headings.map(() => "---"), ...rows]
    .map((cells) => `|${cells.join("|")}|`)
    .join("\n");
}

// SLOW(>=2s): opens a live spec, edits it through the browser, and waits for the saved text.
// If this test fails because it is brittle, delete it.
test("a document table edits the clicked cells and saves their words @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const headings = ["ReleasePrerequisites", "Plan", "Note"];
  const prose = "Check the cache before opening the gate for traffic today. ".repeat(6).trim();
  const firstRow = ["yes", prose, ""];
  const secondRow = ["no", "Ready", "Seen"];
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: markdownTable(headings, [firstRow, secondRow]),
    title: "Edit table cells",
  });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  const table = editor.locator("table");
  const cells = table.locator("th, td");
  await expect(cells).toHaveText([...headings, ...firstRow, ...secondRow]);

  const longWord = "walkthrough";
  const edits = [
    { column: 0, point: "short", text: " checkpoint" },
    { column: 2, point: "empty", text: "approved" },
    { column: 1, point: "end", text: ` ${longWord}` },
  ] as const;
  const expected = [...firstRow];
  for (const { column, point, text } of edits) {
    await test.step(`edit the ${point} cell (column ${column + 1})`, async () => {
      const cell = table.locator("td").nth(column);
      await cell.scrollIntoViewIfNeeded();
      const { x, y } = await cell.evaluate(async (element, where) => {
        await document.fonts.ready;
        const bounds = element.getBoundingClientRect();
        const paragraph = element.querySelector(":scope > p");
        if (paragraph === null) throw new Error("the cell has no paragraph");
        const line = paragraph.getBoundingClientRect();
        const y = line.top + line.height / 2;
        if (where === "empty") return { x: bounds.left + bounds.width / 2, y };
        if (where === "short") {
          const style = getComputedStyle(element);
          const x =
            bounds.right -
            Number.parseFloat(style.paddingRight) -
            Number.parseFloat(style.borderRightWidth) -
            2;
          const words = document.createRange();
          words.selectNodeContents(paragraph);
          if (x <= words.getBoundingClientRect().right) {
            throw new Error("the short cell has no room past its words");
          }
          return { x, y };
        }
        const last = paragraph.lastChild;
        if (!(last instanceof Text) || last.length === 0) {
          throw new Error("the long cell ends without text");
        }
        const range = document.createRange();
        range.setStart(last, last.length - 1);
        range.setEnd(last, last.length);
        const glyph = range.getBoundingClientRect();
        return {
          x: glyph.right - Math.min(1, glyph.width / 4),
          y: glyph.top + glyph.height / 2,
        };
      }, point);
      await page.mouse.click(x, y);
      await page.keyboard.type(text);
      expected[column] = firstRow[column] + text;
      await expect(cells).toHaveText([...headings, ...expected, ...secondRow]);
    });
  }

  let stored = "";
  await expect
    .poll(async () => {
      stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
      return stored;
    })
    .toContain(longWord);
  expect(await engineTables(stored)).toEqual([[headings, expected, secondRow]]);
});
