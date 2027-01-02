import { afterEach, expect, test } from "bun:test";
import { escapeLineStart, escapeMarkdownText } from "../../lib/markdown-text";
import { scanReferences } from "../doc/drawn-titles";
import { createDoc, createEditor } from "../doc/editor";
import { compiledBlockSchema } from "../doc/schema";
import { collectReferenceAnchors } from "../refs/RefLink";
import { readSelectionMarkdown, selectionMarkdown } from "./selection-markdown";

afterEach(() => {
  document.body.replaceChildren();
});

function atReader<T>(path: string, read: () => T): T {
  const previous = window.location.href;
  window.history.replaceState(null, "", path);
  try {
    return read();
  } finally {
    window.history.replaceState(null, "", previous);
  }
}

function markdownOf(html: string, select?: (root: HTMLElement) => Range, drawn = true): string[] {
  const root = document.createElement("div");
  if (drawn) root.className = "dispatch-markdown";
  root.innerHTML = html;
  document.body.append(root);
  let range = select?.(root);
  if (range === undefined) {
    range = document.createRange();
    range.selectNodeContents(root);
  }
  return selectionMarkdown(range, root);
}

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

test("the first source belongs to the first block that contributes quoted Markdown", () => {
  const root = document.createElement("div");
  root.className = "dispatch-markdown";
  root.innerHTML =
    '<p data-block-id="before">Unselected.</p><p data-block-id="empty"> </p>' +
    '<p data-block-id="first"><strong>Ledger</strong> moves.</p><p> </p>' +
    '<p data-block-id="last">Mirror follows.</p><p> </p>';
  document.body.append(root);
  const selection = document.createRange();
  selection.setStart(root, 1);
  selection.setEnd(root, root.childNodes.length);

  const read = readSelectionMarkdown(selection, root);
  expect(read.blocks).toEqual(["**Ledger** moves.", "Mirror follows."]);
  expect(read.firstContentNode?.parentElement?.closest("[data-block-id]")).toBe(
    root.querySelector('[data-block-id="first"]')
  );
  expect(read.lastContentNode?.parentElement).toBe(root.querySelector('[data-block-id="last"]'));
});

test("each paragraph is a block of its own, its line breaks and runs of space one space", () => {
  expect(markdownOf("<p>The audit\n   is done.</p>\n<p>Flip.</p>")).toEqual([
    "The audit is done.",
    "Flip.",
  ]);
});

test("bold, italics and strikethrough keep their marks, outside the spaces at their edges", () => {
  expect(
    markdownOf(
      "<p><strong>Recommended: Flip.</strong> It is <em>much </em>cheaper, <del>not</del> so.</p>"
    )
  ).toEqual(["**Recommended: Flip.** It is *much* cheaper, ~~not~~ so."]);
  expect(markdownOf("<p><b>bold</b> and <i>slanted</i> and <s>gone</s></p>")).toEqual([
    "**bold** and *slanted* and ~~gone~~",
  ]);
  expect(markdownOf("<p><em>very <strong>much</strong> so</em></p>")).toEqual([
    "*very **much** so*",
  ]);
});

test("a part of a formatted run that is selected keeps the run's mark", () => {
  expect(
    markdownOf("<p>Before <strong>Recommended: ship it as is.</strong> After</p>", (root) =>
      between(root, "ship it", "as is")
    )
  ).toEqual(["**ship it as is**"]);
  expect(
    markdownOf("<p>The <code>--dry-run</code> flag</p>", (root) => between(root, "dry", "run"))
  ).toEqual(["`dry-run`"]);
});

test("a code span holds its text as it reads, with no escape, whatever backticks it holds", () => {
  expect(markdownOf("<p>Run <code>__tests__/*.ts</code> first</p>")).toEqual([
    "Run `__tests__/*.ts` first",
  ]);
  expect(markdownOf("<p><code>a `b` c</code></p>")).toEqual(["``a `b` c``"]);
  expect(markdownOf("<p><code>`tick`</code></p>")).toEqual(["`` `tick` ``"]);
  expect(markdownOf("<p>press <kbd>q</kbd></p>")).toEqual(["press `q`"]);
});

test("selected inline code keeps spaces at both edges", () => {
  const code = "<p><code>prefix  flag  suffix</code></p>";
  expect(markdownOf(code, (root) => between(root, "  flag  ", "  flag  "))).toEqual([
    "`   flag   `",
  ]);
  expect(markdownOf(code, (root) => between(root, "  flag", "flag"))).toEqual(["`  flag`"]);
  expect(markdownOf(code, (root) => between(root, "flag", "flag  "))).toEqual(["`flag  `"]);
  expect(markdownOf(code, (root) => between(root, "  ", "  "))).toEqual(["`  `"]);
});

test("a code block is one block: its fence, its language, and its lines as they are", () => {
  expect(
    markdownOf('<pre data-language="ts"><code>const a = "*";\n\n  return __a__;\n</code></pre>')
  ).toEqual(['```ts\nconst a = "*";\n\n  return __a__;\n```']);
  expect(markdownOf('<pre><code class="language-sh">ls -la</code></pre>')).toEqual([
    "```sh\nls -la\n```",
  ]);
  expect(markdownOf("<pre><code>```\ninner\n```</code></pre>")).toEqual([
    "````\n```\ninner\n```\n````",
  ]);
  expect(
    markdownOf("<pre><code>one\ntwo\nthree</code></pre>", (root) => between(root, "two", "three"))
  ).toEqual(["```\ntwo\nthree\n```"]);
});

test("a link keeps its text and where it goes; a bare address stays bare", () => {
  expect(markdownOf('<p>See <a href="https://example.com/a_b">the <em>plan</em></a>.</p>')).toEqual(
    ["See [the *plan*](https://example.com/a_b)."]
  );
  expect(
    markdownOf('<p><a href="https://example.com/a_b">https://example.com/a_b</a></p>')
  ).toEqual(["https://example.com/a_b"]);
  expect(markdownOf('<p><a href="/files/my plan (v2).md">plan</a></p>')).toEqual([
    "[plan](</files/my plan (v2).md>)",
  ]);
  expect(markdownOf("<p><a>plain</a></p>")).toEqual(["plain"]);
});

test("a selection inside an authored Dispatch web link keeps its label, mark and destination", async () => {
  const href = `${window.location.origin}/issues/PANE-5/spec`;
  const reference = "dispatch://PANE-5/spec";
  const root = document.body.appendChild(document.createElement("div"));
  const ydoc = await createDoc();
  try {
    const editor = await createEditor(root, {
      access: "read",
      awareness: null,
      blockSchema: compiledBlockSchema,
      onAskBlockHosts: () => {},
      user: { color: "#f59e0b", name: "alice" },
      watchPicture: () => () => {},
      ydoc,
    });
    try {
      editor.setMarkdown(`Before [the *new design draft*](${href}) and [${href}](${href}) after.`);
      editor.setReferences({
        mentions: new Map(),
        onKeys: () => {},
        scan: scanReferences,
        statusMark: (document) => document.createElement("span"),
        targets: new Map([[href, { href, reference, title: "Design specification" }]]),
      });
      const { dom } = editor.view;
      expect(dom.querySelector("a")).toHaveAttribute("data-dispatch-ref", reference);
      expect(selectionMarkdown(between(dom, "design", "design"), dom)).toEqual([
        `[*design*](${href})`,
      ]);
      const chip = between(dom, "Design specification", "Design specification");
      expect(selectionMarkdown(chip, dom)).toEqual([reference]);
    } finally {
      await editor.destroy();
    }
  } finally {
    ydoc.destroy();
  }
});

test("quoting part of a rendered Dispatch link keeps its label and canonical reference", () => {
  const path = "/issues/PANE-5/spec";
  const root = document.body.appendChild(document.createElement("div"));
  root.className = "dispatch-markdown";
  root.innerHTML = `<p>Before <a href="${window.location.origin}${path}">the <em>new design draft</em></a> after.</p>`;
  collectReferenceAnchors(root);
  expect(root.querySelector("a")).toHaveAttribute("href", path);
  expect(root.querySelector("a")).toHaveAttribute("data-dispatch-ref", "dispatch://PANE-5/spec");
  expect(selectionMarkdown(between(root, "design", "design"), root)).toEqual([
    "[*design*](dispatch://PANE-5/spec)",
  ]);
});

test.each(["plan", "conversation"])("a quoted authored link still opens its %s tab", (tab) => {
  const path = `/issues/PANE-5/${tab}`;
  const origin = window.location.origin;
  const root = document.body.appendChild(document.createElement("div"));
  root.className = "dispatch-markdown";
  root.innerHTML = `<p>Before <a href="${path}">the <em>new design draft</em></a> after.</p>`;
  collectReferenceAnchors(root);
  expect(root.querySelector("a")).toHaveAttribute("href", path);
  expect(root.querySelector("a")).toHaveAttribute("data-dispatch-ref", "dispatch://PANE-5");
  const quote = selectionMarkdown(between(root, "design", "design"), root);
  expect(quote).toEqual([`[*design*](${origin}${path})`]);
});

test("quoting an authored Plan link keeps the selected task query", () => {
  const quote = atReader("/issues/PANE-5/plan", () =>
    markdownOf('<p>Open the <a href="?task=t2"><em>Review task</em></a>.</p>', (root) => {
      const [link] = collectReferenceAnchors(root);
      const anchor = root.querySelector("a");
      expect(anchor?.getAttribute("data-dispatch-ref")).toBe("dispatch://PANE-5");
      expect(link?.anchor === anchor).toBe(true);
      expect(anchor?.href).toBe("http://dispatch.test/issues/PANE-5/plan?task=t2");
      return between(root, "task", "task");
    })
  );
  expect(quote).toEqual(["[*task*](http://dispatch.test/issues/PANE-5/plan?task=t2)"]);
});

test("quoting an authored document comment keeps its preview and exact reader address", () => {
  const id = "8d0ae364-5679-4f44-993a-c639950f5db4";
  const path = `/issues/PANE-5/spec?v=2&comment=${id}#b-chart`;
  const quote = markdownOf(
    `<p>Read <a href="${path}"><em>the review comment</em></a>.</p>`,
    (root) => {
      const [link] = collectReferenceAnchors(root);
      const anchor = root.querySelector("a");
      expect(anchor?.getAttribute("data-dispatch-ref")).toBe(`dispatch://PANE-5/comment/${id}`);
      expect(link?.anchor === anchor).toBe(true);
      expect(anchor).toHaveAttribute("href", path);
      return between(root, "review", "review");
    }
  );
  expect(quote).toEqual([`[*review*](http://dispatch.test${path})`]);
});

test.each([
  ["/issues/PANE-5/plan", "?task=t2", "http://dispatch.test/issues/PANE-5/plan?task=t2"],
  [
    "/issues/PANE-5/artifacts/spec?v=2",
    "#b-chart",
    "http://dispatch.test/issues/PANE-5/artifacts/spec?v=2#b-chart",
  ],
])("a quoted native link resolves against the reader at %s", (reader, href, target) => {
  const quote = atReader(reader, () =>
    markdownOf(`<p><a href="${href}"><strong>Review task</strong></a></p>`, (root) =>
      between(root, "task", "task")
    )
  );
  expect(quote).toEqual([`[**task**](${target})`]);
});

test("a Dispatch reference drawn as a chip posts as the reference", () => {
  expect(
    markdownOf(
      '<p>As <a href="/issues/PANE-5/spec" data-dispatch-ref="dispatch://PANE-5/spec"><span>PANE-5 spec</span></a> says</p>'
    )
  ).toEqual(["As dispatch://PANE-5/spec says"]);
});

test("a Dispatch reference that opens no page keeps the words the reader selected", () => {
  const html =
    '<p>As <a role="link" data-dispatch-ref="dispatch://requirement/1f4a7c2e"><span>each [first] reader waits</span></a>.</p>';
  expect(markdownOf(html)).toEqual([
    "As [each \\[first\\] reader waits](dispatch://requirement/1f4a7c2e).",
  ]);
  expect(markdownOf(html, (root) => between(root, "reader", "waits"))).toEqual([
    "[reader waits](dispatch://requirement/1f4a7c2e)",
  ]);
});

test("a picture keeps its description and its address", () => {
  expect(
    markdownOf('<p><img alt="The [first] chart" src="https://example.com/c.png"></p>')
  ).toEqual(["![The \\[first\\] chart](https://example.com/c.png)"]);
  expect(
    markdownOf(
      '<p><a data-dispatch-href="dispatch://PANE/artifact/chart-png" href="/x"><img alt="chart" src="blob:1"></a></p>'
    )
  ).toEqual(["![chart](dispatch://PANE/artifact/chart-png)"]);
  for (const drawn of ['<img alt="chart" src="blob:1">', "chart"]) {
    expect(
      markdownOf(
        `<p><a data-dispatch-picture="dispatch://PANE/artifact/chart-png@v1" data-picture-caption="chart" href="/issues/PANE/artifacts/chart-png?v=1">${drawn}</a></p>`
      )
    ).toEqual(["![chart](dispatch://PANE/artifact/chart-png@v1)"]);
  }
});

test("a quoted linked picture keeps its source and the authored saved-version destination", () => {
  expect(
    markdownOf(
      '<p><a href="/issues/PANE-5/spec" data-dispatch-ref="dispatch://PANE-5/spec" ' +
        'data-dispatch-authored-link="dispatch://PANE-5/spec#b-chart@v2">' +
        '<span data-dispatch-doc-picture="dispatch://PANE/artifact/chart-png">' +
        '<img alt="chart" src="blob:1"></span></a></p>'
    )
  ).toEqual(["[![chart](dispatch://PANE/artifact/chart-png)](dispatch://PANE-5/spec#b-chart@v2)"]);
});

test("quoting a failed linked picture keeps the selected fallback words and its link", () => {
  expect(
    markdownOf(
      '<p><a href="https://example.com/chart"><span data-dispatch-doc-picture="dispatch://PANE/artifact/chart-png">' +
        "<span>PANE chart-png</span></span></a></p>",
      (root) => between(root, "chart", "chart")
    )
  ).toEqual(["[chart](https://example.com/chart)"]);
});

test("quoting a linked picture resolves both relative addresses against the source reader", () => {
  const quote = atReader("/issues/PANE-5/artifacts/spec?v=2", () =>
    markdownOf('<p><a href="#chart"><img data-link="#chart" src="./chart.png" alt="chart"></a></p>')
  );
  expect(quote).toEqual([
    "[![chart](http://dispatch.test/issues/PANE-5/artifacts/chart.png)](http://dispatch.test/issues/PANE-5/artifacts/spec?v=2#chart)",
  ]);
});

test.each(["/issues/PANE-5/artifacts/spec?v=2#b-chart", "#b-chart"])(
  "a rendered linked picture keeps the exact saved block at %s after it is quoted",
  (href) => {
    const source = "https://example.com/chart.png";
    const html = `<p><a href="${href}"><img data-link="${href}" src="${source}" alt="chart"></a></p>`;
    const quote = atReader("/issues/PANE-5/artifacts/spec?v=2", () =>
      markdownOf(html, (root) => {
        const [reference] = collectReferenceAnchors(root);
        expect(reference?.anchor.getAttribute("href")).toBe(
          "/issues/PANE-5/artifacts/spec?v=2#b-chart"
        );
        const range = document.createRange();
        range.selectNodeContents(root);
        return range;
      })
    );
    expect(quote).toEqual([
      "[![chart](https://example.com/chart.png)](dispatch://PANE-5/artifact/spec#b-chart@v2)",
    ]);
  }
);

test("each list item is a block with its own mark, numbered by its place in the list", () => {
  expect(markdownOf("<ul><li><p>one</p></li><li><p>two <code>2</code></p></li></ul>")).toEqual([
    "- one",
    "- two `2`",
  ]);
  expect(markdownOf("<ol><li>first</li><li>second</li><li>third</li></ol>")).toEqual([
    "1. first",
    "2. second",
    "3. third",
  ]);
  expect(
    markdownOf("<ol><li>first</li><li>second</li><li>third</li></ol>", (root) =>
      between(root, "second", "third")
    )
  ).toEqual(["2. second", "3. third"]);
  expect(markdownOf('<ol start="4"><li>fourth</li><li>fifth</li></ol>')).toEqual([
    "4. fourth",
    "5. fifth",
  ]);
});

test("a nested list and an item's later paragraph stay in their item", () => {
  expect(
    markdownOf(
      "<ul><li><p>outer</p><p>more</p><ul><li><p>inner</p></li></ul></li><li><p>next</p></li></ul>"
    )
  ).toEqual(["- outer", "  more", "  - inner", "- next"]);
});

test("a task list item keeps its box", () => {
  expect(
    markdownOf(
      '<ul><li><input type="checkbox" checked> done</li><li><input type="checkbox"> open</li></ul>'
    )
  ).toEqual(["- [x] done", "- [ ] open"]);
  expect(markdownOf('<ul><li data-checked="true"><p>done</p></li></ul>')).toEqual(["- [x] done"]);
});

test("a quote, a heading and a rule keep their marks", () => {
  expect(
    markdownOf("<blockquote><p>said <em>before</em></p><p>and after</p></blockquote>")
  ).toEqual(["> said *before*", "> and after"]);
  expect(markdownOf("<h2>The plan</h2><p>text</p><hr><h4>Detail</h4>")).toEqual([
    "## The plan",
    "text",
    "---",
    "#### Detail",
  ]);
  expect(markdownOf("<blockquote><ul><li>quoted item</li></ul></blockquote>")).toEqual([
    "> - quoted item",
  ]);
});

test("a table row is a block, its cells apart", () => {
  expect(
    markdownOf(
      "<table><thead><tr><th>Lease</th><th>Shard</th></tr></thead><tbody><tr><td>4411</td><td><code>3</code></td></tr></tbody></table>"
    )
  ).toEqual(["Lease | Shard", "4411 | `3`"]);
});

test("a line break inside a paragraph is a hard break; one that ends it is dropped", () => {
  expect(markdownOf("<p>first<br>second<br></p>")).toEqual(["first\\\nsecond"]);
  expect(markdownOf("<p><strong>first<br></strong>second</p>")).toEqual(["**first**\\\nsecond"]);
});

test("text that is not formatting is escaped, so it posts as it reads", () => {
  expect(markdownOf("<p>Run __tests__ over *.ts and snake_case_name</p>")).toEqual([
    "Run \\_\\_tests\\_\\_ over \\*.ts and snake_case_name",
  ]);
  expect(markdownOf("<p>a [link](x), a `tick`, a ~strike~ and a back\\slash</p>")).toEqual([
    "a \\[link\\](x), a \\`tick\\`, a \\~strike\\~ and a back\\\\slash",
  ]);
  expect(markdownOf("<p>use &lt;div&gt; and &amp;amp; but 3 &lt; 4 &amp; 5</p>")).toEqual([
    "use \\<div> and \\&amp; but 3 < 4 & 5",
  ]);
  expect(escapeMarkdownText("_lead and trail_")).toBe("\\_lead and trail\\_");
});

test("an exclamation mark directly before a link is escaped, so the link is no picture", () => {
  expect(markdownOf('<p>Wow!<a href="https://ledger.test/">the ledger</a></p>')).toEqual([
    "Wow\\![the ledger](https://ledger.test/)",
  ]);
  expect(
    markdownOf(
      '<p>Wow!<a href="https://ledger.test/"><img alt="chart" data-link="" src="https://pictures.test/a.png"></a></p>'
    )
  ).toEqual(["Wow\\![![chart](https://pictures.test/a.png)](https://ledger.test/)"]);
  expect(markdownOf('<p>Wow! <a href="https://ledger.test/">the ledger</a></p>')).toEqual([
    "Wow! [the ledger](https://ledger.test/)",
  ]);
});

test("what Markdown reads as a block's mark at the start of a line is escaped there alone", () => {
  expect(markdownOf("<p># not a heading</p><p>- not an item</p><p>2. not second</p>")).toEqual([
    "\\# not a heading",
    "\\- not an item",
    "2\\. not second",
  ]);
  expect(markdownOf("<p>&gt; not a quote</p><p>+ plus</p><p>---</p><p>:::ask</p>")).toEqual([
    "\\> not a quote",
    "\\+ plus",
    "\\---",
    "\\:::ask",
  ]);
  expect(markdownOf("<p>issue #12 - done, 2. later > now</p>")).toEqual([
    "issue #12 - done, 2. later > now",
  ]);
  expect(markdownOf("<p>one<br># two</p>")).toEqual(["one\\\n\\# two"]);
  expect(escapeLineStart("#hashtag")).toBe("#hashtag");
  expect(escapeLineStart("-5 degrees")).toBe("-5 degrees");
  expect(escapeLineStart("2024 was")).toBe("2024 was");
});

test("a selection across blocks takes the selected part of each", () => {
  expect(
    markdownOf(
      "<p>The check asks for it. <strong>Recommended: Flip.</strong></p><ul><li>Keep it</li><li>Flip it now</li></ul>",
      (root) => between(root, "Recommended", "Flip it")
    )
  ).toEqual(["**Recommended: Flip.**", "- Keep it", "- Flip it"]);
});

test("outside a text drawn from Markdown, the page's own elements post as their words", () => {
  expect(
    markdownOf(
      '<ul><li data-reply=""><div class="dispatch-markdown"><p>Done in <strong>one</strong> build.</p><ul><li><p>first</p></li></ul></div><p><a href="/agents/x">lease-tool implementer</a> · <strong>2 hours ago</strong></p></li><li data-reply=""><h3>Reply</h3><code>id</code></li></ul>',
      undefined,
      false
    )
  ).toEqual([
    "Done in **one** build.",
    "- first",
    "lease-tool implementer · 2 hours ago",
    "Reply",
    "id",
  ]);
  expect(markdownOf("<p>*.ts by __init__</p>", undefined, false)).toEqual([
    "\\*.ts by \\_\\_init\\_\\_",
  ]);
});

test("controls, icons and text only a screen reader hears are left out", () => {
  expect(
    markdownOf(
      '<div><span class="sr-only">Answer options</span><button>Copy</button><input type="radio"><span aria-hidden="true">·</span><span role="img" aria-label="Selected">✓</span><span>Keep</span><textarea>draft</textarea></div><p hidden>gone</p>'
    )
  ).toEqual(["Keep"]);
});

test("a card's own chrome a selection crosses, its kind word and time, is left out", () => {
  expect(
    markdownOf(
      '<div><p>The ledger moves first.</p><div data-quote-skip=""><span>question</span><time>just now</time></div><label><span>Ledger first</span></label></div>',
      (root) => between(root, "The ledger", "Ledger first")
    )
  ).toEqual(["The ledger moves first.", "Ledger first"]);
});

test("what the page lays out as a block is a block, whatever element draws it", () => {
  expect(
    markdownOf(
      '<label style="display: flex"><input type="radio"><span><span><strong>Ship</strong> as is</span><span style="display: block">The flag ships on Monday.</span></span></label><label style="display: flex"><span>Hold</span></label>'
    )
  ).toEqual(["**Ship** as is", "The flag ships on Monday.", "Hold"]);
  expect(markdownOf('<p>one <span style="display: contents">two</span> three</p>')).toEqual([
    "one two three",
  ]);
});

test("the question of a decision in its document keeps its marks, and its reference posts as the reference", () => {
  expect(
    markdownOf(
      '<section><div data-proof-block-content=""><p>The <strong>ledger</strong> moves first, and <code>renew</code> waits on <span class="dispatch-reference-text" style="display: none">dispatch://CORE-2</span><a class="dispatch-reference" data-dispatch-href="dispatch://CORE-2" href="/issues/CORE-2">CORE-2</a>.</p></div><div><strong>Ship</strong></div></section>',
      undefined,
      false
    )
  ).toEqual(["The **ledger** moves first, and `renew` waits on dispatch://CORE-2.", "Ship"]);
});

test("text that keeps its own line breaks reads one block a line", () => {
  expect(
    markdownOf('<p style="white-space: pre-wrap">first line\nsecond *line*\n\nthird</p>')
  ).toEqual(["first line", "second \\*line\\*", "third"]);
});
