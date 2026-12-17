/**
 * The newline key at a link: the split at a line's end of a link that goes on past it, and the
 * blanks at a split inside a link, which stay inside its brackets.
 */

import { expect, test } from "bun:test";

import { type ItemRuns, itemRuns, pressNewline, typeZed } from "./textarea-list-fixture";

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
// blanks after it, and the caret ends after the link's opening bracket, before those blanks. So
// does a link whose words hold nothing but blanks on one side of the caret, as a link's words can,
// unlike those of a mark GFM's flanking rules bind. A mark inside the link closes before the
// blanks and opens after them, as it cannot close after a blank or open before one; a mark that
// goes on past the caret's line opens again there. A line break that the split takes the place of
// is the split point, not blanks the link keeps, and so are the spaces and tabs CommonMark drops
// around it. `|` marks the caret, before the key and after it.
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
  [
    "- [ | a](https://x.y)",
    "- [ ](https://x.y)\n- [| a](https://x.y)",
    [
      [null, [[" ", "link https://x.y"]]],
      [null, [[" a", "link https://x.y"]]],
    ],
  ],
  [
    "- [  |a](https://x.y)",
    "- [  ](https://x.y)\n- [|a](https://x.y)",
    [
      [null, [["  ", "link https://x.y"]]],
      [null, [["a", "link https://x.y"]]],
    ],
  ],
  [
    "- [a|  ](https://x.y)",
    "- [a](https://x.y)\n- [|  ](https://x.y)",
    [
      [null, [["a", "link https://x.y"]]],
      [null, [["  ", "link https://x.y"]]],
    ],
  ],
  [
    "- [a | ](https://x.y)",
    "- [a ](https://x.y)\n- [| ](https://x.y)",
    [
      [null, [["a ", "link https://x.y"]]],
      [null, [[" ", "link https://x.y"]]],
    ],
  ],
  [
    "- [\u00a0|\u00a0a](https://x.y) z",
    "- [\u00a0](https://x.y)\n- [|\u00a0a](https://x.y) z",
    [
      [null, [["\u00a0", "link https://x.y"]]],
      [
        null,
        [
          ["\u00a0a", "link https://x.y"],
          [" z", ""],
        ],
      ],
    ],
  ],
  [
    "- [\u00a0\u00a0|a](https://x.y) z",
    "- [\u00a0\u00a0](https://x.y)\n- [|a](https://x.y) z",
    [
      [null, [["\u00a0\u00a0", "link https://x.y"]]],
      [
        null,
        [
          ["a", "link https://x.y"],
          [" z", ""],
        ],
      ],
    ],
  ],
  [
    "- **a** [ |b](https://x.y)",
    "- **a** [ ](https://x.y)\n- [|b](https://x.y)",
    [
      [
        null,
        [
          ["a", "strong"],
          [" ", ""],
          [" ", "link https://x.y"],
        ],
      ],
      [null, [["b", "link https://x.y"]]],
    ],
  ],
  [
    "- [a| ][r]\n\n[r]: https://x.y",
    "- [a][r]\n- [| ][r]\n\n[r]: https://x.y",
    [
      [null, [["a", "linkReference"]]],
      [null, [[" ", "linkReference"]]],
    ],
  ],
  [
    "- [a|\u00a0\n  ](https://x.y)",
    "- [a](https://x.y)\n- [|\u00a0\n  ](https://x.y)",
    [
      [null, [["a", "link https://x.y"]]],
      [null, [["\u00a0\n", "link https://x.y"]]],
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

// At the end of a link's words before a hard break of spaces that the link holds, the editor's new
// item opens with the break: where words follow the link, the key writes the break as a backslash,
// which a marker line can hold, the link open again around it, and the caret before it; where
// nothing follows the link, the break alone is no words to GFM, which Markdown cannot write, so
// the new item starts after the link and holds nothing. `|` marks the caret, before the key and
// after it.
for (const [before, after, runs, typed] of [
  [
    "- [a|  \n  ](u) b",
    "- [a](u)\n- [|\\\n  ](u) b",
    [
      [null, [["a", "link u"]]],
      [null, [[" b", ""]]],
    ],
    [
      [null, [["a", "link u"]]],
      [
        null,
        [
          ["Zed", "link u"],
          [" b", ""],
        ],
      ],
    ],
  ],
  [
    "- [a | \n  ](u) b",
    "- [a](u)\n- [|\\\n  ](u) b",
    [
      [null, [["a", "link u"]]],
      [null, [[" b", ""]]],
    ],
    [
      [null, [["a", "link u"]]],
      [
        null,
        [
          ["Zed", "link u"],
          [" b", ""],
        ],
      ],
    ],
  ],
  [
    "- [a b|  \n  ](u) c",
    "- [a b](u)\n- [|\\\n  ](u) c",
    [
      [null, [["a b", "link u"]]],
      [null, [[" c", ""]]],
    ],
    [
      [null, [["a b", "link u"]]],
      [
        null,
        [
          ["Zed", "link u"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- [a|  \n  ](u)",
    "- [a](u)\n- |",
    [
      [null, [["a", "link u"]]],
      [null, []],
    ],
    [
      [null, [["a", "link u"]]],
      [null, [["Zed", ""]]],
    ],
  ],
] as const) {
  test(`the newline key at the end of a link's words before a hard break it holds: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(itemRuns(text)).toEqual(runs);
    expect(itemRuns(typeZed(text, caret))).toEqual(typed);
  });
}

// A hard break right after a link whose words end with a hard break is a run of its own, as the
// link's closing delimiter stands between the two: at the end of its line, or at the start of the
// next, the key splits after it alone, as after any break that ends a line before more words, and
// the split item keeps both breaks.
for (const [before, after] of [
  ["- [a  \n  ](u)  |\n  b", "- [a  \n  ](u)  \n  []()\n- |b"],
  ["- [a  \n  ](u)  \n|  b", "- [a  \n  ](u)  \n  []()\n- |b"],
  ["- [a\\\n  ](u)  |\n  b", "- [a\\\n  ](u)  \n  []()\n- |b"],
  ["1. **[a b  \n   ](u)**  |\n   b", "1. **[a b  \n   ](u)**  \n   []()\n2. |b"],
] as const) {
  test(`the newline key after a hard break that follows a link ending with one: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    const words = itemRuns(before.replace("|", ""))[0][1];
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(itemRuns(text)).toEqual([
      [null, words.slice(0, -1)],
      [null, [["b", ""]]],
    ]);
    expect(itemRuns(typeZed(text, caret))).toEqual([
      [null, words.slice(0, -1)],
      [null, [["Zedb", ""]]],
    ]);
  });
}

// Brackets right before a link that holds a hard break of spaces are words, a task's box among
// them, as GFM reads no task's box without a blank after it: micromark first tries them as a
// reference link's label, and ends the break past the next line's indent. At the end of the
// break's line the caret stands after the break, as after any other words, so the key splits
// after the link, as the editor does, and the new item opens with the words that follow the link,
// in a quote and under a number too; a later item stays as it was. GFM reads the split item's
// words before the link (`words`) and the link's (`link`), and the new item's (`rest`), with `Zed`
// before them once typed. `|` marks the caret, before the key and after it.
for (const [before, after, words, link, rest, later] of [
  ["- x[a  |\n  ](u) b", "- x[a  \n  ](u)\n- | b", "x", "a", "b", []],
  ["- [x][a  |\n  ](u) b", "- [x][a  \n  ](u)\n- | b", "[x]", "a", "b", []],
  ["- [ ][a  |\n  ](u) b\n- z", "- [ ][a  \n  ](u)\n- | b\n- z", "[ ]", "a", "b", ["z"]],
  ["- [y][a  |\n  ](u) b", "- [y][a  \n  ](u)\n- | b", "[y]", "a", "b", []],
  ["1. [x][a  |\n   ](u) b", "1. [x][a  \n   ](u)\n2. | b", "[x]", "a", "b", []],
  ["- [x][a b  |\n  ](u) c", "- [x][a b  \n  ](u)\n- | c", "[x]", "a b", "c", []],
  [
    "> - [x][a  |\n>   ](u) b\n> - z",
    "> - [x][a  \n>   ](u)\n> - | b\n> - z",
    "[x]",
    "a",
    "b",
    ["z"],
  ],
] as const) {
  test(`the newline key at the end of a hard break's line in a link after brackets splits after the link: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    const split: ItemRuns[number] = [
      null,
      [
        [words, ""],
        [link, "link u"],
      ],
    ];
    const kept = later.map((each): ItemRuns[number] => [null, [[each, ""]]]);
    const added: ItemRuns[number] = [null, [[rest, ""]]];
    const typed: ItemRuns[number] = [null, [[`Zed ${rest}`, ""]]];
    expect(itemRuns(text)).toEqual([split, added, ...kept]);
    expect(itemRuns(typeZed(text, caret))).toEqual([split, typed, ...kept]);
  });
}
