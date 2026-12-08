import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import {
  classSelectorNames,
  declarationsWithTrailingComment,
  quotedEnd,
  ruleDeclarations,
  templateExpressions,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";

describe("css-source", () => {
  test("keeps a /* inside a string intact without cutting the rule after it", () => {
    const css = [
      '.quoted { content: "/* keep"; }',
      ".after { color: #0f172b; } /* slate-900 */",
      "/* real comment */",
      ".escaped { content: 'a \\' /* still string'; color: #f8fafc; /* slate-50 */ }",
    ].join("\n");

    const stripped = withoutComments(css);
    expect(stripped).toContain('.quoted { content: "/* keep"; }');
    expect(stripped).toContain(".after { color: #0f172b; }");
    expect(stripped).toContain("'a \\' /* still string'");
    expect(stripped).not.toContain("real comment");
    expect(stripped).not.toContain("slate-900");

    expect(declarationsWithTrailingComment(css)).toEqual([
      { comment: undefined, line: 1, property: "content", value: '"/* keep"' },
      { comment: undefined, line: 2, property: "color", value: "#0f172b" },
      { comment: undefined, line: 4, property: "content", value: "'a \\' /* still string'" },
      { comment: "slate-50", line: 4, property: "color", value: "#f8fafc" },
    ]);
  });

  test("removes a comment between two rules and counts no colour inside it", () => {
    const css = [
      ".first { color: #0f172b; /* slate-900 */ }",
      "/* between rules: mentions #123456 and rgb(1, 2, 3) */",
      ".second { background: #f8fafc; /* slate-50 */ }",
    ].join("\n");

    const stripped = withoutComments(css);
    expect(stripped).not.toContain("#123456");
    expect(stripped).not.toContain("rgb(1, 2, 3)");
    expect(stripped).toContain(".first");
    expect(stripped).toContain(".second");

    expect(declarationsWithTrailingComment(css)).toEqual([
      { comment: "slate-900", line: 1, property: "color", value: "#0f172b" },
      { comment: "slate-50", line: 3, property: "background", value: "#f8fafc" },
    ]);
  });

  test("reads a declaration with its trailing comment and ignores comments on other lines", () => {
    const css = [
      "@media (prefers-color-scheme: dark) {",
      "  :root {",
      "    /* leading comment with #abcdef */",
      "    color: /* inline #112233 */ #f1f5f9; /* slate-100 */",
      "    font-weight: 600;",
      "    /* comment on next line is not trailing */",
      "    background: #020618; /* slate-950 */",
      "  }",
      "}",
    ].join("\n");

    expect(declarationsWithTrailingComment(css)).toEqual([
      { comment: "slate-100", line: 4, property: "color", value: "#f1f5f9" },
      { comment: undefined, line: 5, property: "font-weight", value: "600" },
      { comment: "slate-950", line: 7, property: "background", value: "#020618" },
    ]);
  });

  test('keeps a ; inside url("data:…;base64,…") and unquoted url(…) inside one declaration', () => {
    const css = [
      ".icon {",
      '  mask: url("data:image/svg+xml;base64,PHN2Zy8+") center / 100% no-repeat; /* tick-mask */',
      "  background-image: url(data:image/svg+xml;base64,QUJD/*keep*/); /* unquoted */",
      "  color: #0f172b; /* slate-900 */",
      "}",
    ].join("\n");

    const stripped = withoutComments(css);
    expect(stripped).toContain('url("data:image/svg+xml;base64,PHN2Zy8+")');
    expect(stripped).toContain("url(data:image/svg+xml;base64,QUJD/*keep*/)");
    expect(stripped).not.toContain("tick-mask");

    expect(declarationsWithTrailingComment(css)).toEqual([
      {
        comment: "tick-mask",
        line: 2,
        property: "mask",
        value: 'url("data:image/svg+xml;base64,PHN2Zy8+") center / 100% no-repeat',
      },
      {
        comment: "unquoted",
        line: 3,
        property: "background-image",
        value: "url(data:image/svg+xml;base64,QUJD/*keep*/)",
      },
      { comment: "slate-900", line: 4, property: "color", value: "#0f172b" },
    ]);
  });

  test("keeps a brace inside a string from closing or opening a block", () => {
    const css = [
      ".brace {",
      '  content: "}";',
      "  --open: '{';",
      "  color: #0f172b; /* slate-900 */",
      "}",
    ].join("\n");

    expect(declarationsWithTrailingComment(css)).toEqual([
      { comment: undefined, line: 2, property: "content", value: '"}"' },
      { comment: undefined, line: 3, property: "--open", value: "'{'" },
      { comment: "slate-900", line: 4, property: "color", value: "#0f172b" },
    ]);
  });

  test("splits a sheet into its top-level blocks past a brace or a /* inside a string or a url", () => {
    const css = [
      '@import "a;b.css";',
      '/* { */ .a::after { content: "}"; }',
      "@media (min-width: 1px) { .b { content: '{'; } }",
      ".c { background: url(data:image/svg+xml;utf8,<svg/>}) no-repeat; }",
      '.d { content: "/*"; } .e { color: red; }',
    ].join("\n");

    expect(topLevelBlocks(css)).toEqual([
      { body: ' content: "}"; ', prelude: ".a::after" },
      { body: " .b { content: '{'; } ", prelude: "@media (min-width: 1px)" },
      { body: " background: url(data:image/svg+xml;utf8,<svg/>}) no-repeat; ", prelude: ".c" },
      { body: ' content: "/*"; ', prelude: ".d" },
      { body: " color: red; ", prelude: ".e" },
    ]);
  });

  test("reads the declarations inside one rule, past a ; or a } in a string, the last with no ;", () => {
    const body =
      ' font-family: "A;}"; /* c */ src: url(data:font/woff2;base64,AAAA) format("woff2"); unicode-range: U+0100 ';

    expect(ruleDeclarations(body)).toEqual([
      { comment: "c", line: 1, property: "font-family", value: '"A;}"' },
      {
        comment: undefined,
        line: 1,
        property: "src",
        value: 'url(data:font/woff2;base64,AAAA) format("woff2")',
      },
      { comment: undefined, line: 1, property: "unicode-range", value: "U+0100" },
    ]);
  });

  test("gives each declaration the line its property starts on, past the comments ahead of it", () => {
    const css = [
      ".a {",
      "  /* one",
      "     two */ color: red;",
      "  background:",
      "    blue; /* b */",
      "}",
    ].join("\n");

    expect(declarationsWithTrailingComment(css)).toEqual([
      { comment: undefined, line: 3, property: "color", value: "red" },
      { comment: "b", line: 4, property: "background", value: "blue" },
    ]);
  });

  test("reads a property written with escapes, and an escaped ;, }, /* or quote as none", () => {
    const body = [
      " \\63 olor: red;",
      " --\\31 x: 1;",
      " --1x: 2;",
      " --_bg: 3;",
      " --foo\\:bar: 4;",
      " Color: 5; --Mixed-Case: 6;",
      " 1x: 7;",
      " --note: it\\'s; --semi: a\\;b; --slash: a\\/*b; --brace: a\\}b",
    ].join("\n");

    expect(ruleDeclarations(body)).toEqual([
      { comment: undefined, line: 1, property: "color", value: "red" },
      { comment: undefined, line: 2, property: "--1x", value: "1" },
      { comment: undefined, line: 3, property: "--1x", value: "2" },
      { comment: undefined, line: 4, property: "--_bg", value: "3" },
      { comment: undefined, line: 5, property: "--foo:bar", value: "4" },
      { comment: undefined, line: 6, property: "color", value: "5" },
      { comment: undefined, line: 6, property: "--Mixed-Case", value: "6" },
      { comment: undefined, line: 8, property: "--note", value: "it\\'s" },
      { comment: undefined, line: 8, property: "--semi", value: "a\\;b" },
      { comment: undefined, line: 8, property: "--slash", value: "a\\/*b" },
      { comment: undefined, line: 8, property: "--brace", value: "a\\}b" },
    ]);
  });

  test("reads a ;, a { or a } inside parentheses as part of a value or a selector", () => {
    const css = ".a { --x: f(a;b{c}d); color: red; } :is(.b, .c) { color: blue; }";

    expect(declarationsWithTrailingComment(css)).toEqual([
      { comment: undefined, line: 1, property: "--x", value: "f(a;b{c}d)" },
      { comment: undefined, line: 1, property: "color", value: "red" },
      { comment: undefined, line: 1, property: "color", value: "blue" },
    ]);
    expect(topLevelBlocks(css)).toEqual([
      { body: " --x: f(a;b{c}d); color: red; ", prelude: ".a" },
      { body: " color: blue; ", prelude: ":is(.b, .c)" },
    ]);
  });

  test("reads an unquoted url(…) to its own ), past an escaped \\) and a /*", () => {
    const css = ".a { background: url(a\\)b/*c;d{) no-repeat; color: red; }";

    expect(withoutComments(css)).toBe(css);
    expect(declarationsWithTrailingComment(css)).toEqual([
      {
        comment: undefined,
        line: 1,
        property: "background",
        value: "url(a\\)b/*c;d{) no-repeat",
      },
      { comment: undefined, line: 1, property: "color", value: "red" },
    ]);
    expect(topLevelBlocks(css)).toEqual([
      { body: " background: url(a\\)b/*c;d{) no-repeat; color: red; ", prelude: ".a" },
    ]);
  });

  test("ends a string just past its closing quote, past an escaped one, or at a line break", () => {
    expect(quotedEnd('"a\\"b" c', 0)).toBe(6);
    expect(quotedEnd("'ab\ncd'", 0)).toBe(3);
  });

  test("balances a template expression against the braces and the templates inside it", () => {
    // biome-ignore-start lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
    const source = [
      "// `${in} a comment`",
      'const plain = "${in} a string";',
      "const braces = `${f({ a })}-500`;",
      "const nested = `${a ? `x-${b}` : c}`;",
      "const address = `https://example.test/${path}`;",
    ].join("\n");
    const found = templateExpressions(source).map(({ start, end }) => source.slice(start, end));

    expect(found).toEqual(["${f({ a })}", "${a ? `x-${b}` : c}", "${b}", "${path}"]);
    // biome-ignore-end lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
  });
});

test("class selector names preserve escaped variants, arbitrary values, hex escapes and nested rules", () => {
  const css = String.raw`
    @layer utilities {
      .bg-surface-recessed, .hover\:bg-surface:hover { background: black }
      @media (width >= 80rem) {
        .\32 xl\:min-h-7 { min-height: 1.75rem }
      }
      .\[mask-image\:linear-gradient\(to_right\,black_calc\(100\%-32px\)\,transparent\)\] {
        mask-image: linear-gradient(to right, black, transparent);
      }
      .group:has(.descendant) {
        color: red;
        &.nested { color: blue }
      }
      .text-\[\#fff\]\/50 { color: white }
      .font-caf\e9 { font-family: serif }
    }
  `;
  expect([...classSelectorNames(css)].sort()).toEqual([
    "2xl:min-h-7",
    "[mask-image:linear-gradient(to_right,black_calc(100%-32px),transparent)]",
    "bg-surface-recessed",
    "descendant",
    "font-café",
    "group",
    "hover:bg-surface",
    "nested",
    "text-[#fff]/50",
  ]);
});

test("only class selectors, not attributes, escaped dots, comments or values, contribute names", () => {
  const css = String.raw`
    /* .comment {} */
    @supports selector(.condition-only) {
      [class=".attribute-string"][data-match=\.attribute-bare] {
        --probe: ".string";
        --block: { .value-block {} };
        background: url(https://example.invalid/.url);
      }
      #escaped\.id { content: ".content" }
    }
    .real { color: blue }
  `;
  expect([...classSelectorNames(css)]).toEqual(["real"]);
});

test("the bar stylesheet separates drawn height from the coarse hit target", () => {
  const css = readFileSync(new URL("../../css/controls.css", import.meta.url), "utf8");
  const rules = topLevelBlocks(css);
  const isBarSizing = ({ prelude }: { prelude: string }) => prelude.startsWith(":is(.bar-control,");
  const base = rules.find(isBarSizing);
  const primaryCoarse = rules.find(({ prelude }) => prelude === "@media (pointer: coarse)");
  const primarySize = topLevelBlocks(primaryCoarse?.body ?? "").find(isBarSizing);
  const anyCoarse = rules.find(({ prelude }) => prelude === "@media (any-pointer: coarse)");
  const touchRules = topLevelBlocks(anyCoarse?.body ?? "");
  const touchSize = touchRules.find(isBarSizing);
  const touchArea = touchRules.find(({ prelude }) => prelude.endsWith("::after"));
  for (const [rule, expected] of [
    [
      base,
      {
        "--bar-control-height": "28px",
        "--bar-control-target": "var(--bar-control-height)",
        height: "var(--bar-control-height)",
        "min-height": "0",
      },
    ],
    [primarySize, { "--bar-control-height": "36px" }],
    [touchSize, { "--bar-control-target": "44px", "min-width": "var(--bar-control-target)" }],
    [
      touchArea,
      { height: "var(--bar-control-target)", width: "max(100%, var(--bar-control-target))" },
    ],
  ] as const) {
    const declarations = ruleDeclarations(rule?.body ?? "");
    expect(
      Object.fromEntries(declarations.map(({ property, value }) => [property, value]))
    ).toMatchObject(expected);
  }
  expect(ruleDeclarations(touchSize?.body ?? "").map(({ property }) => property)).not.toContain(
    "--bar-control-height"
  );
});
