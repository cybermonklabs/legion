/**
 * The newline key inside an item's marked words: the marks it closes and opens again around the
 * split, on the marker line and on a later line, and a caret at a mark's edge.
 */

import { expect, test } from "bun:test";

import { type ItemRuns, itemRuns, pressNewline, typeZed } from "./textarea-list-fixture";

// Inside inline markup the newline key splits the item as the editor's Enter does, which leaves
// the words on each side of the caret with the marks they had. Each mark the caret stands in, of
// strong, emphasis, strikethrough, a link, a full reference link and a code span, closes before
// the new line and opens again after the new marker, so GFM reads each item's words with the
// editor's marks, and a link as two links to the same address: a full reference link's two parts
// keep its label. Strong, emphasis and strikethrough cannot close after a space or open before
// one, so at a space the marks close before it and open again after the spaces after the caret,
// which go after the new marker, outside the marks, where the editor's stored Markdown puts them
// and GFM reads them as the marker's padding. A caret right after a space leaves that space after
// the closing delimiters, at the end of the line. A link's brackets close and open beside any
// blank, so a link keeps the spaces at the split inside them, on both sides. A
// code span keeps its spaces.
// The caret ends after the markup opened again, so the words typed next take its marks, as in the
// editor; the editor's code mark does not reach the words typed before it, so the caret ends
// before a code span's backtick. Before the spaces the caret ends right after the new marker, as
// the editor's ends before them, so the words typed there go before the spaces, outside the marks
// the editor's typing there takes, but inside a link, after its opening bracket.
for (const [before, at, after, caret, items, typed] of [
  [
    "- **Bold text**",
    8,
    "- **Bold**\n-  **text**",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "strong"],
        ],
      ],
    ],
  ],
  [
    "- **Bold text**",
    6,
    "- **Bo**\n- **ld text**",
    13,
    [
      [null, [["Bo", "strong"]]],
      [null, [["ld text", "strong"]]],
    ],
    [
      [null, [["Bo", "strong"]]],
      [null, [["Zedld text", "strong"]]],
    ],
  ],
  [
    "- *em text*",
    5,
    "- *em*\n-  *text*",
    9,
    [
      [null, [["em", "emphasis"]]],
      [null, [["text", "emphasis"]]],
    ],
    [
      [null, [["em", "emphasis"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "emphasis"],
        ],
      ],
    ],
  ],
  [
    "- *em text*",
    4,
    "- *e*\n- *m text*",
    9,
    [
      [null, [["e", "emphasis"]]],
      [null, [["m text", "emphasis"]]],
    ],
    [
      [null, [["e", "emphasis"]]],
      [null, [["Zedm text", "emphasis"]]],
    ],
  ],
  [
    "- ~~del text~~",
    7,
    "- ~~del~~\n-  ~~text~~",
    12,
    [
      [null, [["del", "delete"]]],
      [null, [["text", "delete"]]],
    ],
    [
      [null, [["del", "delete"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "delete"],
        ],
      ],
    ],
  ],
  [
    "- ~~del text~~",
    5,
    "- ~~d~~\n- ~~el text~~",
    12,
    [
      [null, [["d", "delete"]]],
      [null, [["el text", "delete"]]],
    ],
    [
      [null, [["d", "delete"]]],
      [null, [["Zedel text", "delete"]]],
    ],
  ],
  [
    "- [link text](https://example.com)",
    7,
    "- [link](https://example.com)\n- [ text](https://example.com)",
    33,
    [
      [null, [["link", "link https://example.com"]]],
      [null, [[" text", "link https://example.com"]]],
    ],
    [
      [null, [["link", "link https://example.com"]]],
      [null, [["Zed text", "link https://example.com"]]],
    ],
  ],
  [
    "- [link text](https://example.com)",
    5,
    "- [li](https://example.com)\n- [nk text](https://example.com)",
    31,
    [
      [null, [["li", "link https://example.com"]]],
      [null, [["nk text", "link https://example.com"]]],
    ],
    [
      [null, [["li", "link https://example.com"]]],
      [null, [["Zednk text", "link https://example.com"]]],
    ],
  ],
  [
    "- `code text`",
    7,
    "- `code`\n- ` text`",
    11,
    [
      [null, [["code", "inlineCode"]]],
      [null, [[" text", "inlineCode"]]],
    ],
    [
      [null, [["code", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          [" text", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- `code text`",
    5,
    "- `co`\n- `de text`",
    9,
    [
      [null, [["co", "inlineCode"]]],
      [null, [["de text", "inlineCode"]]],
    ],
    [
      [null, [["co", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          ["de text", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- **a *b c* d**",
    8,
    "- **a *b***\n-  ***c* d**",
    14,
    [
      [
        null,
        [
          ["a ", "strong"],
          ["b", "emphasis+strong"],
        ],
      ],
      [
        null,
        [
          ["c", "emphasis+strong"],
          [" d", "strong"],
        ],
      ],
    ],
    [
      [
        null,
        [
          ["a ", "strong"],
          ["b", "emphasis+strong"],
        ],
      ],
      [
        null,
        [
          ["Zed ", ""],
          ["c", "emphasis+strong"],
          [" d", "strong"],
        ],
      ],
    ],
  ],
  [
    "- [x] **Bold text**",
    10,
    "- [x] **Bo**\n- [ ] **ld text**",
    21,
    [
      [true, [["Bo", "strong"]]],
      [false, [["ld text", "strong"]]],
    ],
    [
      [true, [["Bo", "strong"]]],
      [false, [["Zedld text", "strong"]]],
    ],
  ],
  [
    "- **Bold** text",
    8,
    "- **Bold**\n-  text",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", ""]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zed text", ""]]],
    ],
  ],
  [
    "- **Bold text**",
    9,
    "- **Bold** \n- **text**",
    16,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zedtext", "strong"]]],
    ],
  ],
  [
    "- [link text][ref]\n\n[ref]: https://example.com",
    7,
    "- [link][ref]\n- [ text][ref]\n\n[ref]: https://example.com",
    17,
    [
      [null, [["link", "linkReference"]]],
      [null, [[" text", "linkReference"]]],
    ],
    [
      [null, [["link", "linkReference"]]],
      [null, [["Zed text", "linkReference"]]],
    ],
  ],
  [
    "- [link text][ref]\n\n[ref]: https://example.com",
    8,
    "- [link ][ref]\n- [text][ref]\n\n[ref]: https://example.com",
    18,
    [
      [null, [["link ", "linkReference"]]],
      [null, [["text", "linkReference"]]],
    ],
    [
      [null, [["link ", "linkReference"]]],
      [null, [["Zedtext", "linkReference"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    5,
    "- [re][r]\n- [f text][r]\n\n[r]: https://example.com",
    13,
    [
      [null, [["re", "linkReference"]]],
      [null, [["f text", "linkReference"]]],
    ],
    [
      [null, [["re", "linkReference"]]],
      [null, [["Zedf text", "linkReference"]]],
    ],
  ],
  [
    "- Alpha [ref text][r]\n\n[r]: https://example.com",
    13,
    "- Alpha [ref ][r]\n- [text][r]\n\n[r]: https://example.com",
    21,
    [
      [
        null,
        [
          ["Alpha ", ""],
          ["ref ", "linkReference"],
        ],
      ],
      [null, [["text", "linkReference"]]],
    ],
    [
      [
        null,
        [
          ["Alpha ", ""],
          ["ref ", "linkReference"],
        ],
      ],
      [null, [["Zedtext", "linkReference"]]],
    ],
  ],
] as const) {
  test(`the newline key closes and opens again the markup it splits: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}

// The editor has no place inside a mark's delimiters, and the edge of marked words is the place
// next to the mark outside it: a caret in an opening delimiter or at the start of the marked words
// stands before the mark, and one in a closing delimiter or at the end of the words after it. So
// the key splits there as between any two words, and before the mark the caret ends past its
// opening delimiters, at the start of the words the new item takes. A mark that goes on past the
// marker line's end closes at the end of the words on that line and opens again where the new
// item's words start, on the next line. A link whose title or destination goes on to the next
// line ends there, so a caret in its destination stands after it on that line: the link stays
// whole in the item, and the new item starts after the link, with the words that follow it there.
for (const [before, at, after, caret, items] of [
  [
    "- **Bold**",
    3,
    "- \n- **Bold**",
    7,
    [
      [null, []],
      [null, [["Bold", "strong"]]],
    ],
  ],
  [
    "- **Bold**",
    8,
    "- **Bold**\n- ",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, []],
    ],
  ],
  [
    "- **Bold**",
    9,
    "- **Bold**\n- ",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, []],
    ],
  ],
  [
    "- **Bold\n  text**",
    8,
    "- **Bold**\n- \n  **text**",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    3,
    "- \n- [ref text][r]\n\n[r]: https://example.com",
    6,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    13,
    "- [ref text][r]\n- \n\n[r]: https://example.com",
    18,
    [
      [null, [["ref text", "linkReference"]]],
      [null, []],
    ],
  ],
  [
    '- [Docs](https://x.y\n  "Guide")',
    20,
    '- [Docs](https://x.y\n  "Guide")\n- ',
    34,
    [
      [null, [["Docs", "link https://x.y"]]],
      [null, []],
    ],
  ],
  [
    "- [Docs](\n  https://x.y)",
    9,
    "- [Docs](\n  https://x.y)\n- ",
    27,
    [
      [null, [["Docs", "link https://x.y"]]],
      [null, []],
    ],
  ],
  [
    '- [Docs](https://x.y\n  "Guide") tail',
    20,
    '- [Docs](https://x.y\n  "Guide")\n-  tail',
    34,
    [
      [null, [["Docs", "link https://x.y"]]],
      [null, [["tail", ""]]],
    ],
  ],
  [
    '- [Docs](https://x.y\n  "Guide")\n  - Kid',
    20,
    '- [Docs](https://x.y\n  "Guide")\n- \n  - Kid',
    34,
    [
      [null, [["Docs", "link https://x.y"]]],
      [null, []],
      [null, [["Kid", ""]]],
    ],
  ],
  [
    '- **x [Docs](https://x.y\n  "Guide") more**',
    24,
    '- **x [Docs](https://x.y\n  "Guide")**\n-  **more**',
    40,
    [
      [
        null,
        [
          ["x ", "strong"],
          ["Docs", "link https://x.y+strong"],
        ],
      ],
      [null, [["more", "strong"]]],
    ],
  ],
  [
    "- Alpha **Bold text*Zed*",
    9,
    "- Alpha *\n- \\*Bold text*Zed*",
    12,
    [
      [null, [["Alpha *", ""]]],
      [
        null,
        [
          ["*Bold text", ""],
          ["Zed", "emphasis"],
        ],
      ],
    ],
  ],
  [
    "- Alpha ~~del text~Zed~",
    9,
    "- Alpha ~\n- \\~del text~Zed~",
    12,
    [
      [null, [["Alpha ~", ""]]],
      [
        null,
        [
          ["~del text", ""],
          ["Zed", "delete"],
        ],
      ],
    ],
  ],
] as const) {
  test(`the newline key at the edge of markup splits outside it: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
  });
}

// On a later line of an item's words the newline key splits marked words as on the marker line,
// also in words that start on the line after an empty marker line:
// each mark the caret stands in, of strong, a link whose words go on past their first line and a
// code span, closes before the new line and opens again after the new marker, and the caret ends
// past the opening delimiters of strong and the link, and before the code span's backtick. A
// caret at the start of a line's words stands after the line break the editor holds as a space of
// the marked words: the marks close at the end of the line before, as the editor's split leaves
// the space at the end of the item's words, before a hard break there, which the item keeps with
// `[]()` after it, and a code span keeps its line break, as it keeps its blanks. GFM reads the
// editor's items and marks, with its line breaks written as spaces, after the key (`runs`) and
// after `Zed` typed at the caret (`typed`). `|` marks the caret, before the key and after it.
for (const [before, after, runs, typed] of [
  [
    "- Zero\n- **Alpha\n  mo|re** x\n- Bravo",
    "- Zero\n- **Alpha\n  mo**\n- **|re** x\n- Bravo",
    [
      [null, [["Zero", ""]]],
      [null, [["Alpha\nmo", "strong"]]],
      [
        null,
        [
          ["re", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["Zero", ""]]],
      [null, [["Alpha\nmo", "strong"]]],
      [
        null,
        [
          ["Zedre", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Zero\n- **Alpha\n  |more** x\n- Bravo",
    "- Zero\n- **Alpha**\n- **|more** x\n- Bravo",
    [
      [null, [["Zero", ""]]],
      [null, [["Alpha", "strong"]]],
      [
        null,
        [
          ["more", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["Zero", ""]]],
      [null, [["Alpha", "strong"]]],
      [
        null,
        [
          ["Zedmore", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Zero\n- **Alpha\\\n  |more** x\n- Bravo",
    "- Zero\n- **Alpha**\\\n  []()\n- **|more** x\n- Bravo",
    [
      [null, [["Zero", ""]]],
      [null, [["Alpha", "strong"]]],
      [
        null,
        [
          ["more", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["Zero", ""]]],
      [null, [["Alpha", "strong"]]],
      [
        null,
        [
          ["Zedmore", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Zero\n- [Bold\n  te|xt](https://x.y) z\n- Bravo",
    "- Zero\n- [Bold\n  te](https://x.y)\n- [|xt](https://x.y) z\n- Bravo",
    [
      [null, [["Zero", ""]]],
      [null, [["Bold\nte", "link https://x.y"]]],
      [
        null,
        [
          ["xt", "link https://x.y"],
          [" z", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["Zero", ""]]],
      [null, [["Bold\nte", "link https://x.y"]]],
      [
        null,
        [
          ["Zedxt", "link https://x.y"],
          [" z", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Zero\n- [Bold\n  |text](https://x.y) z\n- Bravo",
    "- Zero\n- [Bold](https://x.y)\n- [|text](https://x.y) z\n- Bravo",
    [
      [null, [["Zero", ""]]],
      [null, [["Bold", "link https://x.y"]]],
      [
        null,
        [
          ["text", "link https://x.y"],
          [" z", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["Zero", ""]]],
      [null, [["Bold", "link https://x.y"]]],
      [
        null,
        [
          ["Zedtext", "link https://x.y"],
          [" z", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Zero\n- `co\n  d|e` x\n- Bravo",
    "- Zero\n- `co\n  d`\n- |`e` x\n- Bravo",
    [
      [null, [["Zero", ""]]],
      [null, [["co\nd", "inlineCode"]]],
      [
        null,
        [
          ["e", "inlineCode"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["Zero", ""]]],
      [null, [["co\nd", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          ["e", "inlineCode"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Zero\n- `co\n  |de` x\n- Bravo",
    "- Zero\n- `co\n  `\n- |`de` x\n- Bravo",
    [
      [null, [["Zero", ""]]],
      [null, [["co\n", "inlineCode"]]],
      [
        null,
        [
          ["de", "inlineCode"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["Zero", ""]]],
      [null, [["co\n", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          ["de", "inlineCode"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- \n  **mo|re** x\n- Bravo",
    "- \n  **mo**\n- **|re** x\n- Bravo",
    [
      [null, [["mo", "strong"]]],
      [
        null,
        [
          ["re", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
    [
      [null, [["mo", "strong"]]],
      [
        null,
        [
          ["Zedre", "strong"],
          [" x", ""],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
] as const) {
  test(`the newline key splits marked words on a later line of the item's words: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(itemRuns(text)).toEqual(runs);
    expect(itemRuns(typeZed(text, caret))).toEqual(typed);
  });
}

// At the end of a later line inside strong that goes on past it, the key closes the mark at the
// end of the words there and opens it again where the new item's words start, on the next line,
// as on the marker line, and GFM reads the editor's items and marks.
test("the newline key at the end of a later line inside strong opens it again on the next line", () => {
  const before = "- Zero\n- **Alpha\n  more|\n  even** x\n- Bravo";
  const after = "- Zero\n- **Alpha\n  more**\n- |\n  **even** x\n- Bravo";
  const text = after.replace("|", "");
  expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
    caret: after.indexOf("|"),
    text,
  });
  expect(itemRuns(text)).toEqual([
    [null, [["Zero", ""]]],
    [null, [["Alpha\nmore", "strong"]]],
    [
      null,
      [
        ["even", "strong"],
        [" x", ""],
      ],
    ],
    [null, [["Bravo", ""]]],
  ]);
});

// A run of `*`, `_` or `~` that a hard break of spaces follows opens no mark, as a blank follows
// it: it is words, as the editor holds them. Before or among the break's spaces the key writes the
// break as a backslash that opens the new item's words, as before any break; where a later run
// would close a mark that the backslash right after the run would let it open, the key splits at
// the break, not before that mark, and the run stays as written: the split leaves it at the end of
// the split item's words, apart from that later run, where it is words. GFM reads the split item's
// words (`left`) and the new item's (`right`) with their boxes (`boxes`), after the items above
// them (`above`), and `Zed` typed before the break. `|` marks the caret, before the key and after
// it.
for (const [before, after, left, right, boxes, above] of [
  ["- **|  \n  a**", "- **\n- |\\\n  a**", "**", "a**", [null, null], []],
  ["- ** | \n  a**", "- **\n- |\\\n  a**", "**", "a**", [null, null], []],
  ["- **|  \n  a** b", "- **\n- |\\\n  a** b", "**", "a** b", [null, null], []],
  ["- ~~|  \n  a~~", "- ~~\n- |\\\n  a~~", "~~", "a~~", [null, null], []],
  ["- _|  \n  a_", "- _\n- |\\\n  a_", "_", "a_", [null, null], []],
  ["- x **|  \n  a**", "- x **\n- |\\\n  a**", "x **", "a**", [null, null], []],
  ["- [x] **|  \n  a**", "- [x] **\n- [ ] |\\\n  a**", "**", "a**", [true, false], []],
  ["- **|  \n  a", "- **\n- |\\\n  a", "**", "a", [null, null], []],
  ["> - **|  \n>   a**", "> - **\n> - |\\\n>   a**", "**", "a**", [null, null], []],
  ["1. **|  \n   a**", "1. **\n2. |\\\n   a**", "**", "a**", [null, null], []],
  ["- p\n  - **|  \n    a**", "- p\n  - **\n  - |\\\n    a**", "**", "a**", [null, null], ["p"]],
] as const) {
  test(`the newline key at a hard break after a literal run of delimiters keeps the run words: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    const items = above.map((words): ItemRuns[number] => [null, [[words, ""]]]);
    const split: ItemRuns[number] = [boxes[0], [[left, ""]]];
    const added: ItemRuns[number] = [boxes[1], [[right, ""]]];
    expect(itemRuns(text)).toEqual([...items, split, added]);
    const typed: ItemRuns[number] = [
      boxes[1],
      [
        ["Zed", ""],
        [right, ""],
      ],
    ];
    expect(itemRuns(typeZed(text, caret))).toEqual([...items, split, typed]);
  });
}

// Inside a mark or a link, a literal run that the closing delimiter the key writes right after it
// would join is escaped, so the mark closes after it and the run stays the same words; one that
// would stay words there keeps its bytes, also where the backslash written for a hard break of
// spaces would have let it open a mark with a later run, which the split leaves in the new item.
// The new item opens the marks again before its words, and the part of a run the caret cuts that
// the reopened delimiter would join is escaped too. After a hard break the split item keeps, a run
// its words end with is escaped before the mark closes after them. Where an escape or a backslash
// opens the new item's words right after emphasis opened again after a link's bracket, the
// literal rest of the run that closes that emphasis is escaped, so it closes where it did.
// Emphasis right inside emphasis, whose delimiters the key would write beside the person's into
// runs GFM reads as strong, takes `_` in the item where that happens, so GFM reads both marks on
// each side. The editor keeps one emphasis when it loads such a text and drops the other mark of
// the inner one's words, a loss of its own that the box does not copy: the box keeps every word
// and mark GFM reads. `|` marks the caret, before the key and after it.
for (const [before, after] of [
  ["- *x **| b*", "- *x \\*\\**\n- | *b*"],
  ["- *x *|* b*", "- *x \\**\n- *|\\* b*"],
  ["- **x *|* b**", "- **x \\***\n- **|\\* b**"],
  ["- *x **|  \n  a** y*", "- *x \\*\\**\n- *|\\\n  a** y*"],
  ["- *x **|  \n  a y*", "- *x \\*\\**\n- *|\\\n  a y*"],
  ["- *x *|*  \n  a** y* b", "- *x \\**\n- *|\\*  \n  a** y* b"],
  ["- *x **  |\n  a** y* b", "- *x \\*\\**  \n  []()\n- *|a** y* b"],
  ["- *x **  \n  |a** y* b", "- *x \\*\\**  \n  []()\n- *|a** y* b"],
  ["- [x **|  \n  a**](u) b", "- [x **](u)\n- [|\\\n  a**](u) b"],
  ["- [x **|  \n  a](u) b", "- [x **](u)\n- [|\\\n  a](u) b"],
  ["- [*x |** a** y*](u) b", "- [*x* ](u)\n- [*|\\*\\* a*\\* y*](u) b"],
  ["- [*x **|  \n  a** y*](u) b", "- [*x \\*\\**](u)\n- [*|\\\n  a*\\* y*](u) b"],
  ["- **x| * a* y** b", "- *_x_*\n- | **\\* a* y** b"],
  ["- **x * a|* y** b", "- *_x * a_*\n- | *y** b"],
  ["- **x *|  \n  a* y** b", "- *_x *_*\n- **|\\\n  a* y** b"],
  ["- **x *  \n  |a* y** b", "- *_x *_*  \n  []()\n- **|a* y** b"],
] as const) {
  test(`the newline key keeps a literal run beside a mark it closes words: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// The delimiters the key writes stand beside one another and beside the person's. Where GFM reads
// each side's words with every mark they had, they stay as the person wrote them, as `***` reads
// emphasis and strong; where it would read other marks, the fewest marks take the other character,
// inner ones first, so it does, as a second emphasis in one run or a mark whose delimiter the key's
// would let pair otherwise. `|` marks the caret, before the key and after it.
for (const [before, after] of [
  ["- ***Z|eda***", "- ***Z***\n- ***|eda***"],
  ["- **a| *b***", "- **a**\n- | ***b***"],
  ["- ***w| *x y* z***", "- ***w***\n- | ****x y* z***"],
  ["- ***x| *a* y***", "- ***x***\n- | ****a* y***"],
  ["- ***_x|_y***", "- ***_x***\n- ***|_y***"],
  ["- *_x |*a* y_*", "- *_x_* \n- *__|a_ y_*"],
  ["- _*x |*a* y*_", "- _*x*_ \n- _*_|a_ y*_"],
  ["- _*x *a*| y*_", "- _*x _a_*_\n- | _*y*_"],
  ["- ****x| y* z***", "- ***_x_***\n- | ****y* z***"],
  ["- ***z| *x y****", "- ***z***\n- | ***_x y_***"],
  ["- ******x|***y***", "- _*****x*****_\n- ***|y***"],
  ["- __w **x| * a* y** z__", "- __w *_x_*__\n- | ___*\\* a* y_* z__"],
  ["- __w **x * a|* y** z__", "- __w *_x * a_*__\n- | __*y*\\* z__"],
  ["- ___x| **a** y___", "- ___x___\n- | ___**a** y___"],
  ["> - ___x| **a** y___", "> - ___x___\n> - | ___**a** y___"],
] as const) {
  test(`the newline key keeps the marks of delimiters it writes side by side: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// A literal run of `*`, `_` or `~` that the delimiter the key writes beside it would let open or
// close a mark, as micromark lets `_` close before `*`, or that the split leaves at the start of
// the new item's words where it could open, is escaped, so it stays the same words. `|` marks the
// caret, before the key and after it.
for (const [before, after] of [
  ["- *_x_|y*", "- *_x\\_*\n- *|y*"],
  ["- a|**x* q*b", "- a\n- |\\*\\*x* q*b"],
] as const) {
  test(`the newline key escapes a literal run the delimiters beside it would pair: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// Strikethrough right inside strikethrough keeps one strikethrough on each side of the split, as
// GFM reads no run of more than two tildes as one and the editor holds the two as one mark: every
// character keeps its strikethrough, and the inner one's own delimiters go on the side where they
// would stand beside the key's. `|` marks the caret, before the key and after it.
for (const [before, after] of [
  ["- ~~w| ~~x y~~ z~~", "- ~~w~~\n- | ~~x y z~~"],
  ["- ~~w ~~x| y~~ z~~", "- ~~w x~~\n- | ~~y z~~"],
  ["- ~~w |~~x y~~ z~~", "- ~~w~~ \n- ~~|x y z~~"],
  ["- ~~w ~~x y|~~ z~~", "- ~~w x y~~\n- | ~~z~~"],
  ["- ~w| ~x y~ z~", "- ~w~\n- | ~x y z~"],
  ["- ~~a ~~b|~~ c~~ d", "- ~~a b~~\n- | ~~c~~ d"],
  ["> - ~~w| ~~x y~~ z~~", "> - ~~w~~\n> - | ~~x y z~~"],
  ["- [ ] ~~w| ~~x y~~ z~~", "- [ ] ~~w~~\n- [ ] | ~~x y z~~"],
  ["1. ~~w| ~~x y~~ z~~", "1. ~~w~~\n2. | ~~x y z~~"],
] as const) {
  test(`the newline key keeps one strikethrough on each side of strikethrough in strikethrough: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}
