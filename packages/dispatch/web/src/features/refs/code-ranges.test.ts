import { expect, test } from "bun:test";

import { codeRanges } from "./code-ranges";

/** The code a text writes, each range's characters in order, as the server's `codeTexts`
 *  reads it. */
function codeOf(text: string): string[] {
  return codeRanges(text).map((range) => text.slice(range.start, range.end));
}

// Inline raw HTML and an autolink hide what they hold, as CommonMark reads them: a `<` outside a
// code span that opens one is read to its end, and no backtick inside it opens a span, while a
// span that opens before the `<` holds it. Each row's code is what the server's display read
// (`pmdoc.ReadForDisplay`) and this editor's parse draw as code there, and the server's reader is
// held to the same rows (`TestCodeRangesHideWhatInlineHTMLHolds`). No row holds a closing tag,
// whose grammar admits no backtick: the rows below read one.
test.each([
  ["an open tag holding a backtick in an attribute value", "x <a title='`'> `y` z", ["`y`"]],
  ["an open tag of several attributes, spaced around its `=`", "x <a b c = '`' /> `y` z", ["`y`"]],
  ["an open tag crossing a line", 'x <a\ntitle="`"> `y` z', ["`y`"]],
  ["a comment", "x <!-- ` --> `y` z", ["`y`"]],
  ["a comment closing at its first `-->`", "x <!-- `-->` `a*` w", ["` `"]],
  ["a processing instruction", "x <? ` ?> `y` z", ["`y`"]],
  ["a declaration", "x <!DOCTYPE `> `y` z", ["`y`"]],
  ["a declaration at a lowercase letter", "x <!doctype `> `y` z", ["`y`"]],
  ["a CDATA section", "x <![CDATA[ ` ]]> `y` z", ["`y`"]],
  ["a URI autolink", "x <http://a.example/`> `y` z", ["`y`"]],
  ["an email autolink", "x <a`b@example.com> `y` z", ["`y`"]],
  [
    "a code span opening before the `<` and holding it",
    "x `<!--` y <!-- ` --> `z`",
    ["`<!--`", "`z`"],
  ],
  ["an open tag crossing a quoted line, past its marker", "> x <a\n> title='`'> `y` z", ["`y`"]],
  ["a declaration crossing a quoted line, past its marker", "> x <!A\n> `b` > `y` z", ["`y`"]],
] as const)("%s", (_name, text, code) => {
  expect(codeOf(text)).toEqual([...code]);
});

// A `<` opens a construct only where one ends, and a construct ends where its own closer does: a
// closing tag, which holds no backtick, ends at its `>`; `<!-->` and `<!--->` are whole comments;
// and a `<` whose construct breaks off - at a backtick a tag or an email address cannot hold,
// behind a backslash, or at the end of the paragraph - is text, and the backticks after it open
// spans as they would with no `<` there. The server's reader is held to the same rows
// (`TestCodeRangesReadInlineHTMLOnlyWhereItEnds`).
test.each([
  ["a closing tag crossing a line", "x </a\n    > `y` z", ["`y`"]],
  ["no closing tag: a backtick after its space", "x </a `y` z>", ["`y`"]],
  ["the comment `<!-->`", "x <!--> `y` -->", ["`y`"]],
  ["the comment `<!--->`", "x <!---> `y` -->", ["`y`"]],
  ["no open tag: a backtick in an unquoted value", "x <a b=`> `y` z", ["`> `"]],
  ["no email autolink: a label ending in `-`", "x <a`b@c-.d> `y` z", ["`b@c-.d> `"]],
  ["an escaped `<`", "x \\<!-- ` --> `y` z", ["` --> `"]],
  ["a comment no `-->` closes inside its paragraph", "x <!-- `y`\n\n-->", ["`y`"]],
] as const)("%s", (_name, text, code) => {
  expect(codeOf(text)).toEqual([...code]);
});

// A text near the 1 MiB request cap of openers that close nowhere inside their paragraph, each
// kind's closer standing past a blank line, is read in one pass: a search for a closer answers
// every later opener its answer covers, a declaration's passing every quote marker it skips. The
// bound is generous for a loaded machine; a reader that searched again from every opener takes
// minutes on these texts.
test.each([
  ["comments", "<!-- ", "\n\n-->"],
  ["processing instructions", "<? ", "\n\n?>"],
  ["CDATA sections", "<![CDATA[ ", "\n\n]]>"],
  ["declarations", "<!a ", "\n\nb>"],
  ["declarations on quoted lines", "> <!a\n", "\nb>"],
  ["open tags", "<a b='", "\n\n'>"],
] as const)("unclosed %s are read in one pass", (_name, unit, tail) => {
  const text = unit.repeat(Math.floor((1 << 20) / unit.length)) + tail;
  const start = performance.now();
  codeRanges(text);
  expect(performance.now() - start).toBeLessThan(3000);
});
