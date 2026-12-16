/**
 * How the newline key splits inside a code span that goes on past its line: on a later line of
 * the span, and at the start of one, where its closing delimiter would otherwise open fenced code.
 */

import { expect, test } from "bun:test";

import { expectSplitWords, itemRuns, pressedNewline } from "./textarea-list-fixture";

// Where the code of a code span that goes on past its line holds runs of both one and two
// backticks, a split on any of its lines keeps its fence and puts the span on the new item's first
// line as GFM reads its code, each line ending in it written as one space and each column of a
// later line past its containers', the quotes and the item's content column, kept as the code it
// is. Where a split at the start of a later line of a code span would leave its closing delimiter
// of three or more backticks first on that line less than four columns past the item's content
// column, or on a line that lacks one of the item's quotes, which would open fenced code, the code
// before the caret ends with the space GFM reads the line break as, then the columns of that line
// past its containers' before the caret, right before that delimiter on the line before, as the
// editor's code ends with the line break it holds and those columns, in a quote, inside a mark and
// on a lazy line. Four or more columns past it, the delimiter opens no fenced code, and it goes
// where the caret stands, after those columns. GFM reads the editor's items and words after the key
// (`runs`) and after `Zed` typed at the caret (`typed`), and the two items the key leaves, their
// words joined with the whitespace CommonMark drops between them, hold the words GFM read in the
// item before the key, their code spans its code, no more and no less, a code span's line endings
// read as the spaces they are (`expectSplitWords`). `|` marks the caret, before the key and after
// it.
for (const [before, after, runs, typed] of [
  [
    "- x ```a\n  bc|de\n  ` `` f```",
    "- x ```a\n  bc```\n- |```de ` `` f```",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [null, [["de ` `` f", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["de ` `` f", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "> - x ```a\n>   bc|de\n>   ` `` f```",
    "> - x ```a\n>   bc```\n> - |```de ` `` f```",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [null, [["de ` `` f", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["de ` `` f", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x ```a\n  |bc\n  d```\n- Bravo",
    "- x ```a ```\n- |`bc\n  d`\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc\nd", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc\nd", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- x ``` a\n  |bc ```\n- Bravo",
    "- x ``` a  ```\n- |``` bc ```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Alpha\n  more ```a\n  |bc```\n- Bravo",
    "- Alpha\n  more ```a ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["Alpha\nmore ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["Alpha\nmore ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "> - x ```a\n>   |bc\n>   d```",
    "> - x ```a ```\n> - |`bc\n>   d`",
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc\nd", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc\nd", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x ```a\n      |bc```\n- Bravo",
    "- x ```a\n      ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- x ```a\n    |bc```\n- Bravo",
    "- x ```a   ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a   ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a   ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "> - x ```a\n>       |bc```\n> - Bravo",
    "> - x ```a\n>       ```\n> - |```bc```\n> - Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- **x ```a\n    |bc```**\n- Bravo",
    "- **x ```a   ```**\n- **|```bc```**\n- Bravo",
    [
      [
        null,
        [
          ["x ", "strong"],
          ["a   ", "inlineCode+strong"],
        ],
      ],
      [null, [["bc", "inlineCode+strong"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", "strong"],
          ["a   ", "inlineCode+strong"],
        ],
      ],
      [
        null,
        [
          ["Zed", "strong"],
          ["bc", "inlineCode+strong"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- x ```a\n |bc```\n- Bravo",
    "- x ```a  ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a  ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a  ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
] as const) {
  test(`the newline key leaves no block syntax in the words it splits: ${JSON.stringify(before)}`, () => {
    expectSplitWords(before, after, runs, typed);
  });
}

// A code span whose code is a line ending alone stands on two lines. In a quote the second line's
// `>` and indent are the quote's and the item's, no code, so a split right before the span writes
// the code GFM reads, one space, on the new item's line, as it does outside a quote, and GFM reads
// that space as the new item's code before ` b` and the lazy line that goes on with it.
for (const [text, caret, written, words] of [
  ["> - a ``\n>   `` b", 5, { caret: 10, text: "> - a\n> -  `` `` b" }, " b"],
  ["> - a `\n>   ` b", 5, { caret: 10, text: "> - a\n> -  ` ` b" }, " b"],
  ["> 1. a ``\n>    `` b", 6, { caret: 12, text: "> 1. a\n> 2.  `` `` b" }, " b"],
  [
    "> - P\n>   - a ``\n>     `` b",
    13,
    { caret: 20, text: "> - P\n>   - a\n>   -  `` `` b" },
    " b",
  ],
  ["> - a ``\n>   `` b\n> - c", 5, { caret: 10, text: "> - a\n> -  `` `` b\n> - c" }, " b"],
  [
    "> - P\n>   - a ``\n>     `` b\n> - Q",
    13,
    { caret: 20, text: "> - P\n>   - a\n>   -  `` `` b\n> - Q" },
    " b",
  ],
  ["> - a ``\n>   `` b\nlazy", 5, { caret: 10, text: "> - a\n> -  `` `` b\nlazy" }, " b\nlazy"],
  [
    "> > - a ``\n> >   `` b\n> > - Q",
    7,
    { caret: 14, text: "> > - a\n> > -  `` `` b\n> > - Q" },
    " b",
  ],
  [
    "- P\n  > - a ``\n  >   `` b\n  > - Q",
    11,
    { caret: 18, text: "- P\n  > - a\n  > -  `` `` b\n  > - Q" },
    " b",
  ],
] as const) {
  test(`the newline key splits right before a quoted code span of a line ending alone: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
    expect(itemRuns(written.text)).toContainEqual([
      null,
      [
        [" ", "inlineCode"],
        [words, ""],
      ],
    ]);
  });
}
