/** @stack real
 * Dispatch stores the Markdown that the list keys leave in a document, a priority description and
 * an issue-page row, and serves that Markdown again when each editor reopens. An Undo in a
 * priority description takes back the reader's own edits and never a load of the stored text, and
 * there and in an issue-page row a list key is an Undo step of its own. In a document, the words
 * typed after Tab nests a new empty item land in that item, and the editor carries no help text. */
import { fromMarkdown } from "mdast-util-from-markdown";

import { itemWords, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import {
  createIssue,
  createPriority,
  createProject,
  getArtifact,
  getArtifactText,
  listPriorities,
  patchPriority,
} from "./api";
import { documentEditor, openSpec, placeCaretIn } from "./editor";
import { expectNoHelpText } from "./help-text";
import { gotoIssue } from "./issue-page";
import { blockNode, expectOpeningLanded, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { type Item, listItems, openListSpec, selectionInEditor } from "./list-items";
import { pauseClock } from "./page-clock";
import { spendPageClock } from "./round-trips";
import { expect, type Locator, type Page, type Request, test } from "./test";

/** The description Dispatch stores for the priority `id`, or "" while it stores none. */
async function storedDescription(id: string): Promise<string> {
  return (await listPriorities()).priorities?.find((row) => row.id === id)?.description ?? "";
}

for (const surface of ["document", "priority description", "issue-page row"] as const) {
  for (const kind of ["bullet", "numbered", "task"] as const) {
    // SLOW(>=2s): Drives the real editor, its undo managers and keyboard exit, then reads its saved Markdown.
    test(`${surface}: ${kind} subtree, boundary no-ops, empty item and native undo`, async ({
      page,
    }, info) => {
      const ordered = kind === "numbered";
      const task = kind === "task";
      const marker = ordered ? "10." : task ? "- [ ]" : "-";
      const child = ordered ? "1." : task ? "- [x]" : "-";
      const width = ordered ? 4 : 2;
      const indent = " ".repeat(width);
      const markdown = `${marker} Parent\n${indent}${child} Child\n${ordered ? "11." : marker} Target\n${indent}${child} Descendant\n${ordered ? "12." : marker} Tail\n\nPlain paragraph\n`;
      let editor: Locator;
      let row: Locator | undefined;
      let stored: () => Promise<string>;
      if (surface === "priority description") {
        const priority = await createPriority({
          description: markdown,
          owner: "alice",
          title: "List undo and exit",
        });
        await page.goto(`/priorities/${priority.id}`);
        editor = page.getByRole("textbox", { exact: true, name: "Description" });
        stored = () => storedDescription(priority.id);
      } else {
        await createProject({ key: "CORE", name: "Core" });
        const spec =
          surface === "document"
            ? markdown
            : `:::callout{#summary kind="note"}\nSummary.\n:::\n\n:::callout{#row-list kind="note"}\n${markdown}:::\n`;
        const issue = await createIssue({ project: "CORE", spec, title: "List undo and exit" });
        stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
        if (surface === "document") {
          await openSpec(page, issue.key, "Target");
          editor = documentEditor(page);
        } else {
          const { slug } = await getArtifact(issue.primary_artifact_id);
          await withIssuePage(page.context(), "alice");
          await gotoIssue(page, `/issues/${issue.key}/conversation`);
          await expectOpeningLanded(page);
          row = await focusRow(page, blockNode(slug, "row-list"));
          await page.keyboard.press("Enter");
          editor = row.getByRole("textbox", { name: "Document editor" });
        }
      }
      await expect(editor).toContainText("Target");
      const place = (text: string, offset = 3) =>
        placeCaretIn(editor, "after", text.slice(0, offset));
      const flat = await listItems(editor);
      await place("Target");
      const selection = await selectionInEditor(editor);
      await page.keyboard.press("Tab");
      const nested = await listItems(editor);
      expect(nested.find(([text]) => text === "Target")?.[1]).toBe("Parent");
      expect(nested.find(([text]) => text === "Descendant")?.[1]).toBe("Target");
      expect(await selectionInEditor(editor)).toEqual(selection);
      await page.keyboard.press("ControlOrMeta+z");
      expect(await listItems(editor)).toEqual(flat);
      await page.keyboard.press("Tab");
      await page.keyboard.press("Shift+Tab");
      expect(await listItems(editor)).toEqual(flat);
      await page.keyboard.press("ControlOrMeta+z");
      expect(await listItems(editor)).toEqual(nested);
      await page.keyboard.press("Shift+Tab");
      expect(await listItems(editor)).toEqual(flat);
      for (const [text, key] of [
        ["Parent", "Tab"],
        ["Target", "Shift+Tab"],
      ] as const) {
        await place(text);
        const before = await selectionInEditor(editor);
        await page.keyboard.press(key);
        await expect(editor).toBeFocused();
        expect(await listItems(editor)).toEqual(flat);
        expect(await selectionInEditor(editor)).toEqual(before);
      }
      await place("Tail", 4);
      await page.keyboard.press("Enter");
      await page.keyboard.press("Shift+Tab");
      // This synchronous list snapshot asserts the outdent result without choosing another test path.
      expect((await listItems(editor)).at(-1)?.slice(0, 2)).toEqual(["", null]);
      await expect(editor).not.toContainText("<br />");
      await expect(editor).toBeFocused();
      await page.keyboard.press("Tab");
      // This synchronous list snapshot asserts the indent result without choosing another test path.
      expect((await listItems(editor)).at(-1)?.slice(0, 2)).toEqual(["", "Tail"]);
      await expect(editor).toBeFocused();
      await page.keyboard.press("ControlOrMeta+z");
      // This synchronous list snapshot asserts the undo result without choosing another test path.
      expect((await listItems(editor)).at(-1)?.slice(0, 2)).toEqual(["", null]);
      await page.keyboard.press("ControlOrMeta+z");
      expect(await listItems(editor)).toEqual(flat);
      for (const key of ["Tab", "Shift+Tab"]) {
        await place("Plain paragraph");
        await page.keyboard.press(key);
        await expect(editor.and(page.locator(":focus"))).toHaveCount(0);
        if (row !== undefined) {
          await row.focus();
          await page.keyboard.press("Enter");
        }
        await expect(editor).toContainText("Target");
      }

      // Shift+Tab exits toward the row on the outline, and natively toward the previous control elsewhere.
      await place("Target");
      await page.keyboard.press("Control+m");
      await page.keyboard.press("Shift+Tab");
      await expect(editor.and(page.locator(":focus"))).toHaveCount(0);
      if (row !== undefined) {
        await expect(row).toBeFocused();
        await page.keyboard.press("Enter");
      }
      await expect(editor).toContainText("Target");
      await place("Target");
      await page.keyboard.press("Tab");
      const screenshot = info.outputPath(`${surface.replaceAll(" ", "-")}-${kind}.png`);
      await page.screenshot({ path: screenshot });
      await info.attach("List edit", { contentType: "image/png", path: screenshot });
      await editor.blur();
      await expect.poll(stored).toMatch(/^\s+(?:[-*+] (?:\[[ x]\] )?|\d+[.)] )Target/m);
    });
  }
}

// SLOW(>=2s): Drives a real document's Undo and Redo through Tab and Shift+Tab on a list item.
test("document: each Redo of Tab and Shift+Tab puts the caret where the key left it", async ({
  page,
}) => {
  const editor = await openListSpec(page, "- A\n  - B\n- C\n- D\n", "D");
  const flat: Item[] = [
    ["A", null],
    ["B", "A"],
    ["C", null],
    ["D", null],
  ];
  const nested: Item[] = [
    ["A", null],
    ["B", "A"],
    ["C", null],
    ["D", "C"],
  ];
  const caret = { anchor: ["D", 1], focus: ["D", 1] };
  await placeCaretIn(editor, "after", "D");
  expect(await listItems(editor)).toEqual(flat);
  expect(await selectionInEditor(editor)).toEqual(caret);
  for (const [step, key, items] of [
    ["Tab", "Tab", nested],
    ["Shift+Tab", "Shift+Tab", flat],
    ["first Undo", "ControlOrMeta+z", nested],
    ["second Undo", "ControlOrMeta+z", flat],
    ["first Redo", "ControlOrMeta+Shift+z", nested],
    ["second Redo", "ControlOrMeta+Shift+z", flat],
  ] as const) {
    await page.keyboard.press(key);
    expect(await listItems(editor), step).toEqual(items);
    expect(await selectionInEditor(editor), step).toEqual(caret);
  }
});

// SLOW(>=2s): Drives a real document through Ctrl+M, another key, then Tab in a list item.
test("the keyboard exit arms only the next key in a document", async ({ page }) => {
  const editor = await openListSpec(page, "- Parent\n- Target\n", "Target");
  await placeCaretIn(editor, "after", "Target");
  await page.keyboard.press("Control+m");
  await page.keyboard.press("ArrowLeft");
  await page.keyboard.press("Tab");
  expect(await listItems(editor)).toEqual([
    ["Parent", null],
    ["Target", "Parent"],
  ]);
  await expect(editor).toBeFocused();
});

for (const [kind, first, last] of [
  ["bullet", "-", "-"],
  ["numbered", "1.", "2."],
  ["task", "- [ ]", "- [ ]"],
] as const) {
  // SLOW(>=2s): Makes a new empty item after a real document's last list item, nests it with Tab, types in it and reads the saved Markdown.
  test(`document: ${kind} list: the words typed after Tab nests a new empty item after the last one land in that item, in the editor and stored`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: `${first} First\n${last} Last\n`,
      title: "Typing in a nested new item",
    });
    await openSpec(page, issue.key, "Last");
    const editor = documentEditor(page);
    // An item's number in a numbered list, which `listItems` reads and a bullet or task item lacks.
    const at = (number: number): [] | [number] => (kind === "numbered" ? [number] : []);
    await placeCaretIn(editor, "after", "Last");
    await page.keyboard.press("Enter");
    expect(await listItems(editor), "the item Enter made").toEqual([
      ["First", null, ...at(1)],
      ["Last", null, ...at(2)],
      ["", null, ...at(3)],
    ]);
    await page.keyboard.press("Tab");
    expect(await listItems(editor), "the item Tab nested").toEqual([
      ["First", null, ...at(1)],
      ["Last", null, ...at(2)],
      ["", "Last", ...at(1)],
    ]);
    await expect(editor, "the focus after Tab").toBeFocused();
    await page.keyboard.type("Typed words");
    const typed: Item[] = [
      ["First", null, ...at(1)],
      ["Last", null, ...at(2)],
      ["Typed words", "Last", ...at(1)],
    ];
    expect(await listItems(editor), "the words typed after Tab").toEqual(typed);
    await expect(editor, "the focus after typing").toBeFocused();
    // CommonMark reads a task item's box as the first words of the item.
    const box = kind === "task" ? "[ ] " : "";
    await expect
      .poll(
        async () => markdownItems((await getArtifactText(issue.primary_artifact_id)).markdown),
        { message: "the stored Markdown" }
      )
      .toEqual(
        typed.map(([words, parent]) => [box + words, parent === null ? null : box + parent])
      );
  });
}

// SLOW(>=2s): Opens a real document and reads its Spec panel for help text with a list of words, with the caret in a list item, in a new empty item and in an emptied document.
// The panel holds the document's editor, the editor's box and the lines the page draws under it.
// The Proof editor draws a placeholder from CSS on an empty paragraph (`data-placeholder`, its
// lib.css), which a list of words holds nowhere, so the row also reads a new empty item and an
// empty document.
test("document: no help text or help control on the editor, its box or under it", async ({
  page,
}) => {
  const editor = await openListSpec(page, "- Parent\n- Target\n", "Target");
  const panel = page.getByRole("tabpanel", { name: "Spec" });
  await expect(
    panel.getByRole("region", { exact: true, name: "Document editor" }).filter({ has: editor }),
    "the panel holds the editor's box, and the box the editor"
  ).toBeVisible();
  await expectNoHelpText(editor, panel, "at rest, with a list of words");
  await placeCaretIn(editor, "after", "Target");
  await expect(editor).toBeFocused();
  await expectNoHelpText(editor, panel, "with the caret in a list item");
  await page.keyboard.press("Enter");
  expect(await listItems(editor), "the item Enter made").toEqual([
    ["Parent", null],
    ["Target", null],
    ["", null],
  ]);
  await expect(editor).toBeFocused();
  await expectNoHelpText(editor, panel, "with the caret in an empty list item");
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Backspace");
  expect(await listItems(editor), "the list items left in the emptied document").toEqual([]);
  await expect(editor, "the emptied document's text").toHaveText("");
  await expect(editor).toBeFocused();
  await expectNoHelpText(editor, panel, "in an empty document");
});

// SLOW(>=2s): Leaves a real priority description by the keyboard exit, then reads its saved Markdown.
// The new empty item stays an empty item: its saved line is the marker alone, never `<br />`.
test("the keyboard exit leaves a new empty item's text as it was", async ({ page }) => {
  const priority = await createPriority({
    description: "- Before\n- Target\n",
    owner: "alice",
    title: "Exit with an empty item",
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText("Target");
  await placeCaretIn(editor, "after", "Target");
  await page.keyboard.press("Enter");
  await page.keyboard.press("Control+m");
  await page.keyboard.press("Shift+Tab");
  await expect(editor.and(page.locator(":focus"))).toHaveCount(0);
  const stored = () => storedDescription(priority.id);
  await expect.poll(stored).toMatch(/Target\n\S/);
  expect(await stored()).toMatch(/Target\n[-*+][ \t]*\n?$/);
  await expect(editor).not.toContainText("<br");
});

/** The list items CommonMark reads in `markdown`, as `listItems` reads an editor's: each item's
 *  own words, those of its first paragraph, and its parent item's. */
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
  walk(fromMarkdown(markdown), null);
  return items;
}

// SLOW(>=2s): Saves a real priority description with a nested empty item, then reopens it.
// A tight list writes an item's words and its sublist on consecutive lines, where the bare marker
// of an empty item would read back as more of the words, or under `-` as a heading's underline.
test("a priority description reopens a nested empty item under its parent", async ({ page }) => {
  const priority = await createPriority({
    description: "- Parent\n",
    owner: "alice",
    title: "Nested empty item",
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText("Parent");
  await placeCaretIn(editor, "after", "Parent");
  await page.keyboard.press("Enter");
  await page.keyboard.press("Tab");
  const nested: Item[] = [
    ["Parent", null],
    ["", "Parent"],
  ];
  expect(await listItems(editor)).toEqual(nested);
  await editor.blur();
  const stored = () => storedDescription(priority.id);
  // Once the description has saved, its stored Markdown reads back as the same two items.
  await expect.poll(async () => markdownItems(await stored())).toEqual(nested);
  await page.reload();
  await expect(editor).toContainText("Parent");
  expect(await listItems(editor)).toEqual(nested);
  await expect(editor.locator("h1, h2, h3, h4, h5, h6")).toHaveCount(0);
});

// SLOW(>=2s): Clears the words of a real priority description's parent item, saves and reopens it.
// The sub-item stays the child of the emptied item: the saved Markdown must not end that item
// with a blank line, after which CommonMark reads the sub-item as the next item of the outer list.
test("a priority description keeps a sub-item under its emptied parent", async ({ page }) => {
  const priority = await createPriority({
    description: "- A\n",
    owner: "alice",
    title: "Emptied parent",
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText("A");
  await placeCaretIn(editor, "after", "A");
  await page.keyboard.press("Enter");
  await page.keyboard.type("B");
  await page.keyboard.press("Enter");
  await page.keyboard.press("Tab");
  await placeCaretIn(editor, "after", "B");
  await page.keyboard.press("Backspace");
  const emptied: Item[] = [
    ["A", null],
    ["", null],
    ["", ""],
  ];
  expect(await listItems(editor)).toEqual(emptied);
  await editor.blur();
  const stored = () => storedDescription(priority.id);
  await expect.poll(async () => markdownItems(await stored())).toEqual(emptied);
  await page.reload();
  await expect(editor).toContainText("A");
  expect(await listItems(editor)).toEqual(emptied);
});

for (const [kind, description] of [
  ["bullet", "- P\n"],
  ["numbered", "1. P\n"],
] as const) {
  // SLOW(>=2s): Tabs an item into a real priority description's emptied sub-item, saves and reopens it.
  // Tab nests the item in the sub-item before it, as `sinkListItem` does, though Backspace cleared
  // that sub-item's words; the saved Markdown must keep the item there, a sub-item of the empty one.
  test(`${kind} list: a priority description keeps a sub-item that Tab moves into an emptied sub-item`, async ({
    page,
  }) => {
    const priority = await createPriority({
      description,
      owner: "alice",
      title: "Tab into an emptied sub-item",
    });
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toContainText("P");
    await placeCaretIn(editor, "after", "P");
    await page.keyboard.press("Enter");
    await page.keyboard.press("Tab");
    await page.keyboard.type("X");
    await page.keyboard.press("Enter");
    await page.keyboard.type("B");
    await placeCaretIn(editor, "after", "X");
    await page.keyboard.press("Backspace");
    await placeCaretIn(editor, "after", "B");
    await page.keyboard.press("Tab");
    const moved: Item[] = [
      ["P", null],
      ["", "P"],
      ["B", ""],
    ];
    // Each item's words and its parent's, as `markdownItems` reads them: no item numbers.
    expect((await listItems(editor)).map((item) => item.slice(0, 2))).toEqual(moved);
    await editor.blur();
    const stored = () => storedDescription(priority.id);
    // The description also saves 500 ms after typing stops, so its stored Markdown may hold an
    // earlier step first; once it has saved, it reads back as the same items.
    await expect.poll(async () => markdownItems(await stored())).toEqual(moved);
    await page.reload();
    await expect(editor).toContainText("B");
    expect((await listItems(editor)).map((item) => item.slice(0, 2))).toEqual(moved);
  });
}

/** The items `listItems` reads of one flat list of `words`, numbered from 1 where it is ordered. */
function flatItems(words: readonly string[], ordered = false): Item[] {
  return words.map((text, at): Item => (ordered ? [text, null, at + 1] : [text, null]));
}

/** The flat list the rows below open, and the items the editor draws of it. */
const LIST = "- Alpha\n- Beta\n- Gamma\n";
const LIST_ITEMS = flatItems(["Alpha", "Beta", "Gamma"]);
/** Another person's description, which the page takes in while the reader's typing is unwritten. */
const THEIRS = "- Their first\n- Their second";
const THEIRS_ITEMS = flatItems(["Their first", "Their second"]);
/** The reader's own text, which the page keeps beside the editor: `LIST` with her words after it. */
const MINE_ITEMS = flatItems(["Alpha", "Beta", "Gamma mine"]);
/** A description another person writes once the reader's last write has landed. */
const NEWER = "- Newer first\n- Newer second";
const NEWER_ITEMS = flatItems(["Newer first", "Newer second"]);

/**
 * A priority whose description is `description`, open on its own page, and its editor once that
 * shows `shown`. The page's clock is installed before the page loads, so a row can hold it
 * (`pauseClock`) and spend it (`spendPageClock`). `settle` spends five seconds of it, which fire
 * the write that waits for the typing to rest, and answers once every write of the priority the
 * page sent has ended. `leave` takes the focus out of the editor, which writes what it holds at
 * once, settles, and answers the stored description. Leaving an editor that holds the text it
 * last matched writes nothing, so the store is read once no write is out, not when it changes.
 */
async function openDescription(page: Page, title: string, description: string, shown: string) {
  const { id } = await createPriority({ description, owner: "alice", title });
  const writesOut = new Set<Request>();
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (request.method() !== "GET" && pathname === `/api/v1/priorities/${id}`) {
      writesOut.add(request);
    }
  });
  page.on("requestfinished", (request) => writesOut.delete(request));
  page.on("requestfailed", (request) => writesOut.delete(request));
  await page.clock.install();
  await page.goto(`/priorities/${id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText(shown);
  const settle = () =>
    spendPageClock(page, 5_000, () => writesOut.size, 0, "a write of the description never ended");
  // A row that then waits for another person's write lets its own write land in real time: after
  // a jump of the page's clock (`settle`) the page took in no later frame of its live socket.
  const landed = (holds: (stored: string) => boolean, message: string) =>
    expect
      .poll(async () => writesOut.size === 0 && holds(await storedDescription(id)), { message })
      .toBe(true);
  const leave = async () => {
    await editor.blur();
    await settle();
    return storedDescription(id);
  };
  return { editor, id, landed, leave, settle };
}

/** An issue whose spec holds `LIST` in a note of its own, open on the issue page with that note's
 *  row in its editor, as the surface loop above opens an issue-page row. */
async function openRowList(page: Page): Promise<Locator> {
  await createProject({ key: "CORE", name: "Core" });
  const spec = `:::callout{#summary kind="note"}\nSummary.\n:::\n\n:::callout{#row-list kind="note"}\n${LIST}:::\n`;
  const issue = await createIssue({ project: "CORE", spec, title: "List keys and Undo" });
  const { slug } = await getArtifact(issue.primary_artifact_id);
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${issue.key}/conversation`);
  await expectOpeningLanded(page);
  const row = await focusRow(page, blockNode(slug, "row-list"));
  await page.keyboard.press("Enter");
  const editor = row.getByRole("textbox", { name: "Document editor" });
  await expect(editor).toContainText("Gamma");
  return editor;
}

/**
 * Her words typed after the description's last item while another person, bob, writes `THEIRS`
 * through the API, and then her press of Use my text. The page's clock is held while she types,
 * so her typing is still unwritten when his text arrives: the page takes his text in, keeps hers
 * beside the editor and offers Use my text, which puts hers back in the editor.
 */
async function useMyTextOverTheirs(page: Page, editor: Locator, id: string): Promise<void> {
  await placeCaretIn(editor, "after", "Gamma");
  await pauseClock(page);
  await page.keyboard.type(" mine");
  await patchPriority(id, { description: THEIRS }, { login: "bob" });
  await page.clock.resume();
  const notice = page.getByRole("alert", { name: "Description, changed by another person" });
  await expect(notice).toContainText("Gamma mine");
  await expect.poll(() => listItems(editor), "his description in the editor").toEqual(THEIRS_ITEMS);
  await notice.getByRole("button", { name: "Use my text" }).click();
  await expect.poll(() => listItems(editor), "her text put back").toEqual(MINE_ITEMS);
}

/** The first edits of U1 to U4, each made as soon as the editor shows the description. */
const FIRST_EDITS: readonly {
  readonly id: string;
  readonly edit: string;
  readonly make: (page: Page, editor: Locator) => Promise<void>;
}[] = [
  {
    edit: "Enter in an item's words",
    id: "U1",
    make: async (page, editor) => {
      await placeCaretIn(editor, "after", "Be");
      await page.keyboard.press("Enter");
    },
  },
  {
    edit: "Backspace at the start of an item's words",
    id: "U2",
    make: async (page, editor) => {
      await placeCaretIn(editor, "before", "Beta");
      await page.keyboard.press("Backspace");
    },
  },
  {
    edit: "one typed letter",
    id: "U3",
    make: async (page, editor) => {
      await placeCaretIn(editor, "after", "Beta");
      await page.keyboard.type("x");
    },
  },
  {
    edit: "a pasted word",
    id: "U4",
    make: async (page, editor) => {
      await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
      await page.evaluate(() => navigator.clipboard.writeText("Pasted"));
      await placeCaretIn(editor, "after", "Beta");
      await page.keyboard.press("ControlOrMeta+v");
    },
  },
];

for (const [kind, description] of [
  ["bullet", LIST],
  ["numbered", "1. Alpha\n2. Beta\n3. Gamma\n"],
  ["task", "- [ ] Alpha\n- [ ] Beta\n- [ ] Gamma\n"],
] as const) {
  for (const { edit, id, make } of FIRST_EDITS) {
    // SLOW(>=2s): Opens a real priority description, makes its first edit, undoes it twice and reads the saved Markdown.
    test(`${id}: ${kind} list: two Undos of ${edit} made as a priority description shows its text leave the list as it opened, in the editor and stored`, async ({
      page,
    }) => {
      const opened = flatItems(["Alpha", "Beta", "Gamma"], kind === "numbered");
      const { editor, leave } = await openDescription(
        page,
        `${id} ${kind} first edit`,
        description,
        "Gamma"
      );
      expect(await listItems(editor), "the list as the editor opens").toEqual(opened);
      await make(page, editor);
      await expect.poll(() => listItems(editor), `${edit} changed no item`).not.toEqual(opened);
      for (const undo of ["first", "second"]) {
        await page.keyboard.press("ControlOrMeta+z");
        expect(await listItems(editor), `the list after the ${undo} Undo`).toEqual(opened);
      }
      expect(markdownItems(await leave()), "the stored list").toEqual(markdownItems(description));
    });
  }
}

// SLOW(>=2s): Opens a real priority description, spends a second of its clock, edits, undoes twice and reads the saved Markdown.
test("U5: two Undos of an edit made a second after a priority description shows its text leave the list as it opened, in the editor and stored", async ({
  page,
}) => {
  const { editor, leave } = await openDescription(page, "U5 edit after a second", LIST, "Gamma");
  expect(await listItems(editor), "the list as the editor opens").toEqual(LIST_ITEMS);
  // An edit within 500 ms of the step before it joins that step (prosemirror-history's
  // `newGroupDelay`), so an edit a second of the page's clock later is a step of its own.
  await page.clock.runFor(1_000);
  await placeCaretIn(editor, "after", "Beta");
  await page.keyboard.type("x");
  expect(await listItems(editor), "the typed letter").toEqual(
    flatItems(["Alpha", "Betax", "Gamma"])
  );
  await page.keyboard.press("ControlOrMeta+z");
  await page.keyboard.press("ControlOrMeta+z");
  expect(await listItems(editor), "the list after two Undos").toEqual(LIST_ITEMS);
  expect(markdownItems(await leave()), "the stored list").toEqual(LIST_ITEMS);
});

// SLOW(>=2s): Saves a real priority description, has another person save a newer one, undoes and reads the saved Markdown.
test("U6: an Undo after another person's newer description loads keeps the newer description, in the editor and stored", async ({
  page,
}) => {
  const { editor, id, landed, leave } = await openDescription(page, "U6 newer load", LIST, "Gamma");
  await placeCaretIn(editor, "after", "Beta");
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("Rewritten");
  await landed((stored) => stored.includes("Rewritten"), "the typed word saved");
  expect(await storedDescription(id), "Select All took in the whole list").not.toMatch(
    /Alpha|Beta|Gamma/
  );
  await patchPriority(id, { description: NEWER }, { login: "bob" });
  await expect.poll(() => listItems(editor), "the newer description").toEqual(NEWER_ITEMS);
  await expect(editor).toBeFocused();
  await page.keyboard.press("ControlOrMeta+z");
  expect(await listItems(editor), "the editor after the Undo").toEqual(NEWER_ITEMS);
  expect(await leave(), "the stored description").toBe(NEWER);
});

// SLOW(>=2s): Keeps a reader's text beside another person's in a real priority description, uses it, undoes and reads the saved Markdown.
test("U7: an Undo of Use my text brings back the other person's description it replaced, in the editor and stored", async ({
  page,
}) => {
  const { editor, id, leave } = await openDescription(page, "U7 use my text", LIST, "Gamma");
  await useMyTextOverTheirs(page, editor, id);
  await editor.getByText("Alpha", { exact: true }).click();
  await expect(editor).toBeFocused();
  await page.keyboard.press("ControlOrMeta+z");
  expect(await listItems(editor), "the editor after the Undo").toEqual(THEIRS_ITEMS);
  expect(markdownItems(await leave()), "the stored list").toEqual(THEIRS_ITEMS);
});

// SLOW(>=2s): Uses a reader's kept text in a real priority description, has another person save a newer one, undoes and reads the saved Markdown.
test("U8: an Undo after a newer description loads over Use my text keeps the newer description, in the editor and stored", async ({
  page,
}) => {
  const { editor, id, landed, leave } = await openDescription(
    page,
    "U8 newer over use my text",
    LIST,
    "Gamma"
  );
  await useMyTextOverTheirs(page, editor, id);
  await landed(
    (stored) => JSON.stringify(markdownItems(stored)) === JSON.stringify(MINE_ITEMS),
    "Use my text saved"
  );
  await patchPriority(id, { description: NEWER }, { login: "bob" });
  await expect.poll(() => listItems(editor), "the newer description").toEqual(NEWER_ITEMS);
  await editor.getByText("Newer first", { exact: true }).click();
  await expect(editor).toBeFocused();
  await page.keyboard.press("ControlOrMeta+z");
  expect(await listItems(editor), "the editor after the Undo").toEqual(NEWER_ITEMS);
  expect(await leave(), "the stored description").toBe(NEWER);
});

for (const surface of ["priority description", "issue-page row"] as const) {
  // SLOW(>=2s): Opens a real list editor, types, presses Enter and Undo, and reads a priority description's saved Markdown.
  test(`L1: ${surface}: one Undo right after words typed at the end of a list item and Enter takes back the Enter and keeps the words`, async ({
    page,
  }) => {
    const { editor, leave } =
      surface === "priority description"
        ? await openDescription(page, "L1 Enter after words", LIST, "Gamma")
        : { editor: await openRowList(page), leave: undefined };
    await placeCaretIn(editor, "after", "Beta");
    await page.keyboard.type(" more");
    await page.keyboard.press("Enter");
    expect(await listItems(editor), "the item Enter made").toEqual(
      flatItems(["Alpha", "Beta more", "", "Gamma"])
    );
    await page.keyboard.press("ControlOrMeta+z");
    const undone = flatItems(["Alpha", "Beta more", "Gamma"]);
    expect(await listItems(editor), "the list after the Undo").toEqual(undone);
    if (leave !== undefined) {
      expect(markdownItems(await leave()), "the stored list").toEqual(undone);
    }
  });

  // SLOW(>=2s): Opens a real list editor, types, presses Enter, Backspace and Undo, and reads a priority description's saved Markdown.
  test(`L2: ${surface}: one Undo right after words typed at the end of a list item, Enter and Backspace brings the new item back and keeps the words`, async ({
    page,
  }) => {
    const { editor, leave } =
      surface === "priority description"
        ? await openDescription(page, "L2 Backspace after Enter", LIST, "Gamma")
        : { editor: await openRowList(page), leave: undefined };
    await placeCaretIn(editor, "after", "Beta");
    await page.keyboard.type(" more");
    await page.keyboard.press("Enter");
    await page.keyboard.press("Backspace");
    expect(await listItems(editor), "the list after Backspace").toEqual(
      flatItems(["Alpha", "Beta more", "Gamma"])
    );
    await page.keyboard.press("ControlOrMeta+z");
    const undone = flatItems(["Alpha", "Beta more", "", "Gamma"]);
    expect(await listItems(editor), "the list after the Undo").toEqual(undone);
    if (leave !== undefined) {
      expect(markdownItems(await leave()), "the stored list").toEqual(undone);
    }
  });
}
