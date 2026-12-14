/**
 * The newline key before blanks that go after the new marker: the blanks after the caret in
 * marked words, Unicode whitespace among them, and between plain words; the key left to the
 * browser where a split mark would keep nothing but blanks on one side, with more than spaces and
 * tabs after the caret on its line; and the split at a line's end of a link that goes on past it.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { itemRuns, pressNewline, typeZed } from "./textarea-list-fixture";

// GFM's mark flanking uses Unicode whitespace too, as micromark reads it: JavaScript's `\s`, the
// byte order mark U+FEFF among it. It stays outside the closed and reopened marks, but only
// leading ASCII spaces and tabs widen marker padding. A Unicode space starts the new item's words
// and moves no later line; an ASCII blank after it is words too. A code span keeps both kinds of
// whitespace inside the code, and a link keeps every blank inside its brackets, so there nothing
// moves and the caret ends after the link's opening bracket.
// The spaces after the caret in marked words go after the new marker and before the marks opened
// again, and the caret ends before them, as between plain words: they widen the marker's padding,
// so the item's child list moves right as far and stays in the new item, before and after typing,
// as the editor keeps it. GFM reads the spaces as padding, where the editor's words start with
// them inside the marks. The words typed there go before the spaces and outside the marks, where
// the editor's take the marks: the one way the box's words differ from the editor's. After a
// task's new box the spaces are the task's words, and move nothing. Padding of five columns or more
// is one column to CommonMark, so there the spaces go, nothing moves, and the caret ends after the
// marks opened again, where the words typed take them, as the editor's do.
for (const [before, at, after, caret, items, runs, typed, typedRuns] of [
  [
    "- **Bold text**\n  - Kid",
    8,
    "- **Bold**\n-  **text**\n   - Kid",
    13,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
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
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000", "\ufeff"] as const).flatMap(
    (space) =>
      [
        [
          `- **Bold${space}text**\n  - Kid`,
          8,
          `- **Bold**\n- ${space}**text**\n  - Kid`,
          13,
          [
            ["", null, 1, null],
            [space, null, 1, null],
            ["Kid", space, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [space, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed${space}`, null, 1, null],
            ["Kid", `Zed${space}`, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed${space}`, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- **Bold${space}text**\n  - Kid`,
          9,
          `- **Bold**${space}\n- **text**\n  - Kid`,
          16,
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["Bold", "strong"],
                [space, ""],
              ],
            ],
            [null, [["text", "strong"]]],
            [null, [["Kid", ""]]],
          ],
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["Bold", "strong"],
                [space, ""],
              ],
            ],
            [null, [["Zedtext", "strong"]]],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- *em text*\n  - Kid",
    5,
    "- *em*\n-  *text*\n   - Kid",
    9,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["em", "emphasis"]]],
      [null, [["text", "emphasis"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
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
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- *em${space}text*\n  - Kid`,
          5,
          `- *em*\n- ${space}*text*\n  - Kid`,
          9,
          [
            ["", null, 1, null],
            [space, null, 1, null],
            ["Kid", space, 2, null],
          ],
          [
            [null, [["em", "emphasis"]]],
            [
              null,
              [
                [space, ""],
                ["text", "emphasis"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed${space}`, null, 1, null],
            ["Kid", `Zed${space}`, 2, null],
          ],
          [
            [null, [["em", "emphasis"]]],
            [
              null,
              [
                [`Zed${space}`, ""],
                ["text", "emphasis"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- *em${space}text*\n  - Kid`,
          6,
          `- *em*${space}\n- *text*\n  - Kid`,
          11,
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["em", "emphasis"],
                [space, ""],
              ],
            ],
            [null, [["text", "emphasis"]]],
            [null, [["Kid", ""]]],
          ],
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["em", "emphasis"],
                [space, ""],
              ],
            ],
            [null, [["Zedtext", "emphasis"]]],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- ~~del text~~\n  - Kid",
    7,
    "- ~~del~~\n-  ~~text~~\n   - Kid",
    12,
    [
      ["~~del~~", null, 1, null],
      ["~~text~~", null, 1, null],
      ["Kid", "~~text~~", 2, null],
    ],
    [
      [null, [["del", "delete"]]],
      [null, [["text", "delete"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["~~del~~", null, 1, null],
      ["Zed ~~text~~", null, 1, null],
      ["Kid", "Zed ~~text~~", 2, null],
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
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- ~~del${space}text~~\n  - Kid`,
          7,
          `- ~~del~~\n- ${space}~~text~~\n  - Kid`,
          12,
          [
            ["~~del~~", null, 1, null],
            [`${space}~~text~~`, null, 1, null],
            ["Kid", `${space}~~text~~`, 2, null],
          ],
          [
            [null, [["del", "delete"]]],
            [
              null,
              [
                [space, ""],
                ["text", "delete"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["~~del~~", null, 1, null],
            [`Zed${space}~~text~~`, null, 1, null],
            ["Kid", `Zed${space}~~text~~`, 2, null],
          ],
          [
            [null, [["del", "delete"]]],
            [
              null,
              [
                [`Zed${space}`, ""],
                ["text", "delete"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- ~~del${space}text~~\n  - Kid`,
          8,
          `- ~~del~~${space}\n- ~~text~~\n  - Kid`,
          15,
          [
            [`~~del~~${space}`, null, 1, null],
            ["~~text~~", null, 1, null],
            ["Kid", "~~text~~", 2, null],
          ],
          [
            [
              null,
              [
                ["del", "delete"],
                [space, ""],
              ],
            ],
            [null, [["text", "delete"]]],
            [null, [["Kid", ""]]],
          ],
          [
            [`~~del~~${space}`, null, 1, null],
            ["~~Zedtext~~", null, 1, null],
            ["Kid", "~~Zedtext~~", 2, null],
          ],
          [
            [
              null,
              [
                ["del", "delete"],
                [space, ""],
              ],
            ],
            [null, [["Zedtext", "delete"]]],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- [link text](https://example.com)\n  - Kid",
    7,
    "- [link](https://example.com)\n- [ text](https://example.com)\n  - Kid",
    33,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["link", "link https://example.com"]]],
      [null, [[" text", "link https://example.com"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["link", "link https://example.com"]]],
      [null, [["Zed text", "link https://example.com"]]],
      [null, [["Kid", ""]]],
    ],
  ],
  [
    "1. **Bold text**\n   - Kid",
    9,
    "1. **Bold**\n2.  **text**\n    - Kid",
    15,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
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
      [null, [["Kid", ""]]],
    ],
  ],
  [
    "> - **Bold text**\n>   - Kid",
    10,
    "> - **Bold**\n> -  **text**\n>    - Kid",
    17,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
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
      [null, [["Kid", ""]]],
    ],
  ],
  [
    "- [ ] **Bold text**\n  - Kid",
    12,
    "- [ ] **Bold**\n- [ ]  **text**\n  - Kid",
    21,
    [
      ["", null, 1, false],
      [" ", null, 1, false],
      ["Kid", " ", 2, null],
    ],
    [
      [false, [["Bold", "strong"]]],
      [
        false,
        [
          [" ", ""],
          ["text", "strong"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, false],
      ["Zed ", null, 1, false],
      ["Kid", "Zed ", 2, null],
    ],
    [
      [false, [["Bold", "strong"]]],
      [
        false,
        [
          ["Zed ", ""],
          ["text", "strong"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000", "\ufeff"] as const).flatMap(
    (space) =>
      [
        [
          `- **Bold ${space}text**\n  - Kid`,
          8,
          `- **Bold**\n-  ${space}**text**\n   - Kid`,
          13,
          [
            ["", null, 1, null],
            [space, null, 1, null],
            ["Kid", space, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [space, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed ${space}`, null, 1, null],
            ["Kid", `Zed ${space}`, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed ${space}`, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- **Bold${space} text**\n  - Kid`,
          8,
          `- **Bold**\n- ${space} **text**\n  - Kid`,
          13,
          [
            ["", null, 1, null],
            [`${space} `, null, 1, null],
            ["Kid", `${space} `, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`${space} `, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed${space} `, null, 1, null],
            ["Kid", `Zed${space} `, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed${space} `, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- **Bold${space}\n  text**`,
          8,
          `- **Bold**\n- ${space}\n  **text**`,
          13,
          [
            ["", null, 1, null],
            [`${space}\n`, null, 1, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`${space}\n`, ""],
                ["text", "strong"],
              ],
            ],
          ],
          [
            ["", null, 1, null],
            [`Zed${space}\n`, null, 1, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed${space}\n`, ""],
                ["text", "strong"],
              ],
            ],
          ],
        ],
        [
          `- \`code${space}text\`\n  - Kid`,
          7,
          `- \`code\`\n- \`${space}text\`\n  - Kid`,
          11,
          [
            ["code", null, 1, null],
            [`${space}text`, null, 1, null],
            ["Kid", `${space}text`, 2, null],
          ],
          [
            [null, [["code", "inlineCode"]]],
            [null, [[`${space}text`, "inlineCode"]]],
            [null, [["Kid", ""]]],
          ],
          [
            ["code", null, 1, null],
            [`Zed${space}text`, null, 1, null],
            ["Kid", `Zed${space}text`, 2, null],
          ],
          [
            [null, [["code", "inlineCode"]]],
            [
              null,
              [
                ["Zed", ""],
                [`${space}text`, "inlineCode"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- **Bold    text**\n  - Kid",
    8,
    "- **Bold**\n- **text**\n  - Kid",
    15,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zedtext", "strong"]]],
      [null, [["Kid", ""]]],
    ],
  ],
] as const) {
  test(`the newline key before blanks in marked words keeps the item's later lines in the new item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(itemRuns(after)).toEqual(runs);
    const zed = typeZed(after, caret);
    expect(gfmItems(zed)).toEqual(typed);
    expect(itemRuns(zed)).toEqual(typedRuns);
  });
}

// Between plain words the editor's Enter leaves the blanks after the caret at the start of the new
// item's words and its caret before them, so the words typed there go before the blanks. The box
// keeps the blanks after the new marker and ends the caret before them, where they widen the
// marker's padding and so the new item's content column: the item's later lines at or past that
// column move right as far and stay in the new item, as the editor keeps them, before and after
// typing. GFM reads the blanks as padding, where the editor's words start with them. Padding of
// five columns or more is one column to CommonMark, and the rest code, so there the blanks go and
// nothing moves; the words typed there run on into the next word, where the editor keeps the
// blanks. After a task's new box the blanks are the task's words to GFM, as in the editor, and
// move nothing. A line the item reads lazily goes on with the moved words.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Bold text\n  - Kid",
    6,
    "- Bold\n-  text\n   - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
  [
    "1. Bold text\n   - Kid",
    7,
    "1. Bold\n2.  text\n    - Kid",
    11,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
  [
    "- [ ] Bold text\n      - Kid",
    10,
    "- [ ] Bold\n- [ ]  text\n      - Kid",
    17,
    [
      ["Bold", null, 1, false],
      [" text\n- Kid", null, 1, false],
    ],
    [
      ["Bold", null, 1, false],
      ["Zed text\n- Kid", null, 1, false],
    ],
  ],
  [
    "- [ ] Bold    text\n  - Kid",
    10,
    "- [ ] Bold\n- [ ]     text\n  - Kid",
    17,
    [
      ["Bold", null, 1, false],
      ["    text", null, 1, false],
      ["Kid", "    text", 2, null],
    ],
    [
      ["Bold", null, 1, false],
      ["Zed    text", null, 1, false],
      ["Kid", "Zed    text", 2, null],
    ],
  ],
  [
    "- Bold  text\n  - Kid",
    6,
    "- Bold\n-   text\n    - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed  text", null, 1, null],
      ["Kid", "Zed  text", 2, null],
    ],
  ],
  [
    "- Bold    text\n  - Kid",
    6,
    "- Bold\n- text\n  - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zedtext", null, 1, null],
      ["Kid", "Zedtext", 2, null],
    ],
  ],
  [
    "- Bold text\nlazy",
    6,
    "- Bold\n-  text\nlazy",
    9,
    [
      ["Bold", null, 1, null],
      ["text\nlazy", null, 1, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text\nlazy", null, 1, null],
    ],
  ],
  [
    "> - Bold text\n>   - Kid",
    8,
    "> - Bold\n> -  text\n>    - Kid",
    13,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
] as const) {
  test(`the newline key before blanks keeps the item's later lines in the new item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// Where a split of a mark would leave it nothing but blanks on one side, and more than spaces and
// tabs stand after the caret on its line, the newline key is the browser's own, whose line break
// leaves no blank line in the mark: blanks before the caret, after it on its line, and after it
// past the line's end, where the lines after hold nothing but blanks before the mark's words end,
// so the mark would open again around none. `|` marks the caret.
for (const before of [
  "- [\u00a0 |Bold](https://x.y)",
  "- [Bold| \u00a0](https://x.y)",
  "- [Bold|\u00a0\n\u00a0](https://x.y)",
  "- [Bold|\u00a0\n\u00a0\n](https://x.y)",
] as const) {
  test(`the newline key stays the browser's own where a split mark keeps nothing but blanks on one side: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toBeUndefined();
  });
}

// At the end of a line, the browser's line break would leave a blank line in a link that goes on
// past it, and GFM would read the link's brackets as words, so the key splits as the editor's
// Enter does there. Where the link's words after the caret are nothing but spaces, tabs and the
// line break, the editor holds that line break as a space of the link's words: the link closes at
// the caret, and the new item holds the link over one space, opened again right before its
// closing delimiter, which keeps its address and title, with the words that follow the link on
// its line; the caret ends before that space, so the words typed there go in the link. Other
// whitespace is words of the link, as the editor holds them: before the caret the link closes
// after it, and after the line the link opens again before it. Where only spaces and tabs, which
// CommonMark drops at a line's end, stand before the caret in the link's words, the editor's
// caret stands before the link, and the new item takes it whole, but two or more spaces there are
// a hard break, which the item keeps with the link closed after it. A full
// reference link splits as a link does. `|` marks the caret, before the key and after it.
for (const [before, after, runs] of [
  [
    "- [Bold|\n](https://x.y)",
    "- [Bold](https://x.y)\n- [| ](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    "- Alpha\n- [Bold|\n](https://x.y)\n- Charlie",
    "- Alpha\n- [Bold](https://x.y)\n- [| ](https://x.y)\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["Bold", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- [Bold |\n](https://x.y)",
    "- [Bold](https://x.y)\n- [| ](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    '- [Bold|\n  ](https://x.y "T")',
    '- [Bold](https://x.y "T")\n- [| ](https://x.y "T")',
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    "9. [Bold|\n   ](https://x.y)\n   more",
    "9. [Bold](https://x.y)\n10. [| ](https://x.y)\n    more",
    [
      [null, [["Bold", "link https://x.y"]]],
      [
        null,
        [
          [" ", "link https://x.y"],
          ["\nmore", ""],
        ],
      ],
    ],
  ],
  [
    "- [x] [Bold|\n](https://x.y)",
    "- [x] [Bold](https://x.y)\n- [ ] [| ](https://x.y)",
    [
      [true, [["Bold", "link https://x.y"]]],
      [false, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold|\n\u00a0\n](https://x.y)",
    "- [Bold](https://x.y)\n- |\n  [\u00a0\n  ](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["\u00a0\n", "link https://x.y"]]],
    ],
  ],
  [
    "- [\u00a0|\nBold](https://x.y)",
    "- [\u00a0](https://x.y)\n- |\n  [Bold](https://x.y)",
    [
      [null, [["\u00a0", "link https://x.y"]]],
      [null, [["Bold", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold\u00a0|\nmore](https://x.y)",
    "- [Bold\u00a0](https://x.y)\n- |\n  [more](https://x.y)",
    [
      [null, [["Bold\u00a0", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold|\n\u00a0more](https://x.y)",
    "- [Bold](https://x.y)\n- |\n  [\u00a0more](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["\u00a0more", "link https://x.y"]]],
    ],
  ],
  [
    "- [  |\nBold](https://x.y)",
    "- [  \n  ](https://x.y)\n- [|Bold](https://x.y)",
    [
      [null, []],
      [null, [["Bold", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold|\n](https://x.y) tail",
    "- [Bold](https://x.y)\n- [| ](https://x.y) tail",
    [
      [null, [["Bold", "link https://x.y"]]],
      [
        null,
        [
          [" ", "link https://x.y"],
          [" tail", ""],
        ],
      ],
    ],
  ],
  [
    "- [Bold|\n](https://x.y) - y",
    "- [Bold](https://x.y)\n- [| ](https://x.y) - y",
    [
      [null, [["Bold", "link https://x.y"]]],
      [
        null,
        [
          [" ", "link https://x.y"],
          [" - y", ""],
        ],
      ],
    ],
  ],
  [
    "- **x [Bold|\n](https://x.y) y**",
    "- **x [Bold](https://x.y)**\n- **[| ](https://x.y) y**",
    [
      [
        null,
        [
          ["x ", "strong"],
          ["Bold", "link https://x.y+strong"],
        ],
      ],
      [
        null,
        [
          [" ", "link https://x.y+strong"],
          [" y", "strong"],
        ],
      ],
    ],
  ],
  [
    "> - [Bold|\n> ](https://x.y)",
    "> - [Bold](https://x.y)\n> - [| ](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold|\n][r]\n\n[r]: https://x.y",
    "- [Bold][r]\n- [| ][r]\n\n[r]: https://x.y",
    [
      [null, [["Bold", "linkReference"]]],
      [null, [[" ", "linkReference"]]],
    ],
  ],
  [
    "- [\u00a0|\nBold][r]\n\n[r]: https://x.y",
    "- [\u00a0][r]\n- |\n  [Bold][r]\n\n[r]: https://x.y",
    [
      [null, [["\u00a0", "linkReference"]]],
      [null, [["Bold", "linkReference"]]],
    ],
  ],
] as const) {
  test(`the newline key at the end of a line splits a link that goes on past it: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
    expect(itemRuns(after.replace("|", ""))).toEqual(runs);
  });
}

// Every blank at a split inside a link stays inside its brackets, at both edges, ordinary spaces
// and tabs included: the link closes after the blanks before the caret and opens again before the
// blanks after it, and the caret ends after the link's opening bracket, before those blanks. A
// mark inside the link closes before the blanks and opens after them, as it cannot close after a
// blank or open before one; a mark that goes on past the caret's line opens again there. A line
// break that the split takes the place of is the split point, not blanks the link keeps, and so
// are the spaces and tabs CommonMark drops around it. `|` marks the caret, before the key and
// after it.
for (const [before, after, runs] of [
  [
    "- Alpha\n- [Bold\u00a0|\n  \u00a0more](https://x.y)\n- Charlie",
    "- Alpha\n- [Bold\u00a0](https://x.y)\n- |\n  [\u00a0more](https://x.y)\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["Bold\u00a0", "link https://x.y"]]],
      [null, [["\u00a0more", "link https://x.y"]]],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha\n- [Bold\u00a0\n  |\u00a0more](https://x.y)\n- Charlie",
    "- Alpha\n- [Bold\u00a0](https://x.y)\n- [|\u00a0more](https://x.y)\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["Bold\u00a0", "link https://x.y"]]],
      [null, [["\u00a0more", "link https://x.y"]]],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- [Bold|\u00a0more](https://x.y)",
    "- [Bold](https://x.y)\n- [|\u00a0more](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["\u00a0more", "link https://x.y"]]],
    ],
  ],
  [
    "- [Bold\u00a0|more](https://x.y)",
    "- [Bold\u00a0](https://x.y)\n- [|more](https://x.y)",
    [
      [null, [["Bold\u00a0", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- [link |text](https://x.y)",
    "- [link ](https://x.y)\n- [|text](https://x.y)",
    [
      [null, [["link ", "link https://x.y"]]],
      [null, [["text", "link https://x.y"]]],
    ],
  ],
  [
    "- [link| text](https://x.y)",
    "- [link](https://x.y)\n- [| text](https://x.y)",
    [
      [null, [["link", "link https://x.y"]]],
      [null, [[" text", "link https://x.y"]]],
    ],
  ],
  [
    "- [link\t|text](https://x.y)",
    "- [link\t](https://x.y)\n- [|text](https://x.y)",
    [
      [null, [["link\t", "link https://x.y"]]],
      [null, [["text", "link https://x.y"]]],
    ],
  ],
  [
    "- [**Bold\u00a0|more**](https://x.y)",
    "- [**Bold**\u00a0](https://x.y)\n- [**|more**](https://x.y)",
    [
      [
        null,
        [
          ["Bold", "link https://x.y+strong"],
          ["\u00a0", "link https://x.y"],
        ],
      ],
      [null, [["more", "link https://x.y+strong"]]],
    ],
  ],
  [
    "- [**Bold|\u00a0more**](https://x.y)",
    "- [**Bold**](https://x.y)\n- [|\u00a0**more**](https://x.y)",
    [
      [null, [["Bold", "link https://x.y+strong"]]],
      [
        null,
        [
          ["\u00a0", "link https://x.y"],
          ["more", "link https://x.y+strong"],
        ],
      ],
    ],
  ],
  [
    "- [**Bold |more**](https://x.y)",
    "- [**Bold** ](https://x.y)\n- [**|more**](https://x.y)",
    [
      [
        null,
        [
          ["Bold", "link https://x.y+strong"],
          [" ", "link https://x.y"],
        ],
      ],
      [null, [["more", "link https://x.y+strong"]]],
    ],
  ],
  [
    "- [Bold|\u00a0\nmore](https://x.y)",
    "- [Bold](https://x.y)\n- [|\u00a0\nmore](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["\u00a0\nmore", "link https://x.y"]]],
    ],
  ],
  [
    "- [**Bold|\u00a0\nmore**](https://x.y)",
    "- [**Bold**](https://x.y)\n- [|\u00a0\n**more**](https://x.y)",
    [
      [null, [["Bold", "link https://x.y+strong"]]],
      [
        null,
        [
          ["\u00a0\n", "link https://x.y"],
          ["more", "link https://x.y+strong"],
        ],
      ],
    ],
  ],
  [
    "- [Bold \n  |more](https://x.y)",
    "- [Bold](https://x.y)\n- [|more](https://x.y)",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["more", "link https://x.y"]]],
    ],
  ],
  [
    "- [**Bold\u00a0\n  |more**](https://x.y)",
    "- [**Bold**\u00a0](https://x.y)\n- [**|more**](https://x.y)",
    [
      [
        null,
        [
          ["Bold", "link https://x.y+strong"],
          ["\u00a0", "link https://x.y"],
        ],
      ],
      [null, [["more", "link https://x.y+strong"]]],
    ],
  ],
  [
    "- [**Bold\u00a0|\nmore**](https://x.y)",
    "- [**Bold**\u00a0](https://x.y)\n- |\n  [**more**](https://x.y)",
    [
      [
        null,
        [
          ["Bold", "link https://x.y+strong"],
          ["\u00a0", "link https://x.y"],
        ],
      ],
      [null, [["more", "link https://x.y+strong"]]],
    ],
  ],
  [
    "- [**Bold|\n\u00a0more**](https://x.y)",
    "- [**Bold**](https://x.y)\n- |\n  [\u00a0**more**](https://x.y)",
    [
      [null, [["Bold", "link https://x.y+strong"]]],
      [
        null,
        [
          ["\u00a0", "link https://x.y"],
          ["more", "link https://x.y+strong"],
        ],
      ],
    ],
  ],
] as const) {
  test(`the newline key keeps the whitespace at a split inside a link in its brackets: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
    expect(itemRuns(after.replace("|", ""))).toEqual(runs);
  });
}
