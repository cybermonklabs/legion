import { beforeAll, expect, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { type ProseMirrorNode, Y } from "@legion/proof-editor/testing";
import {
  loadedEngine,
  type MarkdownEngine,
  type RawHtml,
  warmMarkdownRenderer,
} from "../refs/markdown-engine";
import {
  ADDED_WORDS_CLASS,
  CHANGED_BLOCK_CLASS,
  type ChangeBaseline,
  changeCount,
  changeMarksAgainst,
  REMOVED_BLOCK_CLASS,
  REMOVED_WORDS_CLASS,
} from "./change-marks";
import { createEditor } from "./editor";
import { compiledBlockSchema } from "./schema";

function render(markdown: string, rawHtml: RawHtml = "refuse"): ProseMirrorNode {
  const doc = loadedEngine()?.parse(markdown, undefined, rawHtml);
  if (doc === undefined) throw new Error(`the engine rendered nothing for "${markdown}"`);
  return doc;
}

function baselineOf(markdown: string): ChangeBaseline {
  const doc = loadedEngine()?.parse(markdown);
  return { markdown, tree: doc === undefined ? undefined : (doc.toJSON() as DisplayTree) };
}

function baselineWithoutTree(markdown: string): ChangeBaseline {
  return { markdown, tree: undefined };
}

function warmEngine(): MarkdownEngine {
  const engine = loadedEngine();
  if (engine === undefined) throw new Error("the markdown engine is not warm");
  return engine;
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("a word changed inside a paragraph marks that paragraph, the added words and the lost ones", () => {
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n\nThe end.\n";
  const doc = render("# Plan\n\nThe plan ships behind a canary today.\n\nThe end.\n");
  const text = "The plan ships behind a canary today.";

  expect(changeMarksAgainst(baselineOf(baseline), doc)).toEqual({
    text: [
      { blockIndex: 1, className: CHANGED_BLOCK_CLASS },
      {
        blockIndex: 1,
        className: ADDED_WORDS_CLASS,
        range: { from: text.indexOf("canary"), to: text.indexOf("canary") + "canary".length },
      },
    ],
    widgets: [
      {
        blockIndex: 1,
        className: REMOVED_WORDS_CLASS,
        offset: text.indexOf("canary"),
        text: "flag",
      },
    ],
  });
});

test("a changed pair too far apart to diff is drawn as the whole block, struck through and added", () => {
  const before = Array.from({ length: 600 }, (_, index) => `before${index}`).join(" ");
  const after = Array.from({ length: 600 }, (_, index) => `after${index}`).join(" ");
  const doc = render(`# Plan\n\n${after}\n`);

  expect(changeMarksAgainst(baselineOf(`# Plan\n\n${before}\n`), doc)).toEqual({
    text: [
      { blockIndex: 1, className: CHANGED_BLOCK_CLASS },
      { blockIndex: 1, className: ADDED_WORDS_CLASS, range: { from: 0, to: after.length } },
    ],
    widgets: [{ blockIndex: 1, className: REMOVED_WORDS_CLASS, offset: 0, text: before }],
  });
});

test("a paragraph that only lost words draws them where they stood", () => {
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const doc = render("# Plan\n\nThe plan ships today.\n");
  const text = "The plan ships today.";

  expect(changeMarksAgainst(baselineOf(baseline), doc)).toEqual({
    text: [{ blockIndex: 1, className: CHANGED_BLOCK_CLASS }],
    widgets: [
      {
        blockIndex: 1,
        className: REMOVED_WORDS_CLASS,
        offset: text.indexOf("today"),
        text: "behind a flag ",
      },
    ],
  });
});

test("a paragraph replaced by a rule draws the words it lost in the editor", async () => {
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const lost = "The plan ships behind a flag today.";
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: new Y.Doc(),
  });

  try {
    handle.setMarkdown("# Plan\n\n---\n");
    const marks = changeMarksAgainst(baselineOf(baseline), handle.view.state.doc);
    expect(marks).toEqual({
      text: [{ blockIndex: 1, className: CHANGED_BLOCK_CLASS }],
      widgets: [{ blockIndex: 1, className: REMOVED_WORDS_CLASS, offset: 0, text: lost }],
    });

    handle.setChangeDecorations(marks);

    expect(
      Array.from(
        handle.view.dom.querySelectorAll(`.${REMOVED_WORDS_CLASS}`),
        (element) => element.textContent
      )
    ).toEqual([lost]);
  } finally {
    await handle.destroy();
    root.remove();
  }
});

test("a block removed since the baseline becomes a widget between the two blocks it sat between", () => {
  const baseline = "# Plan\n\nThe middle block.\n\nThe end.\n";
  const doc = render("# Plan\n\nThe end.\n");

  expect(changeMarksAgainst(baselineOf(baseline), doc)).toEqual({
    text: [],
    widgets: [{ blockIndex: 1, className: REMOVED_BLOCK_CLASS, text: "The middle block." }],
  });
});

test("a block removed from the end of the baseline becomes a widget at the end of the document", () => {
  const baseline = "# Plan\n\nThe end.\n";
  const doc = render("# Plan\n");

  expect(changeMarksAgainst(baselineOf(baseline), doc)).toEqual({
    text: [],
    widgets: [{ blockIndex: 1, className: REMOVED_BLOCK_CLASS, text: "The end." }],
  });
});

test("a block added since the baseline is marked as changed, with every word of it added", () => {
  const baseline = "# Plan\n\nThe end.\n";
  const added = "A new middle block.";
  const doc = render(`# Plan\n\n${added}\n\nThe end.\n`);

  expect(changeMarksAgainst(baselineOf(baseline), doc)).toEqual({
    text: [
      { blockIndex: 1, className: CHANGED_BLOCK_CLASS },
      { blockIndex: 1, className: ADDED_WORDS_CLASS, range: { from: 0, to: added.length } },
    ],
    widgets: [],
  });
});

test("the change count names each edited, added and removed block once", () => {
  const engine = warmEngine();
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n\nThe old note.\n\nThe end.\n";
  const version = "# Plan\n\nThe plan ships behind a canary today.\n\nThe end.\n\nA new close.\n";

  expect(changeCount(engine, baselineOf(baseline), baselineOf(version))).toBe(3);
  expect(changeCount(engine, baselineWithoutTree(baseline), baselineWithoutTree(version))).toBe(3);
});

test("the change count of a version that only adds or only removes a block is one", () => {
  const engine = warmEngine();
  const short = "# Plan\n\nThe end.\n";
  const long = "# Plan\n\nA new middle block.\n\nThe end.\n";

  expect(changeCount(engine, baselineOf(short), baselineOf(long))).toBe(1);
  expect(changeCount(engine, baselineOf(long), baselineOf(short))).toBe(1);
});

test("the change count of an equal version is zero", () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n";

  expect(changeCount(warmEngine(), baselineOf(markdown), baselineOf(markdown))).toBe(0);
});

test("the change count against a baseline that held no text is every block of the version", () => {
  const engine = warmEngine();

  expect(
    changeCount(engine, baselineWithoutTree(""), baselineOf("# Plan\n\nA first block.\n"))
  ).toBe(2);
  expect(changeCount(engine, baselineWithoutTree(""), baselineWithoutTree(""))).toBe(0);
});

test("the change count against a baseline the engine refuses is unknown", () => {
  const refused = 'see <span data-dispatch="bogus">this</span> now';

  expect(
    changeCount(warmEngine(), baselineOf(refused), baselineOf("# Plan\n\nThe only block.\n"))
  ).toBeUndefined();
});

test("a baseline equal to the rendered document marks nothing", () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n";

  expect(changeMarksAgainst(baselineOf(markdown), render(markdown))).toEqual({
    text: [],
    widgets: [],
  });
});

test("an absent baseline marks nothing", () => {
  expect(changeMarksAgainst(undefined, render("# Plan\n\nA first approval request.\n"))).toEqual({
    text: [],
    widgets: [],
  });
});

test("a baseline that held no text marks every block of the version as added", () => {
  const markdown = "# Plan\n\nA first approval request.\n";
  const first = "Plan";
  const second = "A first approval request.";

  expect(changeMarksAgainst(baselineWithoutTree(""), render(markdown))).toEqual({
    text: [
      { blockIndex: 0, className: CHANGED_BLOCK_CLASS },
      { blockIndex: 0, className: ADDED_WORDS_CLASS, range: { from: 0, to: first.length } },
      { blockIndex: 1, className: CHANGED_BLOCK_CLASS },
      { blockIndex: 1, className: ADDED_WORDS_CLASS, range: { from: 0, to: second.length } },
    ],
    widgets: [],
  });
  expect(changeCount(warmEngine(), baselineWithoutTree(""), baselineOf(markdown))).toBe(2);
});

test("a baseline and a version that both held no text mark nothing and count none", () => {
  expect(changeMarksAgainst(baselineWithoutTree(""), render(""))).toEqual({
    text: [],
    widgets: [],
  });
  expect(changeCount(warmEngine(), baselineWithoutTree(""), baselineWithoutTree(""))).toBe(0);
});

test("a baseline whose answer carried no reading is parsed into the same marks", () => {
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n\nThe old note.\n";
  const doc = render("# Plan\n\nThe plan ships behind a canary today.\n");
  const text = "The plan ships behind a canary today.";

  expect(changeMarksAgainst(baselineWithoutTree(baseline), doc)).toEqual({
    text: [
      { blockIndex: 1, className: CHANGED_BLOCK_CLASS },
      {
        blockIndex: 1,
        className: ADDED_WORDS_CLASS,
        range: { from: text.indexOf("canary"), to: text.indexOf("canary") + "canary".length },
      },
    ],
    widgets: [
      {
        blockIndex: 1,
        className: REMOVED_WORDS_CLASS,
        offset: text.indexOf("canary"),
        text: "flag",
      },
      { blockIndex: 2, className: REMOVED_BLOCK_CLASS, text: "The old note." },
    ],
  });
  expect(changeMarksAgainst(baselineWithoutTree(baseline), doc)).toEqual(
    changeMarksAgainst(baselineOf(baseline), doc)
  );
});

test("a baseline the engine refuses marks nothing", () => {
  const refused = 'see <span data-dispatch="bogus">this</span> now';

  expect(changeMarksAgainst(baselineOf(refused), render("# Plan\n\nThe only block.\n"))).toEqual({
    text: [],
    widgets: [],
  });
});

test("an unchanged version holding an inline HTML comment keeps it in the baseline and marks nothing", () => {
  const markdown =
    "# Plan\n\nHeld <!-- legion: keep me --> here.\n\n<!-- legion: and me -->\n\nAfter.\n";
  const baseline = render(markdown);
  const comments: string[] = [];
  baseline.descendants((node) => {
    if (node.type.name === "html") comments.push(String(node.attrs.value ?? ""));
    return true;
  });

  expect(comments).toEqual(["<!-- legion: keep me -->", "<!-- legion: and me -->"]);
  expect(changeMarksAgainst(baselineOf(markdown), baseline)).toEqual({ text: [], widgets: [] });

  const asABodyDrawsIt = render(markdown, "text");
  expect(asABodyDrawsIt.childCount).toBe(baseline.childCount - 1);
  expect(changeMarksAgainst(baselineOf(markdown), asABodyDrawsIt)).toEqual({
    text: [],
    widgets: [{ blockIndex: 2, className: REMOVED_BLOCK_CLASS, text: "" }],
  });
});
