/**
 * How the newline key splits inside a code span that goes on past its line: on a later line of
 * the span, and at the start of one, where its closing delimiter would otherwise open fenced code.
 */

import { test } from "bun:test";

import { expectSplitWords } from "./textarea-list-fixture";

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
