import { afterEach, beforeAll, expect, test } from "bun:test";
import type { ProseMirrorNode } from "@legion/proof-editor/display";

import { loadedEngine } from "../refs/engine-state";
import { type MarkdownEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { quoteMarkdown } from "./quote-reply";
import { selectionMarkdown, selectionTree } from "./selection-markdown";

// The one serializer writes the selection's tree, and the one parser reads the writing back, so
// the rows load the engine first. Each row holds what the reader sees in the writing read back:
// its blocks, their words and the marks on them, and no spelling of the Markdown.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  document.body.replaceChildren();
});

function engine(): MarkdownEngine {
  const loaded = loadedEngine();
  if (loaded === undefined) throw new Error("The Markdown engine did not load");
  return loaded;
}

/** The Markdown the serializer writes for `html` drawn on the page as a text drawn from Markdown
 *  is (`drawn`), or as the page's own elements around one: of all of it, or of the range `select`
 *  makes inside it. */
function markdownOf(html: string, select?: (root: HTMLElement) => Range, drawn = true): string {
  const root = document.createElement("div");
  if (drawn) root.className = "dispatch-markdown";
  root.innerHTML = html;
  document.body.append(root);
  let range = select?.(root);
  if (range === undefined) {
    range = document.createRange();
    range.selectNodeContents(root);
  }
  return selectionMarkdown(engine(), selectionTree(range, root));
}

/** A block's name with the attributes a reader sees in it. */
function blockName(node: ProseMirrorNode): string {
  const { attrs } = node;
  switch (node.type.name) {
    case "heading":
      return `heading ${attrs.level}`;
    case "ordered_list":
      return `ordered_list from ${attrs.order}`;
    case "code_block":
      return attrs.language ? `code_block ${attrs.language}` : "code_block";
    case "list_item":
      return typeof attrs.checked === "boolean"
        ? `list_item checked=${attrs.checked}`
        : "list_item";
    default:
      return node.type.name;
  }
}

/** A textblock's runs, each mark around its words by name, a link with its target. */
function runsOf(block: ProseMirrorNode): string {
  let runs = "";
  block.forEach((node) => {
    if (node.type.name === "hardbreak") {
      runs += "[break]";
      return;
    }
    if (node.type.name === "image") {
      runs += `[image alt=${node.attrs.alt} src=${node.attrs.src}]`;
      return;
    }
    const names = node.marks.map((mark) =>
      mark.type.name === "link" ? `link ${mark.attrs.href}` : mark.type.name
    );
    runs += names.reduceRight(
      (text, name) => `[${name}]${text}[/${name.split(" ")[0]}]`,
      node.text ?? ""
    );
  });
  return runs;
}

/** What the reader sees in `markdown` read back: each textblock and leaf block, by the blocks it
 *  stands in, with its runs. */
function readBack(markdown: string): string[] {
  const doc = engine().read(markdown);
  if (doc === undefined) throw new Error(`the engine refused ${markdown}`);
  const lines: string[] = [];
  const visit = (node: ProseMirrorNode, path: readonly string[]): void => {
    const at = [...path, blockName(node)];
    if (node.isTextblock) {
      lines.push(`${at.join(" > ")}: ${runsOf(node)}`);
    } else if (node.isLeaf) {
      lines.push(at.join(" > "));
    } else {
      node.forEach((child) => {
        visit(child, at);
      });
    }
  };
  doc.forEach((child) => {
    visit(child, []);
  });
  return lines;
}

/** What the reader sees in the selection's Markdown. */
function seen(html: string, select?: (root: HTMLElement) => Range, drawn = true): string[] {
  return readBack(markdownOf(html, select, drawn));
}

/** A range from `from` in the first text holding it to the end of `to` in the first holding it. */
function between(root: HTMLElement, from: string, to: string): Range {
  const range = document.createRange();
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let started = false;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const text = node.textContent ?? "";
    if (!started && text.includes(from)) {
      range.setStart(node, text.indexOf(from));
      started = true;
    }
    if (started && text.includes(to)) {
      range.setEnd(node, text.indexOf(to) + to.length);
      return range;
    }
  }
  throw new Error(`no "${from}" … "${to}" in the text`);
}

test("each paragraph is a block of its own, its line breaks and runs of space one space", () => {
  expect(seen("<p>The audit\n   is done.</p>\n<p>Flip.</p>")).toEqual([
    "paragraph: The audit is done.",
    "paragraph: Flip.",
  ]);
});

test("bold, italics and strikethrough keep their marks, outside the spaces at their edges", () => {
  expect(
    seen(
      "<p><strong>Recommended: Flip.</strong> It is <em>much </em>cheaper, <del>not</del> so.</p>"
    )
  ).toEqual([
    "paragraph: [strong]Recommended: Flip.[/strong] It is [emphasis]much[/emphasis] cheaper, [strike_through]not[/strike_through] so.",
  ]);
  expect(seen("<p><b>bold</b> and <i>slanted</i> and <s>gone</s></p>")).toEqual([
    "paragraph: [strong]bold[/strong] and [emphasis]slanted[/emphasis] and [strike_through]gone[/strike_through]",
  ]);
  // Bold inside italics keeps both.
  expect(seen("<p><em>very <strong>much</strong> so</em></p>")).toEqual([
    "paragraph: [emphasis]very [/emphasis][emphasis][strong]much[/strong][/emphasis][emphasis] so[/emphasis]",
  ]);
});

test("a part of a formatted run that is selected keeps the run's mark", () => {
  expect(
    seen("<p>Before <strong>Recommended: ship it as is.</strong> After</p>", (root) =>
      between(root, "ship it", "as is")
    )
  ).toEqual(["paragraph: [strong]ship it as is[/strong]"]);
  expect(
    seen("<p>The <code>--dry-run</code> flag</p>", (root) => between(root, "dry", "run"))
  ).toEqual(["paragraph: [inlineCode]dry-run[/inlineCode]"]);
});

test("a code span holds its text as it reads, whatever backticks it holds", () => {
  expect(seen("<p>Run <code>__tests__/*.ts</code> first</p>")).toEqual([
    "paragraph: Run [inlineCode]__tests__/*.ts[/inlineCode] first",
  ]);
  expect(seen("<p><code>a `b` c</code></p>")).toEqual([
    "paragraph: [inlineCode]a `b` c[/inlineCode]",
  ]);
  expect(seen("<p><code>`tick`</code></p>")).toEqual([
    "paragraph: [inlineCode]`tick`[/inlineCode]",
  ]);
  expect(seen("<p>press <kbd>q</kbd></p>")).toEqual([
    "paragraph: press [inlineCode]q[/inlineCode]",
  ]);
});

test("a code block is one block: its language, and its lines as they are", () => {
  expect(
    seen('<pre data-language="ts"><code>const a = "*";\n\n  return __a__;\n</code></pre>')
  ).toEqual(['code_block ts: const a = "*";\n\n  return __a__;']);
  expect(seen('<pre><code class="language-sh">ls -la</code></pre>')).toEqual([
    "code_block sh: ls -la",
  ]);
  // A fence the code itself holds stays the code's.
  expect(seen("<pre><code>```\ninner\n```</code></pre>")).toEqual(["code_block: ```\ninner\n```"]);
  // The selected lines alone.
  expect(
    seen("<pre><code>one\ntwo\nthree</code></pre>", (root) => between(root, "two", "three"))
  ).toEqual(["code_block: two\nthree"]);
});

test("a link keeps its text and where it goes; a bare address stays its address", () => {
  expect(seen('<p>See <a href="https://example.com/a_b">the <em>plan</em></a>.</p>')).toEqual([
    "paragraph: See [link https://example.com/a_b]the [/link][link https://example.com/a_b][emphasis]plan[/emphasis][/link].",
  ]);
  expect(seen('<p><a href="https://example.com/a_b">https://example.com/a_b</a></p>')).toEqual([
    "paragraph: [link https://example.com/a_b]https://example.com/a_b[/link]",
  ]);
  expect(seen('<p><a href="/files/my plan (v2).md">plan</a></p>')).toEqual([
    "paragraph: [link /files/my plan (v2).md]plan[/link]",
  ]);
  // A link with nowhere to go is its text.
  expect(seen("<p><a>plain</a></p>")).toEqual(["paragraph: plain"]);
});

test("a Dispatch reference drawn as a chip posts as the reference", () => {
  expect(
    seen(
      '<p>As <a href="/issues/PANE-5/spec" data-dispatch-ref="dispatch://PANE-5/spec"><span>PANE-5 spec</span></a> says</p>'
    )
  ).toEqual(["paragraph: As dispatch://PANE-5/spec says"]);
});

test("a picture keeps its description and its address", () => {
  expect(seen('<p><img alt="The [first] chart" src="https://example.com/c.png"></p>')).toEqual([
    "paragraph: [image alt=The [first] chart src=https://example.com/c.png]",
  ]);
  expect(
    seen(
      '<p><a data-dispatch-href="dispatch://PANE/artifact/chart-png" href="/x"><img alt="chart" src="blob:1"></a></p>'
    )
  ).toEqual(["paragraph: [image alt=chart src=dispatch://PANE/artifact/chart-png]"]);
});

test("each list item is an item of its list, numbered from its place in the list", () => {
  expect(seen("<ul><li><p>one</p></li><li><p>two <code>2</code></p></li></ul>")).toEqual([
    "bullet_list > list_item > paragraph: one",
    "bullet_list > list_item > paragraph: two [inlineCode]2[/inlineCode]",
  ]);
  expect(seen("<ol><li>first</li><li>second</li><li>third</li></ol>")).toEqual([
    "ordered_list from 1 > list_item > paragraph: first",
    "ordered_list from 1 > list_item > paragraph: second",
    "ordered_list from 1 > list_item > paragraph: third",
  ]);
  // A selection that starts at the second item keeps the number the page shows.
  expect(
    seen("<ol><li>first</li><li>second</li><li>third</li></ol>", (root) =>
      between(root, "second", "third")
    )
  ).toEqual([
    "ordered_list from 2 > list_item > paragraph: second",
    "ordered_list from 2 > list_item > paragraph: third",
  ]);
  expect(seen('<ol start="4"><li>fourth</li><li>fifth</li></ol>')).toEqual([
    "ordered_list from 4 > list_item > paragraph: fourth",
    "ordered_list from 4 > list_item > paragraph: fifth",
  ]);
});

/** A drawn source to quote, the quote whose reading the caller keeps (`main`), and in document
 *  order each list's and item's `spread` in that reading. */
interface QuoteSpacingCase {
  readonly name: string;
  readonly source: string;
  readonly main: string;
  readonly spreads: (readonly [string, boolean])[];
}

const QUOTE_SPACING_CASES: readonly QuoteSpacingCase[] = [
  {
    name: "tight two-item list",
    source: "- **skip** and `one`\n- *stale* and `two`",
    main: "> - **skip** and `one`\n>\n> - *stale* and `two`",
    spreads: [
      ["bullet_list", true],
      ["list_item", false],
      ["list_item", false],
    ],
  },
  {
    name: "loose two-item list",
    source: "- **skip** and `one`\n\n- *stale* and `two`",
    main: "> - **skip** and `one`\n>\n> - *stale* and `two`",
    spreads: [
      ["bullet_list", true],
      ["list_item", false],
      ["list_item", false],
    ],
  },
  {
    name: "one-item list",
    source: "- **skip** and `one`",
    main: "> - **skip** and `one`",
    spreads: [
      ["bullet_list", false],
      ["list_item", false],
    ],
  },
  {
    name: "paragraph followed by a nested list in one item",
    source: "- **outer**\n  - `inner`",
    main: "> - **outer**\n>\n>   - `inner`",
    spreads: [
      ["bullet_list", false],
      ["list_item", true],
      ["bullet_list", false],
      ["list_item", false],
    ],
  },
  {
    name: "two paragraphs in one item",
    source: "- **first**\n\n  *second*",
    main: "> - **first**\n>\n>   *second*",
    spreads: [
      ["bullet_list", false],
      ["list_item", true],
    ],
  },
  {
    name: "nested tight list",
    source: "- **outer**\n  - `inner one`\n  - *inner two*\n- last",
    main: "> - **outer**\n>\n>   - `inner one`\n>\n>   - *inner two*\n>\n> - last",
    spreads: [
      ["bullet_list", false],
      ["list_item", true],
      ["bullet_list", true],
      ["list_item", false],
      ["list_item", false],
      ["list_item", false],
    ],
  },
  {
    name: "heading, list and paragraph",
    source: "## Before\n\n- **skip** and `one`\n- *stale* and `two`\n\nAfter.",
    main: "> ## Before\n>\n> - **skip** and `one`\n>\n> - *stale* and `two`\n>\n> After.",
    spreads: [
      ["bullet_list", true],
      ["list_item", false],
      ["list_item", false],
    ],
  },
];

for (const row of QUOTE_SPACING_CASES) {
  test(`quoting a ${row.name} keeps main's list and item spacing, text, marks and blocks`, () => {
    const shape = (node: ProseMirrorNode): unknown => {
      const { blockId: _blockId, ...attrs } = node.attrs;
      return {
        type: node.type.name,
        attrs,
        text: node.text ?? null,
        marks: node.marks.map((mark) => mark.toJSON()),
        content: Array.from({ length: node.childCount }, (_, at) => shape(node.child(at))),
      };
    };
    const source = engine().read(row.source);
    const expected = engine().read(row.main);
    if (source === undefined || expected === undefined) {
      throw new Error("the engine refused a recorded quote case");
    }
    const root = document.createElement("div");
    root.className = "dispatch-markdown";
    root.append(engine().serializer.serializeFragment(source.content));
    document.body.append(root);
    const range = document.createRange();
    range.selectNodeContents(root);
    const selected = selectionTree(range, root);
    const selectedQuote = engine().schema.nodeFromJSON({
      type: "doc",
      content: [{ type: "blockquote", content: selected }],
    });
    const actual = engine().read(quoteMarkdown(engine(), selected));
    if (actual === undefined) throw new Error("the engine refused its quote");
    const spreads: (readonly [string, boolean])[] = [];
    actual.descendants((node) => {
      if (typeof node.attrs.spread === "boolean") {
        spreads.push([node.type.name, node.attrs.spread]);
      }
    });
    expect(spreads).toEqual(row.spreads);
    expect(shape(actual)).toEqual(shape(expected));
    expect(shape(selectedQuote)).toEqual(shape(expected));
  });
}

test("a nested list and an item's later paragraph stay in their item", () => {
  expect(
    seen(
      "<ul><li><p>outer</p><p>more</p><ul><li><p>inner</p></li></ul></li><li><p>next</p></li></ul>"
    )
  ).toEqual([
    "bullet_list > list_item > paragraph: outer",
    "bullet_list > list_item > paragraph: more",
    "bullet_list > list_item > bullet_list > list_item > paragraph: inner",
    "bullet_list > list_item > paragraph: next",
  ]);
});

test("a task list item keeps its box", () => {
  expect(
    seen(
      '<ul><li><input type="checkbox" checked> done</li><li><input type="checkbox"> open</li></ul>'
    )
  ).toEqual([
    "bullet_list > list_item checked=true > paragraph: done",
    "bullet_list > list_item checked=false > paragraph: open",
  ]);
  expect(seen('<ul><li data-checked="true"><p>done</p></li></ul>')).toEqual([
    "bullet_list > list_item checked=true > paragraph: done",
  ]);
});

test("a quote, a heading and a rule keep their kinds", () => {
  expect(seen("<blockquote><p>said <em>before</em></p><p>and after</p></blockquote>")).toEqual([
    "blockquote > paragraph: said [emphasis]before[/emphasis]",
    "blockquote > paragraph: and after",
  ]);
  expect(seen("<h2>The plan</h2><p>text</p><hr><h4>Detail</h4>")).toEqual([
    "heading 2: The plan",
    "paragraph: text",
    "hr",
    "heading 4: Detail",
  ]);
  expect(seen("<blockquote><ul><li>quoted item</li></ul></blockquote>")).toEqual([
    "blockquote > bullet_list > list_item > paragraph: quoted item",
  ]);
});

test("a table row is a block, its cells apart", () => {
  expect(
    seen(
      "<table><thead><tr><th>Lease</th><th>Shard</th></tr></thead><tbody><tr><td>4411</td><td><code>3</code></td></tr></tbody></table>"
    )
  ).toEqual(["paragraph: Lease | Shard", "paragraph: 4411 | [inlineCode]3[/inlineCode]"]);
});

test("a line break inside a paragraph is a hard break; one that ends it is dropped", () => {
  expect(seen("<p>first<br>second<br></p>")).toEqual(["paragraph: first[break]second"]);
  expect(seen("<p><strong>first<br></strong>second</p>")).toEqual([
    "paragraph: [strong]first[/strong][break]second",
  ]);
});

test("text that is not formatting reads back as the characters it is", () => {
  expect(seen("<p>Run __tests__ over *.ts and snake_case_name</p>")).toEqual([
    "paragraph: Run __tests__ over *.ts and snake_case_name",
  ]);
  expect(seen("<p>a [link](x), a `tick`, a ~strike~ and a back\\slash</p>")).toEqual([
    "paragraph: a [link](x), a `tick`, a ~strike~ and a back\\slash",
  ]);
  expect(seen("<p>use &lt;div&gt; and &amp;amp; but 3 &lt; 4 &amp; 5</p>")).toEqual([
    "paragraph: use <div> and &amp; but 3 < 4 & 5",
  ]);
  expect(seen("<p>_lead and trail_</p>")).toEqual(["paragraph: _lead and trail_"]);
});

test("what Markdown reads as a block's mark at the start of a line reads back as its characters", () => {
  expect(seen("<p># not a heading</p><p>- not an item</p><p>2. not second</p>")).toEqual([
    "paragraph: # not a heading",
    "paragraph: - not an item",
    "paragraph: 2. not second",
  ]);
  expect(seen("<p>&gt; not a quote</p><p>+ plus</p><p>---</p><p>:::ask</p>")).toEqual([
    "paragraph: > not a quote",
    "paragraph: + plus",
    "paragraph: ---",
    "paragraph: :::ask",
  ]);
  // The same characters inside a line are the characters they are.
  expect(seen("<p>issue #12 - done, 2. later > now</p>")).toEqual([
    "paragraph: issue #12 - done, 2. later > now",
  ]);
  expect(seen("<p>one<br># two</p>")).toEqual(["paragraph: one[break]# two"]);
  expect(seen("<p>#hashtag, -5 degrees, 2024 was</p>")).toEqual([
    "paragraph: #hashtag, -5 degrees, 2024 was",
  ]);
});

test("a selection across blocks takes the selected part of each", () => {
  expect(
    seen(
      "<p>The check asks for it. <strong>Recommended: Flip.</strong></p><ul><li>Keep it</li><li>Flip it now</li></ul>",
      (root) => between(root, "Recommended", "Flip it")
    )
  ).toEqual([
    "paragraph: [strong]Recommended: Flip.[/strong]",
    "bullet_list > list_item > paragraph: Keep it",
    "bullet_list > list_item > paragraph: Flip it",
  ]);
});

test("outside a text drawn from Markdown, the page's own elements post as their words", () => {
  // A thread the page lays out as a list: its reply is no list item, its author's link no link.
  expect(
    seen(
      '<ul><li data-reply=""><div class="dispatch-markdown"><p>Done in <strong>one</strong> build.</p><ul><li><p>first</p></li></ul></div><p><a href="/agents/x">lease-tool implementer</a> · <strong>2 hours ago</strong></p></li><li data-reply=""><h3>Reply</h3><code>id</code></li></ul>',
      undefined,
      false
    )
  ).toEqual([
    "paragraph: Done in [strong]one[/strong] build.",
    "bullet_list > list_item > paragraph: first",
    "paragraph: lease-tool implementer · 2 hours ago",
    "paragraph: Reply",
    "paragraph: id",
  ]);
  // Their text reads back as written all the same.
  expect(seen("<p>*.ts by __init__</p>", undefined, false)).toEqual([
    "paragraph: *.ts by __init__",
  ]);
});

test("controls, icons and text only a screen reader hears are left out", () => {
  expect(
    seen(
      '<div><span class="sr-only">Answer options</span><button>Copy</button><input type="radio"><span aria-hidden="true">·</span><span role="img" aria-label="Selected">✓</span><span>Keep</span><textarea>draft</textarea></div><p hidden>gone</p>'
    )
  ).toEqual(["paragraph: Keep"]);
});

test("a card's own chrome a selection crosses, its kind word and time, is left out", () => {
  // The ask body draws its first line's end beside the question, between it and the options in
  // the page's order (`AskBody.tsx`), so a drag from the question to an option crosses it.
  expect(
    seen(
      '<div><p>The ledger moves first.</p><div data-quote-skip=""><span>question</span><time>just now</time></div><label><span>Ledger first</span></label></div>',
      (root) => between(root, "The ledger", "Ledger first")
    )
  ).toEqual(["paragraph: The ledger moves first.", "paragraph: Ledger first"]);
});

test("what the page lays out as a block is a block, whatever element draws it", () => {
  // An option's row: its label, and its description on the line under it.
  expect(
    seen(
      '<label style="display: flex"><input type="radio"><span><span><strong>Ship</strong> as is</span><span style="display: block">The flag ships on Monday.</span></span></label><label style="display: flex"><span>Hold</span></label>'
    )
  ).toEqual([
    "paragraph: [strong]Ship[/strong] as is",
    "paragraph: The flag ships on Monday.",
    "paragraph: Hold",
  ]);
  // A wrapper that takes no box of its own breaks nothing.
  expect(seen('<p>one <span style="display: contents">two</span> three</p>')).toEqual([
    "paragraph: one two three",
  ]);
});

test("text that keeps its own line breaks reads one block a line", () => {
  expect(seen('<p style="white-space: pre-wrap">first line\nsecond *line*\n\nthird</p>')).toEqual([
    "paragraph: first line",
    "paragraph: second *line*",
    "paragraph: third",
  ]);
});

test("the serializer writes the selection's tree, and nothing else writes Markdown", () => {
  expect(
    markdownOf("<p><strong>Recommended: Flip.</strong> It is <em>much</em> cheaper.</p>")
  ).toBe(
    engine()
      .serialize(
        engine().schema.nodeFromJSON({
          content: [
            {
              content: [
                { marks: [{ type: "strong" }], text: "Recommended: Flip.", type: "text" },
                { text: " It is ", type: "text" },
                { marks: [{ type: "emphasis" }], text: "much", type: "text" },
                { text: " cheaper.", type: "text" },
              ],
              type: "paragraph",
            },
          ],
          type: "doc",
        })
      )
      .replace(/\n+$/u, "")
  );
});
