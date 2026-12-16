/** @stack real */
import { gfmItems, gfmTree } from "../web/src/__tests__/markdown-list-items";
import { createComment, createIssue, getArtifactText, getComment, getCommentBlocks, replyToCommentBlock } from "./api";
import { documentEditor, openSpec, placeCaretIn } from "./editor";
import { wordsInField } from "./issue-page-l";
import { expect, type Locator, type Page, test } from "./test";
import { boxes, caret, openBox, select } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const TWO_MARKERS = {
  before: "- Alpha\n- - Bravo",
  items: [
    ["Alpha", null, 1, null],
    ["Zed", null, 1, null],
    ["Bravo", "Zed", 2, null],
  ],
  places: ["- Alpha\n".length, "- Alpha\n- ".length],
} as const;
type TesterPath = "keys" | "insertText" | "composition" | "paste";
const testerPaths = ["keys", "insertText", "composition", "paste"] as const;
async function putWords(page: Page, field: Locator, path: TesterPath, words: string) {
  if (path === "keys") await field.pressSequentially(words);
  else if (path === "insertText") await page.keyboard.insertText(words);
  else if (path === "composition") {
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.imeSetComposition", { selectionEnd: words.length, selectionStart: words.length, text: words });
    await cdp.send("Input.insertText", { text: words });
    await cdp.detach();
  } else {
    await page.evaluate((text) => navigator.clipboard.writeText(text), words);
    await field.press("ControlOrMeta+V");
  }
}

/** A node of the tree GFM reads, as far as `richItems` looks into it. */
interface RichNode {
  readonly type: string;
  readonly value?: string;
  readonly url?: string;
  readonly alt?: string;
  readonly checked?: boolean | null;
  readonly children?: readonly RichNode[];
  readonly ordered?: boolean;
  readonly start?: number;
  readonly position?: {
    readonly start: { readonly offset?: number };
    readonly end: { readonly offset?: number };
  };
}
/** A paragraph's inline content with its links and marks, soft breaks read as spaces. */
function inline(node: RichNode): string {
  const inner = () => (node.children ?? []).map(inline).join("");
  switch (node.type) {
    case "text":
      return (node.value ?? "").replace(/[ \t]*\n[ \t]*/g, " ");
    case "inlineCode":
      return `<code>${node.value ?? ""}</code>`;
    case "break":
      return "<br>";
    case "link":
      return `<a ${node.url}>${inner()}</a>`;
    case "image":
      return `<img ${node.url} ${node.alt}>`;
    case "strong":
      return `<b>${inner()}</b>`;
    case "emphasis":
      return `<i>${inner()}</i>`;
    case "delete":
      return `<s>${inner()}</s>`;
    case "html":
      return `<html ${node.value}>`;
    default:
      return `<${node.type}>`;
  }
}
/** Each list item GFM reads in `markdown`: its first paragraph with its links and marks, trimmed,
 *  its depth, its box, and its other blocks but sublists, each a paragraph's content or a type. */
function richItems(markdown: string) {
  const items: [string, number, boolean | null, string[]][] = [];
  const walk = (node: RichNode, depth: number) => {
    const inner = node.type === "listItem" ? depth + 1 : depth;
    if (node.type === "listItem") {
      const [first, ...rest] = node.children ?? [];
      const edges = (text: string) => text.replace(/(<[abis](?: [^>]*)?>) +/g, "$1").replace(/ +(<\/[abis]>)/g, "$1").trim();
      const words = first?.type === "paragraph" ? edges((first.children ?? []).map(inline).join("")) : "";
      const blocks = (first?.type === "paragraph" ? rest : (node.children ?? []))
        .filter((child) => child.type !== "list")
        .map((child) => (child.type === "paragraph" ? (child.children ?? []).map(inline).join("").trim() : `<${child.type}>`));
      items.push([words, inner, node.checked ?? null, blocks]);
    }
    for (const child of node.children ?? []) walk(child, inner);
  };
  walk(gfmTree(markdown) as unknown as RichNode, 0);
  return items;
}

type TaskFlowReading =
  | { type: "doc" | "quote"; content: TaskFlowReading[] }
  | { type: "list"; ordered: boolean; start: number | null; content: TaskFlowReading[] }
  | { type: "item"; checked: boolean | null; content: TaskFlowReading[] }
  | { type: "paragraph"; text: string };

function emptyTaskBox(item: RichNode, markdown: string): boolean | undefined {
  if (item.checked != null) return undefined;
  const first = item.children?.[0];
  if (first?.type !== "paragraph" || first.children?.length !== 1) return undefined;
  const word = first.children[0];
  if (word.type !== "text" || (word.value !== "[ ]" && word.value !== "[x]")) return undefined;
  const start = word.position?.start.offset;
  const end = word.position?.end.offset;
  if (start === undefined || end === undefined) throw new Error("Task-flow box has no source span");
  const source = markdown.slice(start, end);
  if (source !== word.value) return undefined;
  return source === "[x]";
}

function taskFlowBoxReading(markdown: string): TaskFlowReading {
  const read = (node: RichNode): TaskFlowReading => {
    if (node.type === "paragraph") {
      const text = (node.children ?? []).map((child) => {
        if (child.type !== "text") throw new Error(`Unexpected task-flow inline node: ${child.type}`);
        return child.value ?? "";
      }).join("").trim();
      return { type: "paragraph", text };
    }
    const content = (node.children ?? []).map(read);
    if (node.type === "root") return { type: "doc", content };
    if (node.type === "blockquote") return { type: "quote", content };
    if (node.type === "list") {
      return { type: "list", ordered: node.ordered === true, start: node.ordered ? node.start ?? 1 : null, content };
    }
    if (node.type === "listItem") {
      const box = emptyTaskBox(node, markdown);
      if (content[0]?.type !== "paragraph") content.unshift({ type: "paragraph", text: "" });
      if (box !== undefined) content[0] = { type: "paragraph", text: "" };
      return { type: "item", checked: box ?? node.checked ?? null, content };
    }
    throw new Error(`Unexpected task-flow block: ${node.type}`);
  };
  return read(gfmTree(markdown) as unknown as RichNode);
}

// Empty tasks lose their checked state in stored Markdown. The editor's authorship provenance is
// no formatting; every other mark or inline node fails instead of disappearing from the comparison.
function taskFlowEditorReading(editor: Locator): Promise<TaskFlowReading> {
  return editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("The task-flow editor has no test handle");
    const doc = handle.view.state.doc;
    const read = (node: typeof doc): TaskFlowReading => {
      if (node.type.name === "paragraph") {
        let text = "";
        node.forEach((child) => {
          const marks = child.marks.filter((mark) => mark.type.name !== "proofAuthored");
          if (!child.isText || marks.length !== 0) {
            const names = marks.map((mark) => mark.type.name).join(",");
            throw new Error(`Unexpected task-flow inline content: ${child.type.name} [${names}]`);
          }
          text += child.text ?? "";
        });
        return { type: "paragraph", text: text.trim() };
      }
      const content: TaskFlowReading[] = [];
      node.forEach((child) => content.push(read(child)));
      if (node.type.name === "doc") return { type: "doc", content };
      if (node.type.name === "blockquote") return { type: "quote", content };
      if (node.type.name === "bullet_list" || node.type.name === "ordered_list") {
        const ordered = node.type.name === "ordered_list";
        const start: unknown = node.attrs.order ?? 1;
        if (ordered && (typeof start !== "number" || !Number.isSafeInteger(start))) {
          throw new Error("Unexpected task-flow list start");
        }
        return { type: "list", ordered, start: ordered ? start as number : null, content };
      }
      if (node.type.name === "list_item") {
        const checked: unknown = node.attrs.checked;
        if (checked !== null && typeof checked !== "boolean") {
          throw new Error("Unexpected task-flow checked state");
        }
        if (content[0]?.type !== "paragraph") throw new Error("Task-flow item has no first paragraph");
        return { type: "item", checked, content };
      }
      throw new Error(`Unexpected task-flow block: ${node.type.name}`);
    };
    return read(doc);
  });
}
async function textareaState(field: Locator) {
  return field.evaluate((element) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    return { focused: document.activeElement === element, sel: [element.selectionStart, element.selectionEnd], value: element.value };
  });
}

// Each box: Zed and " Zed" along four paths at both places of the two-marker line.
for (const box of [...boxes, "issue page composer"] as const) {
  test(`tester-r17: two-marker paths in the ${box}`, async ({ context, page }) => {
    test.setTimeout(8 * 60_000);
    const world = await seedWritingBoxes();
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const { field } = await openBox(page, world, box);
    const { before, items, places } = TWO_MARKERS;
    for (const words of ["Zed", " Zed"]) {
      for (const path of testerPaths) {
        for (const at of places) {
          await field.fill(before);
          await caret(field, at);
          await putWords(page, field, path, words);
          const after = await textareaState(field);
          await field.press("ControlOrMeta+z");
          const undo1 = (await textareaState(field)).value;
          console.log(`TESTER17_BOX ${JSON.stringify({ box, words, path, at, after, undo1, items: gfmItems(after.value) })}`);
          expect.soft(gfmItems(after.value), `${box} ${JSON.stringify(words)} ${path} at ${at}`).toEqual(items);
          expect.soft(after.focused, `${box} ${JSON.stringify(words)} ${path} at ${at} focus`).toBe(true);
          if (path === "insertText" || path === "paste") expect.soft(undo1, `${box} ${JSON.stringify(words)} ${path} at ${at} undo`).toBe(before);
        }
      }
    }
  });
}

// Shapes of words, each along each path, at each place of a line of two markers in several
// contexts, in the comment box. Logged for offline comparison; nothing asserted here.
const shapeContexts: { id: string; before: string; places: number[] }[] = [
  { id: "flat", before: "- Alpha\n- - Bravo", places: [8, 10] },
  { id: "first", before: "- - Bravo", places: [0, 2] },
  { id: "quoted", before: "> - Alpha\n> - - Bravo", places: [10, 12, 14] },
  { id: "nested", before: "- Alpha\n  - - Bravo", places: [8, 10, 12] },
  { id: "child", before: "- Alpha\n- - Bravo\n    - Kid", places: [8, 10] },
  { id: "three", before: "- Alpha\n- - - Bravo", places: [8, 10, 12] },
  { id: "task-inner", before: "- Alpha\n- - [ ] Bravo", places: [8, 10] },
  { id: "ordered", before: "1. Alpha\n2. 1. Bravo", places: [9, 12] },
  { id: "empty-inner", before: "- Alpha\n- - ", places: [8, 10] },
  { id: "grandchild", before: "- Alpha\n- - Bravo\n    - Kid\n      - Grand", places: [8, 10] },
  { id: "inner-cont", before: "- Alpha\n- - Bravo\n    Cont", places: [8, 10] },
  { id: "outer-para", before: "- Alpha\n- - Bravo\n\n  Para", places: [8, 10] },
  { id: "after", before: "- Alpha\n- - Bravo\n  - Second", places: [8, 10] },
];
const shapeWords = [
  "Zed", " Zed", "  Zed", "   Zed", "    Zed", "\tZed", "\nZed", "\n\nZed", " \n Zed", "Zed\n", "Zed\nMore",
  "Zed\n\nMore", "Zed\r\nMore", " Zed ", " ", "  ", "\n", "     Zed", "Zed  \nMore",
];
for (const context of shapeContexts) {
  test(`tester-r17: word shapes on a two-marker line, ${context.id}`, async ({ context: browserContext, page }) => {
    test.setTimeout(15 * 60_000);
    const world = await seedWritingBoxes();
    await browserContext.grantPermissions(["clipboard-read", "clipboard-write"]);
    const { field } = await openBox(page, world, "comment");
    for (const at of context.places) {
      for (const words of shapeWords) {
        for (const path of testerPaths) {
          if (path === "keys" && /[\t\r]/.test(words)) continue;
          await field.fill(context.before);
          await caret(field, at);
          await putWords(page, field, path, words);
          const after = await textareaState(field);
          await field.press("ControlOrMeta+z");
          const undo1 = (await textareaState(field)).value;
          console.log(`TESTER17_SHAPE ${JSON.stringify({ context: context.id, before: context.before, at, words, path, after, undo1, items: gfmItems(after.value) })}`);
        }
      }
    }
  });
}

// The newline key at the end of an item's words whose item goes on after blank lines with a
// sublist that cannot interrupt a paragraph, then More: the comment box against the editor.
const newlineBlankCases = [
  "- Alpha\n- \n- Zed\n\n  - \n- Charlie",
  "1. Alpha\n2. \n3. Zed\n\n   1. \n4. Charlie",
  "> - Alpha\n> - \n> - Zed\n>\n>   - \n> - Charlie",
  "- Alpha\n- Zed\n\n  2. Kid\n- Charlie",
  "- Alpha\n- Zed\n\n      - \n- Charlie",
  "- Alpha\n- Zed\n\n  - Kid\n- Charlie",
  "- Alpha\n- Zed\n\n  1. Kid\n- Charlie",
  "- Alpha\n- Zed\n\n  Para\n- Charlie",
  "- Alpha\n- Zed\n\n\n  - \n- Charlie",
  "- Alpha\n  - Zed\n\n    - \n- Charlie",
  "- [ ] Alpha\n- [ ] Zed\n\n  - [ ] \n- [ ] Charlie",
  "- Alpha\n- Zed\n\n  Para\n\n  - \n- Charlie",
  "9. Zed\n\n   2. Kid\n10. Charlie",
];
test("tester-r17: the newline key before a sublist after blank lines, box against editor", async ({ page }) => {
  test.setTimeout(20 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; after: string; typed: string; undo1: string; focused: boolean }[] = [];
  for (const before of newlineBlankCases) {
    await field.fill(before);
    await caret(field, before.indexOf("Zed") + 3);
    await field.press("Enter");
    const after = (await textareaState(field)).value;
    await field.pressSequentially("More");
    const typed = await textareaState(field);
    await field.fill(before);
    await caret(field, before.indexOf("Zed") + 3);
    await field.press("Enter");
    await field.press("ControlOrMeta+z");
    const undo1 = (await textareaState(field)).value;
    boxRows.push({ before, after, typed: typed.value, undo1, focused: typed.focused });
  }
  for (const row of boxRows) {
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: ["Amber","Basalt","Cobalt","Dune","Ember","Fjord","Granite","Harbor","Iris","Juniper","Kestrel","Lagoon","Meadow","Nectar","Orchid","Pumice","Quarry","Russet"][boxRows.indexOf(row)] });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Zed");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", "Zed");
    const start = await stored();
    await page.keyboard.press("Enter");
    let afterKey = start;
    await expect.poll(async () => { afterKey = await stored(); return afterKey; }).not.toEqual(start);
    await page.keyboard.type("More");
    let markdown = start;
    await expect
      .poll(async () => {
        markdown = await stored();
        return markdown.includes("More");
      })
      .toBe(true);
    console.log(`TESTER17_NEWLINE ${JSON.stringify({ ...row, boxAfterItems: gfmItems(row.after), editorAfterKey: afterKey, editorAfterItems: gfmItems(afterKey), boxItems: gfmItems(row.typed), editor: markdown, editorItems: gfmItems(markdown) })}`);
    expect.soft(gfmItems(row.after), `${JSON.stringify(row.before)} right after the key`).toEqual(gfmItems(afterKey));
    expect.soft(gfmItems(row.typed), JSON.stringify(row.before)).toEqual(gfmItems(markdown));
    expect.soft(row.undo1, `${JSON.stringify(row.before)} undo`).toBe(row.before);
  }
});

const shiftTabTwoMarkers = [
  ["- Alpha\n  - - Bravo\n  - Charlie\n- Delta", "Bravo"],
  ["1. Alpha\n   1. 1. Bravo\n   2. Charlie\n2. Delta", "Bravo"],
  ["> - Alpha\n>   - - Bravo\n>   - Charlie\n> - Delta", "Bravo"],
  ["- [ ] Alpha\n  - - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta", "Bravo"],
  ["- Alpha\n  - Bravo\n    - - Charlie\n- Delta", "Charlie"],
  ["- Alpha\n  - - Bravo\n      - Kid\n- Delta", "Bravo"],
] as const;
test("tester-r17: Shift+Tab on the inner item of an indented line of two markers, box against editor", async ({ page }) => {
  test.setTimeout(15 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; word: string; after: string; focused: boolean; undo1: string }[] = [];
  for (const [before, word] of shiftTabTwoMarkers) {
    await field.fill(before);
    await caret(field, before.indexOf(word));
    await field.press("Shift+Tab");
    const after = await textareaState(field);
    await field.press("ControlOrMeta+z");
    const undo1 = (await textareaState(field)).value;
    boxRows.push({ before, word, after: after.value, focused: after.focused, undo1 });
  }
  let n = 0;
  for (const row of boxRows) {
    n += 1;
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: ["Amber","Basalt","Cobalt","Dune","Ember","Fjord","Granite","Harbor","Iris","Juniper","Kestrel","Lagoon","Meadow","Nectar","Orchid","Pumice","Quarry","Russet"][n] });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, row.word);
    const editor = documentEditor(page);
    await placeCaretIn(editor, "before", row.word);
    const start = await stored();
    await page.keyboard.press("Shift+Tab");
    let markdown = start;
    await expect.poll(async () => { markdown = await stored(); return markdown; }, { timeout: 8000 }).not.toEqual(start).catch(() => undefined);
    console.log(`TESTER17_SHIFTTAB ${JSON.stringify({ ...row, boxItems: gfmItems(row.after), editor: markdown, editorItems: gfmItems(markdown) })}`);
    expect.soft(gfmItems(row.after), JSON.stringify(row.before)).toEqual(gfmItems(markdown));
    expect.soft(row.undo1, `${JSON.stringify(row.before)} undo`).toBe(row.before);
    expect.soft(row.focused, `${JSON.stringify(row.before)} focus`).toBe(true);
  }
});

// The newline key next to Unicode whitespace inside a mark, then Zed typed: the box against the editor.
const unicodeSplits = [
  ["- **Bold\u00A0text** Alpha\n- Charlie", "Bold\u00A0"],
  ["- **Bold\u00A0text** Alpha\n- Charlie", "Bold"],
  ["- **Bold\u3000text** Alpha\n- Charlie", "Bold\u3000"],
  ["- *em\u00A0text* Alpha\n- Charlie", "em\u00A0"],
  ["- ~~del\u00A0text~~ Alpha\n- Charlie", "del\u00A0"],
  ["- Alpha\u00A0Bravo\n- Charlie", "Alpha\u00A0"],
  ["- Alpha\u3000Bravo\n- Charlie", "Alpha"],
] as const;
test("tester-r17: the newline key next to Unicode whitespace, box against editor", async ({ page }) => {
  test.setTimeout(15 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; at: string; after: string; typed: string; undo1: string }[] = [];
  for (const [before, at] of unicodeSplits) {
    const place = before.indexOf(at) + at.length;
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    const after = (await textareaState(field)).value;
    await field.press("ControlOrMeta+z");
    const undo1 = (await textareaState(field)).value;
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    await field.pressSequentially("Zed");
    boxRows.push({ before, at, after, typed: (await textareaState(field)).value, undo1 });
  }
  const names = ["Tamarack", "Umber", "Vellum", "Wicker", "Xenon", "Yarrow", "Zinnia"];
  for (const [n, row] of boxRows.entries()) {
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: names[n] });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Charlie");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", row.at);
    const start = await stored();
    await page.keyboard.press("Enter");
    let afterKey = start;
    await expect.poll(async () => { afterKey = await stored(); return afterKey; }).not.toEqual(start);
    await page.keyboard.type("Zed");
    let typed = afterKey;
    await expect.poll(async () => { typed = await stored(); return typed.includes("Zed"); }).toBe(true);
    console.log(`TESTER17_UNICODE ${JSON.stringify({ ...row, boxAfterItems: gfmItems(row.after), editorAfterKey: afterKey, editorAfterItems: gfmItems(afterKey), boxTypedItems: gfmItems(row.typed), editorTyped: typed, editorTypedItems: gfmItems(typed) })}`);
    expect.soft(gfmItems(row.after), `${JSON.stringify(row.before)} at ${JSON.stringify(row.at)} right after the key`).toEqual(gfmItems(afterKey));
    expect.soft(row.undo1, `${JSON.stringify(row.before)} undo`).toBe(row.before);
  }
});

// Findings B and C: the newline key at the end of a line inside a link's words or destination,
// then Zed: the comment box against the document editor's Enter at the end of the link's words.
// Each row: the text, the words the box's caret stands after, the words the editor's caret stands after.
const linkLines = [
  ["- Alpha\n- [Bold\n  text](https://x.y)\n- Charlie", "Bold", "Bold"],
  ["- Alpha\n- [Bold\n](https://x.y)\n- Charlie", "Bold", "Bold"],
  ["- Alpha\n- [Docs](\n  https://x.y)\n- Charlie", "[Docs](", "Docs"],
  ["- Alpha\n- [Docs](https://x.y\n  \"Guide\")\n- Charlie", "https://x.y", "Docs"],
  ["- Alpha\n- **[Bold\n  text](https://x.y)**\n- Charlie", "Bold", "Bold"],
  ["> - Alpha\n> - [Bold\n>   text](https://x.y)\n> - Charlie", "Bold", "Bold"],
  ["1. Alpha\n2. [Bold\n   text](https://x.y)\n3. Charlie", "Bold", "Bold"],
  ["- [ ] Alpha\n- [ ] [Bold\n  text](https://x.y)\n- [ ] Charlie", "Bold", "Bold"],
  ["- Alpha\n- [Bold\\\n  text](https://x.y)\n- Charlie", "Bold\\", "Bold"],
  ["- Alpha\n- [Bold  \n  text](https://x.y)\n- Charlie", "Bold  ", "Bold"],
  ["- Alpha\n- [Bold\\\\\n  text](https://x.y)\n- Charlie", "Bold\\\\", "Bold\\"],
  ["- Alpha\n- https://x.y/a\\\n  more\n- Charlie", "https://x.y/a\\", "x.y/a"],
] as const;
test("tester-r17: the newline key at a line end inside a link, box against editor", async ({ page }) => {
  test.setTimeout(25 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; boxAt: string; editorAt: string; after: string; typed: string; undo1: string; focused: boolean }[] = [];
  for (const [before, boxAt, editorAt] of linkLines) {
    const place = before.indexOf(boxAt) + boxAt.length;
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    const after = (await textareaState(field)).value;
    await field.press("ControlOrMeta+z");
    const undo1 = (await textareaState(field)).value;
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    await field.pressSequentially("Zed");
    const typed = await textareaState(field);
    boxRows.push({ before, boxAt, editorAt, after, typed: typed.value, undo1, focused: typed.focused });
  }
  const names = ["Aspen", "Birch", "Cedar", "Dogwood", "Elm", "Fir", "Ginkgo", "Hazel", "Ilex", "Jacaranda", "Kapok", "Larch"];
  for (const [n, row] of boxRows.entries()) {
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: names[n] });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Charlie");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", row.editorAt);
    const start = await stored();
    await page.keyboard.press("Enter");
    let afterKey = start;
    await expect.poll(async () => { afterKey = await stored(); return afterKey; }).not.toEqual(start);
    await page.keyboard.type("Zed");
    let editorTyped = afterKey;
    await expect.poll(async () => { editorTyped = await stored(); return editorTyped.includes("Zed"); }).toBe(true);
    console.log(`TESTER17_LINK ${JSON.stringify({ ...row, boxAfterRich: richItems(row.after), editorAfterRich: richItems(afterKey), boxTypedRich: richItems(row.typed), editorTypedRich: richItems(editorTyped), boxAfterItems: gfmItems(row.after), editorAfterKey: afterKey, editorAfterItems: gfmItems(afterKey), boxTypedItems: gfmItems(row.typed), editorTyped, editorTypedItems: gfmItems(editorTyped) })}`);
    expect.soft(richItems(row.after), `${JSON.stringify(row.before)} right after the key`).toEqual(richItems(afterKey));
    expect.soft(richItems(row.typed), `${JSON.stringify(row.before)} after Zed`).toEqual(richItems(editorTyped));
    expect.soft(row.undo1, `${JSON.stringify(row.before)} undo`).toBe(row.before);
    expect.soft(row.focused, `${JSON.stringify(row.before)} focus`).toBe(true);
  }
});

/** Opens the editor of a comment that a reply cites, on the issue's conversation. */
async function editComment(page: Page, host: string, id: string) {
  await page.goto(`/issues/${host}/conversation`);
  const card = page.locator(`[data-turn="comment:${id}"]`);
  await card.getByRole("button", { name: "Expand thread" }).click();
  await card.getByRole("button", { exact: true, name: "Edit" }).click();
  const field = card.getByLabel("Edit comment");
  await expect(field).toBeVisible();
  return { card, field };
}

/** The ids of a comment's blocks with their text, as Dispatch stores them. */
async function blockIds(id: string) {
  return ((await getCommentBlocks(id)).blocks ?? []).map(({ id: block, text }) => ({ id: block, text }));
}

/** Drops the words of `word`, selected, at offset `at` of the field's text, with the mouse. */
async function dropAt(page: Page, word: Locator, field: Locator, at: number) {
  const text = await field.inputValue();
  await word.scrollIntoViewIfNeeded();
  await field.scrollIntoViewIfNeeded();
  await expect(word).toBeInViewport();
  await expect(field).toBeInViewport();
  const { width } = await wordsInField(field, text.slice(text.lastIndexOf("\n", at - 1) + 1, at));
  const box = await field.evaluate((element) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    const style = getComputedStyle(element);
    const rect = element.getBoundingClientRect();
    const lineHeight = style.lineHeight === "normal" ? Number.parseFloat(style.fontSize) * 1.2 : Number.parseFloat(style.lineHeight);
    return {
      left: rect.left + element.clientLeft + Number.parseFloat(style.paddingLeft) - element.scrollLeft,
      lineHeight,
      top: rect.top + element.clientTop + Number.parseFloat(style.paddingTop) - element.scrollTop,
    };
  });
  const lines = text.slice(0, at).split("\n").length;
  const place = { x: box.left + width + 1, y: box.top + box.lineHeight * (lines - 0.5) };
  await word.selectText();
  const from = await word.evaluate((element) => {
    const rect = element.getBoundingClientRect();
    return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
  });
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(place.x, place.y, { steps: 8 });
  await page.mouse.up();
}

// Finding A: words dropped at the start of a line of two markers in an edited comment, where a
// block follows the list. The list's block grows over the dropped words and the block after the
// list keeps its id, so the reply that cites it still names it. Runs in Chromium and in WebKit.
test("tester-r17: words dropped on a line of two markers in an edited comment keep each block's id @webkit", async ({ browserName, page }) => {
  test.setTimeout(5 * 60_000);
  await page.setViewportSize({ width: 1280, height: 1000 });
  const world = await seedWritingBoxes();
  await createComment(world.host, { body: "Zed" });
  const before = "- One\n- - Bravo\n\nOk";
  const comment = await createComment(world.host, { body: before });
  const start = await blockIds(comment.id);
  const ok = start.find((block) => block.text === "Ok");
  if (ok === undefined) throw new Error(`no Ok block in ${JSON.stringify(start)}`);
  const reply = await replyToCommentBlock(world.host, comment.id, ok.id, { body: "Citing Ok." }, { actor: { id: "e2e-tester-r17", kind: "session" }, as: "agent" });
  const { card, field } = await editComment(page, world.host, comment.id);
  await expect(field).toHaveValue(before);
  const word = page.getByRole("list", { name: "Conversation turns" }).getByText("Zed", { exact: true });
  await expect(word).toHaveCount(1);
  await dropAt(page, word, field, "- One\n".length);
  const dropped = await field.inputValue();
  await card.getByRole("button", { exact: true, name: "Save" }).click();
  await expect(field).toHaveCount(0);
  const saved = await blockIds(comment.id);
  const thread = await getComment(comment.id);
  const cited = (thread.replies ?? []).find((posted) => posted.id === reply.id)?.reply_block;
  console.log(`TESTER17_DROP ${JSON.stringify({ browserName, before, start, dropped, saved, cited, body: thread.comment.body })}`);
  expect.soft(dropped, "the drop puts the words on the outer item's line").toBe("- One\n- Zed\n  - Bravo\n\nOk");
  expect.soft(saved.find((block) => block.text === "Ok")?.id, "Ok keeps its id").toBe(ok.id);
  expect.soft(saved.filter((block) => block.id === ok.id).map((block) => block.text), "Ok's id names Ok alone").toEqual(["Ok"]);
  expect.soft(cited, "the reply still cites Ok").toMatchObject({ block_id: ok.id, removed: false, text: "Ok" });
});

/** Puts `text` on the clipboard by the browser's own copy from a scratch textarea. */
async function copyText(page: Page, text: string) {
  await page.evaluate((value) => {
    const area = document.createElement("textarea");
    area.id = "tester-r17-clip";
    area.value = value;
    document.body.append(area);
  }, text);
  const area = page.locator("#tester-r17-clip");
  await area.focus();
  await area.press("ControlOrMeta+a");
  await area.press("ControlOrMeta+c");
  await page.evaluate(() => document.getElementById("tester-r17-clip")?.remove());
}

// Finding D: in an edited comment, a block cut out (held), then blanks pasted alone before the
// inner marker of a line of two markers, which add nothing, then Tab. The Tab's edit carries its
// own input type, not the paste's, so no held block comes back and each kept block keeps its id.
test("tester-r17: blanks pasted alone on a line of two markers, then Tab, in an edited comment keep each block's id @webkit", async ({ browserName, page }) => {
  test.setTimeout(5 * 60_000);
  const world = await seedWritingBoxes();
  const before = "Gone\n\n- Alpha\n- - Bravo\n\nOk";
  const comment = await createComment(world.host, { body: before });
  const start = await blockIds(comment.id);
  const ok = start.find((block) => block.text === "Ok");
  if (ok === undefined) throw new Error(`no Ok block in ${JSON.stringify(start)}`);
  const reply = await replyToCommentBlock(world.host, comment.id, ok.id, { body: "Citing Ok." }, { actor: { id: "e2e-tester-r17", kind: "session" }, as: "agent" });
  const { card, field } = await editComment(page, world.host, comment.id);
  await expect(field).toHaveValue(before);
  await select(field, 0, "Gone\n\n".length);
  await field.press("ControlOrMeta+x");
  const cut = await field.inputValue();
  await copyText(page, "  ");
  await field.focus();
  await caret(field, "- Alpha\n- ".length);
  await field.press("ControlOrMeta+v");
  const pasted = await field.inputValue();
  await field.press("Tab");
  const tabbed = await textareaState(field);
  await card.getByRole("button", { exact: true, name: "Save" }).click();
  await expect(field).toHaveCount(0);
  const saved = await blockIds(comment.id);
  const thread = await getComment(comment.id);
  const cited = (thread.replies ?? []).find((posted) => posted.id === reply.id)?.reply_block;
  console.log(`TESTER17_PASTE_TAB ${JSON.stringify({ browserName, before, start, cut, pasted, tabbed, saved, cited, body: thread.comment.body })}`);
  const gone = start.find((block) => block.text === "Gone")?.id;
  const list = start.find((block) => block.text.includes("Alpha"))?.id;
  expect.soft(cut, "the cut").toBe("- Alpha\n- - Bravo\n\nOk");
  expect.soft(pasted, "the blanks add nothing").toBe(cut);
  expect.soft(tabbed.value, "Tab indents the line").toBe("- Alpha\n  - - Bravo\n\nOk");
  expect.soft(tabbed.focused, "the box keeps the focus").toBe(true);
  expect.soft(saved.map((block) => block.id), "no cut block comes back").not.toContain(gone);
  expect.soft(saved.find((block) => block.text.includes("Alpha"))?.id, "the list keeps its id").toBe(list);
  expect.soft(saved.find((block) => block.text === "Ok")?.id, "Ok keeps its id").toBe(ok.id);
  expect.soft(cited, "the reply still cites Ok").toMatchObject({ block_id: ok.id, removed: false, text: "Ok" });
});

// Finding D in the comment box: blanks pasted alone before the inner marker, then Tab, then one
// undo, which restores the text before the Tab.
test("tester-r17: blanks pasted alone on a line of two markers, then Tab and one undo, in the comment box @webkit", async ({ browserName, page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- Alpha\n- - Bravo";
  const rows: unknown[] = [];
  for (const at of TWO_MARKERS.places) {
    await field.fill(before);
    await copyText(page, "  ");
    await field.focus();
    await caret(field, at);
    await field.press("ControlOrMeta+v");
    const pasted = await textareaState(field);
    await field.press("Tab");
    const tabbed = await textareaState(field);
    await field.press("ControlOrMeta+z");
    const undo1 = await textareaState(field);
    rows.push({ at, pasted, tabbed, undo1 });
    expect.soft(pasted.value, `paste at ${at}`).toBe(before);
    expect.soft(tabbed.value, `Tab after the paste at ${at}`).toBe("- Alpha\n  - - Bravo");
    expect.soft(tabbed.focused, `focus after Tab at ${at}`).toBe(true);
    expect.soft(undo1.value, `undo after Tab at ${at}`).toBe(before);
  }
  console.log(`TESTER17_PASTE_BOX ${JSON.stringify({ browserName, rows })}`);
});

// Plan v41 finding 1: the newline key in an item's words moves the rest of the line to the new
// item; where that rest starts with block syntax, the box escapes it as the editor's writer does,
// so the new item keeps its words. Each row: the text, the words the caret stands after.
const blockStarts = [
  ["- Monday - Friday\n- Charlie", "Monday"],
  ["- Monday * Friday\n- Charlie", "Monday"],
  ["- Monday + Friday\n- Charlie", "Monday"],
  ["- Alpha ---\n- Charlie", "Alpha"],
  ["- Alpha ***\n- Charlie", "Alpha"],
  ["- Alpha # y\n- Charlie", "Alpha"],
  ["- Alpha ### y\n- Charlie", "Alpha"],
  ["- Alpha > y\n- Charlie", "Alpha"],
  ["- Alpha 1. y\n- Charlie", "Alpha"],
  ["- Alpha 3) y\n- Charlie", "Alpha"],
  ["- Alpha ```js\n- Charlie", "Alpha"],
  ["- Alpha ~~~\n- Charlie", "Alpha"],
  ["- Alpha [ ] y\n- Charlie", "Alpha"],
  ["- Alpha [x] y\n- Charlie", "Alpha"],
  ["- Alpha <div>\n- Charlie", "Alpha"],
  ["- Alpha #y\n- Charlie", "Alpha"],
  ["- Alpha 1 y\n- Charlie", "Alpha"],
  ["1. Alpha - y\n2. Charlie", "Alpha"],
  ["> - Alpha - y\n> - Charlie", "Alpha"],
  ["- [ ] Alpha - y\n- [ ] Charlie", "Alpha"],
  ["- Alpha\n  - Bravo # y\n- Charlie", "Bravo"],
] as const;
test("tester-r17: the newline key before words that start with block syntax, box against editor", async ({ page }) => {
  test.setTimeout(30 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; at: string; after: string; typed: string; undo1: string; focused: boolean }[] = [];
  for (const [before, at] of blockStarts) {
    const place = before.indexOf(at) + at.length;
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    const after = (await textareaState(field)).value;
    await field.press("ControlOrMeta+z");
    const undo1 = (await textareaState(field)).value;
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    await field.pressSequentially("Zed");
    const typed = await textareaState(field);
    boxRows.push({ before, at, after, typed: typed.value, undo1, focused: typed.focused });
  }
  for (const [n, row] of boxRows.entries()) {
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: ["Acorn", "Bramble", "Clover", "Daisy", "Fennel", "Gorse", "Heather", "Iris", "Jasmine", "Kelp", "Lichen", "Mallow", "Nettle", "Oxalis", "Poppy", "Quince", "Rowan", "Sorrel", "Thistle", "Umbel", "Violet"][n] });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Charlie");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", row.at);
    const start = await stored();
    await page.keyboard.press("Enter");
    let afterKey = start;
    await expect.poll(async () => { afterKey = await stored(); return afterKey; }).not.toEqual(start);
    await page.keyboard.type("Zed");
    let editorTyped = afterKey;
    await expect.poll(async () => { editorTyped = await stored(); return editorTyped.includes("Zed"); }).toBe(true);
    console.log(`TESTER17_BLOCKSTART ${JSON.stringify({ ...row, boxAfterRich: richItems(row.after), editorAfterRich: richItems(afterKey), boxTypedRich: richItems(row.typed), editorTypedRich: richItems(editorTyped), start, boxAfterItems: gfmItems(row.after), editorAfterKey: afterKey, editorAfterItems: gfmItems(afterKey), boxTypedItems: gfmItems(row.typed), editorTyped, editorTypedItems: gfmItems(editorTyped) })}`);
    expect.soft(richItems(row.after), `${JSON.stringify(row.before)} right after the key`).toEqual(richItems(afterKey));
    expect.soft(richItems(row.typed), `${JSON.stringify(row.before)} after Zed`).toEqual(richItems(editorTyped));
    expect.soft(row.undo1, `${JSON.stringify(row.before)} undo`).toBe(row.before);
    expect.soft(row.focused, `${JSON.stringify(row.before)} focus`).toBe(true);
  }
});

// Spec v41: a list item line is the item's marker line or a line that continues its paragraph, so
// a caret on the continuation line acts in the item for Tab, Shift-Tab and the newline key, as the
// editor does from either line. Each row: the text, the key, the words the caret stands after on
// the continuation line (the box), and the same place in the editor.
const continuationLines = [
  ["- Zero\n- Alpha\n  more\n- Bravo", "Tab", "mo"],
  ["- Zero\n- Alpha\n  more\n- Bravo", "Tab", "more"],
  ["- Zero\n- Alpha\nmore\n- Bravo", "Tab", "mo"],
  ["- Zero\n  - Alpha\n    more\n- Bravo", "Shift+Tab", "mo"],
  ["- Zero\n  - Alpha\n    more\n  - Kid\n- Bravo", "Shift+Tab", "more"],
  ["1. Zero\n2. Alpha\n   more\n3. Bravo", "Tab", "mo"],
  ["- [ ] Zero\n- [ ] Alpha\n  more\n- [ ] Bravo", "Tab", "mo"],
  ["> - Zero\n> - Alpha\n>   more\n> - Bravo", "Tab", "mo"],
  ["- Zero\n- Alpha\n  more\n- Bravo", "Enter", "more"],
  ["- Zero\n- Alpha\n  more\n- Bravo", "Enter", "mo"],
  ["- Zero\n- Alpha\nmore\n- Bravo", "Enter", "more"],
  ["1. Zero\n2. Alpha\n   more\n3. Bravo", "Enter", "more"],
  ["- [ ] Zero\n- [x] Alpha\n  more\n- [ ] Bravo", "Enter", "mo"],
  ["- Zero\n- Alpha\n  more\n  - Kid\n- Bravo", "Enter", "more"],
] as const;
test("tester-r17: a caret on a continuation line acts in its item, box against editor", async ({ page }) => {
  test.setTimeout(30 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; key: string; at: string; after: string; caretAfter: number[]; typed: string; undo1: string; focused: boolean }[] = [];
  for (const [before, key, at] of continuationLines) {
    const place = before.indexOf("\n", before.indexOf("Alpha")) + 1 + before.slice(before.indexOf("\n", before.indexOf("Alpha")) + 1).indexOf("more") + at.length;
    await field.fill(before);
    await caret(field, place);
    await field.press(key);
    const after = await textareaState(field);
    await field.press("ControlOrMeta+z");
    const undo1 = (await textareaState(field)).value;
    await field.fill(before);
    await caret(field, place);
    await field.press(key);
    await field.pressSequentially("Zed");
    const typed = await textareaState(field);
    boxRows.push({ before, key, at, after: after.value, caretAfter: after.sel, typed: typed.value, undo1, focused: typed.focused });
  }
  const names = ["Abbey", "Basin", "Canyon", "Delta", "Estuary", "Fjordland", "Glacier", "Highland", "Isthmus", "Jungle", "Karst", "Lowland", "Mesa", "Narrows"];
  for (const [n, row] of boxRows.entries()) {
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: names[n] });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Bravo");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", row.at === "more" ? "Alpha more" : "Alpha mo");
    const start = await stored();
    await page.keyboard.press(row.key);
    let afterKey = start;
    await expect.poll(async () => { afterKey = await stored(); return afterKey; }).not.toEqual(start);
    await page.keyboard.type("Zed");
    let editorTyped = afterKey;
    await expect.poll(async () => { editorTyped = await stored(); return editorTyped.includes("Zed"); }).toBe(true);
    console.log(`TESTER17_CONT ${JSON.stringify({ ...row, start, boxAfterRich: richItems(row.after), editorAfterRich: richItems(afterKey), boxTypedRich: richItems(row.typed), editorTypedRich: richItems(editorTyped), editorAfterKey: afterKey, editorTyped })}`);
    expect.soft(richItems(row.after), `${JSON.stringify(row.before)} ${row.key} right after the key`).toEqual(richItems(afterKey));
    expect.soft(richItems(row.typed), `${JSON.stringify(row.before)} ${row.key} after Zed`).toEqual(richItems(editorTyped));
    expect.soft(row.undo1, `${JSON.stringify(row.before)} ${row.key} undo`).toBe(row.before);
    expect.soft(row.focused, `${JSON.stringify(row.before)} ${row.key} focus`).toBe(true);
  }
});

// Spec v47: a line GFM reads as a row of a table is no list item line, also on an item's marker
// line, so Tab and Shift-Tab move the focus and the newline key is the browser's, as at main.
const tableRows = [
  ["- Alpha\n\n  | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo", "| 1"],
  ["- | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo", "| a"],
  ["- Alpha\n  - | a | b |\n    | - | - |\n- Bravo", "| a"],
  ["1. Alpha\n\n   | a | b |\n   | - | - |\n2. Bravo", "| a"],
] as const;
test("tester-r17: a table row inside an item is no list item line", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const rows: unknown[] = [];
  for (const [before, at] of tableRows) {
    const place = before.indexOf(at) + at.length;
    for (const key of ["Tab", "Shift+Tab"] as const) {
      await field.fill(before);
      await caret(field, place);
      await field.press(key);
      const after = await textareaState(field);
      rows.push({ before, key, after });
      expect.soft(after.value, `${JSON.stringify(before)} ${key} text`).toBe(before);
      expect.soft(after.focused, `${JSON.stringify(before)} ${key} focus moves`).toBe(false);
    }
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    const after = await textareaState(field);
    rows.push({ before, key: "Enter", after });
    expect.soft(after.value, `${JSON.stringify(before)} Enter is the browser's`).toBe(`${before.slice(0, place)}\n${before.slice(place)}`);
  }
  console.log(`TESTER17_TABLE ${JSON.stringify(rows)}`);
});

// Spec v51: a line of a heading, a quote or code inside an item is no list item line, also on the
// item's marker line, so Tab and Shift-Tab move the focus and the newline key is the browser's.
const blockLines = [
  ["- # Heading\n- Bravo", "# Head"],
  ["- Alpha\n  # Heading\n- Bravo", "# Head"],
  ["- > quoted words\n- Bravo", "> quoted"],
  ["- Alpha\n  > quoted words\n- Bravo", "> quoted"],
  ["- ```\n  code line\n  ```\n- Bravo", "code"],
  ["- Alpha\n\n      code line\n- Bravo", "code"],
  ["1. ## Heading\n2. Bravo", "## Head"],
] as const;
test("tester-r17: a heading, quote or code inside an item is no list item line", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const rows: unknown[] = [];
  for (const [before, at] of blockLines) {
    const place = before.indexOf(at) + at.length;
    for (const key of ["Tab", "Shift+Tab"] as const) {
      await field.fill(before);
      await caret(field, place);
      await field.press(key);
      const after = await textareaState(field);
      rows.push({ before, key, after });
      expect.soft(after.value, `${JSON.stringify(before)} ${key} text`).toBe(before);
      expect.soft(after.focused, `${JSON.stringify(before)} ${key} focus moves`).toBe(false);
    }
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    const after = await textareaState(field);
    rows.push({ before, key: "Enter", after });
    expect.soft(after.value, `${JSON.stringify(before)} Enter is the browser's`).toBe(`${before.slice(0, place)}\n${before.slice(place)}`);
  }
  console.log(`TESTER17_BLOCKLINE ${JSON.stringify(rows)}`);
});

// Spec v53: where Tab or Shift-Tab puts blocks into an empty item that Markdown would end at a
// blank line before them, the blank lines between go.
test("tester-r17: Tab into an empty item across a blank line drops the blank line", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- Alpha\n-\n\n- Bravo";
  await field.fill(before);
  await caret(field, before.indexOf("Bravo"));
  await field.press("Tab");
  const after = await textareaState(field);
  await field.press("ControlOrMeta+z");
  const undo1 = await textareaState(field);
  console.log(`TESTER17_EMPTYBLANK ${JSON.stringify({ before, after, undo1, items: gfmItems(after.value) })}`);
  expect.soft(gfmItems(after.value), "Bravo is the empty item's child").toEqual([
    ["Alpha", null, 1, null],
    ["", null, 1, null],
    ["Bravo", "", 2, null],
  ]);
  expect.soft(after.value, "no blank line before Bravo").not.toContain("\n\n");
  expect.soft(after.focused, "focus").toBe(true);
  expect.soft(undo1.value, "one undo").toBe(before);
});

// Spec v57: the newline key on an empty item keeps a later line where CommonMark read it by its
// leading spaces, and where no change of leading spaces keeps it, the key changes nothing.
test("tester-r17: the newline key on an empty item keeps later lines or changes nothing", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const rows: unknown[] = [];
  for (const before of ["- Alpha\n- \n\n      code", "- Alpha\n  - \n\n        code", "- Alpha\n- \n\n  more"]) {
    const place = before.indexOf("\n- ") >= 0 ? before.indexOf("\n- ") + 3 : before.indexOf("\n  - ") + 5;
    await field.fill(before);
    await caret(field, place);
    await field.press("Enter");
    const after = await textareaState(field);
    rows.push({ before, place, after, beforeItems: gfmTreeBlocks(before), afterItems: gfmTreeBlocks(after.value) });
    if (before === "- Alpha\n- \n\n      code") {
      expect.soft(after.value, `${JSON.stringify(before)} text`).toBe(before);
      expect.soft(after.focused, `${JSON.stringify(before)} focus`).toBe(true);
      expect.soft(after.sel, `${JSON.stringify(before)} caret`).toEqual([place, place]);
    } else if (before.includes("code")) {
      expect.soft(after.value === before || gfmTreeBlocks(after.value).includes("code"), `${JSON.stringify(before)} keeps the code`).toBe(true);
      if (after.value === before) {
        expect.soft(after.focused, `${JSON.stringify(before)} focus`).toBe(true);
        expect.soft(after.sel, `${JSON.stringify(before)} caret`).toEqual([place, place]);
      }
    }
  }
  console.log(`TESTER17_EMPTYKEEP ${JSON.stringify(rows)}`);
});

/** The kinds of the top-level blocks GFM reads in `markdown`, and of each list item's blocks. */
function gfmTreeBlocks(markdown: string): string {
  const out: string[] = [];
  const walk = (node: { type: string; children?: unknown[] }, depth: number) => {
    out.push(`${"  ".repeat(depth)}${node.type}`);
    for (const child of (node.children ?? []) as { type: string; children?: unknown[] }[]) if (child.type !== "text") walk(child, depth + 1);
  };
  walk(gfmTree(markdown) as unknown as { type: string; children?: unknown[] }, 0);
  return out.join("\n");
}

// Round 20 (2fb0a6c1): the push's cases, box against editor. `^` marks the box's caret; `edge` and
// `anchor` put the editor's caret at the same place (no anchor: the box alone, which must change
// nothing). A quote that opens an item on its marker line, a table header row the newline key
// would put under the new item, a task's box with words right after it, a lone box, and a
// paragraph after the list that a moved item closes the list before.
const round20 = [
  ["- Alpha\n- > - Quill^", "Enter", "after", "Quill"],
  ["- Alpha\n- > - ^Quill", "Enter", "before", "Quill"],
  ["- Alpha\n- ^> - Quill", "Enter", "before", "Quill"],
  ["- Alpha\n- > - ^Quill", "Tab", "before", "Quill"],
  ["- Alpha\n- > - Quill^", "Tab", "after", "Quill"],
  ["- Alpha\n- ^> - Quill", "Tab", "before", "Quill"],
  ["- Alpha\n- > - ^Quill", "Shift+Tab", "before", "Quill"],
  ["- Alpha\n- > - Quill^", "Shift+Tab", "after", "Quill"],
  ["- Alpha\n- ^> - Quill", "Shift+Tab", "before", "Quill"],
  ["- Alpha | ^Xeno | Yak\n  -|-\n  -|-", "Enter", "before", "Xeno"],
  ["- Alpha | ^Xeno | Yak\n  --|--\n  --|--\n  1 | 2", "Enter", "before", "Xeno"],
  ["- [x]^Zebra", "Enter", "before", "Zebra"],
  ["- [ ]^Zebra", "Enter", "before", "Zebra"],
  ["1. [x]^Zebra", "Enter", "before", "Zebra"],
  ["> - [ ]^Zebra", "Enter", "before", "Zebra"],
  ["- Alpha\n- [x]^Zebra\n- Bravo", "Enter", "before", "Zebra"],
  ["- Zero\n  - [x]^Zebra\n\n    more", "Enter", "before", "Zebra"],
  ["- [X]^Zebra", "Enter", "before", "Zebra"],
  ["- [X] ^\n\n  more", "Enter", "after", "[X]"],
  ["- [ ] Zero\n  - [ ] Alpha\n  - [x] ^\n\n    more\n- [x] Bravo", "Enter", "after", "[x]"],
  ["- Alpha\n-   ^Bravo\n\n  Para\n\n    Code", "Tab", "before", "Bravo"],
  ["- Alpha\n-\n\n  - ^Bravo\n\n  Para\n\n    Code", "Tab", "before", "Bravo"],
  ["-    Alpha\n     - ^Bravo\n\n  Para\n\n    Code", "Shift+Tab", "before", "Bravo"],
  ["- Alpha\n-   ^Bravo\n\n  Para\n\n  More", "Tab", "before", "Bravo"],
  ["- Alpha\n- ^\n\n      Code", "Enter", null, null],
  ["- Alpha\n  - ^\n\n        Code", "Enter", null, null],
] as const;
test("tester-r20: the push's cases, box against editor", async ({ page }) => {
  test.setTimeout(40 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; key: string; place: number; after: string; sel: number[]; afterFocused: boolean; typed: string; undo1: string; focused: boolean }[] = [];
  for (const [marked, key] of round20) {
    const place = marked.indexOf("^");
    const before = marked.replace("^", "");
    await field.fill(before);
    await caret(field, place);
    await field.press(key);
    const after = await textareaState(field);
    await field.press("ControlOrMeta+z");
    const undo1 = (await textareaState(field)).value;
    await field.fill(before);
    await caret(field, place);
    await field.press(key);
    await field.pressSequentially("Zed");
    const typed = await textareaState(field);
    boxRows.push({ before, key, place, after: after.value, sel: after.sel, afterFocused: after.focused, typed: typed.value, undo1, focused: typed.focused });
  }
  const names = ["Aster", "Birch", "Cedar", "Dogwood", "Elm", "Fir", "Ginkgo", "Hazel", "Ilex", "Juniper", "Kapok", "Larch", "Maple", "Neem", "Oak", "Pine", "Quassia", "Rowan", "Spruce", "Teak", "Ulmus", "Vitex", "Willow", "Xylosma", "Yew", "Zelkova"];
  for (const [n, row] of boxRows.entries()) {
    const [, , edge, anchor] = round20[n];
    const noChange = row.after === row.before;
    if (noChange) {
      expect.soft(row.sel, `${JSON.stringify(row.before)} ${row.key} caret`).toEqual([row.place, row.place]);
      expect.soft(row.afterFocused, `${JSON.stringify(row.before)} ${row.key} focus after the key`).toBe(true);
    } else {
      expect.soft(row.undo1, `${JSON.stringify(row.before)} ${row.key} undo`).toBe(row.before);
    }
    expect.soft(row.focused, `${JSON.stringify(row.before)} ${row.key} focus`).toBe(true);
    if (anchor === null || edge === null) {
      console.log(`TESTER20_ROW ${JSON.stringify({ ...row, editor: null })}`);
      expect.soft(noChange, `${JSON.stringify(row.before)} ${row.key} changes nothing`).toBe(true);
      continue;
    }
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: `Grove ${names[n]}` });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, anchor);
    const editor = documentEditor(page);
    await placeCaretIn(editor, edge, anchor);
    const start = await stored();
    await page.keyboard.press(row.key);
    let afterKey = start;
    try {
      await expect.poll(async () => { afterKey = await stored(); return afterKey; }, { timeout: 4000 }).not.toEqual(start);
    } catch {
      afterKey = await stored();
    }
    const editorFocused = await editor.evaluate((element) => element === document.activeElement || element.contains(document.activeElement));
    await page.keyboard.type("Zed");
    let editorTyped: string | null = afterKey;
    try {
      await expect.poll(async () => { editorTyped = await stored(); return (editorTyped ?? "").includes("Zed"); }, { timeout: 8000 }).toBe(true);
    } catch {
      editorTyped = null;
    }
    console.log(`TESTER20_ROW ${JSON.stringify({ ...row, start, editorAfterKey: afterKey, editorTyped, editorFocused, boxAfterRich: richItems(row.after), editorAfterRich: richItems(afterKey), boxTypedRich: richItems(row.typed), editorTypedRich: editorTyped === null ? null : richItems(editorTyped) })}`);
    expect.soft(richItems(row.after), `${JSON.stringify(row.before)} ${row.key} right after the key`).toEqual(richItems(afterKey));
    if (editorTyped !== null) expect.soft(richItems(row.typed), `${JSON.stringify(row.before)} ${row.key} after Zed`).toEqual(richItems(editorTyped));
  }
});

// Round 20: an empty sublist item that Tab put right under an item's words, in an item that holds
// more after a blank line. The same keys in the box and the editor from the same start: the newline
// key after the item's words, Tab, then the newline key on the empty sublist item, then `Zed`.
const nestedFlows = [
  ["- Alpha\n\n  more", ["Enter", "Tab", "Enter"]],
  ["- Alpha\n\n      Code", ["Enter", "Tab", "Enter"]],
  ["- Alpha\n\n  more", ["Enter", "Tab", "Shift+Tab"]],
  ["- Alpha\n\n      Code", ["Enter", "Tab", "Shift+Tab"]],
  ["- Alpha\n\n  more", ["Enter", "Tab"]],
] as const;
test("tester-r20: an empty sublist item under an item's words with more after a blank line, box against editor", async ({ page }) => {
  test.setTimeout(30 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { start: string; keys: readonly string[]; steps: { value: string; sel: number[]; focused: boolean }[]; typed: string }[] = [];
  for (const [start, keys] of nestedFlows) {
    await field.fill(start);
    await caret(field, start.indexOf("Alpha") + "Alpha".length);
    const steps = [];
    for (const key of keys) {
      await field.press(key);
      steps.push(await textareaState(field));
    }
    await field.pressSequentially("Zed");
    boxRows.push({ start, keys, steps, typed: (await textareaState(field)).value });
  }
  const names = ["Basalt", "Chert", "Dolomite", "Flint", "Gneiss"];
  for (const [n, row] of boxRows.entries()) {
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.start}\n`, title: `Stone ${names[n]}` });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Alpha");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", "Alpha");
    const editorSteps: string[] = [];
    let last = await stored();
    for (const key of row.keys) {
      await page.keyboard.press(key);
      try {
        await expect.poll(async () => stored(), { timeout: 4000 }).not.toEqual(last);
      } catch {}
      last = await stored();
      editorSteps.push(last);
    }
    await page.keyboard.type("Zed");
    let editorTyped = last;
    try {
      await expect.poll(async () => { editorTyped = await stored(); return editorTyped.includes("Zed"); }, { timeout: 8000 }).toBe(true);
    } catch {}
    console.log(`TESTER20_NESTED ${JSON.stringify({ ...row, editorSteps, editorTyped, boxRich: row.steps.map((s) => richItems(s.value)), editorRich: editorSteps.map(richItems), boxTypedRich: richItems(row.typed), editorTypedRich: richItems(editorTyped) })}`);
    for (const [i, step] of row.steps.entries()) expect.soft(richItems(step.value), `${JSON.stringify(row.start)} ${row.keys.slice(0, i + 1).join(" ")}`).toEqual(richItems(editorSteps[i]));
    expect.soft(richItems(row.typed), `${JSON.stringify(row.start)} ${row.keys.join(" ")} Zed`).toEqual(richItems(editorTyped));
  }
});

// Spec v61: a line that holds only a marker and a task's box compares with the editor holding an
// empty task there, the state its own Enter makes after a task item, not `[x]` read back as words
// from stored Markdown. So each flow starts on a task item with words and makes the empty task with
// the newline key after those words, in the box and in the editor alike, then presses the key again
// on that empty task, then types `Zed`. `[X] Alpha` is a filled task; only a lone `[X]` is words.
const emptyTaskFlows = [
  ["- [ ] Zero\n  - [x] Alpha\n\n    more\n- [x] Bravo", ["Enter", "Enter"]],
  ["- [x] Alpha\n\n  more", ["Enter", "Enter"]],
  ["- [ ] Zero\n  - [x] Alpha\n\n    more\n- [x] Bravo", ["Enter"]],
  ["- [x] Alpha\n- [ ] Bravo", ["Enter", "Enter"]],
  ["- [ ] Zero\n  - [x] Alpha", ["Enter", "Enter"]],
  ["- [X] Alpha\n\n  more", ["Enter", "Enter"]],
  ["- [ ] Zero\n  - [x] Alpha\n\n    more\n- [x] Bravo", ["Enter", "Shift+Tab"]],
  ["- [x] Zero\n  - [ ] Alpha\n\n    more", ["Enter", "Shift+Tab"]],
  ["> - [ ] Zero\n>   - [x] Alpha\n>\n>     more", ["Enter", "Shift+Tab"]],
  ["- [ ] Zero\n- [x] Alpha\n\n  more", ["Enter", "Tab"]],
] as const;
// SLOW(>=2s): Compares ten real editor documents with the textarea's typing result.
test("tester-r24: a task box that the newline key empties, box against editor", async ({ page }) => {
  test.setTimeout(30 * 60_000);
  await page.addInitScript(() => { window.__dispatchEditorHandles = new WeakMap(); });
  expect(taskFlowBoxReading("- [X]\n- \\[ ]\n- [X] Alpha")).toEqual({
    type: "doc",
    content: [{
      type: "list", ordered: false, start: null,
      content: [
        { type: "item", checked: null, content: [{ type: "paragraph", text: "[X]" }] },
        { type: "item", checked: null, content: [{ type: "paragraph", text: "[ ]" }] },
        { type: "item", checked: true, content: [{ type: "paragraph", text: "Alpha" }] },
      ],
    }],
  });
  for (const source of ["- `[ ]`", "- *[ ]*", "- [ ] words"]) {
    const root = gfmTree(source) as unknown as RichNode;
    const item = root.children?.[0]?.children?.[0];
    if (item?.type !== "listItem") throw new Error("The task-flow control has no list item");
    expect(emptyTaskBox(item, source)).toBeUndefined();
  }
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { start: string; keys: readonly string[]; steps: { value: string; sel: number[]; focused: boolean }[]; typed: string }[] = [];
  for (const [start, keys] of emptyTaskFlows) {
    await field.fill(start);
    await caret(field, start.indexOf("Alpha") + "Alpha".length);
    const steps = [];
    for (const key of keys) {
      await field.press(key);
      steps.push(await textareaState(field));
    }
    await field.pressSequentially("Zed");
    boxRows.push({ start, keys, steps, typed: (await textareaState(field)).value });
  }
  const names = ["Agate", "Beryl", "Coral", "Garnet", "Jasper", "Onyx", "Peridot", "Quartz", "Ruby", "Spinel"];
  for (const [n, row] of boxRows.entries()) {
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.start}\n`, title: `Gem ${names[n]}` });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Alpha");
    const editor = documentEditor(page);
    await expect.poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) === true)).toBe(true);
    await placeCaretIn(editor, "after", "Alpha");
    const editorSteps: string[] = [];
    let last = await stored();
    for (const key of row.keys) {
      await page.keyboard.press(key);
      try {
        await expect.poll(async () => stored(), { timeout: 4000 }).not.toEqual(last);
      } catch {}
      last = await stored();
      editorSteps.push(last);
    }
    await page.keyboard.type("Zed");
    let editorTyped = last;
    try {
      await expect.poll(async () => { editorTyped = await stored(); return editorTyped.includes("Zed"); }, { timeout: 8000 }).toBe(true);
    } catch {}
    console.log(`TESTER24_EMPTYTASK ${JSON.stringify({ ...row, editorSteps, editorTyped, boxRich: row.steps.map((s) => richItems(s.value)), editorRich: editorSteps.map(richItems), boxTypedRich: richItems(row.typed), editorTypedRich: richItems(editorTyped) })}`);
    // Empty tasks have no lossless Markdown spelling: spec v62 differences (1) and (3).
    // Keep the raw key-stage states in the log; compare the filled task after typing below.
    for (const [i, step] of row.steps.entries()) {
      expect.soft(step.focused, `${JSON.stringify(row.start)} ${row.keys.slice(0, i + 1).join(" ")} focus`).toBe(true);
    }
    const editorDocument = await taskFlowEditorReading(editor);
    const boxDocument = taskFlowBoxReading(row.typed);
    console.log(`TESTER24_DOCUMENT ${JSON.stringify({ start: row.start, keys: row.keys, editorDocument, boxDocument })}`);
    expect.soft(boxDocument, `${JSON.stringify(row.start)} ${row.keys.join(" ")} Zed`).toEqual(editorDocument);
  }
});

// `[X]` is words in the editor: the newline key after `- [X] ` alone, or before it, does what the
// editor's Enter does with those words. `^` marks the box's caret; `edge` and `anchor` the editor's.
// The last field names how words typed after the key compare with the editor: exactly, or under
// spec v72 R7 difference (3), where the new item's empty first paragraph comes before `more`, so
// the textarea joins `Zed` to `more` and the editor keeps `Zed` as a paragraph of its own.
const upperBox = [
  ["- [X] ^", "Enter", "after", "[X]", "exact"],
  ["- Alpha\n- [X] ^\n- Bravo", "Enter", "after", "[X]", "exact"],
  ["- Alpha\n  - [X] ^", "Enter", "after", "[X]", "exact"],
  ["- ^[X] \n\n  more", "Enter", "before", "[X]", "exact"],
  ["- [X] ^\n\n  more", "Enter", "after", "[X]", "difference-3"],
] as const;

type Rich = ReturnType<typeof richItems>;
/** Every word of `items`, in order: each item's own words, then its other blocks'. */
const itemWords = (items: Rich) =>
  items.flatMap(([words, , , blocks]) => [words, ...blocks].join(" ").split(/\s+/).filter(Boolean));
/** How the box's items after typing `typed` compare with the editor's: `exact`, or `difference-3`
 *  where one editor item [typed, depth, box, [later, ...rest]] reads in the box as
 *  [`${typed} ${later}`, depth, box, rest] (R7 difference (3)) and every other item, depth, box and
 *  word is equal, or `fail`: a lost or added word, a changed or added item, or a changed depth. */
function compareTyped(box: Rich, editor: Rich, typed: string): "exact" | "difference-3" | "fail" {
  if (box.length !== editor.length) return "fail";
  let joined = 0;
  for (const [i, item] of box.entries()) {
    const [words, depth, checked, blocks] = item;
    const [editorWords, editorDepth, editorChecked, editorBlocks] = editor[i];
    if (depth !== editorDepth || checked !== editorChecked) return "fail";
    if (JSON.stringify(item) === JSON.stringify(editor[i])) continue;
    const [later, ...rest] = editorBlocks;
    if (editorWords !== typed || later === undefined || words !== `${typed} ${later}`) return "fail";
    if (JSON.stringify(blocks) !== JSON.stringify(rest)) return "fail";
    joined++;
  }
  if (JSON.stringify(itemWords(box)) !== JSON.stringify(itemWords(editor))) return "fail";
  return joined === 0 ? "exact" : joined === 1 ? "difference-3" : "fail";
}
test("tester-r24: an uppercase box alone, box against editor", async ({ page }) => {
  test.setTimeout(20 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const boxRows: { before: string; input: string; key: string; place: number; after: string; afterFocused: boolean; sel: number[]; typed: string; undo1: string; undoFocused: boolean; focused: boolean }[] = [];
  for (const [marked, key] of upperBox) {
    const place = marked.indexOf("^");
    const before = marked.replace("^", "");
    await field.fill(before);
    await caret(field, place);
    const input = (await textareaState(field)).value;
    expect.soft(input, `${JSON.stringify(before)} input`).toBe(before);
    await field.press(key);
    const after = await textareaState(field);
    await field.press("ControlOrMeta+z");
    const undo = await textareaState(field);
    await field.fill(before);
    await caret(field, place);
    await field.press(key);
    await field.pressSequentially("Zed");
    const typed = await textareaState(field);
    boxRows.push({ before, input, key, place, after: after.value, afterFocused: after.focused, sel: after.sel, typed: typed.value, undo1: undo.value, undoFocused: undo.focused, focused: typed.focused });
  }
  const names = ["Xenon", "Yttrium", "Zinc", "Xylem", "Yarrow"];
  for (const [n, row] of boxRows.entries()) {
    const [, , edge, anchor, expectedComparison] = upperBox[n];
    const issue = await createIssue({ force: true, project: "CORE", spec: `${row.before}\n`, title: `Element ${names[n]}` });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, anchor);
    const editor = documentEditor(page);
    await placeCaretIn(editor, edge, anchor);
    const start = await stored();
    await page.keyboard.press(row.key);
    let afterKey = start;
    try {
      await expect.poll(async () => { afterKey = await stored(); return afterKey; }, { timeout: 4000 }).not.toEqual(start);
    } catch {
      afterKey = await stored();
    }
    await page.keyboard.type("Zed");
    let editorTyped: string | null = afterKey;
    try {
      await expect.poll(async () => { editorTyped = await stored(); return (editorTyped ?? "").includes("Zed"); }, { timeout: 8000 }).toBe(true);
    } catch {
      editorTyped = null;
    }
    const boxTypedRich = richItems(row.typed);
    const editorTypedRich = editorTyped === null ? null : richItems(editorTyped);
    const comparison = editorTypedRich === null ? "fail" : compareTyped(boxTypedRich, editorTypedRich, "Zed");
    console.log(`TESTER24_UPPER ${JSON.stringify({ ...row, case: n + 1, start, editorAfterKey: afterKey, editorTyped, expectedComparison, comparison, boxAfterRich: richItems(row.after), editorAfterRich: richItems(afterKey), boxTypedRich, editorTypedRich })}`);
    expect.soft(richItems(row.after), `${JSON.stringify(row.before)} right after the key`).toEqual(richItems(afterKey));
    expect.soft(editorTyped, `${JSON.stringify(row.before)} editor words must be observed`).not.toBeNull();
    if (editorTypedRich !== null) {
      if (expectedComparison === "difference-3") {
        // This allowance belongs only to case 5 and its exact input. No other assertion is waived.
        expect.soft(row.before, "difference (3) case input").toBe("- [X] \n\n  more");
        expect.soft(comparison, "case 5: only the paragraph boundary differs").toBe("difference-3");
        expect.soft(itemWords(boxTypedRich), "case 5: every word in order").toEqual(itemWords(editorTypedRich));
        expect.soft(boxTypedRich.map(([, depth, checked]) => [depth, checked]), "case 5: item count, depths and task states").toEqual(editorTypedRich.map(([, depth, checked]) => [depth, checked]));
        const changes: [string, Rich][] = [];
        const lostWord = structuredClone(boxTypedRich);
        lostWord[1][0] = "Zed";
        changes.push(["word loss", lostWord]);
        const changedItem = structuredClone(boxTypedRich);
        changedItem[0][0] = "[Y]";
        changes.push(["item replacement", changedItem]);
        const changedDepth = structuredClone(boxTypedRich);
        changedDepth[1][1]++;
        changes.push(["depth change", changedDepth]);
        changes.push(["item removal", boxTypedRich.slice(1)]);
        changes.push(["added item", [...boxTypedRich, ["Extra", 1, null, []]]]);
        for (const [name, variant] of changes) {
          const result = compareTyped(variant, editorTypedRich, "Zed");
          console.log(`TESTER24_UPPER_CONTROL ${JSON.stringify({ name, variant, editorTypedRich, result })}`);
          expect.soft(result, `difference (3) rejects ${name}`).toBe("fail");
        }
      } else {
        expect.soft(boxTypedRich, `${JSON.stringify(row.before)} after Zed`).toEqual(editorTypedRich);
        expect.soft(comparison, `${JSON.stringify(row.before)} exact comparison`).toBe("exact");
      }
    }
    expect.soft(row.undo1, `${JSON.stringify(row.before)} undo`).toBe(row.before);
    expect.soft(row.focused, `${JSON.stringify(row.before)} focus`).toBe(true);
    expect.soft(row.afterFocused, `${JSON.stringify(row.before)} focus after the key`).toBe(true);
    expect.soft(row.undoFocused, `${JSON.stringify(row.before)} focus after Undo`).toBe(true);
  }
});

// The moved block's contents, wherever it stands: the code whose value is `x`, the quote that
// opens with `q`, or the list whose first item is `c` or `Charlie`, as JSON with no positions.
function lastMovedBlock(markdown: string): string {
  type Node = { type: string; value?: string; children?: Node[] };
  const text = (node: Node): string => node.value ?? (node.children ?? []).map(text).join("");
  const isMoved = (node: Node) =>
    (node.type === "code" && node.value === "x") ||
    (node.type === "blockquote" && text(node).startsWith("q")) ||
    (node.type === "list" && ["c", "Charlie"].includes(text((node.children ?? [])[0]?.children?.[0] ?? { type: "none" })));
  let found: Node | undefined;
  const walk = (node: Node) => {
    if (isMoved(node)) found = node;
    for (const child of node.children ?? []) walk(child);
  };
  walk(gfmTree(markdown) as unknown as Node);
  return JSON.stringify(found ?? null, (key, value) => (key === "position" ? undefined : value));
}

const movedBlockCases = [
  ["Enter", "code", "- a\n  - b\n  - ^\n\n    ```\n  x\n    ```", "- a\n  - b\n- \n- - \n  ```\n  x\n  ```"],
  ["Enter", "blockquote", "- a\n  - b\n  - ^\n\n    > q\n  > r", "- a\n  - b\n- \n- - \n  > q\n  > r"],
  ["Enter", "list", "- a\n  - b\n  - ^\n\n    * c\n  * d\n\n    dd", "- a\n  - b\n- \n- - \n  * c\n  * d\n\n    dd"],
  ["Tab", "code", "- p\n  - ^a\n    - k\n  -^\n\n    ```\n  x\n    ```", "- p\n  - a\n    - k\n    - \n\n  ```\n  x\n  ```"],
  ["Tab", "blockquote", "- p\n  - ^a\n    - k\n  -^\n\n    > q\n  > r", "- p\n  - a\n    - k\n    - \n\n  > q\n  > r"],
  ["Tab", "list", "- p\n  - ^a\n    - k\n  -^\n\n    * Charlie\n  * Delta\n\n    more", "- p\n  - a\n    - k\n    - \n\n  * Charlie\n  * Delta\n\n    more"],
  ["Shift+Tab", "code", "-    ^a\n     - b^\n\n  ```\nx\n  ```", "-    a\n- b\n\n```\nx\n```"],
  ["Shift+Tab", "blockquote", "-    ^a\n     - b^\n\n  > q\n> r", "-    a\n- b\n\n> q\n> r"],
  ["Shift+Tab", "list", "-    ^a\n     - b^\n\n  * Charlie\n* Delta\n\n  more", "-    a\n- b\n\n* Charlie\n* Delta\n\n  more"],
] as const;

test("tester-r27: moving a block preserves each line in a real textarea", async ({ page }) => {
  test.setTimeout(15 * 60_000);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  for (const [key, kind, marked, expected] of movedBlockCases) {
    const first = marked.indexOf("^");
    const last = marked.lastIndexOf("^");
    const start = first;
    const end = last === first ? first : last - 1;
    const before = marked.replaceAll("^", "");
    const protectedBlock = lastMovedBlock(before);
    expect(JSON.parse(protectedBlock)?.type, "the input must contain the intended block").toBe(kind);
    for (const mode of last === first ? ["caret"] : ["caret", "selection"]) {
      await field.fill(before);
      await select(field, mode === "caret" ? end : start, end);
      await field.press(key);
      const after = await textareaState(field);
      await field.press("ControlOrMeta+z");
      const undo = await textareaState(field);
      console.log(`TESTER27_MOVE ${JSON.stringify({ key, kind, mode, before, after, undo, protectedBlock, afterBlock: lastMovedBlock(after.value) })}`);
      expect.soft(after.value, `${key} ${kind} ${mode} text`).toBe(expected);
      expect.soft(lastMovedBlock(after.value), `${key} ${kind} ${mode} block`).toBe(protectedBlock);
      expect.soft(after.focused, `${key} ${kind} ${mode} focus`).toBe(true);
      expect.soft(undo.value, `${key} ${kind} ${mode} undo`).toBe(before);
    }
  }
  const marked = "- a\n  - b\n  - ^\n\n    ```\n      ```\n    ```";
  const at = marked.indexOf("^");
  const before = marked.replace("^", "");
  await field.fill(before);
  await caret(field, at);
  await field.press("Enter");
  const after = await textareaState(field);
  console.log(`TESTER27_NOOP ${JSON.stringify({ before, at, after })}`);
  expect(after.value, "a fence whose meaning cannot be preserved stays unchanged").toBe(before);
  expect(after.sel, "the no-op caret").toEqual([at, at]);
  expect(after.focused, "the no-op focus").toBe(true);
});

test("tester-r27: a bare task box gets a space before typed words", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  for (const [before, checked, parent, depth] of [
    ["- [x]\n\n  more", true, null, 1],
    ["1. [ ]\n\n   more", false, null, 1],
    ["> - [x]\n>\n>   more", true, null, 1],
    ["- [ ] Zero\n  - [x]\n\n    more", true, "Zero", 2],
  ] as const) {
    const at = before.lastIndexOf("]") + 1;
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    const after = await textareaState(field);
    await field.press("ControlOrMeta+z");
    const undo = await textareaState(field);
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await field.pressSequentially("Zed");
    const typed = await textareaState(field);
    console.log(`TESTER27_BOX ${JSON.stringify({ before, at, after, undo, typed, items: gfmItems(typed.value), rich: richItems(typed.value) })}`);
    expect.soft(after.value.slice(0, after.sel[0]).endsWith("] "), `${JSON.stringify(before)} caret after a space`).toBe(true);
    expect.soft(after.sel[0], `${JSON.stringify(before)} collapsed caret`).toBe(after.sel[1]);
    expect.soft(gfmItems(typed.value).at(-1), `${JSON.stringify(before)} typed task`).toEqual(["Zed", parent, depth, checked]);
    expect.soft(richItems(typed.value).at(-1), `${JSON.stringify(before)} later paragraph`).toEqual(["Zed", depth, checked, ["more"]]);
    expect.soft(after.focused, `${JSON.stringify(before)} focus`).toBe(true);
    expect.soft(undo.value, `${JSON.stringify(before)} undo`).toBe(before);
  }
});

// SLOW(>=2s): compares a live-created empty task in the comment box and document editor.
test("task boundary: a live-created empty task lifted with Shift+Tab keeps its later paragraph", async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  const before = "- [ ] Alpha\n- [ ] Echo\n\n    - [ ] Start\n\n  Para\n- [ ] Charlie";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.indexOf("Start") + "Start".length);
  await field.press("Enter");
  await field.press("Shift+Tab");
  await field.pressSequentially("Zed");
  const box = await textareaState(field);
  expect(box.focused).toBe(true);

  const issue = await createIssue({ force: true, project: "CORE", spec: `${before}\n`, title: "Task paragraph boundary" });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Start");
  const editor = documentEditor(page);
  await placeCaretIn(editor, "after", "Start");
  await page.keyboard.press("Enter");
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.type("Zed");
  await expect.poll(stored).toContain("Zed");
  const document = await stored();
  console.log(`TASK_LIFT_BOUNDARY ${JSON.stringify({ before, box: box.value, document, boxRich: richItems(box.value), documentRich: richItems(document) })}`);
  expect(richItems(box.value)).toEqual(richItems(document));
  expect(box.value).toContain("- [ ] Zed\n\n  Para");
  await page.screenshot({ path: testInfo.outputPath("lifted-task-paragraph.png") });
});

// Round 28 (scratch): the approved read-back on the real comment box.
// SLOW(>=2s): an empty last sub-item whose parent holds a fence after its list changes nothing.
test("round28: the newline key leaves an empty sub-item before the parent's later fence unchanged", async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  const before = "- a\n  - b\n  - \n\n    ```\n  x\n    ```";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  const at = before.indexOf("  - \n") + "  - ".length;
  await caret(field, at);
  await field.press("Enter");
  const afterKey = await textareaState(field);
  console.log(`ROUND28_REFUSAL ${JSON.stringify({ before, at, afterKey })}`);
  expect(afterKey).toEqual({ focused: true, sel: [at, at], value: before });
  await page.screenshot({ path: testInfo.outputPath("round28-refusal.png") });
});

// SLOW(>=2s): Tab on the empty item before an indented HTML block changes nothing, as the read-back refuses it.
test("round28: Tab on an empty item before an indented HTML block changes nothing", async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  const before = "- a\n-\n\n  <div>\n</div>";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  const at = "- a\n-".length;
  await caret(field, at);
  await field.press("Tab");
  const afterKey = await textareaState(field);
  console.log(`ROUND28_HTML ${JSON.stringify({ before, at, afterKey })}`);
  expect(afterKey).toEqual({ focused: true, sel: [at, at], value: before });
  await page.screenshot({ path: testInfo.outputPath("round28-html.png") });
});

// SLOW(>=2s): Shift+Tab puts the parent's later paragraph at the lifted item's content column.
test("round28: Shift+Tab puts the parent's later paragraph in the lifted item at its content column", async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  const before = "-   Alpha\n    - Bravo\n\n    Para";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.indexOf("Bravo"));
  await field.press("Shift+Tab");
  const afterKey = await textareaState(field);
  console.log(`ROUND28_LIFT ${JSON.stringify({ before, afterKey, rich: richItems(afterKey.value) })}`);
  expect(afterKey.value).toBe("-   Alpha\n- Bravo\n\n  Para");
  expect(richItems(afterKey.value)).toEqual([
    ["Alpha", 1, null, []],
    ["Bravo", 1, null, ["Para"]],
  ]);
  expect(afterKey.focused).toBe(true);
  await page.screenshot({ path: testInfo.outputPath("round28-lift.png") });
});
// SLOW(>=2s): a bare checked box gets its space, so typed words are the checked task's, as in the document editor.
test("round27: the newline key gives a bare task box its space before typed words", async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  const before = "- [x]\n\n  more";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, "- [x]".length);
  await field.press("Enter");
  const afterKey = await textareaState(field);
  await field.pressSequentially("Zed");
  const typed = await textareaState(field);
  console.log(`ROUND27_BOX ${JSON.stringify({ before, afterKey, typed, items: gfmItems(typed.value), rich: richItems(typed.value) })}`);
  expect(afterKey.value).toBe("- [ ] \n- [x] \n\n  more");
  expect(afterKey.sel).toEqual(["- [ ] \n- [x] ".length, "- [ ] \n- [x] ".length]);
  expect(taskFlowBoxReading(typed.value)).toEqual({
    type: "doc",
    content: [{
      type: "list", ordered: false, start: null,
      content: [
        { type: "item", checked: false, content: [{ type: "paragraph", text: "" }] },
        { type: "item", checked: true, content: [
          { type: "paragraph", text: "Zed" },
          { type: "paragraph", text: "more" },
        ] },
      ],
    }],
  });
  await page.screenshot({ path: testInfo.outputPath("round27-box.png") });
});
// Scratch real-browser proof of the valid moves required by the current task.
const validMoves = [
  {
    name: "Tab keeps the paragraph after an item's table outside the move",
    before: "- a\n- b\n\n  | c | d |\n  | - | - |\nx | y",
    after: "- a\n  - b\n\n    | c | d |\n    | - | - |\nx | y",
    caret: "- a\n- b".length,
    key: "Tab",
  },
  {
    name: "Shift+Tab indents the adopted paragraph under the lifted ordered item",
    before: "- Alpha\n  1. Bravo\n\n  para",
    after: "- Alpha\n- Bravo\n\n  para",
    caret: "- Alpha\n  1. Bravo".length,
    key: "Shift+Tab",
  },
  {
    name: "the newline key retains the quote when its first empty item ends",
    before: "- Alpha\n> - ",
    after: "- Alpha\n>\n> ",
    caret: "- Alpha\n> - ".length,
    key: "Enter",
  },
  {
    name: "Shift+Tab removes the blank before the empty item's adopted sibling",
    before: "- Alpha\n\n  - \n\n  - Charlie",
    after: "- Alpha\n\n- \n  - Charlie",
    caret: "- Alpha\n\n  - ".length,
    key: "Shift+Tab",
  },
] as const;

for (const row of validMoves) {
  // SLOW(>=2s): each row opens a real comment box and exercises the list-key edit and native undo.
  test(`valid move: ${row.name}`, async ({ page }, testInfo) => {
    test.setTimeout(180_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(row.before);
    await caret(field, row.caret);
    await field.press(row.key);
    const afterKey = await textareaState(field);
    expect(afterKey.value).toBe(row.after);
    expect(afterKey.focused).toBe(true);
    const afterCaret = afterKey.sel[0];
    expect(afterKey.sel[1]).toBe(afterCaret);
    await page.screenshot({ path: testInfo.outputPath(`valid-move-${row.key}.png`) });
    await field.press("Control+z");
    const undone = await textareaState(field);
    expect(undone.value).toBe(row.before);
    expect(undone.focused).toBe(true);
    console.log(`VALID_MOVE ${JSON.stringify({ name: row.name, before: row.before, key: row.key, caret: row.caret, afterKey, undone })}`);
  });
}
// Scratch real-browser proof of plan v78 item 21 and the architect's caret decision (A).
const v78Moves = [
  {
    name: "Shift+Tab writes a lifted padded empty item as one space and keeps its adopted paragraph",
    before: "- Alpha\n  -    \n\n    Para",
    after: "- Alpha\n- \n    Para",
    caret: "- Alpha\n  -    ".length,
    afterCaret: "- Alpha\n-".length + 1,
    key: "Shift+Tab",
  },
  {
    name: "Shift+Tab keeps an adopted sibling under a padded empty bullet",
    before: "- Alpha\n  -    \n  - Charlie",
    after: "- Alpha\n- \n  - Charlie",
    caret: "- Alpha\n  -    ".length,
    afterCaret: "- Alpha\n-".length + 1,
    key: "Shift+Tab",
    typed: "- Alpha\n- Zed\n  - Charlie",
    typedItems: [
      ["Alpha", 1],
      ["Zed", 1],
      ["Charlie", 2],
    ],
  },
  {
    name: "Shift+Tab keeps an adopted sibling under a padded empty numbered item",
    before: "1. Alpha\n   1.   \n   2. Charlie",
    after: "1. Alpha\n2. \n   1. Charlie",
    caret: "1. Alpha\n   1.   ".length,
    afterCaret: "1. Alpha\n2.".length + 1,
    key: "Shift+Tab",
    typed: "1. Alpha\n2. Zed\n   1. Charlie",
    typedItems: [
      ["Alpha", 1],
      ["Zed", 1],
      ["Charlie", 2],
    ],
  },
  {
    name: "Shift+Tab writes a pasted tab after a lifted empty bullet as one space, and typed words keep its adopted sibling",
    before: "- Alpha\n  -\t\n  - Charlie",
    after: "- Alpha\n- \n  - Charlie",
    caret: "- Alpha\n  -\t".length,
    afterCaret: "- Alpha\n-\t".length,
    key: "Shift+Tab",
    typed: "- Alpha\n- Zed\n  - Charlie",
    typedItems: [
      ["Alpha", 1],
      ["Zed", 1],
      ["Charlie", 2],
    ],
  },
  {
    name: "Shift+Tab writes a pasted tab after a lifted empty numbered item as one space, and typed words keep its adopted sibling",
    before: "1. Alpha\n   1.\t\n   1. Charlie",
    after: "1. Alpha\n2. \n   1. Charlie",
    caret: "1. Alpha\n   1.\t".length,
    afterCaret: "1. Alpha\n2.\t".length,
    key: "Shift+Tab",
    typed: "1. Alpha\n2. Zed\n   1. Charlie",
    typedItems: [
      ["Alpha", 1],
      ["Zed", 1],
      ["Charlie", 2],
    ],
  },
  {
    name: "Tab moves a spaces-only code line with its fenced block",
    before: "- a\n- b\n\n  ```\n  x\n      \n  ```",
    after: "- a\n  - b\n\n    ```\n    x\n        \n    ```",
    caret: "- a\n- b".length,
    afterCaret: "- a\n  - b".length,
    key: "Tab",
  },
  {
    name: "Shift+Tab moves a spaces-only code line with an adopted fenced block",
    before: "1. Step\n   - sub\n\n   ```py\n   def f():\n       x = 1\n       \n       return x\n   ```",
    after: "1. Step\n2. sub\n\n   ```py\n   def f():\n       x = 1\n       \n       return x\n   ```",
    caret: "1. Step\n   - sub".length,
    afterCaret: "1. Step\n2. sub".length,
    key: "Shift+Tab",
  },
] as const;

for (const row of v78Moves) {
  // SLOW(>=2s): each row opens a real comment box and exercises a list key, typing and native undo.
  test(`v78 move: ${row.name}`, async ({ page }, testInfo) => {
    test.setTimeout(180_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(row.before);
    await caret(field, row.caret);
    await field.press(row.key);
    const afterKey = await textareaState(field);
    expect(afterKey.value).toBe(row.after);
    expect(afterKey.focused).toBe(true);
    expect(afterKey.sel).toEqual([row.afterCaret, row.afterCaret]);
    await page.screenshot({ path: testInfo.outputPath(`v78-${row.key}.png`) });
    await field.press("Control+z");
    const undone = await textareaState(field);
    expect(undone.value).toBe(row.before);
    expect(undone.focused).toBe(true);
    let typed: Awaited<ReturnType<typeof textareaState>> | undefined;
    if ("typed" in row) {
      await caret(field, row.caret);
      await field.press(row.key);
      await field.pressSequentially("Zed");
      typed = await textareaState(field);
      expect(typed.value).toBe(row.typed);
      expect(richItems(typed.value).map((item) => [item[0], item[1]])).toEqual(row.typedItems);
    }
    console.log(`V78_MOVE ${JSON.stringify({ name: row.name, before: row.before, key: row.key, caret: row.caret, afterKey, undone, typed })}`);
  });
}
