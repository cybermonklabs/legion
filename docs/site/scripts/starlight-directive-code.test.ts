// The text Starlight's own restorer writes back for a text directive that no plugin claimed, when
// the directive's label holds inline code across lines. Starlight writes such a directive back as
// Markdown text through mdast-util-to-markdown, and the page shows that text. Its inline-code
// handler writes a space for each line ending after which the next line would start a block (a
// list item, a heading); patches/mdast-util-to-markdown@2.1.2.patch makes it do so for two such
// line endings in a row and after a CRLF too, and leave every other line ending as written.
import { expect, test } from "bun:test";

// A text directive as the restorer reads it: one that no plugin claimed carries no `data`.
interface UnclaimedTextDirective {
  type: "textDirective";
  name: string;
  attributes: Record<string, string>;
  children: { type: "inlineCode"; value: string }[];
}

// Starlight's package exports do not expose dist/integrations/satteri.js, so neither a static
// import of the module nor of its declared types resolves. This is the part of it the rows call:
// satteri also passes a visitor context to `textDirective`, which the restorer does not read.
interface StarlightSatteri {
  satteriDirectivesRestoration(): {
    textDirective(node: UnclaimedTextDirective): unknown;
  };
}

// Imported by its file URL, beside the package's entry, dist/index.js.
const satteriUrl = new URL("integrations/satteri.js", import.meta.resolve("@astrojs/starlight"));
const { satteriDirectivesRestoration }: StarlightSatteri = await import(satteriUrl.href);

// A directive of its own and a restorer of its own for each row.
function restoredLabel(code: string): unknown {
  const node: UnclaimedTextDirective = {
    type: "textDirective",
    name: "x",
    attributes: {},
    children: [{ type: "inlineCode", value: code }],
  };
  return satteriDirectivesRestoration().textDirective(node);
}

test("two list-item lines in a row of a label's inline code are written on one line", () => {
  expect(restoredLabel("a\n-\n- c")).toStrictEqual({ type: "text", value: ":x[`a - - c`]" });
});

test("two heading lines in a row, the first after a CRLF, are written on one line", () => {
  expect(restoredLabel("a\r\n#\n# c")).toStrictEqual({ type: "text", value: ":x[`a # # c`]" });
});

test("a line of a label's inline code that would start no block keeps its line ending", () => {
  expect(restoredLabel("b\nc")).toStrictEqual({ type: "text", value: ":x[`b\nc`]" });
});
