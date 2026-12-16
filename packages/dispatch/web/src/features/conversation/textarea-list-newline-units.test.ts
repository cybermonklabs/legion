/**
 * The newline key inside what the box keeps whole: a picture, an inline HTML tag, an escape, a
 * character reference, an autolink, a bare web address, a reference link and a code span; and an
 * unknown name after `&`, which is words.
 */

import { expect, test } from "bun:test";

import { firstItem, gfmItems, gfmTree, itemWords } from "../../__tests__/markdown-list-items";
import { boxBlocks, micromarkBlocks as readerBlocks } from "./textarea-list-box-reading";
import { itemRuns, pressedNewline, pressNewline, typeZed } from "./textarea-list-fixture";
import type { Inline } from "./textarea-list-reading";

// The editor has no place inside a picture, an inline HTML tag, an escape or a character
// reference, which it holds as the one character it stands for, and splits an autolink, a bare
// web address, or a collapsed or shortcut reference link, whose words are its label, into links
// it writes anew; the box keeps each of them whole, as one unit, and does not split a code span
// where a backtick or a space at the edge of a part would change its code, nor one the marker
// line ends inside, where the editor keeps the line break in the code. A caret inside any of them
// stands at its nearer edge, before it where both are as near, as in an escape, also where it goes
// on past the caret's line; the key splits there as the editor's Enter does at that edge. After an
// autolink, a bare web address, or a collapsed or shortcut reference link at the start of the new
// item's words the words typed there stay outside the link, where the editor's join it: typed into
// a reference's words they would change its label. The editor keeps no mark on a picture, so its
// typing before a picture inside marks takes none; the box's typing there, after the marks opened
// again, takes them, since words typed before the delimiters would leave GFM no mark around the
// picture and the words after it.
for (const [before, at, after, caret, items, typed] of [
  [
    "- ![alt text](https://example.com/a.png)",
    7,
    "- \n- ![alt text](https://example.com/a.png)",
    5,
    [
      [null, []],
      [null, [["alt text", "image https://example.com/a.png"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["alt text", "image https://example.com/a.png"],
        ],
      ],
    ],
  ],
  [
    "- a ![alt](https://example.com/a.png) c",
    36,
    "- a ![alt](https://example.com/a.png)\n-  c",
    40,
    [
      [
        null,
        [
          ["a ", ""],
          ["alt", "image https://example.com/a.png"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["alt", "image https://example.com/a.png"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a <b>bold</b> c",
    6,
    "- a <b>\n- bold</b> c",
    10,
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
        ],
      ],
      [
        null,
        [
          ["bold", ""],
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
        ],
      ],
      [
        null,
        [
          ["Zedbold", ""],
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- a <b>bold</b> c",
    13,
    "- a <b>bold\n- </b> c",
    14,
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
          ["bold", ""],
        ],
      ],
      [
        null,
        [
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
          ["bold", ""],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- <https://example.com>",
    12,
    "- \n- <https://example.com>",
    5,
    [
      [null, []],
      [null, [["https://example.com", "link https://example.com"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["https://example.com", "link https://example.com"],
        ],
      ],
    ],
  ],
  [
    "- a <https://example.com> c",
    22,
    "- a <https://example.com>\n-  c",
    28,
    [
      [
        null,
        [
          ["a ", ""],
          ["https://example.com", "link https://example.com"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["https://example.com", "link https://example.com"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a https://example.com c",
    7,
    "- a \n- https://example.com c",
    7,
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["https://example.com", "link https://example.com"],
          [" c", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zedhttps://example.com c", ""]]],
    ],
  ],
  [
    "- a www.example.com c",
    17,
    "- a www.example.com\n-  c",
    22,
    [
      [
        null,
        [
          ["a ", ""],
          ["www.example.com", "link http://www.example.com"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["www.example.com", "link http://www.example.com"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a [link][] c\n\n[link]: https://example.com",
    10,
    "- a [link][]\n-  c\n\n[link]: https://example.com",
    15,
    [
      [
        null,
        [
          ["a ", ""],
          ["link", "linkReference"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["link", "linkReference"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a [link] c\n\n[link]: https://example.com",
    6,
    "- a \n- [link] c\n\n[link]: https://example.com",
    7,
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["link", "linkReference"],
          [" c", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["link", "linkReference"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- a \\*b c",
    5,
    "- a \n- \\*b c",
    7,
    [
      [null, [["a", ""]]],
      [null, [["*b c", ""]]],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zed*b c", ""]]],
    ],
  ],
  [
    "- ``a`b``",
    6,
    "- ``a`b``\n- ",
    12,
    [
      [null, [["a`b", "inlineCode"]]],
      [null, []],
    ],
    [
      [null, [["a`b", "inlineCode"]]],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    "- a ``x`y`` c",
    7,
    "- a \n- ``x`y`` c",
    7,
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["x`y", "inlineCode"],
          [" c", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["x`y", "inlineCode"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- `code\n  text`",
    7,
    "- \n- `code\n  text`",
    5,
    [
      [null, []],
      [null, [["code\ntext", "inlineCode"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["code\ntext", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- **a ![p](u) b**",
    8,
    "- **a** \n- **![p](u) b**",
    13,
    [
      [null, [["a", "strong"]]],
      [
        null,
        [
          ["p", "image u+strong"],
          [" b", "strong"],
        ],
      ],
    ],
    [
      [null, [["a", "strong"]]],
      [
        null,
        [
          ["Zed", "strong"],
          ["p", "image u+strong"],
          [" b", "strong"],
        ],
      ],
    ],
  ],
  [
    "- [ref text][]\n\n[ref text]: https://example.com",
    4,
    "- \n- [ref text][]\n\n[ref text]: https://example.com",
    5,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["ref text", "linkReference"],
        ],
      ],
    ],
  ],
  [
    "- [ref text]\n\n[ref text]: https://example.com",
    4,
    "- \n- [ref text]\n\n[ref text]: https://example.com",
    5,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["ref text", "linkReference"],
        ],
      ],
    ],
  ],
  [
    "- x &amp; z",
    8,
    "- x &amp;\n-  z",
    12,
    [
      [null, [["x &", ""]]],
      [null, [["z", ""]]],
    ],
    [
      [null, [["x &", ""]]],
      [null, [["Zed z", ""]]],
    ],
  ],
  [
    "- x &amp; z",
    6,
    "- x \n- &amp; z",
    7,
    [
      [null, [["x", ""]]],
      [null, [["& z", ""]]],
    ],
    [
      [null, [["x", ""]]],
      [null, [["Zed& z", ""]]],
    ],
  ],
  [
    "- x &#123; z",
    7,
    "- x \n- &#123; z",
    7,
    [
      [null, [["x", ""]]],
      [null, [["{ z", ""]]],
    ],
    [
      [null, [["x", ""]]],
      [null, [["Zed{ z", ""]]],
    ],
  ],
  [
    "- x &#x7B; z",
    8,
    "- x &#x7B;\n-  z",
    13,
    [
      [null, [["x {", ""]]],
      [null, [["z", ""]]],
    ],
    [
      [null, [["x {", ""]]],
      [null, [["Zed z", ""]]],
    ],
  ],
  [
    "- x ![alpha beta gamma\n  d](p) tail",
    20,
    "- x ![alpha beta gamma\n  d](p)\n-  tail",
    33,
    [
      [
        null,
        [
          ["x ", ""],
          ["alpha beta gamma\nd", "image p"],
        ],
      ],
      [null, [["tail", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["alpha beta gamma\nd", "image p"],
        ],
      ],
      [null, [["Zed tail", ""]]],
    ],
  ],
  [
    "- x ![alpha beta gamma\n  d](p)",
    22,
    "- x ![alpha beta gamma\n  d](p)\n- ",
    33,
    [
      [
        null,
        [
          ["x ", ""],
          ["alpha beta gamma\nd", "image p"],
        ],
      ],
      [null, []],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["alpha beta gamma\nd", "image p"],
        ],
      ],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    '- x <span  aaaaaaaaaaaaa\n  b="c">tail',
    24,
    '- x <span  aaaaaaaaaaaaa\n  b="c">\n- tail',
    36,
    [
      [
        null,
        [
          ["x ", ""],
          ['<span  aaaaaaaaaaaaa\nb="c">', "html"],
        ],
      ],
      [null, [["tail", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ['<span  aaaaaaaaaaaaa\nb="c">', "html"],
        ],
      ],
      [null, [["Zedtail", ""]]],
    ],
  ],
  [
    "- x [alpha beta gamma\n  d]\n\n[alpha beta gamma d]: http://u",
    18,
    "- x [alpha beta gamma\n  d]\n- \n\n[alpha beta gamma d]: http://u",
    29,
    [
      [
        null,
        [
          ["x ", ""],
          ["alpha beta gamma\nd", "linkReference"],
        ],
      ],
      [null, []],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["alpha beta gamma\nd", "linkReference"],
        ],
      ],
      [null, [["Zed", ""]]],
    ],
  ],
] as const) {
  test(`the newline key inside a unit of the words splits at its nearer edge: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}

// A name HTML does not know makes no character reference, so `&foo;` is five characters of the
// words, as the editor holds them, and the newline key splits it where the caret stands.
test("the newline key splits an unknown name after `&` as words", () => {
  expect(pressNewline("- x &foo; z", 7)).toEqual({ caret: 10, text: "- x &fo\n- o; z" });
  expect(itemRuns("- x &fo\n- o; z")).toEqual([
    [null, [["x &fo", ""]]],
    [null, [["o; z", ""]]],
  ]);
});

function inlineLeaves(nodes: readonly Inline[], marks: readonly string[] = []): unknown[] {
  return nodes.flatMap((node): unknown[] => {
    if ("children" in node) {
      const mark = node.type === "link" ? `link ${node.url}` : node.type;
      return inlineLeaves(node.children, [...marks, mark]);
    }
    const { position: _position, ...leaf } = node;
    return [node.type === "text" ? { ...leaf, marks } : leaf];
  });
}

function firstParagraphLeaves(text: string, words?: string): unknown[] {
  return [readerBlocks(text), boxBlocks(text)].map((blocks) => {
    const first = firstItem(
      { children: blocks, type: "root" },
      words === undefined ? undefined : (item) => itemWords(item) === words
    )?.children?.[0];
    expect(first?.type).toBe("paragraph");
    return inlineLeaves((first?.children ?? []) as readonly Inline[]);
  });
}

for (const at of [22, 23]) {
  test(`the newline key preserves a completed hard-break run and its moved blocks at ${at}`, () => {
    const before = "- Alpha\n  - Zed\\\n    \\\n    More\n\n    - Bravo\n\n    Para\n- Charlie\n";
    const result = pressedNewline(before, at);
    expect(result.caret).toBe(36);
    for (const text of [result.text, typeZed(result.text, result.caret)]) {
      const more = text === result.text ? "More" : "ZedMore";
      expect(gfmItems(text)).toEqual([
        ["Alpha", null, 1, null],
        ["Zed", "Alpha", 2, null],
        [more, "Alpha", 2, null],
        ["Bravo", more, 3, null],
        ["Charlie", null, 1, null],
      ]);
      const leaves = [
        { marks: [], type: "text", value: "Zed" },
        { type: "break" },
        { type: "break" },
      ];
      expect(firstParagraphLeaves(text, "Zed")).toEqual([leaves, leaves]);
      const tree = gfmTree(text);
      const kept = firstItem(tree, (item) => itemWords(item) === "Zed");
      expect(kept?.children?.map((block) => block.type)).toEqual(["paragraph"]);
      expect(inlineLeaves((kept?.children?.[0]?.children ?? []) as readonly Inline[])).toEqual([
        { marks: [], type: "text", value: "Zed" },
        { type: "break" },
        { type: "break" },
      ]);
      const moved = firstItem(tree, (item) => itemWords(item) === more);
      expect(moved?.children?.map((block) => block.type)).toEqual([
        "paragraph",
        "list",
        "paragraph",
      ]);
      expect(moved?.children?.[2]?.children?.[0]?.value).toBe("Para");
    }
  });
}

for (const [name, before, marks, count] of [
  ["reduced", "- Zed\\\n  \\\n  |More\n", [], 2],
  ["three breaks", "- Zed\\\n  \\\n  \\\n  |More\n", [], 3],
  ["space first break", "- Zed  \n  \\\n  |More\n", [], 2],
  ["strong", "- **Zed\\\n  \\\n  |More**\n", ["strong"], 2],
  ["linked strong", "- [**Zed\\\n  \\\n  |More**](/u)\n", ["link /u", "strong"], 2],
] as const) {
  test(`the newline key keeps native leaves around a completed hard-break run: ${name}`, () => {
    const result = pressedNewline(before.replace("|", ""), before.indexOf("|"));
    const left = [
      { marks, type: "text", value: "Zed" },
      ...Array.from({ length: count }, () => ({ type: "break" })),
    ];
    expect(firstParagraphLeaves(result.text)).toEqual([left, left]);
    expect(itemRuns(result.text)).toEqual([
      [null, [["Zed", [...marks].sort().join("+")]]],
      [null, [["More", [...marks].sort().join("+")]]],
    ]);
    const typed = typeZed(result.text, result.caret);
    expect(firstParagraphLeaves(typed)).toEqual([left, left]);
    expect(itemRuns(typed)).toEqual([
      [null, [["Zed", [...marks].sort().join("+")]]],
      [null, [["ZedMore", [...marks].sort().join("+")]]],
    ]);
  });
}

for (const [name, before, checked] of [
  ["quoted", "> - Zed\\\n>   \\\n>   |More\n>\n>   - Bravo\n> - Charlie\n", null],
  ["numbered width", "9. Zed\\\n   \\\n   |More\n\n   - Bravo\n10. Charlie\n", null],
  ["task", "- [x] Zed\\\n  \\\n  |More\n\n  - Bravo\n- Charlie\n", true],
] as const) {
  test(`the newline key preserves a completed run's content prefixes: ${name}`, () => {
    const result = pressedNewline(before.replace("|", ""), before.indexOf("|"));
    const left = [{ marks: [], type: "text", value: "Zed" }, { type: "break" }, { type: "break" }];
    if (checked === null) expect(firstParagraphLeaves(result.text)).toEqual([left, left]);
    for (const text of [result.text, typeZed(result.text, result.caret)]) {
      const more = text === result.text ? "More" : "ZedMore";
      expect(gfmItems(text)).toEqual([
        ["Zed", null, 1, checked],
        [more, null, 1, checked === null ? null : false],
        ["Bravo", more, 2, null],
        ["Charlie", null, 1, null],
      ]);
      const kept = firstItem(gfmTree(text));
      expect(inlineLeaves((kept?.children?.[0]?.children ?? []) as readonly Inline[])).toEqual(
        left
      );
    }
  });
}

test("the newline key keeps the existing boundary inside an unfinished hard-break unit", () => {
  const result = pressedNewline("- Zed\\\n  \\\n  More", 8);
  expect(gfmItems(result.text)).toEqual([
    ["Zed", null, 1, null],
    ["More", null, 1, null],
  ]);
  expect(gfmItems(typeZed(result.text, result.caret))).toEqual([
    ["Zed", null, 1, null],
    ["ZedMore", null, 1, null],
  ]);
});

test("the newline key keeps real atoms before a completed hard-break run", () => {
  const before = "- Zed ![p](u)<b>\\\n  \\\n  |More";
  const result = pressedNewline(before.replace("|", ""), before.indexOf("|"));
  const leaves = [
    { marks: [], type: "text", value: "Zed " },
    { alt: "p", title: null, type: "image", url: "u" },
    { type: "html", value: "<b>" },
    { type: "break" },
    { type: "break" },
  ];
  expect(firstParagraphLeaves(result.text)).toEqual([leaves, leaves]);
  expect(firstParagraphLeaves(typeZed(result.text, result.caret))).toEqual([leaves, leaves]);
  expect(itemRuns(typeZed(result.text, result.caret)).at(-1)).toEqual([null, [["ZedMore", ""]]]);
});

// The split item keeps everything before the caret, a run of hard breaks right before it of any
// length included, each written as the person wrote it. A caret at the end of a line that ends in
// a hard break stands after the break, the later edge where both are as near, so it gives the
// same result as a caret at the start of the next line. A break inside a link stays inside it, and
// the link closes after the run; anywhere else `[]()` goes after the run, so the breaks stay breaks
// before the paragraph's end rather than a backslash of the words or nothing.
for (const [before, at, after, caret] of [
  [
    "- Alpha\n- [Bold\\\n  text](https://x.y)\n- Charlie",
    16,
    "- Alpha\n- [Bold\\\n  ](https://x.y)\n- [text](https://x.y)\n- Charlie",
    37,
  ],
  [
    "- Alpha\n- [Bold\\\n  text](https://x.y)\n- Charlie",
    19,
    "- Alpha\n- [Bold\\\n  ](https://x.y)\n- [text](https://x.y)\n- Charlie",
    37,
  ],
  [
    "- Alpha\n- [Bold  \n  text](https://x.y)\n- Charlie",
    17,
    "- Alpha\n- [Bold  \n  ](https://x.y)\n- [text](https://x.y)\n- Charlie",
    38,
  ],
  [
    "- Alpha\n- [Bold  \n  text](https://x.y)\n- Charlie",
    20,
    "- Alpha\n- [Bold  \n  ](https://x.y)\n- [text](https://x.y)\n- Charlie",
    38,
  ],
  [
    "- Alpha\n- **[Bold\\\n  text](https://x.y)**\n- Charlie",
    18,
    "- Alpha\n- **[Bold\\\n  ](https://x.y)**\n- **[text](https://x.y)**\n- Charlie",
    43,
  ],
  [
    "- Alpha\n- [**Bold\\\n  text**](https://x.y)\n- Charlie",
    18,
    "- Alpha\n- [**Bold**\\\n  ](https://x.y)\n- [**text**](https://x.y)\n- Charlie",
    43,
  ],
  ["- Alpha\n  -\\\n  Bravo\n- Charlie", 12, "- Alpha\n  -\\\n  []()\n- Bravo\n- Charlie", 22],
  ["- Alpha\n  -\\\n  Bravo\n- Charlie", 15, "- Alpha\n  -\\\n  []()\n- Bravo\n- Charlie", 22],
  ["- Alpha\n  ==\\\n  Bravo\n- Charlie", 13, "- Alpha\n  ==\\\n  []()\n- Bravo\n- Charlie", 23],
  ["- Alpha\n  ==\\\n  Bravo\n- Charlie", 16, "- Alpha\n  ==\\\n  []()\n- Bravo\n- Charlie", 23],
  ["- Alpha\n  #\\\n  Bravo\n- Charlie", 12, "- Alpha\n  #\\\n  []()\n- Bravo\n- Charlie", 22],
  ["- Alpha\n  #\\\n  Bravo\n- Charlie", 15, "- Alpha\n  #\\\n  []()\n- Bravo\n- Charlie", 22],
  ["- Alpha\n  ***\\\n  Bravo\n- Charlie", 14, "- Alpha\n  ***\\\n  []()\n- Bravo\n- Charlie", 24],
  ["- Alpha\n  ***\\\n  Bravo\n- Charlie", 17, "- Alpha\n  ***\\\n  []()\n- Bravo\n- Charlie", 24],
  ["- Zed  \n  \\\n  More\n", 14, "- Zed  \n  \\\n  []()\n- More\n", 21],
  ["- Zed  \n  \\\n  More\n", 11, "- Zed  \n  \\\n  []()\n- More\n", 21],
] as const) {
  test(`the newline key keeps the hard breaks right before the caret as written: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

test("the newline key keeps literal reference brackets at a split boundary", () => {
  const result = pressedNewline("- a [r][missing]\n\n[r]: /u", 7);
  expect(itemRuns(result.text)).toEqual([
    [null, [["a [r]", ""]]],
    [null, [["[missing]", ""]]],
  ]);
  expect(itemRuns(typeZed(result.text, result.caret))).toEqual([
    [null, [["a [r]", ""]]],
    [null, [["Zed[missing]", ""]]],
  ]);
});

test("the newline key keeps a literal protocol and its following hard break", () => {
  const result = pressedNewline("- Zedhttps://x.y/a\\\n  more", 5);
  const leaves = [
    { marks: [], type: "text", value: "https://x.y/a" },
    { type: "break" },
    { marks: [], type: "text", value: "more" },
  ];
  expect(firstParagraphLeaves(result.text, "https://x.y/amore")).toEqual([leaves, leaves]);
  const typed = [
    { marks: [], type: "text", value: "Zedhttps://x.y/a" },
    { type: "break" },
    { marks: [], type: "text", value: "more" },
  ];
  expect(firstParagraphLeaves(typeZed(result.text, result.caret), "Zedhttps://x.y/amore")).toEqual([
    typed,
    typed,
  ]);
  expect(gfmItems(result.text)).toEqual([
    ["Zed", null, 1, null],
    ["https://x.y/amore", null, 1, null],
  ]);
});

for (const [name, before, caret, left, right] of [
  ["quoted link", "> - [Bold|\n> ](https://x.y)", 6, "B", "old|\n"],
  ["literal quote in a link", "> - [B>old|\n> ](https://x.y)", 8, "B>o", "ld|\n"],
] as const) {
  test(`the newline key relocates only inline closing syntax: ${name}`, () => {
    const result = pressedNewline(before, caret);
    expect(itemRuns(result.text)).toEqual([
      [null, [[left, "link https://x.y"]]],
      [null, [[right, "link https://x.y"]]],
    ]);
    expect(itemRuns(typeZed(result.text, result.caret))).toEqual([
      [null, [[left, "link https://x.y"]]],
      [null, [[`Zed${right}`, "link https://x.y"]]],
    ]);
    expect(gfmItems(result.text).map(([, holder, depth]) => [holder, depth])).toEqual([
      [null, 1],
      [null, 1],
    ]);
  });
}

test("the newline key does not reopen inline code with a source line break as padding", () => {
  const result = pressedNewline("- x |```\n  a`b``c ```", 12);
  expect(itemRuns(result.text)).toEqual([
    [
      null,
      [
        ["x |", ""],
        ["a", "inlineCode"],
      ],
    ],
    [null, [["`b``c", "inlineCode"]]],
  ]);
  expect(itemRuns(typeZed(result.text, result.caret))).toEqual([
    [
      null,
      [
        ["x |", ""],
        ["a", "inlineCode"],
      ],
    ],
    [
      null,
      [
        ["Zed", ""],
        ["`b``c", "inlineCode"],
      ],
    ],
  ]);
});

test("the newline key preserves real HTML atoms at the new paragraph's start", () => {
  const result = pressedNewline('- a<textarea class="a_b"></textarea>', 3);
  const leaves = [
    { type: "html", value: '<textarea class="a_b">' },
    { type: "html", value: "</textarea>" },
  ];
  expect(firstParagraphLeaves(result.text, '<textarea class="a_b"></textarea>')).toEqual([
    leaves,
    leaves,
  ]);
  const typed = [{ marks: [], type: "text", value: "Zed" }, ...leaves];
  expect(
    firstParagraphLeaves(typeZed(result.text, result.caret), 'Zed<textarea class="a_b"></textarea>')
  ).toEqual([typed, typed]);
  expect(gfmItems(result.text)).toEqual([
    ["a", null, 1, null],
    ['<textarea class="a_b"></textarea>', null, 1, null],
  ]);
});
