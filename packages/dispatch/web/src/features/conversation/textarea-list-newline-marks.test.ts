/**
 * The newline key inside an item's marked words: the marks it closes and opens again around the
 * split, on the marker line and on a later line, and a caret at a mark's edge.
 */

import { expect, test } from "bun:test";

import { itemRuns, pressNewline, typeZed } from "./textarea-list-fixture";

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
    "- Alpha \\*\n- \\*Bold text*Zed*",
    13,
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
    "- Alpha \\~\n- \\~del text~Zed~",
    13,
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
