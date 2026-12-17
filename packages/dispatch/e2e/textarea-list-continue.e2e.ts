/** @stack real
 * Dispatch stores or sends the actual Markdown written in each box, while a real browser
 * preserves native insertText undo and focus. These rows press the newline key in a list: each
 * kind of list it continues, an empty item, inside an item's words, a task, item 999999999 and
 * the boxes that send on Enter, beside the document editor's Enter. */
import { fromMarkdown } from "mdast-util-from-markdown";
import {
  blockWords,
  type GfmItem,
  gfmItems,
  type MarkdownNode,
} from "../web/src/__tests__/markdown-list-items";
import { createIssue, getArtifactText } from "./api";
import { documentEditor, openSpec, placeCaretIn } from "./editor";
import { listItems, selectionInEditor } from "./list-items";
import { refPicker } from "./ref-picker";
import { expect, type Page, test } from "./textarea-list-test";
import {
  type Box,
  boxes,
  caret,
  expectCaret,
  expectSent,
  openBox,
  sendsOnEnter,
  sendTarget,
} from "./textarea-lists";
import { type BoxWorld, seedWritingBoxes } from "./writing-boxes";

/** The blocks CommonMark reads in `markdown`, in order: at its top level, or inside the node that
 *  `path`, the index of each child down from the top, reaches. A paragraph reads as its words,
 *  and any other block as its type. */
function markdownBlocks(markdown: string, ...path: number[]): string[] {
  let node: MarkdownNode | undefined = fromMarkdown(markdown);
  for (const index of path) node = node?.children?.[index];
  return blockWords(node);
}

/** The sends `page` makes from now on to `box`'s endpoint (`sendTarget`), each as its URL. */
function recordSends(page: Page, world: BoxWorld, box: Box): string[] {
  const { endpoint } = sendTarget(world, box);
  const sent: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname.endsWith(endpoint)) {
      sent.push(request.url());
    }
  });
  return sent;
}

/** Each kind of list as the newline key continues it: the first item typed, the item the key makes
 *  after it, the second item once Tab nested it under the first, the items the key makes after
 *  the second (`afterTwo`) and the third (`afterThree`), and the marker of that last empty item
 *  once the key moved it out to the first level (`outdented`). `box` is an item's box as GFM reads
 *  it, and `split` is what the key makes of `alpha` after `Br`. */
const continuations = [
  {
    kind: "bullet",
    first: "- ",
    next: "- ",
    child: "  - ",
    afterTwo: "  - ",
    afterThree: "  - ",
    outdented: "- ",
    box: null,
    alpha: "- Alpha\n- Bravo",
    split: "- Alpha\n- Br\n- avo",
  },
  {
    kind: "numbered",
    first: "1. ",
    next: "2. ",
    child: "   1. ",
    afterTwo: "   2. ",
    afterThree: "   3. ",
    outdented: "2. ",
    box: null,
    alpha: "1. Alpha\n2. Bravo",
    split: "1. Alpha\n2. Br\n3. avo",
  },
  {
    kind: "task",
    first: "- [ ] ",
    next: "- [ ] ",
    child: "  - [ ] ",
    afterTwo: "  - [ ] ",
    afterThree: "  - [ ] ",
    outdented: "- [ ] ",
    box: false,
    alpha: "- [ ] Alpha\n- [ ] Bravo",
    split: "- [ ] Alpha\n- [ ] Br\n- [ ] avo",
  },
] as const;

for (const box of [...boxes, "issue page composer"] as const) {
  for (const list of continuations) {
    // SLOW(>=2s): Opens the real writing surface, types a list with its newline key and Tab, undoes each key, then reads its stored or delivered write.
    test(`${box}: ${list.kind} list continues on the newline key, with native undo and sent Markdown`, async ({
      page,
    }) => {
      const world = await seedWritingBoxes();
      const { field, scope } = await openBox(page, world, box);
      if (box === "ask answer") {
        await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
      }
      // Enter is Send in the live composer and on the new issue page's line: Shift+Enter is their
      // newline key.
      const newline = sendsOnEnter(box) ? "Shift+Enter" : "Enter";
      const one = `${list.first}One`;
      const two = `${one}\n${list.child}Two`;
      const three = `${two}\n${list.afterTwo}Three`;
      const empty = `${three}\n${list.afterThree}`;
      const lifted = `${three}\n${list.outdented}`;
      const ended = `${three}\n\n`;
      /** The newline key at the end of `before` makes `after`, with the caret at its end. One undo
       *  takes back the key alone, with the words typed before it kept and the caret back where it
       *  stood, and the key then makes `after` again. */
      const continueList = async (before: string, after: string) => {
        await field.press(newline);
        await expect(field).toHaveValue(after);
        await expectCaret(field, after.length);
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(before);
        await expectCaret(field, before.length);
        await field.press(newline);
        await expect(field).toHaveValue(after);
      };
      // No key the row presses before its send key sends anything.
      const sent = recordSends(page, world, box);
      await field.focus();
      if (!sendsOnEnter(box)) {
        // Shift+Enter is no newline key where Enter adds a line: it adds a plain line, with no
        // marker. End, a caret key, ends the typing before it in the box's undo history, so one
        // undo takes back the line alone.
        await field.pressSequentially(one);
        await field.press("End");
        await field.press("Shift+Enter");
        await expect(field).toHaveValue(`${one}\n`);
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(one);
        await caret(field, one.length);
        await field.press("Shift+Enter");
        await field.pressSequentially("Two");
        await expect(field).toHaveValue(`${one}\nTwo`);
        await field.fill("");
      }
      // Real typing before each key, so the undo after it has typing to keep apart from the key.
      await field.pressSequentially(one);
      await continueList(one, `${one}\n${list.next}`);
      await field.pressSequentially("Two");
      await field.press("Tab");
      await expect(field).toHaveValue(two);
      await expectCaret(field, two.length);
      await continueList(two, `${two}\n${list.afterTwo}`);
      await field.pressSequentially("Three");
      await expect(field).toHaveValue(three);
      await continueList(three, empty);
      // On the empty last item of the sublist the newline key moves the item out to the first
      // level, as Shift+Tab does. On the empty item there it ends the list: the marker goes, and a
      // blank line parts the line from the list.
      await continueList(empty, lifted);
      await continueList(lifted, ended);
      // The words written there are a paragraph after the list, which keeps its three items. One
      // insertText is one input, so one undo step however long the runner takes between keys,
      // where the box's history joins typed keys into one step only while they come close together.
      const four = `${ended}Four`;
      await page.keyboard.insertText("Four");
      await expect(field).toHaveValue(four);
      const items = [
        ["One", null, 1, list.box],
        ["Two", "One", 2, list.box],
        ["Three", "One", 2, list.box],
      ];
      expect(gfmItems(three)).toEqual(items);
      expect(gfmItems(four)).toEqual(items);
      expect(markdownBlocks(four)).toEqual(["list", "Four"]);
      // Each key is an undo step of its own, after the words and before the step of the key that
      // made the empty item.
      for (const step of [ended, lifted, empty, three]) {
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(step);
      }
      await expectCaret(field, three.length);

      // Inside an item's words the newline key splits the item there: the next item, a number
      // counting on and a task getting an empty box, takes the rest of the line, and the words
      // typed next go before it.
      const inWords = list.alpha.indexOf("Bravo") + "Br".length;
      await field.fill(list.alpha);
      await caret(field, inWords);
      await field.press(newline);
      await expect(field).toHaveValue(list.split);
      await expectCaret(field, list.split.indexOf("avo"));
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(list.alpha);
      await caret(field, inWords);
      await field.press(newline);
      const zed = list.split.replace("avo", "Zedavo");
      await field.pressSequentially("Zed");
      await expect(field).toHaveValue(zed);
      expect(gfmItems(zed)).toEqual([
        ["Alpha", null, 1, list.box],
        ["Br", null, 1, list.box],
        ["Zedavo", null, 1, list.box],
      ]);

      // At the end of a list item, Enter still sends where it sends, and Ctrl/Cmd+Enter elsewhere.
      // Each earlier key is long past the task a send of its own would have left in.
      await field.fill(three);
      expect(sent).toEqual([]);
      await expectSent(page, world, box, field, three);
      // The record holds this send, so it would have held a send an earlier key made.
      expect(sent).not.toEqual([]);
    });
  }
}

// The newline key on an empty item and inside an item's words, in the comment box, as the
// document editor's Enter does there. On an empty item of the first level with an item after it,
// the key ends the list there: the marker goes, and a blank line goes between the line and each
// item before and after it, so the words typed there are a paragraph between two lists. On an
// empty item of a sublist with an item after it, the marker goes and the line stays in the parent
// item at its content column, with a blank line before and after it, so the words typed there are
// a paragraph of the parent between its two sublists. On the empty last item of a sublist the key
// moves the item out to the first level, as Shift+Tab does. Inside an item's words the key splits
// the item there: the next item takes the rest of the line, a number counting on and a task
// getting an empty box, the items after it keep their numbers, and the words typed next go before
// the moved words. The box keeps the focus, and one undo takes back the key. `path` leads from the
// top of the typed Markdown to the node whose `blocks` CommonMark reads.
for (const { after, at, before, blocks, items, path, rule, to, typed, word } of [
  {
    rule: "on an empty item of the first level between two items ends the list there",
    before: "- One\n- \n- Three",
    at: "- One\n- ".length,
    after: "- One\n\n\n\n- Three",
    to: "- One\n\n".length,
    word: "Two",
    typed: "- One\n\nTwo\n\n- Three",
    items: [
      ["One", null, 1, null],
      ["Three", null, 1, null],
    ],
    path: [],
    blocks: ["list", "Two", "list"],
  },
  {
    rule: "on an empty item of a sublist with an item after it leaves a paragraph of the parent",
    before: "- Parent\n  - Before\n  - \n  - Tail",
    at: "- Parent\n  - Before\n  - ".length,
    after: "- Parent\n  - Before\n\n  \n\n  - Tail",
    to: "- Parent\n  - Before\n\n  ".length,
    word: "Zed",
    typed: "- Parent\n  - Before\n\n  Zed\n\n  - Tail",
    items: [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
    path: [0, 0],
    blocks: ["Parent", "list", "Zed", "list"],
  },
  {
    rule: "on the empty last item of a sublist moves it out to the first level",
    before: "- Parent\n  - Before\n  - ",
    at: "- Parent\n  - Before\n  - ".length,
    after: "- Parent\n  - Before\n- ",
    to: "- Parent\n  - Before\n- ".length,
    word: "Zed",
    typed: "- Parent\n  - Before\n- Zed",
    items: [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Zed", null, 1, null],
    ],
    path: [],
    blocks: ["list"],
  },
  {
    rule: "inside a numbered item's words splits it",
    before: "1. Bravo\n2. Tail",
    at: "1. Br".length,
    after: "1. Br\n2. avo\n2. Tail",
    to: "1. Br\n2. ".length,
    word: "Zed",
    typed: "1. Br\n2. Zedavo\n2. Tail",
    items: [
      ["Br", null, 1, null],
      ["Zedavo", null, 1, null],
      ["Tail", null, 1, null],
    ],
    path: [],
    blocks: ["list"],
  },
  {
    rule: "inside a checked task's words splits it into a checked and an unchecked task",
    before: "- [x] Bravo",
    at: "- [x] Br".length,
    after: "- [x] Br\n- [ ] avo",
    to: "- [x] Br\n- [ ] ".length,
    word: "Zed",
    typed: "- [x] Br\n- [ ] Zedavo",
    items: [
      ["Br", null, 1, true],
      ["Zedavo", null, 1, false],
    ],
    path: [],
    blocks: ["list"],
  },
] as const) {
  // SLOW(>=2s): Opens a real comment, presses Enter in a list, undoes it, and types where it left the caret.
  test(`comment: the newline key ${rule}: ${JSON.stringify(before)}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expectCaret(field, to);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
    await expectCaret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await field.pressSequentially(word);
    await expect(field).toHaveValue(typed);
    expect(gfmItems(typed)).toEqual(items);
    expect(markdownBlocks(typed, ...path)).toEqual(blocks);
  });
}

for (const before of [
  "- Alpha\n- Zed\n\n  - \n- Charlie",
  "- Alpha\n- Zed\n\n  2. Kid\n- Charlie",
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment and presses Enter at the end of Zed's words
  // in each one. Zed goes on after a blank line with a sublist whose first item cannot interrupt
  // a paragraph. The editor's Enter gives the new item that sublist, and right after the key
  // CommonMark reads the box's text as the items, depths and words of the Markdown the editor
  // stores; the box keeps the focus, and one undo takes back the key.
  test(`comment: the newline key at the end of an item's words that a blank line and a sublist follow gives the new item that sublist, as the editor does: ${JSON.stringify(before)}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "Split before a sublist after a blank line",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Charlie");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", "Zed");
    const unsplit = gfmItems(await stored());
    await page.keyboard.press("Enter");
    let editorItems = unsplit;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unsplit);

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("Zed") + "Zed".length);
    await field.press("Enter");
    expect(gfmItems(await field.inputValue())).toEqual(editorItems);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): Opens a real spec and a real comment, presses Enter on the empty last task of a
// sublist in each one, types the moved item's words, and compares the items GFM reads in the
// Markdown the document stores and in the box's text. Markdown reads no empty task back as a
// task, so the spec's last task holds Tail, which the editor's own Backspace deletes. The editor's
// Enter moves the empty task out to the first level and keeps it a task with an unchecked box,
// as Shift+Tab keeps it a task and as the box's newline key writes it; the box keeps the focus.
test("comment: the newline key on the empty last task of a sublist moves it out to the first level as an unchecked task, as the editor does", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const issue = await createIssue({
    project: "CORE",
    spec: "- [ ] Parent\n  - [ ] Before\n  - [ ] Tail\n",
    title: "Lift an empty task",
  });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Tail");
  const editor = documentEditor(page);
  expect(gfmItems(await stored())).toEqual([
    ["Parent", null, 1, false],
    ["Before", "Parent", 2, false],
    ["Tail", "Parent", 2, false],
  ]);
  await placeCaretIn(editor, "after", "Tail");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["Tail", 4], focus: ["Tail", 4] });
  for (let press = 0; press < "Tail".length; press += 1) await page.keyboard.press("Backspace");
  // The last item of the sublist is empty, still a task, and holds the caret.
  await expect
    .poll(() => listItems(editor))
    .toEqual([
      ["Parent", null],
      ["Before", "Parent"],
      ["", "Parent"],
    ]);
  await expect(editor.locator("li").nth(2)).toHaveAttribute("data-item-type", "task");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
  await page.keyboard.press("Enter");
  await page.keyboard.type("Zed");
  // The document stores the edit a moment after the keys, and GFM then reads an item Zed.
  let editorItems: readonly GfmItem[] = [];
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems.some(([words]) => words === "Zed");
    })
    .toBe(true);
  expect(editorItems).toEqual([
    ["Parent", null, 1, false],
    ["Before", "Parent", 2, false],
    ["Zed", null, 1, false],
  ]);

  const { field } = await openBox(page, world, "comment");
  const before = "- [ ] Parent\n  - [ ] Before\n  - [ ] ";
  await field.fill(before);
  await caret(field, before.length);
  await field.press("Enter");
  await expect(field).toHaveValue("- [ ] Parent\n  - [ ] Before\n- [ ] ");
  await expect(field).toBeFocused();
  await field.pressSequentially("Zed");
  const typed = "- [ ] Parent\n  - [ ] Before\n- [ ] Zed";
  await expect(field).toHaveValue(typed);
  expect(gfmItems(typed)).toEqual(editorItems);
});

// SLOW(>=2s): Opens a real comment, where the newline key after item 999999998 starts item
// 999999999, the largest number CommonMark reads. A ten-digit number is no list marker, so the key
// after that item's words adds a plain line.
test("comment: after item 999999999 the newline key adds a plain line", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.focus();
  await field.pressSequentially("999999998. One");
  await field.press("Enter");
  await expect(field).toHaveValue("999999998. One\n999999999. ");
  await expectCaret(field, "999999998. One\n999999999. ".length);
  await page.keyboard.insertText("Two");
  await field.press("Enter");
  await expect(field).toHaveValue("999999998. One\n999999999. Two\n");
  await expectCaret(field, "999999998. One\n999999999. Two\n".length);
});

for (const box of ["agent live composer", "issue page composer"] as const) {
  // The picker leaves a modified Enter to the box, so Shift+Enter, the box's newline key, starts
  // the next item there too, keeps the focus and sends nothing.
  // SLOW(>=2s): Opens a real box that sends on Enter, opens its reference picker in a list item, and waits out the window a send would land in.
  test(`${box}: Shift+Enter with the reference picker open continues the list and sends nothing`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    const posts: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (request.method() === "POST" && /\/(messages|comments)$/.test(path)) posts.push(path);
    });
    await field.fill("- Parent\n- ");
    await field.pressSequentially("@zephyr");
    const zephyr = refPicker(page).getByRole("option", { name: /Zephyr bot/ });
    await expect(zephyr.first()).toBeVisible();
    await field.press("Shift+Enter");
    const continued = "- Parent\n- @zephyr\n- ";
    await expect(field).toHaveValue(continued);
    await expectCaret(field, continued.length);
    // A send leaves in the task of the key that made it, so 500 ms of real time is many frames
    // past where its request would show.
    await page.waitForTimeout(500);
    expect(posts).toEqual([]);
  });
}

/** `item` as the document stores it where the box writes an empty task, `- [ ] `, which GFM reads
 *  as an item whose words are `[ ]`: the document stores the editor's empty task as an empty
 *  plain item, `- `, since Markdown reads no empty task back as a task. */
const asStoredEmptyTask = ([words, parent, depth, box]: GfmItem): GfmItem => [
  words === "[ ]" ? "" : words,
  parent === "[ ]" ? "" : parent,
  depth,
  box,
];

for (const { after, before, keys, paragraph, quote } of [
  {
    after: "- [ ] \n- [ ]\n  words",
    before: "- [ ]\n  words",
    keys: [],
    paragraph: "words",
    quote: "words",
  },
  {
    after: "- \n- \n  - B",
    before: "- \n  - B",
    keys: ["ArrowUp"],
    paragraph: "",
    quote: "B",
  },
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment, presses Enter at the same place in each one
  // and compares their items. On a blank marker line whose item still holds content below it,
  // the newline key splits the item as the editor's Enter does: a new empty item goes above, and
  // the item keeps its box and its content. Where the item is a task, the box writes that empty
  // item as an unchecked empty task, which GFM reads as the words `[ ]`, and the document stores
  // the editor's as a plain empty item, since Markdown reads no empty task back as a task. So the
  // box's text is compared with the Markdown the document stores with that one difference taken
  // out: each item's words, parent, depth and box. The box keeps the focus, and one undo takes
  // back the key.
  test(`comment: Enter on a blank marker line splits an item that holds more as the editor does: ${JSON.stringify(before)}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "Split a blank marker line",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, quote);
    const editor = documentEditor(page);
    // The editor's caret stands where the box's will, at the start of the item's words: before
    // the task's words, or in the empty paragraph the editor gives an item that opens with its
    // sublist, one line above B.
    await placeCaretIn(editor, "before", quote);
    for (const key of keys) await page.keyboard.press(key);
    expect(await selectionInEditor(editor)).toEqual({
      anchor: [paragraph, 0],
      focus: [paragraph, 0],
    });
    const unsplit = gfmItems(await stored());
    await page.keyboard.press("Enter");
    // The document stores the split a moment after the key, and GFM then reads other items.
    let editorItems = unsplit;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unsplit);

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("\n"));
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    expect(gfmItems(after).map(asStoredEmptyTask)).toEqual(editorItems);
    await expect(field).toBeFocused();
    // The caret ends where the editor's stands, at the start of the new item's words: on its
    // marker line, after its box where it has one, or at that line's end where it holds none.
    await expectCaret(
      field,
      after.endsWith("words")
        ? after.indexOf("words")
        : after.indexOf("\n", after.indexOf("\n") + 1)
    );
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const { before, last, word } of [
  { before: "1. One\n\n   More of one\n2. Two", last: "Two", word: "One" },
  { before: "- One\n\n  - Kid\n- Two", last: "Two", word: "One" },
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment, presses Enter at the end of One's words in
  // each one and compares the items GFM reads in the box's text and in the Markdown the document
  // stores. One's later content follows a blank line. The editor's Enter splits the item there, and
  // the new item takes that content and keeps every later item; the box's newline key must do so
  // too, keep the focus, and one undo takes back the key.
  test(`comment: Enter at the end of an item whose later content follows a blank line splits it as the editor does: ${JSON.stringify(before)}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "Split an item before a blank line",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, last);
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", word);
    const unsplit = gfmItems(await stored());
    await page.keyboard.press("Enter");
    let editorItems = unsplit;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unsplit);

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("\n"));
    await field.press("Enter");
    expect(gfmItems(await field.inputValue())).toEqual(editorItems);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): Opens a real spec and a real comment, presses Enter at the end of a checked task's
// words in each one, writes the new item's words, and compares the items GFM reads in the box's
// text and in the Markdown the document stores. The editor's Enter starts an unchecked task, as
// the box's newline key does; the box keeps the focus, one undo takes back the words, and one
// more takes back the key.
test("comment: Enter at the end of a checked task's words starts an unchecked task, as the editor does", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const before = "- [x] One\n- [ ] Two";
  const issue = await createIssue({
    project: "CORE",
    spec: `${before}\n`,
    title: "Split a checked task",
  });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Two");
  const editor = documentEditor(page);
  expect(gfmItems(await stored())).toEqual([
    ["One", null, 1, true],
    ["Two", null, 1, false],
  ]);
  await placeCaretIn(editor, "after", "One");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["One", 3], focus: ["One", 3] });
  await page.keyboard.press("Enter");
  await page.keyboard.type("Zed");
  // The document stores the edit a moment after the keys, and GFM then reads an item Zed.
  let editorItems: readonly GfmItem[] = [];
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems.some(([words]) => words === "Zed");
    })
    .toBe(true);
  expect(editorItems).toEqual([
    ["One", null, 1, true],
    ["Zed", null, 1, false],
    ["Two", null, 1, false],
  ]);

  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.indexOf("\n"));
  await field.press("Enter");
  const split = "- [x] One\n- [ ] \n- [ ] Two";
  await expect(field).toHaveValue(split);
  // One insertText is one input, so one undo step however long the runner takes between keys,
  // where the box's history joins typed keys into one step only while they come close together.
  await page.keyboard.insertText("Zed");
  const typed = "- [x] One\n- [ ] Zed\n- [ ] Two";
  await expect(field).toHaveValue(typed);
  expect(gfmItems(typed)).toEqual(editorItems);
  await expect(field).toBeFocused();
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(split);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});
