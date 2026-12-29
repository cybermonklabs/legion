export interface DispatchCodeRangeRow {
  name: string;
  body: string;
  code: readonly string[];
}

export const DISPATCH_CODE_RANGES: readonly DispatchCodeRangeRow[] = [
  {
    name: "an open tag holding a backtick in an attribute value",
    body: "x <a title='`'> `y` z",
    code: ["`y`"],
  },
  {
    name: "an open tag of several attributes, spaced around its `=`",
    body: "x <a b c = '`' /> `y` z",
    code: ["`y`"],
  },
  { name: "an open tag crossing a line", body: 'x <a\ntitle="`"> `y` z', code: ["`y`"] },
  { name: "a comment", body: "x <!-- ` --> `y` z", code: ["`y`"] },
  { name: "a comment closing at its first `-->`", body: "x <!-- `-->` `a*` w", code: ["` `"] },
  { name: "a processing instruction", body: "x <? ` ?> `y` z", code: ["`y`"] },
  { name: "a declaration", body: "x <!DOCTYPE `> `y` z", code: ["`y`"] },
  { name: "a declaration at a lowercase letter", body: "x <!doctype `> `y` z", code: ["`y`"] },
  { name: "a CDATA section", body: "x <![CDATA[ ` ]]> `y` z", code: ["`y`"] },
  { name: "a URI autolink", body: "x <http://a.example/`> `y` z", code: ["`y`"] },
  { name: "an email autolink", body: "x <a`b@example.com> `y` z", code: ["`y`"] },
  {
    name: "a code span opening before the `<` and holding it",
    body: "x `<!--` y <!-- ` --> `z`",
    code: ["`<!--`", "`z`"],
  },
  {
    name: "an open tag crossing a quoted line, past its marker",
    body: "> x <a\n> title='`'> `y` z",
    code: ["`y`"],
  },
  {
    name: "a declaration crossing a quoted line, past its marker",
    body: "> x <!A\n> `b` > `y` z",
    code: ["`y`"],
  },
  { name: "a closing tag crossing a line", body: "x </a\n    > `y` z", code: ["`y`"] },
  { name: "no closing tag: a backtick after its space", body: "x </a `y` z>", code: ["`y`"] },
  { name: "the comment `<!-->`", body: "x <!--> `y` -->", code: ["`y`"] },
  { name: "the comment `<!--->`", body: "x <!---> `y` -->", code: ["`y`"] },
  {
    name: "no open tag: a backtick in an unquoted value",
    body: "x <a b=`> `y` z",
    code: ["`> `"],
  },
  {
    name: "no email autolink: a label ending in `-`",
    body: "x <a`b@c-.d> `y` z",
    code: ["`b@c-.d> `"],
  },
  { name: "an escaped `<`", body: "x \\<!-- ` --> `y` z", code: ["` --> `"] },
  {
    name: "a comment no `-->` closes inside its paragraph",
    body: "x <!-- `y`\n\n-->",
    code: ["`y`"],
  },
  {
    name: "a fenced block on the line behind one byte order mark",
    body: "\uFEFF```\nhttps://x\n```",
    code: ["```\nhttps://x\n```"],
  },
  {
    name: "an indented block on the line behind one byte order mark",
    body: "\uFEFF    indented `y`\n\nlast `z`",
    code: ["    indented `y`\n", "`z`"],
  },
  {
    name: "a fenced block in a quote opened on the line behind one byte order mark",
    body: "\uFEFF> ```\n> dispatch://CORE-1\n> ```\n\n`span`",
    code: ["> ```\n> dispatch://CORE-1\n> ```\n", "`span`"],
  },
  {
    name: "a fence on the line behind two byte order marks",
    body: "\uFEFF\uFEFF```\nhttps://x\n```",
    code: ["```"],
  },
  {
    name: "an indented block after a list marker and a tab",
    body: "-\t  `y`\n\n`z`",
    code: ["-\t  `y`\n", "`z`"],
  },
  {
    name: "an indented block whose tab crosses a list item's content column",
    body: "- x\n\n\t  `y`\n\n`z`",
    code: ["\t  `y`\n", "`z`"],
  },
  {
    name: "an indented block after an empty list item and a blank line",
    body: "-\n\n    `y`\n\n`z`",
    code: ["    `y`\n", "`z`"],
  },
  {
    name: "a line that continues a paragraph past an empty list marker in a quote",
    body: "x\n> -\n    a `y` b",
    code: ["`y`"],
  },
  {
    name: "a fence after a list marker numbered 2 that interrupts no paragraph",
    body: "x\n- 2. ~~~\n     `y`",
    code: ["`y`"],
  },
  {
    name: "a line that continues a paragraph under an open front matter",
    body: "---\n> x\n    a `y` b",
    code: ["`y`"],
  },
  {
    name: "a fence line inside a front matter",
    body: "---\n~~~\n---\na `y` b",
    code: ["`y`"],
  },
  {
    name: "a fenced block after a footnote marker and two tabs",
    body: "[^a]:\t\t~~~\n    x\n    ~~~\n`z`",
    code: ["[^a]:\t\t~~~\n    x\n    ~~~\n", "`z`"],
  },
  {
    name: "a fenced block in a list item in a footnote",
    body: "[^a]: - ~~~\n      x\n      ~~~\n`z`",
    code: ["[^a]: - ~~~\n      x\n      ~~~\n", "`z`"],
  },
  {
    name: "an indented block after a typed block's opener",
    body: ":::note{#n}\n    `y`\n:::\n`z`",
    code: ["    `y`\n", "`z`"],
  },
  {
    name: "a fenced block that the closing colons of its typed block end",
    body: ":::note{#n}\n~~~\nx\n:::\n`z`",
    code: ["~~~\nx\n", "`z`"],
  },
  {
    name: "an indented line after a `:::` line whose attributes open no block",
    body: ":::note{a=b}\n    x `y`",
    code: ["`y`"],
  },
  {
    name: "a fence that closing colons do not end after a `:::` line that opens no block",
    body: ":::note{a=b}\n~~~\nx\n:::\n`z`",
    code: ["~~~\nx\n:::\n`z`"],
  },
  {
    name: "a quote with a fence under an open front matter",
    body: "---\n> ~~~\n`y`",
    code: ["`y`"],
  },
  {
    name: "a tab after a list marker past a label that is not ASCII",
    body: "[^éxy]:-\t `y`",
    code: ["`y`"],
  },
  {
    name: "an indented block past a label that is not ASCII",
    body: "[^é]: -\t  `y`",
    code: ["[^é]: -\t  `y`"],
  },
  {
    name: "a footnote label that holds only white space",
    body: "[^ \r]: - \n\n      `y`",
    code: ["      `y`"],
  },
  {
    name: "a code span in each of two cells of a table",
    body: "| h | i |\n|---|---|\n| `y` | x `z` |\n",
    code: ["`y`", "`z`"],
  },
  {
    name: "a code span after a backtick run that nothing closes",
    body: "`` x `y` z",
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with a named blockId, which opens no block",
    body: ':::note{blockId="q"}\n    `y`',
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with a name written twice with no space between, which opens no block",
    body: ':::note{a="1"a="2"}\n    `y`',
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with a name written twice, which opens no block",
    body: ':::note{a="1" a="1"}\n    `y`',
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with an empty id mark, which opens no block",
    body: ":::note{#}\n    `y`",
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with two id marks, which opens no block",
    body: ":::note{#q#q}\n    `y`",
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with an empty named id, which opens no block",
    body: ':::note{id=""}\n    `y`',
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with a value that nothing closes, which opens no block",
    body: ':::note{id="a}\n    `y`',
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with an empty class mark, which opens no block",
    body: ":::note{.}\n    `y`",
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with two classes in one word, which opens no block",
    body: ":::note{.x.x}\n    `y`",
    code: ["`y`"],
  },
  {
    name: "an indented line after an opener with one class",
    body: ":::note{.x}\n    `y`",
    code: ["    `y`"],
  },
  {
    name: "an indented line after an opener with a name written alone",
    body: ":::note{a}\n    `y`",
    code: ["    `y`"],
  },
  {
    name: "an indented line after an opener with a named id",
    body: ':::note{id="a"}\n    `y`',
    code: ["    `y`"],
  },
];
