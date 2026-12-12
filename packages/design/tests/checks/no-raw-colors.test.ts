import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { DESIGN_ROOT, DESIGN_SOURCE, filesUnder } from "../../src/checks/design-app";
import {
  checkRawColors,
  dynamicClassOffenders,
  rawColorFiles,
  rawColorOffenders,
} from "../../src/checks/no-raw-colors";
import { packageApp } from "./package-app";

describe("no raw Tailwind color utilities outside theme/", () => {
  const fixtures = filesUnder(join(DESIGN_ROOT, "tests/testing"))
    .filter((file) => file.endsWith(".fixture.tsx"))
    .map((file) => [relative(DESIGN_SOURCE, file), file] as const);
  test.each(fixtures)("%s has no raw color utility literal", (_name, file) => {
    expect(rawColorOffenders(readFileSync(file, "utf8"))).toEqual([]);
  });

  test("finds a class written over two lines, and one in a comment", () => {
    const source = [
      'const joined = "bg-" +',
      '  "white";',
      'const continued = "px-2 text-\\',
      'slate-700";',
      "// border-sky-500 stays a literal in a comment",
      'const whole = "ring-black";',
      'const fine = "bg-page-paper";',
    ].join("\n");
    expect(rawColorOffenders(source)).toEqual([
      { line: 1, text: "bg-white" },
      { line: 3, text: "text-slate-700" },
      { line: 5, text: "border-sky-500" },
      { line: 6, text: "ring-black" },
    ]);
  });

  test("an arbitrary colour such as bg-[rgba(28,25,23,0.25)] is refused outside theme/", () => {
    const colors = [
      "bg-[rgba(28,25,23,0.25)]",
      "bg-[rgb(28_25_23)]",
      "text-[#123abc]",
      "border-l-[hsl(0_80%_60%)]",
      "ring-[hsla(0,80%,60%,0.5)]",
      "outline-[hwb(0_0%_0%)]",
      "decoration-[lab(50%_0_0)]",
      "from-[lch(50%_0_0)]",
      "via-[oklab(50%_0_0)]",
      "to-[oklch(50%_0_0)]",
      "accent-[color(display-p3_1_0_0)]",
      "caret-[color-mix(in_srgb,red,white)]",
      "divide-[light-dark(white,black)]",
      "text-[color:var(--ink)]",
      "bg-[var(--color-page-paper)]",
      "bg-[rebeccapurple]",
      "fill-[#123abc]",
      "stroke-[rgb(28_25_23)]",
    ];
    const source = `className="hover:${colors.join(" dark:")}/50! text-[22px] border-[1.5px] stroke-[3px] bg-[position:center_top] bg-[url(/logo.svg)] bg-[none]"`;
    expect(rawColorOffenders(source)).toEqual(colors.map((text) => ({ line: 1, text })));
  });

  // The Tailwind this package builds with (4.3.3, `tailwindcss/theme.css`) also draws a colour
  // from a custom property written in parentheses, the shorthand of `[var(--…)]`, and defines the
  // colour families mauve, mist, olive and taupe beside the 22 older ones. Each class below
  // compiles to a `color`, `background-color`, `border-color`, `fill` or `--tw-ring-color`.
  test("a Tailwind 4 colour the bracketed row leaves out is refused outside theme/: a custom property in parentheses, and the mauve, mist, olive and taupe families", () => {
    const colors = [
      "bg-(--color-page-paper)",
      "text-(--ink)",
      "border-(color:--ink)",
      "bg-mauve-500",
      "text-mist-700",
      "ring-olive-300",
      "fill-taupe-900",
    ];
    const source = `className="${colors.join(" ")} bg-(image:--hero) text-(length:--size) bg-[length:var(--size)]"`;
    expect(rawColorOffenders(source)).toEqual(colors.map((text) => ({ line: 1, text })));
  });

  test("a shadow custom property is refused as a colour only with a color: hint", () => {
    const prefixes = ["shadow", "inset-shadow", "drop-shadow", "text-shadow"];
    const shadows = prefixes.flatMap((prefix) => [`${prefix}-(--x)`, `${prefix}-[var(--x)]`]);
    const colors = prefixes.flatMap((prefix) => [
      `${prefix}-(color:--x)`,
      `${prefix}-[color:var(--x)]`,
      `${prefix}-[rgba(28,25,23,0.25)]`,
      `${prefix}-[#123]`,
      `${prefix}-[rebeccapurple]`,
    ]);

    expect(rawColorOffenders(`className="${shadows.join(" ")}"`)).toEqual([]);
    expect(rawColorOffenders(`className="${colors.join(" ")}"`)).toEqual(
      colors.map((text) => ({ line: 1, text }))
    );
  });
});

describe("no dynamic Tailwind class construction in classes.ts or shell-classes.ts", () => {
  test("finds a hyphen glued onto an expression written over two lines, and reads no comment", () => {
    const source = [
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "// a comment may write `${prefix}-${name}` in prose",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "/* and so may a block one: `${prefix}-` */",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "const address = `https://example.test/${path}-x`;",
      "const spread = `${",
      "  active",
      "    ? primary",
      "    : secondary",
      "}-500`;",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "const braces = `${f({ a })}-500`;",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "const inner = `${active ? `x-${name}` : secondary}`;",
    ].join("\n");
    expect(dynamicClassOffenders(source)).toEqual([
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the text of the source's expression, not a placeholder.
      { line: 3, text: "${path}-" },
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the text of the source's expression, not a placeholder.
      { line: 4, text: "${ active ? primary : secondary }-" },
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the text of the source's expression, not a placeholder.
      { line: 9, text: "${f({ a })}-" },
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the text of the source's expression, not a placeholder.
      { line: 10, text: "-${name}" },
    ]);
  });
});
test("the package has no raw colour utility or dynamic class", () => {
  expect(checkRawColors(packageApp)).toEqual([]);
});

test("shared files cannot satisfy an app's raw-colour scan minimum", () => {
  const app = { ...packageApp, sourceRoots: [], minimums: { rawColors: 20 } };
  expect(rawColorFiles(app).length).toBeGreaterThan(20);
  expect(checkRawColors(app)).toContainEqual({
    file: DESIGN_SOURCE,
    message: "Expected more than 20 source files; read 0.",
  });
});
