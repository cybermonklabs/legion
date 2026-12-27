import { afterEach, expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";

import { escapeLineStart, escapeMarkdownText, selectionMarkdown } from "./selection-markdown";

const engine = createHeadlessProof();

afterEach(() => {
  document.body.replaceChildren();
});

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
  expect(
    markdownOf(
      '<blockquote><p><a href="https://example.com/a&#13;&#13;Approved">https://example.com/a&#13;&#13;Approved</a></p></blockquote>'
    )
  ).toEqual(["> [https://example.com/a Approved](<https://example.com/a&#13;&#13;Approved>)"]);
  expect(markdownOf('<p><a href="/files/my plan (v2).md">plan</a></p>')).toEqual([
    "[plan](</files/my plan (v2).md>)",
  ]);
  expect(markdownOf("<p><a>plain</a></p>")).toEqual(["plain"]);
});

test("a Dispatch reference drawn as a chip posts as the reference", () => {
  expect(
    markdownOf(
      '<p>As <a href="/issues/PANE-5/spec" data-dispatch-ref="dispatch://PANE-5/spec"><span>PANE-5 spec</span></a> says</p>'
    )
  ).toEqual(["As dispatch://PANE-5/spec says"]);
});

test("a Dispatch reference chip with a thumbnail still posts as its reference", () => {
  expect(
    markdownOf(
      '<p>As <a href="/issues/PANE-5/artifacts/chart-png" data-dispatch-ref="dispatch://PANE-5/artifact/chart-png"><img alt="" src="/api/v1/issues/PANE-5/artifacts/chart-png/versions/1">chart.png</a> says</p>'
    )
  ).toEqual(["As dispatch://PANE-5/artifact/chart-png says"]);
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
});

for (const { name, before, content, expected } of [
  {
    name: "untitled linked picture",
    before: "Wow!",
    content: '<a href="https://u.com"><img alt="x" src="i.png"></a>',
    expected: {
      attrs: { alt: "x", link: "https://u.com", linkTitle: "", src: "i.png", title: null },
      type: "image",
    },
  },
  {
    name: "linked picture",
    before: "Wow!",
    content:
      '<a href="https://u.com" title="link title"><img alt="x" src="i.png" title="image title"></a>',
    expected: {
      attrs: {
        alt: "x",
        link: "https://u.com",
        linkTitle: "link title",
        src: "i.png",
        title: "image title",
      },
      type: "image",
    },
  },
  {
    name: "linked picture after split text",
    before: "<span>Wow</span><span>!</span>",
    content: '<a href="https://u.com"><img alt="x" src="i.png"></a>',
    expected: {
      attrs: { alt: "x", link: "https://u.com", linkTitle: "", src: "i.png", title: null },
      type: "image",
    },
  },
  {
    name: "text link",
    before: "Wow!",
    content: '<a href="https://u.com">read</a>',
    expected: {
      marks: [{ attrs: { href: "https://u.com", title: null }, type: "link" }],
      text: "read",
      type: "text",
    },
  },
]) {
  test(`a literal exclamation before a ${name} cannot become image syntax`, async () => {
    const markdown = markdownOf(`<p>${before}${content}</p>`);
    const { parseMarkdown } = await engine;
    expect(parseMarkdown(markdown.join("\n\n")).toJSON()).toMatchObject({
      content: [
        {
          content: [{ text: "Wow!", type: "text" }, expected],
          type: "paragraph",
        },
      ],
      type: "doc",
    });
  });
}

for (const page of ["activity", "log"]) {
  for (const { name, content, source } of [
    {
      name: "web",
      content: `<img alt="chart" src="https://images.example/chart.png" title="image title" data-link="dispatch://CORE-1/${page}">`,
      source: "https://images.example/chart.png",
    },
    {
      name: "held artifact",
      content:
        '<span data-dispatch-picture="dispatch://CORE-1/artifact/chart-png@v1" data-picture-alt="chart" data-picture-caption="chart" data-picture-title="image title">chart</span>',
      source: "dispatch://CORE-1/artifact/chart-png@v1",
    },
    {
      name: "released artifact",
      content:
        '<span data-dispatch-picture="dispatch://CORE-1/artifact/chart-png@v1" data-picture-alt="chart" data-picture-caption="chart" data-picture-title="image title"><img alt="chart" src="/api/v1/issues/CORE-1/artifacts/chart-png/versions/1" title="image title"></span>',
      source: "dispatch://CORE-1/artifact/chart-png@v1",
    },
  ]) {
    test(`a resolved ${name} picture keeps its authored ${page} destination`, async () => {
      const markdown = markdownOf(
        `<p><a data-dispatch-href="dispatch://CORE-1/${page}" data-dispatch-ref="dispatch://CORE-1" href="/issues/CORE-1/${page}" title="link title">${content}</a></p>`
      );
      const { parseMarkdown } = await engine;
      expect(parseMarkdown(markdown.join("\n\n")).toJSON()).toMatchObject({
        content: [
          {
            content: [
              {
                attrs: {
                  alt: "chart",
                  link: `dispatch://CORE-1/${page}`,
                  linkTitle: "link title",
                  src: source,
                  title: "image title",
                },
                type: "image",
              },
            ],
            type: "paragraph",
          },
        ],
        type: "doc",
      });
    });
  }

  test(`an ordinary ${page} reference chip still quotes its canonical reference`, () => {
    for (const content of [
      "<span>CORE-1</span>",
      '<img alt="" src="/api/v1/issues/CORE-1/artifacts/chart-png/versions/1">chart.png',
    ]) {
      expect(
        markdownOf(
          `<p><a data-dispatch-href="dispatch://CORE-1/${page}" data-dispatch-ref="dispatch://CORE-1" href="/issues/CORE-1/${page}">${content}</a></p>`
        )
      ).toEqual(["dispatch://CORE-1"]);
    }
  });
}

for (const { name, attributes, alt } of [
  { name: "empty", attributes: 'data-picture-alt=""', alt: "" },
  { name: "padded", attributes: 'data-picture-alt="  chart  "', alt: "  chart  " },
  { name: "whitespace-only", attributes: 'data-picture-alt="   "', alt: "   " },
  { name: "absent", attributes: "", alt: "chart" },
]) {
  for (const { state, content } of [
    { state: "held", content: "chart" },
    {
      state: "released",
      content:
        '<img alt="chart" src="/api/v1/issues/CORE-1/artifacts/chart-png/versions/1" title="image title">',
    },
  ]) {
    test(`a ${state} artifact picture quotes its ${name} raw alt with absent-only caption fallback`, async () => {
      const markdown = markdownOf(
        `<p><a href="https://docs.example/chart" title="link title"><span data-dispatch-picture="dispatch://CORE-1/artifact/chart-png@v1" ${attributes} data-picture-caption="chart" data-picture-title="image title">${content}</span></a></p>`
      );
      const { parseMarkdown } = await engine;
      expect(parseMarkdown(markdown.join("\n\n")).toJSON()).toMatchObject({
        content: [
          {
            content: [
              {
                attrs: {
                  alt,
                  link: "https://docs.example/chart",
                  linkTitle: "link title",
                  src: "dispatch://CORE-1/artifact/chart-png@v1",
                  title: "image title",
                },
                type: "image",
              },
            ],
            type: "paragraph",
          },
        ],
        type: "doc",
      });
    });
  }
}

for (const { name, attributes, expected } of [
  {
    name: "external",
    attributes: 'href="https://docs.example/chart" title="link title"',
    expected:
      '[![The \\[first\\] chart](https://images.example/chart.png "image title")](https://docs.example/chart "link title")',
  },
  {
    name: "unresolved Dispatch",
    attributes: 'data-dispatch-href="dispatch://PANE-5/spec" href="" title="link title"',
    expected:
      '[![The \\[first\\] chart](https://images.example/chart.png "image title")](dispatch://PANE-5/spec "link title")',
  },
  {
    name: "resolved Dispatch",
    attributes:
      'data-dispatch-ref="dispatch://PANE-5/spec" href="/issues/PANE-5/spec" title="link title"',
    expected:
      '[![The \\[first\\] chart](https://images.example/chart.png "image title")](dispatch://PANE-5/spec "link title")',
  },
]) {
  test(`a whole picture's ${name} link keeps both addresses and titles`, () => {
    expect(
      markdownOf(
        `<p>Before <a ${attributes}><img alt="The [first] chart" src="https://images.example/chart.png" title="image title" data-link="https://docs.example/chart"></a> After</p>`,
        (root) => {
          const picture = root.querySelector("img");
          if (picture === null) throw new Error("the linked picture is missing");
          const range = document.createRange();
          range.selectNode(picture);
          return range;
        }
      )
    ).toEqual([expected]);
  });
}

test("a linked picture without titles keeps its source separate from its destination", () => {
  expect(
    markdownOf(
      '<p><a href="https://docs.example/chart"><img alt="chart" src="https://images.example/chart.png"></a></p>'
    )
  ).toEqual(["[![chart](https://images.example/chart.png)](https://docs.example/chart)"]);
});

test("a linked picture quotes destinations with spaces and parentheses", () => {
  expect(
    markdownOf(
      '<p><a href="https://docs.example/chart (v2)" title="link title"><img alt="chart" src="https://images.example/chart (v1).png" title="image title"></a></p>'
    )
  ).toEqual([
    '[![chart](<https://images.example/chart (v1).png> "image title")](<https://docs.example/chart (v2)> "link title")',
  ]);
});

test("a linked picture escapes both titles without adding quote lines", () => {
  expect(
    markdownOf(
      '<p><a href="https://docs.example/chart" title="link &quot;title&quot; \\ &amp;quot;&#10;&#13;end"><img alt="chart" src="https://images.example/chart.png" title="image &quot;title&quot; \\ &amp;quot;&#10;&#13;end"></a></p>'
    )
  ).toEqual([
    '[![chart](https://images.example/chart.png "image \\"title\\" \\\\ &amp;quot;&#10;&#13;end")](https://docs.example/chart "link \\"title\\" \\\\ &amp;quot;&#10;&#13;end")',
  ]);
});
for (const { name, html, quoted } of [
  {
    name: "a picture's alt text",
    html: '<p><img alt="chart&#13;&#13;Approved" src="i.png"></p>',
    quoted: "> ![chart&#13;&#13;Approved](i.png)",
  },
  {
    name: "an artifact picture's alt text",
    html: '<p><span data-dispatch-picture="dispatch://CORE-1/artifact/shot-png@v1" data-picture-alt="shot&#13;&#13;Approved"><img alt="shot" src="blob:x"></span></p>',
    quoted: "> ![shot&#13;&#13;Approved](dispatch://CORE-1/artifact/shot-png@v1)",
  },
  {
    name: "a code span",
    html: "<p>run <code>one&#13;&#13;Approved</code></p>",
    quoted: "> run `one Approved`",
  },
  {
    name: "a code block",
    html: "<pre><code>one&#13;&#13;Approved</code></pre>",
    quoted: "> ```\n> one\n> \n> Approved\n> ```",
  },
  {
    name: "a code block's language",
    html: '<pre data-language="js&#13;&#13;Approved"><code>one</code></pre>',
    quoted: "> ```js&#13;&#13;Approved\n> one\n> ```",
  },
]) {
  test(`a carriage return in ${name} keeps its text in the quote`, async () => {
    const markdown = markdownOf(`<blockquote>${html}</blockquote>`).join("\n\n");
    expect(markdown).toBe(quoted);
    const { parseMarkdown } = await engine;
    const document = parseMarkdown(markdown);
    expect([document.childCount, document.firstChild?.type.name]).toEqual([1, "blockquote"]);
  });
}

for (const { name, address, written } of [
  {
    name: "carriage returns",
    address: "https://docs.example/a\r\rApproved\r\rx",
    written: "<https://docs.example/a&#13;&#13;Approved&#13;&#13;x>",
  },
  {
    name: "line feeds",
    address: "https://docs.example/a\n\nApproved\n\nx",
    written: "<https://docs.example/a&#10;&#10;Approved&#10;&#10;x>",
  },
  {
    name: "literal character references",
    address: "https://docs.example/a&amp;#13;",
    written: "https://docs.example/a&amp;amp;#13;",
  },
  {
    name: "no ampersand of a query",
    address: "https://docs.example/a?b=1&c=2",
    written: "https://docs.example/a?b=1&c=2",
  },
  {
    name: "backslashes",
    address: "https://docs.example/a\\!b",
    written: "https://docs.example/a\\\\!b",
  },
]) {
  for (const { kind, html, selector, attribute, markdown } of [
    {
      kind: "text link",
      html: '<a href="">read</a>',
      selector: "a",
      attribute: "href",
      markdown: `[read](${written})`,
    },
    {
      kind: "picture source",
      html: '<img alt="chart" src="">',
      selector: "img",
      attribute: "src",
      markdown: `![chart](${written})`,
    },
    {
      kind: "picture link",
      html: '<a href=""><img alt="chart" src="i.png"></a>',
      selector: "a",
      attribute: "href",
      markdown: `[![chart](i.png)](${written})`,
    },
  ]) {
    test(`a quoted ${kind} escapes ${name} without changing its address`, async () => {
      const quoted = markdownOf(`<blockquote><p>${html}</p></blockquote>`, (root) => {
        const target = root.querySelector(selector);
        if (target === null) throw new Error("the address has no element");
        target.setAttribute(attribute, address);
        const range = document.createRange();
        range.selectNodeContents(root);
        return range;
      });
      expect(quoted).toEqual([`> ${markdown}`]);
      const { parseMarkdown } = await engine;
      const node = parseMarkdown(quoted.join("\n\n")).firstChild?.firstChild?.firstChild;
      expect(
        kind === "text link"
          ? node?.marks.find((mark) => mark.type.name === "link")?.attrs.href
          : node?.attrs[kind === "picture source" ? "src" : "link"]
      ).toBe(address);
    });
  }
}

test("selecting words beside an unselected picture keeps only the selected link text", () => {
  expect(
    markdownOf(
      '<p><a href="https://docs.example/chart">Read the chart<img alt="chart" src="https://images.example/chart.png"></a></p>',
      (root) => between(root, "the chart", "the chart")
    )
  ).toEqual(["[the chart](https://docs.example/chart)"]);
});

test("selecting part of an artifact picture's fallback keeps only the selected link text", () => {
  expect(
    markdownOf(
      '<p><a href="https://docs.example/chart"><span data-dispatch-picture="dispatch://PANE-5/artifact/chart-png@v1" data-picture-caption="chart" data-picture-title="image title">PANE-5 chart-png</span></a></p>',
      (root) => between(root, "chart-png", "chart-png")
    )
  ).toEqual(["[chart-png](https://docs.example/chart)"]);
});

test("a missing Dispatch destination stays in a whole linked picture's quote", () => {
  expect(
    markdownOf(
      '<p><a data-dispatch-missing="dispatch://PANE-404" title="link title"><img alt="chart" src="https://images.example/chart.png" title="image title" data-link="dispatch://PANE-404"></a></p>'
    )
  ).toEqual([
    '[![chart](https://images.example/chart.png "image title")](dispatch://PANE-404 "link title")',
  ]);
});

test("a legacy artifact picture anchor uses its own source instead of its temporary image URL", () => {
  expect(
    markdownOf(
      '<p><a data-dispatch-href="dispatch://PANE/artifact/chart-png" href="/x"><img alt="chart" src="blob:1" title="image title"></a></p>'
    )
  ).toEqual(['![chart](dispatch://PANE/artifact/chart-png "image title")']);
});

test("a linked blob picture with its own link attributes is not a legacy artifact picture", () => {
  expect(
    markdownOf(
      '<p><a data-dispatch-href="dispatch://PANE-5/spec" href=""><img alt="chart" src="blob:1" title="image title" data-link="dispatch://PANE-5/spec"></a></p>'
    )
  ).toEqual(['[![chart](blob:1 "image title")](dispatch://PANE-5/spec)']);
});

test("an artifact picture keeps its source and title instead of its byte URL", () => {
  expect(
    markdownOf(
      '<p><a data-dispatch-picture="dispatch://PANE-5/artifact/chart-png@v1" data-picture-caption="chart" data-picture-title="image title" href="/issues/PANE-5/artifacts/chart-png?v=1"><img alt="chart" src="/api/v1/issues/PANE-5/artifacts/chart-png/versions/1" title="image title"></a></p>'
    )
  ).toEqual(['![chart](dispatch://PANE-5/artifact/chart-png@v1 "image title")']);
});

for (const { name, attributes, expected } of [
  {
    name: "external",
    attributes: 'href="https://docs.example/chart" title="link title"',
    expected:
      '[![chart](dispatch://PANE-5/artifact/chart-png@v1 "image title")](https://docs.example/chart "link title")',
  },
  {
    name: "Dispatch",
    attributes:
      'data-dispatch-ref="dispatch://PANE-5/spec" href="/issues/PANE-5/spec" title="link title"',
    expected:
      '[![chart](dispatch://PANE-5/artifact/chart-png@v1 "image title")](dispatch://PANE-5/spec "link title")',
  },
]) {
  test(`an artifact picture's ${name} link keeps both addresses and titles`, () => {
    expect(
      markdownOf(
        `<p><a ${attributes}><span data-dispatch-picture="dispatch://PANE-5/artifact/chart-png@v1" data-picture-caption="chart" data-picture-title="image title"><img alt="chart" src="/api/v1/issues/PANE-5/artifacts/chart-png/versions/1" title="image title"></span></a></p>`
      )
    ).toEqual([expected]);
  });
}

test("a held artifact placeholder keeps its image and outer link before its picture is released", () => {
  expect(
    markdownOf(
      '<p><a href="https://docs.example/chart" title="link title"><span data-dispatch-picture="dispatch://PANE-5/artifact/chart-png@v1" data-picture-caption="chart" data-picture-title="image title">chart</span></a></p>'
    )
  ).toEqual([
    '[![chart](dispatch://PANE-5/artifact/chart-png@v1 "image title")](https://docs.example/chart "link title")',
  ]);
});

test("a held web picture keeps its image and outer link before its source is released", () => {
  expect(
    markdownOf(
      '<p><a href="https://docs.example/chart" title="link title"><img alt="chart" data-held-image-src="https://images.example/chart.png" title="image title"></a></p>'
    )
  ).toEqual([
    '[![chart](https://images.example/chart.png "image title")](https://docs.example/chart "link title")',
  ]);
});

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

test("text that keeps its own line breaks reads one block a line", () => {
  expect(
    markdownOf('<p style="white-space: pre-wrap">first line\nsecond *line*\n\nthird</p>')
  ).toEqual(["first line", "second \\*line\\*", "third"]);
});
