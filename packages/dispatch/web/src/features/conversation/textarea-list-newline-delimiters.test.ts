/**
 * The newline key at the delimiters of marked words: a literal run it cuts, a backslash that would
 * escape the closing delimiter it writes, and the caret past the opening delimiters of the new
 * item's words.
 */

import { expect, test } from "bun:test";

import { itemRuns, pressNewline, typeZed } from "./textarea-list-fixture";

// A literal run that the split cuts gets no escape where neither part can open or close a mark
// at its new edge, as a run of tildes between spaces: both parts stay the literal words they were.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Alpha ~~~ Bravo\n- Charlie",
    9,
    "- Alpha ~\n- ~~ Bravo\n- Charlie",
    12,
    [
      [null, [["Alpha ~", ""]]],
      [null, [["~~ Bravo", ""]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha ~", ""]]],
      [null, [["Zed~~ Bravo", ""]]],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha ~~~ Bravo\n- Charlie",
    10,
    "- Alpha ~~\n- ~ Bravo\n- Charlie",
    13,
    [
      [null, [["Alpha ~~", ""]]],
      [null, [["~ Bravo", ""]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha ~~", ""]]],
      [null, [["Zed~ Bravo", ""]]],
      [null, [["Charlie", ""]]],
    ],
  ],
] as const) {
  test(`the newline key escapes no literal run whose parts cannot open or close a mark: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}

// A literal run that the split cuts between two of its delimiters keeps its part before the caret
// as written, which pairs with nothing at the end of the split item's words, and gets each
// delimiter after the caret escaped once. That escape keeps the new item's words from opening
// with a bullet, so they read as the rest of the run, one star for each written after the caret.
for (const [before, at, after, caret] of [
  [
    "- Alpha x **Bol\n- d** y\n  - Bravo\n- Charlie",
    20,
    "- Alpha x **Bol\n- d*\n- \\* y\n  - Bravo\n- Charlie",
    23,
  ],
  [
    "1. **Bol\n2. d text** Alpha\n   1. Bravo\n2. Charlie",
    19,
    "1. **Bol\n2. d text*\n3. \\* Alpha\n   1. Bravo\n2. Charlie",
    23,
  ],
  ["- a|***", 6, "- a|**\n- \\*", 9],
  ["- a\n- |\\***", 10, "- a\n- |\\**\n- \\*", 13],
] as const) {
  test(`the newline key escapes the part of a split literal run that would read otherwise: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

for (const [before, at, items, typed] of [
  [
    "- Zed**[Bold text](https://x.y)**",
    5,
    [
      [null, [["Zed", ""]]],
      [
        null,
        [
          ["**", ""],
          ["Bold text", "link https://x.y"],
          ["**", ""],
        ],
      ],
    ],
    [
      [null, [["Zed", ""]]],
      [
        null,
        [
          ["Zed**", ""],
          ["Bold text", "link https://x.y"],
          ["**", ""],
        ],
      ],
    ],
  ],
  [
    "- **[Bold text](https://x.y)**Zed",
    30,
    [
      [
        null,
        [
          ["**", ""],
          ["Bold text", "link https://x.y"],
          ["**", ""],
        ],
      ],
      [null, [["Zed", ""]]],
    ],
    [
      [
        null,
        [
          ["**", ""],
          ["Bold text", "link https://x.y"],
          ["**", ""],
        ],
      ],
      [null, [["ZedZed", ""]]],
    ],
  ],
] as const) {
  test(`the newline key preserves a literal delimiter at a split edge: ${JSON.stringify(before)}`, () => {
    const result = pressNewline(before, at);
    expect(result).toBeDefined();
    if (result === undefined) throw new Error("The list newline was not handled");
    expect(itemRuns(result.text)).toEqual(items);
    expect(itemRuns(typeZed(result.text, result.caret))).toEqual(typed);
  });
}

// An unescaped backslash that ends the marked words before the caret would escape the closing
// delimiter the key puts after it, and GFM would read the mark's delimiters as words. A
// backslash of the words, one a space follows or one inside the line, gets a second one before
// the delimiter, as the editor writes it, and an escaped one, a pair, needs none. One right
// before the line's end is a hard break, and a caret at the line's end stands after it, so the
// item keeps it as written: a link closes after it, at the start of the next line
// past the item's content column, and opens again in the new item, but where the link already
// closes there, the new item starts after the link; strong, emphasis and strikethrough close
// before it, the whitespace before it outside them, with `[]()` after it, and a backslash of the
// words that ends what is left before them gets its second one. A backslash that ends a bare web
// address is the address's, which the closing
// delimiter ends, and stays one. Where nothing but the line break follows the caret in a link's
// words, the new item holds the link over one space, as the editor holds that line break
// (`textarea-list-newline-links.test.ts`). `|` marks the caret, before the key and after it.
for (const [before, after, runs] of [
  [
    "- [Bold\\ |\n](https://x.y)",
    "- [Bold\\\\](https://x.y)\n- [| ](https://x.y)",
    [
      [null, [["Bold\\", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold\\ |\n][r]\n\n[r]: https://x.y",
    "- [Bold\\\\][r]\n- [| ][r]\n\n[r]: https://x.y",
    [
      [null, [["Bold\\", "linkReference"]]],
      [null, [[" ", "linkReference"]]],
    ],
  ],
  [
    "- [Bold\\|\n](https://x.y)",
    "- [Bold\\\n](https://x.y)\n- |",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, []],
    ],
  ],
  [
    "- [Bold\\|\n][r]\n\n[r]: https://x.y",
    "- [Bold\\\n][r]\n- |\n\n[r]: https://x.y",
    [
      [null, [["Bold", "linkReference"]]],
      [null, []],
    ],
  ],
  [
    "- [Bold\\ |\nmore](https://x.y)",
    "- [Bold\\\\](https://x.y) \n- |\n  [more](https://x.y)",
    [
      [null, [["Bold\\", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold\\|\nmore](https://x.y)",
    "- [Bold\\\n  ](https://x.y)\n- [|more](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- [\\|\nBold](https://x.y)",
    "- [\\\n  ](https://x.y)\n- [|Bold](https://x.y)",
    [
      [null, []],
      [null, [["Bold", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold\\|more](https://x.y)",
    "- [Bold\\\\](https://x.y)\n- [|more](https://x.y)",
    [
      [null, [["Bold\\", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- **Bold\\ |\nmore**",
    "- **Bold\\\\** \n- |\n  **more**",
    [
      [null, [["Bold\\", "strong"]]],
      [null, [["more", "strong"]]],
    ],
  ],
  [
    "- [Bold\\\\ |\n](https://x.y)",
    "- [Bold\\\\](https://x.y)\n- [| ](https://x.y)",
    [
      [null, [["Bold\\", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    "- **Bold \\|\nmore**",
    "- **Bold** \\\n  []()\n- **|more**",
    [
      [
        null,
        [
          ["Bold", "strong"],
          [" ", ""],
        ],
      ],
      [null, [["more", "strong"]]],
    ],
  ],
  [
    "- ~~Bold\u00a0\\|\nmore~~",
    "- ~~Bold~~\u00a0\\\n  []()\n- ~~|more~~",
    [
      [
        null,
        [
          ["Bold", "delete"],
          ["\u00a0", ""],
        ],
      ],
      [null, [["more", "delete"]]],
    ],
  ],
  [
    "- [Bold \\|\nmore](https://x.y)",
    "- [Bold \\\n  ](https://x.y)\n- [|more](https://x.y)",
    [
      [null, [["Bold ", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- **see https://x.y\\|\nmore**",
    "- **see https://x.y\\**\n- |\n  **more**",
    [
      [
        null,
        [
          ["see ", "strong"],
          ["https://x.y\\", "link https://x.y\\+strong"],
        ],
      ],
      [null, [["more", "strong"]]],
    ],
  ],
  [
    "- **see https://x.y\\| more**",
    "- **see https://x.y\\**\n- | **more**",
    [
      [
        null,
        [
          ["see ", "strong"],
          ["https://x.y\\", "link https://x.y\\+strong"],
        ],
      ],
      [null, [["more", "strong"]]],
    ],
  ],
  [
    "- **Bold\\ \\|\nmore**",
    "- **Bold\\\\** \\\n  []()\n- **|more**",
    [
      [
        null,
        [
          ["Bold\\", "strong"],
          [" ", ""],
        ],
      ],
      [null, [["more", "strong"]]],
    ],
  ],
  [
    "- ~~Bold\\\u00a0\\|\nmore~~",
    "- ~~Bold\\\\~~\u00a0\\\n  []()\n- ~~|more~~",
    [
      [
        null,
        [
          ["Bold\\", "delete"],
          ["\u00a0", ""],
        ],
      ],
      [null, [["more", "delete"]]],
    ],
  ],
  [
    "- [Bold\\ \\|\nmore](https://x.y)",
    "- [Bold\\ \\\n  ](https://x.y)\n- [|more](https://x.y)",
    [
      [null, [["Bold\\ ", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold\\ \\|\n](https://x.y)",
    "- [Bold\\ \\\n](https://x.y)\n- |",
    [
      [null, [["Bold\\ ", "link https://x.y"]]],
      [null, []],
    ],
  ],
  [
    "- [Bold\\ \\|\n][r]\n\n[r]: https://x.y",
    "- [Bold\\ \\\n][r]\n- |\n\n[r]: https://x.y",
    [
      [null, [["Bold\\ ", "linkReference"]]],
      [null, []],
    ],
  ],
] as const) {
  test(`the newline key keeps a backslash from escaping the closing delimiter it puts after the words: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
    expect(itemRuns(after.replace("|", ""))).toEqual(runs);
  });
}

// At the start of an item's words, the editor's caret takes the marks the words open with, but not
// a code span's: the words typed there join the strong, emphasis, strikethrough, link or full
// reference link the words open with, and stay outside a code span. So where the new item's words
// open with such a mark, the caret ends past its opening delimiters, and before a code span's
// backtick, whether the split is at the start of the item's words or between words.
for (const [before, at, after, caret, items, typed] of [
  [
    "- **Bold** x",
    0,
    "- \n- **Bold** x",
    7,
    [
      [null, []],
      [
        null,
        [
          ["Bold", "strong"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["ZedBold", "strong"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- *em* x",
    2,
    "- \n- *em* x",
    6,
    [
      [null, []],
      [
        null,
        [
          ["em", "emphasis"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zedem", "emphasis"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- ~~del~~ x",
    2,
    "- \n- ~~del~~ x",
    7,
    [
      [null, []],
      [
        null,
        [
          ["del", "delete"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zeddel", "delete"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- [link](https://example.com) x",
    2,
    "- \n- [link](https://example.com) x",
    6,
    [
      [null, []],
      [
        null,
        [
          ["link", "link https://example.com"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zedlink", "link https://example.com"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- `code` x",
    2,
    "- \n- `code` x",
    5,
    [
      [null, []],
      [
        null,
        [
          ["code", "inlineCode"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["code", "inlineCode"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- **`code`** x",
    0,
    "- \n- **`code`** x",
    7,
    [
      [null, []],
      [
        null,
        [
          ["code", "inlineCode+strong"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", "strong"],
          ["code", "inlineCode+strong"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- [x] **Bold**",
    0,
    "- [ ] \n- [x] **Bold**",
    15,
    [
      [null, [["[ ]", ""]]],
      [true, [["Bold", "strong"]]],
    ],
    [
      [null, [["[ ]", ""]]],
      [true, [["ZedBold", "strong"]]],
    ],
  ],
  [
    "- a **b**",
    4,
    "- a \n- **b**",
    9,
    [
      [null, [["a", ""]]],
      [null, [["b", "strong"]]],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zedb", "strong"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    0,
    "- \n- [ref text][r]\n\n[r]: https://example.com",
    6,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, []],
      [null, [["Zedref text", "linkReference"]]],
    ],
  ],
  [
    "- a [ref text][r]\n\n[r]: https://example.com",
    4,
    "- a \n- [ref text][r]\n\n[r]: https://example.com",
    8,
    [
      [null, [["a", ""]]],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zedref text", "linkReference"]]],
    ],
  ],
] as const) {
  test(`the newline key leaves the caret past the opening delimiters of the new item's words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}
