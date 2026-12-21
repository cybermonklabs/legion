/** @stack real
 * Tester's probe (LINUX-2760 doc-rows), never for merge: in the priority description and an
 * issue-page row, the words typed after Tab nests a new empty item after the last one land in
 * that item, in the editor and stored, and the box's area holds no help text at rest, with the
 * caret in a list item and with the caret in an empty item just made with Enter. */
import { fromMarkdown } from "mdast-util-from-markdown";

import { itemWords, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import {
  createIssue,
  createPriority,
  createProject,
  getArtifact,
  getArtifactText,
  listPriorities,
} from "./api";
import { placeCaretIn } from "./editor";
import { expectNoHelpText } from "./help-text";
import { gotoIssue } from "./issue-page";
import { blockNode, expectOpeningLanded, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { type Item, listItems } from "./list-items";
import { expect, type Locator, type Page, test } from "./test";

function markdownItems(markdown: string): Item[] {
  const items: Item[] = [];
  const walk = (node: MarkdownNode, parent: string | null) => {
    for (const child of node.children ?? []) {
      if (child.type !== "listItem") walk(child, parent);
      else {
        items.push([itemWords(child), parent]);
        walk(child, itemWords(child));
      }
    }
  };
  // The row's container fences (`:::callout{...}` and `:::`) are no list text; without the
  // directive extension CommonMark would read a closing fence as more words of the last item.
  walk(fromMarkdown(markdown.replace(/^:::.*$/gmu, "")), null);
  return items;
}

interface Box {
  readonly area: Locator;
  readonly editor: Locator;
  readonly stored: () => Promise<string>;
}

async function open(page: Page, surface: string, list: string): Promise<Box> {
  if (surface === "priority description") {
    const priority = await createPriority({ description: list, owner: "alice", title: "Probe" });
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toContainText("Last");
    return {
      area: page.getByRole("region", { exact: true, name: "Description" }),
      editor,
      stored: async () =>
        (await listPriorities()).priorities?.find((row) => row.id === priority.id)?.description ??
        "",
    };
  }
  await createProject({ key: "CORE", name: "Core" });
  const spec = `:::callout{#summary kind="note"}\nSummary.\n:::\n\n:::callout{#row-list kind="note"}\n${list}:::\n`;
  const issue = await createIssue({ project: "CORE", spec, title: "Probe" });
  const { slug } = await getArtifact(issue.primary_artifact_id);
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${issue.key}/conversation`);
  await expectOpeningLanded(page);
  const row = await focusRow(page, blockNode(slug, "row-list"));
  await page.keyboard.press("Enter");
  const editor = row.getByRole("textbox", { name: "Document editor" });
  await expect(editor).toContainText("Last");
  return {
    area: row,
    editor,
    stored: async () => (await getArtifactText(issue.primary_artifact_id)).markdown,
  };
}

for (const surface of ["priority description", "issue-page row"] as const) {
  for (const [kind, first, last] of [
    ["bullet", "-", "-"],
    ["numbered", "1.", "2."],
    ["task", "- [ ]", "- [ ]"],
  ] as const) {
    test(`probe ${surface}: ${kind}: words typed after Tab nests a new empty item land in it`, async ({
      page,
    }) => {
      const { editor, stored } = await open(page, surface, `${first} First\n${last} Last\n`);
      const items = async () => (await listItems(editor)).map((item) => item.slice(0, 2));
      await placeCaretIn(editor, "after", "Last");
      await page.keyboard.press("Enter");
      expect(await items(), "the item Enter made").toEqual([
        ["First", null],
        ["Last", null],
        ["", null],
      ]);
      await page.keyboard.press("Tab");
      expect(await items(), "the item Tab nested").toEqual([
        ["First", null],
        ["Last", null],
        ["", "Last"],
      ]);
      await expect(editor, "the focus after Tab").toBeFocused();
      await page.keyboard.type("Typed words");
      expect(await items(), "the words typed after Tab").toEqual([
        ["First", null],
        ["Last", null],
        ["Typed words", "Last"],
      ]);
      await expect(editor, "the focus after typing").toBeFocused();
      const box = kind === "task" ? "[ ] " : "";
      await editor.blur();
      await expect
        .poll(async () => markdownItems(await stored()), { message: "the stored Markdown" })
        .toEqual([
          [`${box}First`, null],
          [`${box}Last`, null],
          [`${box}Typed words`, `${box}Last`],
        ]);
    });
  }

  test(`probe ${surface}: no help text in the box's area at rest, in a list item and in an empty item`, async ({
    page,
  }) => {
    const { area, editor } = await open(page, surface, "- First\n- Last\n");
    await expect(area, "the area holds the editor").toContainText("Last");
    await expectNoHelpText(editor, area, "at rest");
    await placeCaretIn(editor, "after", "Last");
    await expect(editor).toBeFocused();
    await expectNoHelpText(editor, area, "with the caret in a list item");
    await page.keyboard.press("Enter");
    expect((await listItems(editor)).at(-1)?.slice(0, 2), "the item Enter made").toEqual(["", null]);
    await expect(editor).toBeFocused();
    await expectNoHelpText(editor, area, "with the caret in an empty list item");
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Backspace");
    expect(await listItems(editor), "the list items left in the emptied box").toEqual([]);
    await expect(editor, "the emptied box's text").toHaveText("");
    await expect(editor).toBeFocused();
    await expectNoHelpText(editor, area, "in an emptied box");
  });
}
