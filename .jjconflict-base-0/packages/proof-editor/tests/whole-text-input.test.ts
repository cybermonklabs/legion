import { expect, test } from "bun:test";
import { customInputRulesKey } from "@milkdown/kit/prose";
import type { Node } from "@milkdown/kit/prose/model";
import { AllSelection, type Selection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import { domObserverOf, endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret, withDomGlobals } from "./paste";

function before(doc: Node, quote: string): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const at = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (at >= 0) found = pos + at;
    return true;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

function firstEmptyTextblock(doc: Node): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (node.isTextblock) {
      if (node.content.size !== 0) throw new Error("the document's first text block holds text");
      found = pos + 1;
    }
    return true;
  });
  if (found === undefined) throw new Error("the document holds no text block");
  return found;
}

interface Place {
  caret: (doc: Node) => number;
  name: string;
  saved: (words: string) => string;
  seed: string;
}

const insideAParagraph: Place = {
  caret: (doc) => before(doc, "Bravo"),
  name: "inside a paragraph",
  saved: (words) => `Alpha ${words}Bravo\n`,
  seed: "Alpha Bravo",
};

const PLACES: Place[] = [
  {
    caret: firstEmptyTextblock,
    name: "in the outer item of - - Bravo",
    saved: (words) => `* ${words}\n  * Bravo\n`,
    seed: "- - Bravo",
  },
  {
    caret: (doc) => before(doc, "Bravo"),
    name: "at the start of a list item",
    saved: (words) => `* ${words}Bravo\n`,
    seed: "- Bravo",
  },
  insideAParagraph,
];

async function after(
  place: Place,
  put: (view: EditorView) => void
): Promise<{ markdown: string; text: string; zed: string[] }> {
  let markdown = "";
  let text = "";
  const zed: string[] = [];
  await withMarksEditor(place.seed, ({ handle, view }) => {
    placeCaret(view, place.caret(view.state.doc));
    put(view);
    markdown = handle.getMarkdown().replace(/<span data-proof="authored"[^>]*>|<\/span>/g, "");
    text = view.state.doc.textContent;
    const { doc } = view.state;
    doc.descendants((block, pos) => {
      const at = block.isTextblock ? block.textContent.indexOf("Zed") : -1;
      if (at < 0) return !block.isTextblock;
      const names = new Set<string>();
      doc.nodesBetween(pos + 1 + at, pos + 4 + at, (node) => {
        for (const mark of node.marks)
          if (mark.type.name !== "proofAuthored") names.add(mark.type.name);
      });
      zed.push(...names);
      return false;
    });
  });
  return { markdown, text, zed };
}

const MARKED = [
  ["**Zed**", "strong"],
  ["*Zed*", "emphasis"],
  ["_Zed_", "emphasis"],
  ["`Zed`", "inlineCode"],
  ["~~Zed~~", "strike_through"],
] as const;

for (const place of PLACES) {
  for (const [words, mark] of MARKED) {
    test(`${words} put in whole ${place.name} keeps Zed under its mark`, async () => {
      const { markdown, text, zed } = await after(place, (view) => typeText(view, words));
      expect(zed).toEqual([mark]);
      expect(text).not.toContain(words);
      expect(markdown).toBe(place.saved(words));
    });
  }

  test(`**Zed** put in whole ${place.name} saves what the same keys typed one by one save`, async () => {
    const keys = await after(place, (view) => {
      for (const key of "**Zed**") typeText(view, key);
    });
    const whole = await after(place, (view) => typeText(view, "**Zed**"));
    expect(whole.zed).toEqual(["strong"]);
    expect(whole).toEqual(keys);
  });

  for (const words of [
    "Zed",
    " Zed",
    "Zed ",
    "- Zed",
    "1. Zed",
    "*Zed",
    "**Zed**More",
    "x **Zed**",
  ]) {
    test(`${JSON.stringify(words)} put in whole ${place.name} stays as it came`, async () => {
      const plain = await after(place, (view) => typeText(view, words, inputRulesOf(view)));
      const whole = await after(place, (view) => typeText(view, words));
      expect(whole.text).toContain(words);
      expect(whole.markdown).toBe(plain.markdown);
    });
  }
}

test("d** put in whole after **Ze keeps Zed under the strong mark", async () => {
  const place = { ...insideAParagraph, seed: "Alpha **ZeBravo" };
  const { markdown, zed } = await after(place, (view) => typeText(view, "d**"));
  expect(zed).toEqual(["strong"]);
  expect(markdown).toBe(place.saved("**Zed**"));
});

function inputRulesOf(view: EditorView): NonNullable<EditorView["props"]["handleTextInput"]> {
  const inputRules = customInputRulesKey.get(view.state)?.props.handleTextInput;
  if (!inputRules) throw new Error("the editor runs no input rules");
  return inputRules;
}

function insertText(view: EditorView, data: string): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.someProp("handleDOMEvents", (handlers) => handlers.beforeinput?.(view, event));
  return event;
}

function compose(
  view: EditorView,
  type: "compositionend" | "compositionstart" | "compositionupdate",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type), { data });
  view.someProp("handleDOMEvents", (handlers) => handlers[type]?.(view, event));
}

function markedRuns(doc: Node): [string, string[]][][] {
  const read: [string, string[]][][] = [];
  doc.descendants((block) => {
    if (!block.isTextblock) return true;
    const runs: [string, string[]][] = [];
    block.forEach((child) => {
      const names = child.marks
        .map((mark) => mark.type.name)
        .filter((name) => name !== "proofAuthored");
      const text = child.isText ? (child.text ?? "") : "\uFFFC";
      const last = runs.at(-1);
      if (last !== undefined && last[1].join() === names.join()) last[0] += text;
      else runs.push([text, names]);
    });
    read.push(runs);
    return false;
  });
  return read;
}

test("the end of a composition of Zed\\n**More** runs the rules at the caret as the unpatched plugin does", async () => {
  await withMarksEditor("Alpha Bravo", async ({ view }) => {
    const caret = before(view.state.doc, "Bravo");
    placeCaret(view, caret);
    compose(view, "compositionstart");
    const tr = view.state.tr.insertText("Zed", caret).split(caret + 3);
    tr.insertText("**More**", caret + 5);
    view.dispatch(
      tr.setSelection(TextSelection.create(tr.doc, caret + 13)).setMeta("composition", 1)
    );
    compose(view, "compositionend", "Zed\n**More**");
    await endOfTask();
    expect(view.state.doc.textContent).toBe("Alpha ZedMoreBravo");
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha Zed"],
      ["paragraph", "MoreBravo"],
    ]);
    expect(markedRuns(view.state.doc)).toEqual([
      [["Alpha Zed", []]],
      [
        ["More", ["strong"]],
        ["Bravo", []],
      ],
    ]);
  });
});

test("the end of a cancelled composition runs the rules at the caret as the unpatched plugin does", async () => {
  await withMarksEditor("Alpha \\*\\*Zed\\*\\*", async ({ view }) => {
    const caret = before(view.state.doc, "**Zed**") + "**Zed**".length;
    placeCaret(view, caret);
    compose(view, "compositionstart");
    view.dispatch(view.state.tr.insertText("Kilo", caret).setMeta("composition", 1));
    view.dispatch(view.state.tr.delete(caret, caret + "Kilo".length).setMeta("composition", 1));
    compose(view, "compositionend");
    await endOfTask();
    expect(view.state.doc.textContent).toBe("Alpha Zed");
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Zed"]]);
    expect(markedRuns(view.state.doc)).toEqual([
      [
        ["Alpha ", []],
        ["Zed", ["strong"]],
      ],
    ]);
  });
});

function wordsOf(block: Node): string {
  let words = "";
  block.forEach((child) => {
    if (child.isText) words += child.text;
    else if (child.type.name === "hardbreak" && child.attrs.isInline === false) words += "⏎";
    else if (child.isInline) words += "\uFFFC";
    else words += `${words ? "|" : ""}${wordsOf(child)}`;
  });
  return words;
}

function blocks(doc: Node): string[][] {
  const read: string[][] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    read.push([node.type.name, wordsOf(node)]);
    return false;
  });
  return read;
}

function blocksWith(doc: Node, caret: number, words: string): string[][] {
  const $caret = doc.resolve(caret);
  const at = $caret.parent.textContent;
  const offset = $caret.parentOffset;
  const read = blocks(doc);
  const index = blocks(doc.cut(0, $caret.before())).length;
  read[index] = [
    read[index][0],
    at.slice(0, offset) + words.replace(/\n/g, "⏎") + at.slice(offset),
  ];
  return read;
}

function marksBetween(doc: Node, from: number, to: number): string[] {
  const marks: string[] = [];
  doc.nodesBetween(from, to, (node) => {
    if (node.isInline) marks.push(`${node.type.name}:${node.marks.map((mark) => mark.type.name)}`);
    return true;
  });
  return marks;
}

function typedLines(words: string): string[] {
  return words
    .split("\n")
    .flatMap((line, index) => [
      ...(index > 0 ? ["hardbreak:"] : []),
      ...(line ? ["text:proofAuthored"] : []),
    ]);
}

for (const place of PLACES) {
  for (const words of ["Zed\nMore", "\nZed", "**Zed**\nMore"]) {
    test(`${JSON.stringify(words)} put in as one inserted text ${place.name} keeps every character, each line break a hard break`, async () => {
      await withMarksEditor(place.seed, ({ view }) => {
        const caret = place.caret(view.state.doc);
        placeCaret(view, caret);
        const expected = blocksWith(view.state.doc, caret, words);
        expect(insertText(view, words).defaultPrevented, "the browser's edit was prevented").toBe(
          true
        );
        expect(blocks(view.state.doc)).toEqual(expected);
        expect(marksBetween(view.state.doc, caret, caret + words.length)).toEqual(
          typedLines(words)
        );
        expect(view.state.selection.head, "the caret is after the words").toBe(
          caret + words.length
        );
      });
    });
  }
}

test("line breaks written as CR LF and CR put in as one inserted text are each one hard break", async () => {
  await withMarksEditor(insideAParagraph.seed, ({ view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    const expected = blocksWith(view.state.doc, caret, "Zed\nMore\nLast");
    expect(insertText(view, "Zed\r\nMore\rLast").defaultPrevented).toBe(true);
    expect(blocks(view.state.doc)).toEqual(expected);
  });
});

const OTHER_BLOCKS = [
  {
    name: "at the end of a heading",
    put: [
      ["heading", "AlphaZed"],
      ["paragraph", "More"],
    ],
    seed: "# Alpha",
  },
  {
    name: "in the middle of a heading",
    put: [
      ["heading", "AlphaZed"],
      ["heading", "MoreBravo"],
    ],
    seed: "# AlphaBravo",
  },
  {
    name: "at the end of a table cell's text",
    put: [
      ["paragraph", "Head"],
      ["paragraph", "AlphaZed More"],
    ],
    seed: "| Head |\n| --- |\n| Alpha |",
  },
  {
    name: "at the end of a code block's text",
    put: [["code_block", "AlphaZed\nMore"]],
    seed: "```\nAlpha\n```",
  },
];

function afterAlpha(doc: Node): number {
  return before(doc, "Alpha") + "Alpha".length;
}

for (const block of OTHER_BLOCKS) {
  test(`"Zed\\nMore" put in as one inserted text ${block.name} keeps every character`, async () => {
    await withMarksEditor(block.seed, ({ view }) => {
      placeCaret(view, afterAlpha(view.state.doc));
      expect(insertText(view, "Zed\nMore").defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual(block.put);
    });
  });
}

function markedCharacters(doc: Node): [string, unknown[]][] {
  const read: [string, unknown[]][] = [];
  doc.descendants((node) => {
    const marks = node.marks.map((mark) => mark.toJSON());
    if (node.isText) {
      for (const character of node.text ?? "") read.push([character, marks]);
    } else if (node.isInline) {
      read.push([node.type.name === "hardbreak" ? "\n" : "\uFFFC", marks]);
    }
    return true;
  });
  return read;
}

const MARKS_AT_BREAKS: {
  name: string;
  seed: string;
  caret: (doc: Node) => number;
  words: string;
  characters: [string, boolean][];
  blocks?: string[][];
}[] = [
  {
    name: "at a paragraph's end",
    seed: "Alpha\n\nOther",
    caret: afterAlpha,
    words: "Zed\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
      ["Other", false],
    ],
  },
  {
    name: "at a list item's end",
    seed: "- Alpha\n- Other",
    caret: afterAlpha,
    words: "Zed\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
      ["Other", false],
    ],
  },
  {
    name: "in the outer item of - - Bravo",
    seed: "- - Bravo",
    caret: firstEmptyTextblock,
    words: "Zed\n",
    characters: [
      ["Zed", true],
      ["Bravo", false],
    ],
  },
  {
    name: "ending a list with the second line break",
    seed: "- Alpha",
    caret: afterAlpha,
    words: "Zed\n\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
    ],
  },
  {
    name: "ending a quote with the second line break",
    seed: "> Alpha",
    caret: afterAlpha,
    words: "Zed\n\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
    ],
  },
  {
    name: "at a heading's end",
    seed: "# Alpha",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["Alpha", false],
      ["ZedMore", true],
    ],
  },
  {
    name: "in the middle of a heading",
    seed: "# AlphaBravo",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["Alpha", false],
      ["ZedMore", true],
      ["Bravo", false],
    ],
  },
  {
    name: "with literal strong delimiters at a paragraph's end",
    seed: "Alpha",
    caret: afterAlpha,
    words: "**Zed**\n",
    characters: [
      ["Alpha", false],
      ["**Zed**", true],
    ],
    blocks: [
      ["paragraph", "Alpha**Zed**"],
      ["paragraph", ""],
    ],
  },
  {
    name: "beside an unmarked hard break",
    seed: "Alpha Bravo",
    caret: (doc) => before(doc, "Bravo"),
    words: "Zed\nMore",
    characters: [
      ["Alpha ", false],
      ["Zed", true],
      ["\n", false],
      ["More", true],
      ["Bravo", false],
    ],
  },
  {
    name: "in a table cell",
    seed: "| Head |\n| --- |\n| Alpha |",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["HeadAlpha", false],
      ["Zed More", true],
    ],
  },
  {
    name: "in a code block",
    seed: "```\nAlpha\n```",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["Alpha", false],
      ["Zed\nMore", true],
    ],
  },
];

for (const place of MARKS_AT_BREAKS) {
  for (const proofMarks of [true, false]) {
    test(`${JSON.stringify(place.words)} inserted ${place.name} has typed-character marks with proofMarks:${proofMarks}`, async () => {
      let typed: unknown[] = [];
      await withMarksEditor(
        place.seed,
        ({ view }) => {
          const caret = place.caret(view.state.doc);
          placeCaret(view, caret);
          typeText(view, "Zed");
          typed = view.state.doc.nodeAt(caret)?.marks.map((mark) => mark.toJSON()) ?? [];
          const authored = view.state.schema.marks.proofAuthored;
          const allowed = view.state.doc.resolve(caret).parent.type.allowsMarkType(authored);
          expect(typed).toEqual(
            proofMarks && allowed ? [authored.create({ by: "human:alice" }).toJSON()] : []
          );
        },
        { proofMarks }
      );
      await withMarksEditor(
        place.seed,
        ({ view }) => {
          const caret = place.caret(view.state.doc);
          placeCaret(view, caret);
          expect(insertText(view, place.words).defaultPrevented).toBe(true);
          const expected = charactersOf(place.characters, typed);
          expect(markedCharacters(view.state.doc)).toEqual(expected);
          if (place.blocks !== undefined) expect(blocks(view.state.doc)).toEqual(place.blocks);
        },
        { proofMarks }
      );
    });
  }
}

for (const [name, seed, words] of [
  ["at the end of a paragraph", "Alpha\n\nOther", "Zed\n"],
  ["at the end of a list item", "- Alpha\n- Other", "Zed\n"],
  ["at the end of the last list item, twice", "- Alpha", "Zed\n\n"],
  ["at the end of a quote, twice", "> Alpha", "Zed\n\n"],
  ["at the end of an ordered list, three times", "1. Alpha", "Zed\n\n\n"],
] as const) {
  test(`${JSON.stringify(words)} put in as one inserted text ${name} gives the document the keys Zed and Enter give`, async () => {
    const read = async (put: (editor: MarksEditor) => void) => {
      let read: unknown;
      await withMarksEditor(seed, (editor) => {
        const { handle, view } = editor;
        placeCaret(view, afterAlpha(view.state.doc));
        put(editor);
        const containers: string[] = [];
        view.state.doc.descendants((node) => {
          if (node.isBlock && !node.isTextblock) containers.push(node.type.name);
        });
        const markdown = handle
          .getMarkdown()
          .replace(/<span data-proof="authored"[^>]*>|<\/span>/g, "");
        read = { blocks: blocks(view.state.doc), containers, markdown };
      });
      return read;
    };
    const keys = await read(({ press, view }) => {
      typeText(view, "Zed");
      for (const _ of words.slice(3)) press("Enter");
    });
    const whole = await read(({ view }) => {
      expect(insertText(view, words).defaultPrevented).toBe(true);
    });
    expect(whole).toEqual(keys);
  });
}

for (const [name, select, put] of [
  [
    "over a selection from Al|pha into Bra|vo",
    (doc: Node) => TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    "AlZed⏎Morevo",
  ],
  ["over the whole document", (doc: Node) => new AllSelection(doc), "Zed⏎More"],
] as const) {
  test(`"Zed\\nMore" put in as one inserted text ${name} is the words with a hard break in one paragraph`, async () => {
    await withMarksEditor("Alpha\n\nBravo", ({ view }) => {
      view.dispatch(view.state.tr.setSelection(select(view.state.doc)));
      expect(insertText(view, "Zed\nMore").defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual([["paragraph", put]]);
    });
  });
}

for (const words of ["**Zed**\nMore", "Zed\n**More**", "**Zed\nMore**"]) {
  test(`${JSON.stringify(words)} put in whole as one text input runs no input rule`, async () => {
    await withMarksEditor(insideAParagraph.seed, ({ view }) => {
      const caret = insideAParagraph.caret(view.state.doc);
      placeCaret(view, caret);
      typeText(view, words);
      expect(view.state.doc.textBetween(caret, caret + words.length)).toBe(words);
      expect(marksBetween(view.state.doc, caret, caret + words.length)).toEqual([
        "text:proofAuthored",
      ]);
    });
  });
}

function typedMark(view: EditorView): unknown {
  return view.state.schema.marks.proofAuthored.create({ by: "human:alice" }).toJSON();
}

function charactersOf(
  runs: readonly (readonly [string, boolean])[],
  typed: unknown[]
): [string, unknown[]][] {
  return runs.flatMap(([words, authored]) =>
    [...words].map((character): [string, unknown[]] => [character, authored ? typed : []])
  );
}

function sharedDocument(ydoc: Y.Doc, view: EditorView): Node {
  return yXmlFragmentToProseMirrorRootNode(ydoc.getXmlFragment("prosemirror"), view.state.schema);
}

function offeredTexts(view: EditorView): string[] {
  const offered: string[] = [];
  const own = view.props.handleTextInput;
  view.setProps({
    handleTextInput(view, from, to, text, deflt) {
      offered.push(text);
      return own?.call(view.props, view, from, to, text, deflt) ?? false;
    },
  });
  return offered;
}

function composeOnThePage(
  view: EditorView,
  type: "compositionend" | "compositionstart" | "compositionupdate",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type, { bubbles: true }), { data });
  view.dom.dispatchEvent(event);
}

type PagePlace = [globalThis.Node, number];

function readAnUpdate(view: EditorView, edit: () => PagePlace): void {
  const page = view.dom.ownerDocument;
  const drop = (event: Event) => event.stopImmediatePropagation();
  withDomGlobals(["getComputedStyle"], () => {
    const [node, offset] = edit();
    page.addEventListener("selectionchange", drop, true);
    try {
      page.getSelection()?.collapse(node, offset);
    } finally {
      page.removeEventListener("selectionchange", drop, true);
    }
    domObserverOf(view).flush();
  });
}

function overEveryBlock(view: EditorView, text: string): PagePlace {
  const [first, ...rest] = Array.from(view.dom.children);
  const node = first?.firstChild;
  if (!node || node.nodeType !== node.TEXT_NODE) {
    throw new Error("the page's first block opens with no text");
  }
  (node as Text).data = text;
  while (node.nextSibling) node.nextSibling.remove();
  for (const block of rest) block.remove();
  return [node, text.length];
}

function atTheCaret(view: EditorView, text: string): PagePlace {
  const at = view.domAtPos(view.state.selection.head, -1);
  let node: globalThis.Node | null = at.node;
  let offset = at.offset;
  if (node.nodeType !== node.TEXT_NODE) {
    node = node.childNodes[offset - 1] ?? null;
    while (node !== null && node.nodeType !== node.TEXT_NODE) node = node.lastChild;
    if (node === null) {
      const opening = view.dom.ownerDocument.createTextNode(text);
      at.node.insertBefore(opening, at.node.childNodes[at.offset] ?? null);
      return [opening, text.length];
    }
    offset = (node as Text).length;
  }
  (node as Text).insertData(offset, text);
  return [node, offset + text.length];
}

function splitAt(view: EditorView, block: Element, place: PagePlace, text: string): PagePlace {
  const page = view.dom.ownerDocument;
  const after = page.createRange();
  after.setStart(...place);
  after.setEnd(block, block.childNodes.length);
  const moved = after.extractContents();
  const next = block.cloneNode(false);
  const opening = page.createTextNode(text);
  next.appendChild(opening);
  next.appendChild(moved);
  block.after(next);
  return [opening, text.length];
}

function splitAtTheCaret(view: EditorView, text: string): PagePlace {
  const { $head } = view.state.selection;
  const block = view.nodeDOM($head.before(1));
  if (block === null || block.nodeType !== block.ELEMENT_NODE) {
    throw new Error("the caret's block draws no element");
  }
  const { node, offset } = view.domAtPos($head.pos, 1);
  return splitAt(view, block as Element, [node, offset], text);
}

function addedBy(updates: readonly string[]): string[] {
  return updates.map((update, index) => update.slice(index === 0 ? 0 : updates[index - 1].length));
}

const COMPOSED_SELECTIONS: {
  name: string;
  select: (doc: Node) => Selection;
  started: string[][];
  at: number;
  paragraph: string;
  characters: [string, boolean][];
}[] = [
  {
    name: "over the whole document",
    select: (doc) => new AllSelection(doc),
    started: [["paragraph", ""]],
    at: 1,
    paragraph: "Zed",
    characters: [["Zed", true]],
  },
  {
    name: "over a selection from Al|pha to Bra|vo",
    select: (doc) => TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    started: [["paragraph", "Alvo"]],
    at: 3,
    paragraph: "AlZedvo",
    characters: [
      ["Al", false],
      ["Zed", true],
      ["vo", false],
    ],
  },
];

const ZED_UPDATES = [
  ["in one update", ["Zed"]],
  ["one character more at each update", ["Z", "Ze", "Zed"]],
] as const;

interface UpdateRead {
  characters: [string, unknown[]][];
  selection: [number, number];
}

async function composeOver(
  view: EditorView,
  select: (doc: Node) => Selection,
  updates: readonly string[],
  edits: {
    first: (view: EditorView, text: string) => PagePlace;
    next: (view: EditorView, text: string) => PagePlace;
  },
  ended: string,
  started: (doc: Node) => void = () => {}
): Promise<{ offered: string[]; reads: UpdateRead[] }> {
  view.focus();
  view.dispatch(view.state.tr.setSelection(select(view.state.doc)));
  const offered = offeredTexts(view);
  composeOnThePage(view, "compositionstart");
  started(view.state.doc);
  const reads = addedBy(updates).map((added, index): UpdateRead => {
    composeOnThePage(view, "compositionupdate", updates[index]);
    readAnUpdate(view, () => (index === 0 ? edits.first : edits.next)(view, added));
    const { anchor, head } = view.state.selection;
    return { characters: markedCharacters(view.state.doc), selection: [anchor, head] };
  });
  composeOnThePage(view, "compositionend", ended);
  await endOfTask();
  return { offered, reads };
}

for (const selection of COMPOSED_SELECTIONS) {
  for (const [how, updates] of ZED_UPDATES) {
    test(`Zed composed ${how} ${selection.name} replaces the selection, each composed character typed`, async () => {
      await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
        const { offered, reads } = await composeOver(
          view,
          selection.select,
          updates,
          { first: atTheCaret, next: atTheCaret },
          "Zed",
          (doc) =>
            expect(blocks(doc), "the blocks the composition starts on").toEqual(selection.started)
        );
        expect(
          reads.map((read) => read.selection),
          "the selection after each update's read"
        ).toEqual(
          updates.map((update) => [selection.at + update.length, selection.at + update.length])
        );
        const expected = charactersOf(selection.characters, [typedMark(view)]);
        expect(blocks(view.state.doc)).toEqual([["paragraph", selection.paragraph]]);
        expect(markedCharacters(view.state.doc)).toEqual(expected);
        expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
        expect(offered, "the texts ProseMirror offered handleTextInput").toEqual([...updates]);
      });
    });
  }
}

test("a composition of Alo over the whole document starts at a caret in one empty paragraph and leaves one paragraph Alo, each composed character typed", async () => {
  await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
    const updates = ["A", "Al", "Alo"];
    const { reads } = await composeOver(
      view,
      (doc) => new AllSelection(doc),
      updates,
      { first: atTheCaret, next: atTheCaret },
      "Alo",
      (doc) => {
        expect(blocks(doc), "the blocks the composition starts on").toEqual([["paragraph", ""]]);
        const { empty, head } = view.state.selection;
        expect([empty, head], "the caret the composition starts at").toEqual([true, 1]);
      }
    );
    expect(
      reads.map((read) => read.selection),
      "the selection after each update's read"
    ).toEqual(updates.map((update) => [1 + update.length, 1 + update.length]));
    const expected = charactersOf([["Alo", true]], [typedMark(view)]);
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alo"]]);
    expect(markedCharacters(view.state.doc)).toEqual(expected);
    expect(markedCharacters(sharedDocument(ydoc, view)), "the shared document").toEqual(expected);
  });
});

function overPha(doc: Node): Selection {
  return TextSelection.create(doc, before(doc, "pha"), before(doc, "pha") + "pha".length);
}

function inPlaceOfPha(view: EditorView, text: string): PagePlace {
  return oneBlockHolding(view, `Al${text}`, `Al${text}`.length);
}

for (const [how, restart] of [
  [
    "compositionstart restarts while ProseMirror still composes",
    (view: EditorView) => {
      expect(view.composing, "ProseMirror composes at the restart").toBe(true);
      composeOnThePage(view, "compositionstart");
    },
  ],
  [
    "compositionupdate arrives while ProseMirror is not composing",
    (view: EditorView) => {
      composeOnThePage(view, "compositionend");
      expect(view.composing, "ProseMirror composes before the update").toBe(false);
    },
  ],
] as const) {
  test(`a composition of pa over pha inside Alpha whose ${how} marks each read through handleTextInput alone`, async () => {
    await withMarksEditor("Alpha", async ({ view, ydoc }) => {
      const { offered, reads } = await composeOver(
        view,
        overPha,
        ["pa", "paZ"],
        { first: inPlaceOfPha, next: atTheCaret },
        "paZ",
        (doc) => {
          restart(view);
          expect(view.state.doc, "the restart changes no document").toBe(doc);
          expect(view.state.selection.eq(overPha(doc)), "pha stays selected").toBe(true);
        }
      );
      const typed = [typedMark(view)];
      const expected = charactersOf(
        [
          ["Al", false],
          ["paZ", true],
        ],
        typed
      );
      expect(
        reads.map((read) => read.characters),
        "after each update's read"
      ).toEqual([
        charactersOf(
          [
            ["Al", false],
            ["p", true],
            ["a", false],
          ],
          typed
        ),
        expected,
      ]);
      expect(offered, "the texts ProseMirror offered handleTextInput").toEqual(["p", "paZ"]);
      expect(blocks(view.state.doc)).toEqual([["paragraph", "AlpaZ"]]);
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

const LATER_LINE_BREAKS: {
  how: string;
  next: (view: EditorView, added: string) => PagePlace;
  paragraphs: string[][];
  characters: [string, boolean][];
}[] = [
  {
    how: "splits the paragraph there ends with no character marked",
    next: (view, added) => splitAtTheCaret(view, added.slice(1)),
    paragraphs: [
      ["paragraph", "Alpa"],
      ["paragraph", "More"],
    ],
    characters: [["AlpaMore", false]],
  },
  {
    how: "keeps it in the paragraph's text keeps the typist's mark on the first read's text",
    next: atTheCaret,
    paragraphs: [["paragraph", "Alpa More"]],
    characters: [
      ["Al", false],
      ["pa More", true],
    ],
  },
];

for (const { how, next, paragraphs, characters } of LATER_LINE_BREAKS) {
  test(`a composition over pha inside Alpha whose later update holds a line break, which the page ${how}`, async () => {
    await withMarksEditor("Alpha", async ({ view, ydoc }) => {
      const { reads } = await composeOver(
        view,
        overPha,
        ["pa", "pa\nMore"],
        { first: inPlaceOfPha, next },
        "pa\nMore"
      );
      const typed = [typedMark(view)];
      expect(reads[0].characters, "after the first update").toEqual(
        charactersOf(
          [
            ["Al", false],
            ["pa", true],
          ],
          typed
        )
      );
      const expected = charactersOf(characters, typed);
      expect(blocks(view.state.doc)).toEqual(paragraphs);
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

const FIRST_LINE_BREAKS: {
  how: string;
  updates: string[];
  edits: {
    first: (view: EditorView, text: string) => PagePlace;
    next: (view: EditorView, text: string) => PagePlace;
  };
  ended: string;
  firstRead: [string, boolean][];
  paragraphs: string[][];
}[] = [
  {
    how: "keeps it in the block's text, before an update of one line",
    updates: ["p\na", "pa"],
    edits: { first: inPlaceOfPha, next: (view) => inPlaceOfPha(view, "pa") },
    ended: "pa",
    firstRead: [
      ["Alp", false],
      [" ", true],
      ["a", false],
    ],
    paragraphs: [["paragraph", "Alpa"]],
  },
  {
    how: "splits the block there",
    updates: ["pa\nMore"],
    edits: {
      first: (view) => splitAt(view, view.dom.children[0], inPlaceOfPha(view, "pa"), "More"),
      next: atTheCaret,
    },
    ended: "pa\nMore",
    firstRead: [["AlpaMore", false]],
    paragraphs: [
      ["paragraph", "Alpa"],
      ["paragraph", "More"],
    ],
  },
];

for (const { how, updates, edits, ended, firstRead, paragraphs } of FIRST_LINE_BREAKS) {
  test(`a composition over pha inside Alpha whose first update holds a line break, which the page ${how}, marks no character`, async () => {
    await withMarksEditor("Alpha", async ({ view, ydoc }) => {
      const { reads } = await composeOver(view, overPha, updates, edits, ended);
      expect(reads[0].characters, "after the first update").toEqual(
        charactersOf(firstRead, [typedMark(view)])
      );
      expect(blocks(view.state.doc)).toEqual(paragraphs);
      const expected = charactersOf(
        paragraphs.map(([, words]): [string, boolean] => [words, false]),
        []
      );
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

test("a composition of pa over pha inside Alpha that a write of the page meets before its first read marks only what handleTextInput reads, as before", async () => {
  await withMarksEditor("Alpha", async ({ view, ydoc }) => {
    await composeOver(
      view,
      overPha,
      ["pa"],
      {
        first: (view) => oneBlockHolding(view, "Kilo Alpa", "Kilo Alpa".length),
        next: atTheCaret,
      },
      "pa",
      () => view.dispatch(view.state.tr.insertText("Kilo ", 1))
    );
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Kilo Alpa"]]);
    const expected = charactersOf(
      [
        ["Kilo Al", false],
        ["p", true],
        ["a", false],
      ],
      [typedMark(view)]
    );
    expect(markedCharacters(view.state.doc)).toEqual(expected);
    expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
  });
});

test("a composition at a caret whose later update holds a line break is marked as before", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view, ydoc }) => {
    const { offered, reads } = await composeOver(
      view,
      (doc) => TextSelection.create(doc, before(doc, "Bravo")),
      ["Zed", "Zed\nMore"],
      { first: atTheCaret, next: (view, added) => splitAtTheCaret(view, added.slice(1)) },
      "Zed\nMore"
    );
    const typed = [typedMark(view)];
    expect(reads[0].characters, "after the first update").toEqual(
      charactersOf(
        [
          ["Alpha ", false],
          ["Zed", true],
          ["Bravo", false],
        ],
        typed
      )
    );
    const expected = charactersOf(
      [
        ["Alpha Zed", false],
        ["MoreBravo", false],
      ],
      typed
    );
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha Zed"],
      ["paragraph", "MoreBravo"],
    ]);
    expect(markedCharacters(view.state.doc)).toEqual(expected);
    expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    expect(offered, "the texts ProseMirror offered handleTextInput").toEqual(["Zed"]);
  });
});

const TYPIST = "human:alice";

type AuthoredRun = readonly [string, readonly string[], string | null];

function authoredRuns(doc: Node): readonly (readonly AuthoredRun[])[] {
  const read: AuthoredRun[][] = [];
  doc.descendants((block) => {
    if (!block.isTextblock) return true;
    const runs: [string, string[], string | null][] = [];
    block.forEach((child) => {
      const names = child.marks
        .map((mark) => mark.type.name)
        .filter((name) => name !== "proofAuthored");
      const authored = child.marks.find((mark) => mark.type.name === "proofAuthored");
      const by = authored === undefined ? null : String(authored.attrs.by);
      const text = child.isText ? (child.text ?? "") : "\uFFFC";
      const last = runs.at(-1);
      if (last !== undefined && last[1].join() === names.join() && last[2] === by) last[0] += text;
      else runs.push([text, names, by]);
    });
    read.push(runs);
    return false;
  });
  return read;
}

function insertOnThePage(
  view: EditorView,
  data: string,
  edit: (view: EditorView, text: string) => PagePlace
): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.dom.dispatchEvent(event);
  if (!event.defaultPrevented) readAnUpdate(view, () => edit(view, data));
  return event;
}

function overTheSelection(view: EditorView, text: string): PagePlace {
  const { $from, $to } = view.state.selection;
  const start = view.domAtPos($from.pos);
  const end = view.domAtPos($to.pos);
  const blocks = Array.from(view.dom.children);
  const first = blocks[$from.index(0)];
  const last = blocks[$to.index(0)];
  const page = view.dom.ownerDocument;
  const range = page.createRange();
  range.setStart(start.node, start.offset);
  range.setEnd(end.node, end.offset);
  range.deleteContents();
  range.setStart(start.node, start.offset);
  range.collapse(true);
  const node = page.createTextNode(text);
  range.insertNode(node);
  if (first !== last) while (last.firstChild) first.appendChild(last.firstChild);
  for (const block of blocks.slice($from.index(0) + 1, $to.index(0) + 1)) block.remove();
  return [node, text.length];
}

const INSERTED_SELECTIONS = [
  {
    name: "over a selection from Al|pha into Bra|vo",
    select: (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    edit: overTheSelection,
    left: [
      {
        words: "Zed",
        caret: 6,
        runs: [
          ["Al", [], null],
          ["Zed", [], TYPIST],
          ["vo", [], null],
        ],
      },
      {
        words: "**Zed**",
        caret: 10,
        runs: [
          ["Al", [], null],
          ["**Zed**", [], TYPIST],
          ["vo", [], null],
        ],
      },
    ],
    shared: {
      words: "phZ",
      caret: 6,
      runs: [
        ["Al", [], null],
        ["phZ", [], TYPIST],
        ["vo", [], null],
      ],
    },
  },
  {
    name: "over the whole document",
    select: (doc: Node): Selection => new AllSelection(doc),
    edit: overEveryBlock,
    left: [
      { words: "Zed", caret: 4, runs: [["Zed", [], TYPIST]] },
      { words: "**Zed**", caret: 4, runs: [["Zed", ["strong"], TYPIST]] },
    ],
    shared: { words: "Alo", caret: 4, runs: [["Alo", [], TYPIST]] },
  },
] as const;

for (const selection of INSERTED_SELECTIONS) {
  for (const { words, caret, runs } of selection.left) {
    test(`${JSON.stringify(words)} inserted ${selection.name} replaces it as the same keys typed one by one do, each inserted character typed`, async () => {
      let keys: [string, string[]][][] = [];
      await withMarksEditor("Alpha\n\nBravo", ({ view }) => {
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        for (const key of words) typeText(view, key);
        keys = markedRuns(view.state.doc);
      });
      await withMarksEditor("Alpha\n\nBravo", ({ view, ydoc }) => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        insertOnThePage(view, words, selection.edit);
        expect(authoredRuns(view.state.doc)).toEqual([runs]);
        expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual([runs]);
        expect(markedRuns(view.state.doc), "the words and marks the keys leave").toEqual(keys);
        const { empty, head } = view.state.selection;
        expect([empty, head], "the caret after the inserted text").toEqual([true, caret]);
      });
    });
  }
}

for (const undo of ["local", "shared"] as const) {
  test(`one Undo after Zed inserted over the whole document gives the document back, with ${undo} Undo`, async () => {
    await withMarksEditor(
      "Alpha\n\nBravo",
      ({ press, view, ydoc }) => {
        const seed = authoredRuns(view.state.doc);
        view.focus();
        view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
        insertOnThePage(view, "Zed", overEveryBlock);
        expect(authoredRuns(view.state.doc), "after the insert").toEqual([[["Zed", [], TYPIST]]]);
        press("Mod-z");
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha"],
          ["paragraph", "Bravo"],
        ]);
        expect(authoredRuns(view.state.doc)).toEqual(seed);
        expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual(seed);
      },
      { undo }
    );
  });
}

test("keys typed one by one over the whole document leave the first character no one's and the rest the typist's, as before", async () => {
  await withMarksEditor("Alpha\n\nBravo", ({ view }) => {
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
    for (const key of "Zed") typeText(view, key);
    expect(authoredRuns(view.state.doc)).toEqual([
      [
        ["Z", [], null],
        ["ed", [], TYPIST],
      ],
    ]);
  });
});

for (const [name, select, runs] of [
  [
    "at a caret",
    (doc: Node): Selection => TextSelection.create(doc, before(doc, "Bravo")),
    [
      ["Alpha ", [], null],
      ["Zed", [], TYPIST],
      ["Bravo", [], null],
    ],
  ],
  [
    "over pha inside Alpha",
    (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "pha") + "pha".length),
    [
      ["Al", [], null],
      ["Zed", [], TYPIST],
      [" Bravo", [], null],
    ],
  ],
] as const) {
  test(`Zed inserted ${name} is the browser's to put in, as before`, async () => {
    await withMarksEditor("Alpha Bravo", ({ view }) => {
      view.focus();
      view.dispatch(view.state.tr.setSelection(select(view.state.doc)));
      const event = insertOnThePage(view, "Zed", overTheSelection);
      expect(event.defaultPrevented, "the browser's edit was prevented").toBe(false);
      expect(authoredRuns(view.state.doc)).toEqual([runs]);
    });
  });
}

function oneBlockHolding(view: EditorView, text: string, upTo: number): PagePlace {
  const [first, ...rest] = Array.from(view.dom.children);
  if (first === undefined) throw new Error("the page holds no block");
  let node = first.firstChild;
  while (node !== null && node.nodeType !== node.TEXT_NODE) node = node.firstChild;
  if (node === null) {
    node = first.insertBefore(view.dom.ownerDocument.createTextNode(""), first.firstChild);
  }
  (node as Text).data = text;
  for (let part: globalThis.Node = node; part !== first; part = part.parentNode as globalThis.Node)
    while (part.nextSibling) part.nextSibling.remove();
  for (const block of rest) block.remove();
  return [node, upTo];
}

async function composeXZed(
  view: EditorView,
  steps: readonly ((view: EditorView) => void)[]
): Promise<[string, string[]][][][]> {
  view.focus();
  placeCaret(view, before(view.state.doc, "Bravo"));
  composeOnThePage(view, "compositionstart");
  const reads = steps.map((step) => {
    step(view);
    return markedRuns(view.state.doc);
  });
  composeOnThePage(view, "compositionend", "x **Zed**");
  await endOfTask();
  return [...reads, markedRuns(view.state.doc)];
}

function update(data: string, edit: (view: EditorView) => PagePlace): (view: EditorView) => void {
  return (view) => {
    composeOnThePage(view, "compositionupdate", data);
    readAnUpdate(view, () => edit(view));
  };
}

const LITERAL_X_ZED: [string, string[]][][] = [[["Alpha x **Zed**Bravo", []]]];
const BOLD_X_ZED: [string, string[]][][] = [
  [
    ["Alpha x ", []],
    ["Zed", ["strong"]],
    ["Bravo", []],
  ],
];

test("a composition of x\\n**Zed** changed to x **Zed** ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      update("x\n**Zed**", (view) =>
        splitAt(view, view.dom.children[0], atTheCaret(view, "x"), "**Zed**")
      ),
      update("x **Zed**", (view) => oneBlockHolding(view, "Alpha x **Zed**Bravo", 15)),
    ]);
    expect(reads).toEqual([[[["Alpha x", []]], [["**Zed**Bravo", []]]], LITERAL_X_ZED, BOLD_X_ZED]);
  });
});

test("a composition of x **Zed** that Chromium starts again ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      update("x **Zed**", (view) => atTheCaret(view, "x **Zed**")),
      (view) => {
        expect(view.composing, "ProseMirror composes at the second compositionstart").toBe(true);
        composeOnThePage(view, "compositionstart");
        composeOnThePage(view, "compositionupdate", "x **Zed**");
      },
    ]);
    expect(reads).toEqual([LITERAL_X_ZED, LITERAL_X_ZED, BOLD_X_ZED]);
  });
});

test("a composition of x **Zed** that starts again after a write ended it ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      update("x **Ze", (view) => atTheCaret(view, "x **Ze")),
      (view) => {
        view.dispatch(view.state.tr.setStoredMarks([]));
        expect(view.composing, "ProseMirror no longer composes after the write").toBe(false);
      },
      update("x **Zed**", (view) => atTheCaret(view, "d**")),
    ]);
    expect(reads).toEqual([
      [[["Alpha x **ZeBravo", []]]],
      [[["Alpha x **ZeBravo", []]]],
      LITERAL_X_ZED,
      BOLD_X_ZED,
    ]);
  });
});

for (const [words, ends] of [
  ["x **Zed**", LITERAL_X_ZED],
  [
    "**Zed**",
    [
      [
        ["Alpha ", []],
        ["Zed", ["strong"]],
        ["Bravo", []],
      ],
    ],
  ],
] satisfies [string, [string, string[]][][]][]) {
  for (const [how, updates] of [
    ["in one update", [words]],
    ["one character more at each update", [...words].map((_, end) => words.slice(0, end + 1))],
  ] as const) {
    test(`a composition of ${JSON.stringify(words)} set ${how} keeps the coverage limit at its end`, async () => {
      await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
        await composeOver(
          view,
          (doc) => TextSelection.create(doc, before(doc, "Bravo")),
          updates,
          { first: atTheCaret, next: atTheCaret },
          words
        );
        expect(markedRuns(view.state.doc)).toEqual(ends);
      });
    });
  }
}

const SHARED_LETTER_COMPOSITIONS = [
  {
    name: "Alo over the whole document",
    words: "Alo",
    seed: "Alpha\n\nBravo",
    select: (doc: Node): Selection => new AllSelection(doc),
    left: "",
    right: "",
    paragraph: "Alo",
    runs: [["Alo", [], TYPIST]],
  },
  {
    name: "phZ over a selection from Al|pha into Bra|vo",
    words: "phZ",
    seed: "Alpha\n\nBravo",
    select: (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    left: "Al",
    right: "vo",
    paragraph: "AlphZvo",
    runs: [
      ["Al", [], null],
      ["phZ", [], TYPIST],
      ["vo", [], null],
    ],
  },
  {
    name: "pa over pha inside Alpha",
    words: "pa",
    seed: "Alpha",
    select: (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "pha") + 3),
    left: "Al",
    right: "",
    paragraph: "Alpa",
    runs: [
      ["Al", [], null],
      ["pa", [], TYPIST],
    ],
  },
] as const;

for (const selection of SHARED_LETTER_COMPOSITIONS) {
  for (const [how, updates] of [
    ["in one update", [selection.words]],
    [
      "one character more at each update",
      [...selection.words].map((_, end) => selection.words.slice(0, end + 1)),
    ],
  ] as const) {
    test(`${selection.name} composed ${how} leaves every composed character the typist's`, async () => {
      await withMarksEditor(selection.seed, async ({ view, ydoc }) => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        composeOnThePage(view, "compositionstart");
        for (const text of updates) {
          composeOnThePage(view, "compositionupdate", text);
          readAnUpdate(view, () =>
            oneBlockHolding(
              view,
              selection.left + text + selection.right,
              selection.left.length + text.length
            )
          );
        }
        composeOnThePage(view, "compositionend", selection.words);
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([["paragraph", selection.paragraph]]);
        expect(authoredRuns(view.state.doc)).toEqual([selection.runs]);
        expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual([
          selection.runs,
        ]);
      });
    });
  }
}

for (const selection of INSERTED_SELECTIONS) {
  const { words, caret, runs } = selection.shared;
  test(`${words} inserted ${selection.name} marks every inserted character even where it shares letters with the selected text`, async () => {
    await withMarksEditor("Alpha\n\nBravo", ({ view, ydoc }) => {
      view.focus();
      view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
      insertOnThePage(view, words, selection.edit);
      expect(authoredRuns(view.state.doc)).toEqual([runs]);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual([runs]);
      expect([view.state.selection.from, view.state.selection.to]).toEqual([caret, caret]);
    });
  });
}

test("pa typed key by key over pha inside Alpha marks both characters through the real DOM read, as before", async () => {
  await withMarksEditor("Alpha", ({ view }) => {
    view.focus();
    view.dispatch(
      view.state.tr.setSelection(
        TextSelection.create(view.state.doc, before(view.state.doc, "pha"), 6)
      )
    );
    const offered = offeredTexts(view);
    for (const key of "pa") {
      for (const type of ["keydown", "keypress"] as const) {
        const event = new window.KeyboardEvent(type, {
          bubbles: true,
          cancelable: true,
          key,
          keyCode: type === "keypress" ? key.charCodeAt(0) : key.toUpperCase().charCodeAt(0),
        });
        Object.defineProperty(event, "charCode", {
          value: type === "keypress" ? key.charCodeAt(0) : 0,
        });
        view.dom.dispatchEvent(event);
        expect(event.defaultPrevented, `the browser receives ${type} ${key}`).toBe(false);
      }
      const event = insertOnThePage(
        view,
        key,
        key === "p" ? (view, text) => oneBlockHolding(view, `Al${text}`, 3) : atTheCaret
      );
      expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
      view.dom.dispatchEvent(new window.KeyboardEvent("keyup", { bubbles: true, key }));
    }
    expect(offered).toEqual(["p", "a"]);
    expect(authoredRuns(view.state.doc)).toEqual([
      [
        ["Al", [], null],
        ["pa", [], TYPIST],
      ],
    ]);
  });
});

test("pa inserted over pha inside Alpha marks both characters while the browser makes the edit", async () => {
  await withMarksEditor("Alpha", ({ view, ydoc }) => {
    view.focus();
    view.dispatch(
      view.state.tr.setSelection(
        TextSelection.create(view.state.doc, before(view.state.doc, "pha"), 6)
      )
    );
    const offered = offeredTexts(view);
    const event = insertOnThePage(view, "pa", (view, text) =>
      oneBlockHolding(view, `Al${text}`, 2 + text.length)
    );
    expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
    expect(offered, "ProseMirror offers only the diff's new text").toEqual(["p"]);
    const expected: AuthoredRun[][] = [
      [
        ["Al", [], null],
        ["pa", [], TYPIST],
      ],
    ];
    expect(authoredRuns(view.state.doc)).toEqual(expected);
    expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
    expect([view.state.selection.from, view.state.selection.to]).toEqual([5, 5]);
  });
});

async function insertAsAComposition(
  view: EditorView,
  words: string,
  edit: (view: EditorView, text: string) => PagePlace,
  earlier: readonly ((view: EditorView) => void)[] = []
): Promise<void> {
  const { from, to } = view.state.selection;
  const selected = view.state.doc.textBetween(from, to, "\n");
  composeOnThePage(view, "compositionstart", selected);
  for (const step of earlier) step(view);
  composeOnThePage(view, "compositionupdate", words);
  const event = new window.InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    data: words,
    inputType: "insertCompositionText",
    isComposing: true,
  });
  view.dom.dispatchEvent(event);
  expect(event.defaultPrevented, "the browser makes its composition edit").toBe(false);
  readAnUpdate(view, () => {
    const place = edit(view, words);
    composeOnThePage(view, "compositionend", words);
    view.dom.dispatchEvent(
      new window.InputEvent("input", {
        bubbles: true,
        data: words,
        inputType: "insertCompositionText",
      })
    );
    return place;
  });
  await endOfTask();
}

for (const selection of INSERTED_SELECTIONS) {
  for (const { words, caret, runs } of [...selection.left, selection.shared]) {
    test(`${words} inserted as Firefox's composition ${selection.name} marks every inserted character`, async () => {
      await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        await insertAsAComposition(view, words, atTheCaret);
        expect(authoredRuns(view.state.doc)).toEqual([runs]);
        expect(authoredRuns(sharedDocument(ydoc, view))).toEqual([runs]);
        expect([view.state.selection.from, view.state.selection.to]).toEqual([caret, caret]);
      });
    });
  }
}

test("pa inserted as Firefox's composition over pha inside Alpha marks both characters", async () => {
  await withMarksEditor("Alpha", async ({ view, ydoc }) => {
    view.focus();
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 3, 6)));
    await insertAsAComposition(view, "pa", (view, text) =>
      oneBlockHolding(view, `Al${text}`, 2 + text.length)
    );
    const expected: AuthoredRun[][] = [
      [
        ["Al", [], null],
        ["pa", [], TYPIST],
      ],
    ];
    expect(authoredRuns(view.state.doc)).toEqual(expected);
    expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
  });
});

for (const words of ["Zed", "**Zed**"]) {
  test(`${words} inserted over a cross-block selection keeps the authorship and styles outside it`, async () => {
    await withMarksEditor("Alpha\n\nBravo", ({ view, ydoc }) => {
      const { doc, schema } = view.state;
      const start = before(doc, "pha");
      const end = before(doc, "vo");
      const tr = view.state.tr
        .addMark(1, start, schema.marks.proofAuthored.create({ by: "human:bob" }))
        .addMark(1, start, schema.marks.emphasis.create())
        .addMark(end, end + 2, schema.marks.proofAuthored.create({ by: "human:carol" }))
        .addMark(end, end + 2, schema.marks.strong.create());
      view.focus();
      view.dispatch(tr.setSelection(TextSelection.create(tr.doc, start, end)));
      insertOnThePage(view, words, overTheSelection);
      const expected: AuthoredRun[][] = [
        [
          ["Al", ["emphasis"], "human:bob"],
          [words, [], TYPIST],
          ["vo", ["strong"], "human:carol"],
        ],
      ];
      expect(authoredRuns(view.state.doc)).toEqual(expected);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
      expect(view.state.selection.head).toBe(start + words.length);
    });
  });
}

interface KeptTextInput {
  before: string;
  bold: boolean;
  kept: string;
  offered: string;
  seed: string;
  selected: string;
  where: string;
  words: string;
}

const KEPT_TEXT_INPUTS: KeptTextInput[] = [
  {
    kept: "no text",
    seed: "Alpha OldBravo",
    before: "Alpha ",
    selected: "Old",
    where: "",
    words: "x **Zed**",
    offered: "x **Zed**",
    bold: false,
  },
  {
    kept: "no text",
    seed: "Alpha OldBravo",
    before: "Alpha ",
    selected: "Old",
    where: "",
    words: "**Zed**",
    offered: "**Zed**",
    bold: true,
  },
  {
    kept: "the shared prefix",
    seed: "Alpha x OldBravo",
    before: "Alpha ",
    selected: "x Old",
    where: "",
    words: "x **Zed**",
    offered: "**Zed**",
    bold: false,
  },
  {
    kept: "the shared prefix",
    seed: "Alpha **OldBravo",
    before: "Alpha ",
    selected: "**Old",
    where: "",
    words: "**Zed**",
    offered: "Zed**",
    bold: true,
  },
  {
    kept: "the shared suffix",
    seed: "Alpha **ZedOldxBravo",
    before: "Alpha **Zed",
    selected: "Oldx",
    where: " after **Zed",
    words: "**x",
    offered: "**",
    bold: false,
  },
  {
    kept: "the shared suffix",
    seed: "Alpha Foo**Bravo",
    before: "Alpha ",
    selected: "Foo**",
    where: "",
    words: "**Zed**",
    offered: "**Zed",
    bold: true,
  },
  {
    kept: "the shared prefix and suffix",
    seed: "Alpha x OldyBravo",
    before: "Alpha ",
    selected: "x Oldy",
    where: "",
    words: "x **Zed**y",
    offered: "**Zed**",
    bold: false,
  },
  {
    kept: "the shared prefix and suffix",
    seed: "Alpha \\*\\*Old\\*\\*Bravo",
    before: "Alpha ",
    selected: "**Old**",
    where: "",
    words: "**Zed**",
    offered: "Ze",
    bold: true,
  },
];

function selectKeptText(view: EditorView, input: KeptTextInput): number {
  const seed = `${input.before}${input.selected}Bravo`;
  expect(markedRuns(view.state.doc), "the seed's literal text").toEqual([[[seed, []]]]);
  view.focus();
  const from = before(view.state.doc, input.selected);
  view.dispatch(
    view.state.tr.setSelection(
      TextSelection.create(view.state.doc, from, from + input.selected.length)
    )
  );
  return from;
}

function inPlaceOfTheSelection(view: EditorView, input: KeptTextInput, text: string): PagePlace {
  return oneBlockHolding(view, `${input.before}${text}Bravo`, input.before.length + text.length);
}

function expectKeptTextLeft(
  view: EditorView,
  ydoc: Y.Doc,
  input: KeptTextInput,
  from: number
): void {
  const typed: AuthoredRun = input.bold ? ["Zed", ["strong"], TYPIST] : [input.words, [], TYPIST];
  const expected: AuthoredRun[][] = [[[input.before, [], null], typed, ["Bravo", [], null]]];
  expect(authoredRuns(view.state.doc)).toEqual(expected);
  expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual(expected);
  const { empty, head } = view.state.selection;
  expect([empty, head], "the caret after the input").toEqual([true, from + typed[0].length]);
}

for (const input of KEPT_TEXT_INPUTS) {
  const outcome = input.bold ? "makes Zed bold" : "stays literal";
  test(`${input.words} inserted over ${input.selected}${input.where} ${outcome} while the browser makes the edit`, async () => {
    await withMarksEditor(input.seed, ({ view, ydoc }) => {
      const from = selectKeptText(view, input);
      const offered = offeredTexts(view);
      const event = insertOnThePage(view, input.words, (view, text) =>
        inPlaceOfTheSelection(view, input, text)
      );
      expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
      expect(offered, `the DOM diff keeps ${input.kept}`).toEqual([input.offered]);
      expectKeptTextLeft(view, ydoc, input, from);
    });
  });
}

for (const input of KEPT_TEXT_INPUTS) {
  const outcome = input.bold ? "makes Zed bold" : "stays literal";
  test(`${input.words} inserted as Firefox's composition over ${input.selected}${input.where} ${outcome} when ProseMirror reads it after compositionend`, async () => {
    await withMarksEditor(input.seed, async ({ view, ydoc }) => {
      const from = selectKeptText(view, input);
      const offered = offeredTexts(view);
      await insertAsAComposition(view, input.words, (view, text) =>
        inPlaceOfTheSelection(view, input, text)
      );
      expect(offered, `the DOM diff keeps ${input.kept}`).toEqual([input.offered]);
      expectKeptTextLeft(view, ydoc, input, from);
    });
  });
}

const D_AFTER_ZE: KeptTextInput = {
  kept: "the shared suffix",
  seed: "Alpha \\*\\*Zex\\*\\*Bravo",
  before: "Alpha **Ze",
  selected: "x**",
  where: " after **Ze",
  words: "d**",
  offered: "d",
  bold: true,
};

function expectZedAfterZe(view: EditorView, ydoc: Y.Doc): void {
  const expected: AuthoredRun[][] = [
    [
      ["Alpha ", [], null],
      ["Ze", ["strong"], null],
      ["d", ["strong"], TYPIST],
      ["Bravo", [], null],
    ],
  ];
  expect(authoredRuns(view.state.doc)).toEqual(expected);
  expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual(expected);
  const { empty, head } = view.state.selection;
  const caret = before(view.state.doc, "Bravo");
  expect([empty, head], "the caret right after Zed").toEqual([true, caret]);
}

test("d** inserted over x** after **Ze makes Zed bold while the browser makes the edit", async () => {
  await withMarksEditor(D_AFTER_ZE.seed, ({ view, ydoc }) => {
    selectKeptText(view, D_AFTER_ZE);
    const offered = offeredTexts(view);
    const event = insertOnThePage(view, D_AFTER_ZE.words, (view, text) =>
      inPlaceOfTheSelection(view, D_AFTER_ZE, text)
    );
    expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
    expect(offered, `the DOM diff keeps ${D_AFTER_ZE.kept}`).toEqual([D_AFTER_ZE.offered]);
    expectZedAfterZe(view, ydoc);
  });
});

test("d** inserted as Firefox's composition over x** after **Ze makes Zed bold when ProseMirror reads it after compositionend", async () => {
  await withMarksEditor(D_AFTER_ZE.seed, async ({ view, ydoc }) => {
    selectKeptText(view, D_AFTER_ZE);
    const offered = offeredTexts(view);
    await insertAsAComposition(view, D_AFTER_ZE.words, (view, text) =>
      inPlaceOfTheSelection(view, D_AFTER_ZE, text)
    );
    expect(offered, `the DOM diff keeps ${D_AFTER_ZE.kept}`).toEqual([D_AFTER_ZE.offered]);
    expectZedAfterZe(view, ydoc);
  });
});

for (const suffix of ["", "y"]) {
  test(`x **Zed**${suffix} composed over x Old${suffix} stays literal when ProseMirror reads only its last update after compositionend`, async () => {
    await withMarksEditor(
      `Alpha x Old${suffix}Bravo`,
      async ({ view }) => {
        view.focus();
        const from = before(view.state.doc, "x Old");
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, from, from + `x Old${suffix}`.length)
          )
        );
        const offered = offeredTexts(view);
        const sofar = `x **Zed*${suffix}`;
        const words = `x **Zed**${suffix}`;
        await insertAsAComposition(
          view,
          words,
          (view, text) =>
            oneBlockHolding(view, `Alpha ${text}Bravo`, "Alpha ".length + text.length),
          [
            update(sofar, (view) =>
              oneBlockHolding(view, `Alpha ${sofar}Bravo`, `Alpha ${sofar}`.length)
            ),
            (view) =>
              expect(
                [view.state.selection.empty, view.state.selection.head],
                "the caret the read while composing leaves"
              ).toEqual([true, from + sofar.length]),
          ]
        );
        expect(offered, "the texts ProseMirror offered handleTextInput").toEqual(["**Zed*", "*"]);
        expect(markedRuns(view.state.doc)).toEqual([[[`Alpha ${words}Bravo`, []]]]);
        expect(view.state.selection.head).toBe(from + words.length);
      },
      { proofMarks: false }
    );
  });
}

test("a selection input record does not limit a later DOM read after the selection moves", async () => {
  await withMarksEditor("Alpha x Old Bravo", ({ view }) => {
    view.focus();
    const from = before(view.state.doc, "x Old");
    view.dispatch(
      view.state.tr.setSelection(TextSelection.create(view.state.doc, from, from + "x Old".length))
    );
    expect(insertText(view, "x **Zed**").defaultPrevented).toBe(false);
    const old = before(view.state.doc, "Old");
    view.dispatch(
      view.state.tr.setSelection(TextSelection.create(view.state.doc, old, old + "Old".length))
    );
    readAnUpdate(view, () => overTheSelection(view, "**Zed**"));
    expect(markedRuns(view.state.doc)).toEqual([
      [
        ["Alpha x ", []],
        ["Zed", ["strong"]],
        [" Bravo", []],
      ],
    ]);
  });
});

test("a composition of x **Zed** that a write ends with no later update ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      update("x **Zed**", (view) => atTheCaret(view, "x **Zed**")),
      (view) => {
        view.dispatch(view.state.tr.setStoredMarks([]));
        expect(view.composing, "ProseMirror no longer composes after the write").toBe(false);
      },
    ]);
    expect(reads).toEqual([LITERAL_X_ZED, LITERAL_X_ZED, BOLD_X_ZED]);
  });
});

for (const words of ["Zed", "Zed\nMore"]) {
  test(`${JSON.stringify(words)} inserted over a styled cross-block selection keeps the selected strong mark`, async () => {
    await withMarksEditor("Al**pha**\n\nBravo", ({ view, ydoc }) => {
      view.focus();
      const from = before(view.state.doc, "pha");
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(view.state.doc, from, before(view.state.doc, "vo"))
        )
      );
      const event = insertOnThePage(view, words, overTheSelection);
      expect(event.defaultPrevented).toBe(true);
      const expected: AuthoredRun[][] = [
        [
          ["Al", [], null],
          ["Zed", ["strong"], TYPIST],
          ...(words.includes("\n")
            ? ([
                ["\uFFFC", [], null],
                ["More", ["strong"], TYPIST],
              ] as const)
            : []),
          ["vo", [], null],
        ],
      ];
      expect(authoredRuns(view.state.doc)).toEqual(expected);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
      expect(blocks(view.state.doc)).toEqual([["paragraph", `Al${words.replace("\n", "⏎")}vo`]]);
      expect(view.state.selection.head).toBe(from + words.length);
    });
  });
}

test("pa composed over pha on the second line of a code block leaves both characters the typist's", async () => {
  await withMarksEditor("```\nx\nAlpha\n```", async ({ view, ydoc }) => {
    const { offered } = await composeOver(
      view,
      overPha,
      ["pa"],
      {
        first: (view, text) => oneBlockHolding(view, `x\nAl${text}`, "x\nAl".length + text.length),
        next: atTheCaret,
      },
      "pa"
    );
    expect(offered, "the DOM diff kept the shared a").toEqual(["p"]);
    expect(blocks(view.state.doc)).toEqual([["code_block", "x\nAlpa"]]);
    const expected: AuthoredRun[][] = [
      [
        ["x\nAl", [], null],
        ["pa", [], TYPIST],
      ],
    ];
    expect(authoredRuns(view.state.doc)).toEqual(expected);
    expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
  });
});

for (const [name, seed, kept] of [
  ["in a paragraph", "Bravo", []],
  ["in a list item's later paragraph", "- First\n\n  Bravo", [["paragraph", "First"]]],
] satisfies [string, string, string[][]][]) {
  test(`a lone inserted line break after a code fence ${name} runs no input rule, while Enter does`, async () => {
    for (const enter of [false, true]) {
      await withMarksEditor(seed, ({ press, view }) => {
        view.focus();
        placeCaret(view, before(view.state.doc, "Bravo"));
        typeText(view, "```");
        if (enter) press("Enter");
        else expect(insertOnThePage(view, "\n", atTheCaret).defaultPrevented).toBe(true);
        expect(blocks(view.state.doc)).toEqual([
          ...kept,
          enter ? ["code_block", "Bravo"] : ["paragraph", "```⏎Bravo"],
        ]);
        expect(
          markedRuns(view.state.doc)
            .flat()
            .every(([, marks]) => marks.length === 0)
        ).toBe(true);
      });
    }
  });
}

test("a lone inserted line break in a broken ask bypasses input rules when its direct guard dispatches the insert", async () => {
  await withMarksEditor(
    ":::ask{#a1}\nQuestion?\n\n- First\n\n  Bravo\n:::\n",
    ({ view, ydoc }) => {
      const ask = ydoc.getXmlFragment("prosemirror").get(0);
      if (!(ask instanceof Y.XmlElement)) throw new Error("the document opens with no ask");
      const extra = new Y.XmlElement("paragraph");
      extra.insert(0, [new Y.XmlText("Kept")]);
      ask.insert(ask.length, [extra]);
      const broken = view.state.doc.firstChild;
      expect(broken?.type.name).toBe("ask");
      expect(broken?.type.contentMatch.matchFragment(broken.content)?.validEnd).toBeFalsy();
      view.focus();
      placeCaret(view, before(view.state.doc, "Bravo"));
      typeText(view, "```");
      const event = insertOnThePage(view, "\n", atTheCaret);
      expect(event.defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Question?"],
        ["paragraph", "First"],
        ["paragraph", "```⏎Bravo"],
        ["paragraph", "Kept"],
      ]);
      expect(authoredRuns(view.state.doc)).toEqual([
        [["Question?", [], null]],
        [["First", [], null]],
        [
          ["```", [], TYPIST],
          ["\uFFFCBravo", [], null],
        ],
        [["Kept", [], null]],
      ]);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(authoredRuns(view.state.doc));
    },
    { blockSchema: serverBlockSchema }
  );
});
