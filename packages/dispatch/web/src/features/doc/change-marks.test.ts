import { beforeAll, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "prosemirror-model";
import * as Y from "yjs";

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

/** The document the editor would render for `markdown`: `changeMarksAgainst` reads the editor's
 *  own document, and the headless engine builds the same one. Passing `rawHtml: "text"` reads the
 *  source as a body renderer (`MarkdownBody`) draws it, where an HTML comment draws as nothing. */
function render(markdown: string, rawHtml: RawHtml = "refuse"): ProseMirrorNode {
  const doc = loadedEngine()?.parse(markdown, undefined, rawHtml);
  if (doc === undefined) throw new Error(`the engine rendered nothing for "${markdown}"`);
  return doc;
}

/** The baseline the approval column carries: the stored text of the version the one on screen is
 *  marked against, with the reading the server sent of it. The page's own engine reads a text
 *  into the same document Go's version-mode read does (what the pmdoc differential holds equal),
 *  and a text the parser refuses carries no reading, as it does from the server. */
function baselineOf(markdown: string): ChangeBaseline {
  const doc = loadedEngine()?.parse(markdown);
  return { markdown, tree: doc === undefined ? undefined : (doc.toJSON() as DisplayTree) };
}

/** The same baseline as a pod of the build before this one answers it: the stored text, and no
 *  reading at all. */
function baselineWithoutTree(markdown: string): ChangeBaseline {
  return { markdown, tree: undefined };
}

// The marks are computed from the shared engine in the task that asks for them, as the page's
// shell has warmed it by the time a document version is on the screen.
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
    // The word the paragraph lost is drawn at the offset its replacement now stands at.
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
  // The word diff gives up past its bound (`change-set.ts`), and the column draws what it is
  // handed: the baseline's block beside the one that replaced it, rather than nothing.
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

// INFRA-575: a paragraph the version replaced by a rule pairs as a changed block, and the block
// that replaced it holds no text for the lost words to stand inside. The approver is shown the
// changed-block bar, so the words must reach the page too; this row runs them through the real
// editor, which is what draws the decoration set the marks name.
test("a paragraph replaced by a rule draws the words it lost in the editor", async () => {
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const lost = "The plan ships behind a flag today.";
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    // This row reads the editor's decorations, never its decision blocks.
    onAskBlockHosts: () => {},
    // No picture in this row's document, so nothing ever asks for a latest version.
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

    // The rule holds no text, so the editor draws the words before it rather than dropping them.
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

test("a block the version gained is marked, with every word in it gained", () => {
  const baseline = "# Plan\n\nThe queue drains first.\n";
  const gained = "The replica waits an hour.";
  const doc = render(`# Plan\n\nThe queue drains first.\n\n${gained}\n`);

  expect(changeMarksAgainst(baselineOf(baseline), doc)).toEqual({
    text: [
      { blockIndex: 2, className: CHANGED_BLOCK_CLASS },
      {
        blockIndex: 2,
        className: ADDED_WORDS_CLASS,
        range: { from: 0, to: gained.length },
      },
    ],
    widgets: [],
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
  // The server builds no tree for an empty text (`text_trees.go`), so such a baseline arrives as
  // its own empty markdown. Every block of the version is new, and a first approval marks none.
  expect(
    changeMarksAgainst(baselineWithoutTree(""), render("# Plan\n\nA first approval request.\n"))
  ).toEqual({
    text: [],
    widgets: [],
  });
});

// A pod of the build before this one answers the baseline version with its markdown and no
// reading, for as long as a rollout takes. The approver must still be shown what changed: the
// text is parsed by the engine the tree would have been drawn with, and marks the same blocks.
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
  // The two answers are one document: a baseline read on either side of a rollout marks alike.
  expect(changeMarksAgainst(baselineWithoutTree(baseline), doc)).toEqual(
    changeMarksAgainst(baselineOf(baseline), doc)
  );
});

test("a baseline the engine refuses marks nothing", () => {
  // A mark span of a kind this schema does not carry: the parser throws and the engine answers
  // nothing for it (`markdown-engine.ts`), so neither the server's reading of it nor this page's
  // own parse of its text draws anything.
  const refused = 'see <span data-dispatch="bogus">this</span> now';

  expect(changeMarksAgainst(baselineOf(refused), render("# Plan\n\nThe only block.\n"))).toEqual({
    text: [],
    widgets: [],
  });
});

// The raw-HTML policy is a parse option the body renderers pass; the version column passes none,
// so a document's own baseline is parsed with an HTML comment a node of it, as it is a node of
// the document the editor holds. An unchanged version holding one is therefore drawn with no
// marks at all.
//
// The empty marks alone cannot say that, whatever comment the version holds: an inline comment
// adds no text to the paragraph it stands in, and a block comment a version column passing
// `rawHtml: "text"` had dropped would leave the editor's own block unpaired, which
// `changeMarksAgainst` draws nothing for. The second half of the row is what reads the policy:
// against the draw a body makes of that same source, the block the body drops is marked
// removed, and a version column that parsed as a body does would pair those two draws block for
// block and mark nothing.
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

  // And the baseline is the document's own parse rather than a body's: a body holds one block
  // fewer for this source, and the marks against that draw are the removed block it dropped.
  const asABodyDrawsIt = render(markdown, "text");
  expect(asABodyDrawsIt.childCount).toBe(baseline.childCount - 1);
  expect(changeMarksAgainst(baselineOf(markdown), asABodyDrawsIt)).toEqual({
    text: [],
    widgets: [{ blockIndex: 2, className: REMOVED_BLOCK_CLASS, text: "" }],
  });
});
