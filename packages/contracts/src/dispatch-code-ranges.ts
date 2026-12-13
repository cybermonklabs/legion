/** One row of `DISPATCH_CODE_RANGES`: what the row shows, a markdown body, and the characters of
 *  each code range the two deciders read in it, in order. */
export interface DispatchCodeRangeRow {
  name: string;
  body: string;
  code: readonly string[];
}

/**
 * Bodies whose inline raw HTML or autolinks decide where a code span opens, and bodies that start
 * with a byte order mark, with the code each one holds: what pmdoc's display read
 * (`pmdoc.ReadForDisplay`) and the browser editor's parse draw as code there. The two deciders of
 * where code begins and ends, `codeRanges` in `packages/envoy/internal/dispatch/text/code.go` and
 * in `packages/dispatch/web/src/features/refs/code-ranges.ts`, are held to every row, the Go one
 * through its JSON copy, `packages/envoy/internal/dispatch/text/testdata/dispatch-code-ranges.json`,
 * as they are to `CODE_CONTEXT` (`dispatch-text-references-code.ts`), whose rows hold references.
 *
 * Inline raw HTML and an autolink hide what they hold, as CommonMark reads them: a `<` outside a
 * code span that opens one is read to its end, and no backtick inside it opens a span, while a
 * span that opens before the `<` holds it; no row of the first group holds a closing tag, whose
 * grammar admits no backtick. A `<` opens a construct only where one ends, and a construct ends
 * where its own closer does: a closing tag, which holds no backtick, ends at its `>`; `<!-->` and
 * `<!--->` are whole comments; and a `<` whose construct breaks off - at a backtick a tag or an
 * email address cannot hold, behind a backslash, or at the end of the paragraph - is text, and the
 * backticks after it open spans as they would with no `<` there.
 *
 * A body that starts with U+FEFF, a byte order mark, is read past it, as the browser's reader
 * drops the one mark a text starts with: a fence, an indented line or a quote's marker on the line
 * behind it opens the block it opens at a body's start, and each range is the body's own
 * characters, the mark not among them. A second mark is text, so the line behind two marks is a
 * paragraph's, and a fence line under it opens a block that nothing closes.
 */
export const DISPATCH_CODE_RANGES: readonly DispatchCodeRangeRow[] = [
  // Inline raw HTML and autolinks that hide a backtick.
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
  // A `<` that opens a construct only where one ends.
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
  // A byte order mark the body starts with.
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
];
