/** @stack real the document editor's list keys at a list item whose words are only a GitHub line
 *  link, which the editor draws as its snippet in a widget between the item's paragraph and its
 *  sublist: Tab, Shift+Tab and Enter at the end of the link leave the stored Markdown, the caret
 *  and the focus that the same key leaves on the same list with plain words, and one Undo takes
 *  the key back. It guards the key path of `packages/proof-editor/src/list-tab.ts` that the
 *  textareas' keys are judged against: Tab and Shift+Tab through `listTabTransaction`, and Enter
 *  through `taskEnter` and then `splitListItem`, with the widget's DOM between the paragraph and
 *  the sublist those commands move. The snippet comes through the real snippet route from the fake
 *  GitHub, and the preview is read once the page has handled every snippet answer
 *  (`snippetAnswersHandled`). */
import { randomBytes } from "node:crypto";

import { createIssue, createProject, getArtifactText, putProjectDefaultRepository } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  goFile,
  linesOf,
  snippetAnswersHandled,
  watchSnippetAnswers,
} from "./github-snippet-sources";
import { type Item, listItems, selectionInEditor } from "./list-items";
import { expect, type Locator, test } from "./test";

const REPO = "acme/p";
const PATH = "a.go";
const PLAIN = "Plain words";

/** Seeds the fake GitHub's public repository holding PATH at a commit of its own, a project whose
 *  default repository it is, so the editor's snippet read passes the project filter, and two
 *  issues of that project whose specs are one list: one with a line link to lines 10 to 12 of
 *  PATH as the third item's words, one with PLAIN there. That item has a sibling before it and a
 *  sublist, so Tab can indent it, Shift+Tab can lift it out of Parent, and Enter splits it above
 *  its sublist. */
async function seedLists() {
  const pinned = randomBytes(20).toString("hex");
  await seedFakeGithub({
    [REPO]: {
      commits: [pinned],
      contents: "read",
      installation_id: 4766,
      source_files: { [PATH]: goFile(30) },
      visibility: "PUBLIC",
    },
  });
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", REPO);
  const link = `https://github.com/${REPO}/blob/${pinned}/${PATH}#L10-L12`;
  const issueOf = async (words: string, title: string) => {
    const spec = `- Parent\n  - First\n  - ${words}\n    - Child\n`;
    const issue = await createIssue({ project: "CORE", spec, title });
    return {
      key: issue.key,
      stored: async () => (await getArtifactText(issue.primary_artifact_id)).markdown,
    };
  };
  return {
    link,
    linked: await issueOf(link, "Line link item"),
    plain: await issueOf(PLAIN, "Plain words item"),
  };
}

/** A selection end as `selectionInEditor` reads it: its paragraph's words and its offset in them. */
type Point = (string | number | null)[] | null;

/** What a key leaves in the editor beside the stored Markdown: the list items, the selection in
 *  them, and whether the editor still holds the focus. */
interface Reading {
  readonly focused: boolean;
  readonly items: Item[];
  readonly selection: { readonly anchor: Point; readonly focus: Point };
}

async function reading(editor: Locator): Promise<Reading> {
  return {
    focused: await editor.evaluate((element) => element === document.activeElement),
    items: await listItems(editor),
    selection: await selectionInEditor(editor),
  };
}

/** `read`, taken on the plain list, as the list with `link` in place of PLAIN reads: the item's
 *  words and its children's parent are the link, and a caret at the end of PLAIN stands at the end
 *  of the link. */
function withLink(read: Reading, link: string): Reading {
  const point = (at: Point): Point =>
    at?.[0] === PLAIN ? [link, at[1] === PLAIN.length ? link.length : at[1]] : at;
  return {
    focused: read.focused,
    items: read.items.map(
      ([text, parent]): Item => [text === PLAIN ? link : text, parent === PLAIN ? link : parent]
    ),
    selection: { anchor: point(read.selection.anchor), focus: point(read.selection.focus) },
  };
}

test.beforeEach(async ({ context }) => {
  await watchSnippetAnswers(context);
});

for (const key of ["Tab", "Shift+Tab", "Enter"] as const) {
  // SLOW(>=2s): opens two specs, the second until its snippet is drawn, and waits for the key's and the Undo's stored Markdown.
  test(`a GitHub line link's preview between an item and its sublist changes no list key: ${key}`, async ({
    page,
  }) => {
    const { link, linked, plain } = await seedLists();
    const editor = documentEditor(page);
    const withLinkText = (markdown: string) => markdown.replaceAll(PLAIN, () => link);

    await openSpec(page, plain.key, PLAIN);
    await placeCaret(page, "after", PLAIN);
    expect(await selectionInEditor(editor)).toEqual({
      anchor: [PLAIN, PLAIN.length],
      focus: [PLAIN, PLAIN.length],
    });
    const plainBefore = await plain.stored();
    await page.keyboard.press(key);
    await expect.poll(plain.stored, `${key} on the plain list is stored`).not.toBe(plainBefore);
    const plainAfter = await plain.stored();
    const plainRead = await reading(editor);

    await openSpec(page, linked.key, link);
    // Only the link's paragraph holds a link alone, so the one widget after a list item's
    // paragraph is its preview.
    const preview = editor.locator("li > p + [data-link-preview]");
    await expect(
      preview,
      "the link's preview between the item's paragraph and its sublist"
    ).toBeVisible();
    await snippetAnswersHandled(page);
    await expect(preview.locator("figcaption a"), "the preview's header").toHaveAttribute(
      "href",
      link
    );
    await expect(preview.locator("pre code"), "the preview's source lines").toHaveText(
      linesOf(10, 12).join("\n")
    );
    await expect(
      editor.locator("li > p + [data-link-preview] + ul > li > p"),
      "the item's sublist after the preview"
    ).toHaveText(["Child"]);
    const linkedBefore = await linked.stored();
    expect(linkedBefore, "the two lists differ only in the item's words").toBe(
      withLinkText(plainBefore)
    );
    await placeCaret(page, "after", link);
    expect(await selectionInEditor(editor)).toEqual({
      anchor: [link, link.length],
      focus: [link, link.length],
    });

    await page.keyboard.press(key);
    await expect
      .poll(linked.stored, `${key} stores the plain list's Markdown with the link as the words`)
      .toBe(withLinkText(plainAfter));
    expect(
      await reading(editor),
      `${key} leaves the items, the caret and the focus it leaves on the plain list`
    ).toEqual(withLink(plainRead, link));

    await page.keyboard.press("ControlOrMeta+z");
    await expect.poll(linked.stored, `one Undo takes ${key} back`).toBe(linkedBefore);
  });
}
