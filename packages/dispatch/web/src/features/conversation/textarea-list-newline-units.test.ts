/**
 * The newline key inside what the box keeps whole: a picture, an inline HTML tag, an escape, a
 * character reference, an autolink, a bare web address, a reference link and a code span; and an
 * unknown name after `&`, which is words.
 */

import { expect, test } from "bun:test";

import { itemRuns, pressNewline, typeZed } from "./textarea-list-fixture";

// The editor has no place inside a picture, an inline HTML tag, an escape or a character
// reference, which it holds as the one character it stands for, and splits an autolink, a bare
// web address, or a collapsed or shortcut reference link, whose words are its label, into links
// it writes anew; the box keeps each of them whole, as one unit, and does not split a code span
// where a backtick or a space at the edge of a part would change its code, nor one the marker
// line ends inside, where the editor keeps the line break in the code. A caret inside any of them
// stands at its nearer edge, before it where both are as near, as in an escape, and before a unit
// that goes on past the marker line; the key splits there as the editor's Enter does at that
// edge. After an autolink, a bare web address, or a collapsed or shortcut reference link at the
// start of the new item's words the words typed there stay outside the link, where the editor's
// join it: typed into a reference's words they would change its label. The editor keeps no mark
// on a picture, so its typing before a picture inside marks takes none; the box's typing there,
// after the marks opened again, takes them, since words typed before the delimiters would leave
// GFM no mark around the picture and the words after it.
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
