/**
 * How the newline key writes a code span that the new item's words open with: the fence it
 * shortens so that the span opens no fenced code, and the span it writes on the new item's line
 * as GFM reads its code.
 */

import { test } from "bun:test";

import { expectSplitWords } from "./textarea-list-fixture";

// Where the words the newline key puts first in the new item open with a code span whose fence of
// three or more backticks would open fenced code there, as where the span closes on a later line,
// both of its delimiters take a fence of one backtick, or of two where its code holds a single
// one, so GFM reads the editor's code span, which the caret ends before: a span after the caret, a
// span the caret's place at the end of the line moves before, the split one, which opens again
// there, in a numbered item, in a quote and with words and lines after it. Where its code holds
// runs of both one and two backticks, the span keeps its fence and goes on the new item's first
// line as GFM reads its code, each line ending in it written as one space and each column of a
// later line past its containers', the quotes and the item's content column, kept as the code it
// is, from a caret before the span; a line after the span still moves with a wider number. A line
// after the marker line, four or more columns past the item's content column, that opens with such
// a span, which closes on a later line, goes at the new item's content column with the span
// written so too, with words after it, in a quote and after a hard break the key takes out. A line
// after the marker line that opens with such a span and closes it there goes on with the paragraph
// and opens no fence, and one that opens with three backticks and nothing after them on that line
// is fenced code already, which the new item takes as it is. Where the caret stands before blanks
// that the new item keeps as its marker's padding, words typed there take that padding's width off
// its content column, which a later line of a code span of its words would then keep as code: such
// a span goes on the new item's line as GFM reads its code, its fence kept, each line ending in it
// written as one space and each column of a later line past its containers' kept, so GFM reads the
// editor's code after the key and after the words typed, in a bullet, a numbered item and a quote,
// for a span that opens the words or comes later on the line, and with code columns on a later
// line. GFM reads the editor's items and words after the key (`runs`) and after `Zed` typed at the
// caret (`typed`), and the two items the key leaves, their words joined with the whitespace
// CommonMark drops between them, hold the words GFM read in the item before the key, their code
// spans its code, no more and no less, a code span's line endings read as the spaces they are
// (`expectSplitWords`). `|` marks the caret, before the key and after it.
for (const [before, after, runs, typed] of [
  [
    "- a|```js\n  x```",
    "- a\n- |`js\n  x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a ```js|\n  x```",
    "- a \n- |`js\n  x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a ```j|s\n  x```",
    "- a ```j```\n- |`s\n  x`",
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [null, [["s\nx", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["s\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|```js\n  `b` x```",
    "- a\n- |``js\n  `b` x``",
    [
      [null, [["a", ""]]],
      [null, [["js\n`b` x", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\n`b` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "1. a|```js\n   x```",
    "1. a\n2. |`js\n   x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "> - a|```js\n>   x```",
    "> - a\n> - |`js\n>   x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|```js\n  x``` more\n  y",
    "- a\n- |`js\n  x` more\n  y",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["js\nx", "inlineCode"],
          [" more\ny", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
          [" more\ny", ""],
        ],
      ],
    ],
  ],
  [
    "- a|```js\n  `b` ``c`` x```",
    "- a\n- |```js `b` ``c`` x```",
    [
      [null, [["a", ""]]],
      [null, [["js `b` ``c`` x", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js `b` ``c`` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a ```j|s\n  `b` ``c`` x```",
    "- a ```j```\n- |```s `b` ``c`` x```",
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [null, [["s `b` ``c`` x", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["s `b` ``c`` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "9. a|```js\n   `b` ``c`` x```\n   y",
    "9. a\n10. |```js `b` ``c`` x```\n    y",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["js `b` ``c`` x", "inlineCode"],
          ["\ny", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js `b` ``c`` x", "inlineCode"],
          ["\ny", ""],
        ],
      ],
    ],
  ],
  [
    "> - a|```js\n>   `b` ``c`` x```",
    "> - a\n> - |```js `b` ``c`` x```",
    [
      [null, [["a", ""]]],
      [null, [["js `b` ``c`` x", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js `b` ``c`` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|\n  ```js x```\n  more",
    "- a\n- |\n  ```js x```\n  more",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["js x", "inlineCode"],
          ["\nmore", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["js x", "inlineCode"],
          ["\nmore", ""],
        ],
      ],
    ],
  ],
  [
    "- a|\n  ```js\n  x```",
    "- a\n- |\n  ```js\n  x```",
    [
      [null, [["a", ""]]],
      [null, []],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    "- Alpha| ```js\n  Bravo```\n- Charlie",
    "- Alpha\n- | ```js Bravo```\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "1. Alpha| ```js\n   Bravo```\n2. Charlie",
    "1. Alpha\n2. | ```js Bravo```\n2. Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "> - Alpha| ```js\n>   Bravo```\n> - Charlie",
    "> - Alpha\n> - | ```js Bravo```\n> - Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha| `js\n  Bravo`\n- Charlie",
    "- Alpha\n- | `js Bravo`\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha| x `js\n  Bravo`\n- Charlie",
    "- Alpha\n- | x `js Bravo`\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["x ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed x ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha| `js\n     Bravo`\n- Charlie",
    "- Alpha\n- | `js    Bravo`\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js    Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js    Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- x |```\n  a`b``c ```",
    "- x \n- |``` a`b``c ```",
    [
      [null, [["x", ""]]],
      [null, [["a`b``c", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a`b``c", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x |```\r\n  a`b``c ```",
    "- x \n- |``` a`b``c ```",
    [
      [null, [["x", ""]]],
      [null, [["a`b``c", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a`b``c", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x |```a\n      bc ` `` d```",
    "- x \n- |```a     bc ` `` d```",
    [
      [null, [["x", ""]]],
      [null, [["a     bc ` `` d", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a     bc ` `` d", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x |``` a\n  `b``c\n      ```",
    "- x \n- |``` a `b``c     ```",
    [
      [null, [["x", ""]]],
      [null, [["a `b``c    ", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a `b``c    ", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|\n      ```x\n      y```",
    "- a\n- |\n  `x\n      y`",
    [
      [null, [["a", ""]]],
      [null, [["x\n    y", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["x\n    y", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|\n      ```x\n      y``` z",
    "- a\n- |\n  `x\n      y` z",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["x\n    y", "inlineCode"],
          [" z", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["x\n    y", "inlineCode"],
          [" z", ""],
        ],
      ],
    ],
  ],
  [
    "> - a|\n>       ```x\n>       y```",
    "> - a\n> - |\n>   `x\n>       y`",
    [
      [null, [["a", ""]]],
      [null, [["x\n    y", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["x\n    y", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a\\|\n      ```x\n      y```",
    "- a\\\n  []()\n- |`x\n      y`",
    [
      [null, [["a", ""]]],
      [null, [["x\n    y", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["x\n    y", "inlineCode"],
        ],
      ],
    ],
  ],
] as const) {
  test(`the newline key leaves no block syntax in the words it splits: ${JSON.stringify(before)}`, () => {
    expectSplitWords(before, after, runs, typed);
  });
}
