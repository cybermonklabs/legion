import { beforeAll, expect, test } from "bun:test";
import { type ProseMirrorNode, Y } from "@legion/proof-editor/testing";

import type { DisplayTree } from "../../api/types";
import { loadedEngine, type RawHtml, warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  ADDED_WORDS_CLASS,
  CHANGED_BLOCK_CLASS,
  type ChangeBaseline,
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

test("a baseline whose version held no text marks nothing", () => {
  expect(
    changeMarksAgainst(baselineWithoutTree(""), render("# Plan\n\nA first approval request.\n"))
  ).toEqual({
    text: [],
    widgets: [],
  });
});

// The server leaves out a tree it could not encode, and its reader falls back to the markdown
// beside it (`pmdoc/display_json.go`'s `encodeDisplayTree`). The approver must still be shown
// what changed: the text is parsed by the engine the tree would have been drawn with, and marks
// the same blocks.
test("a baseline whose tree failed to encode is parsed into the same marks", () => {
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
