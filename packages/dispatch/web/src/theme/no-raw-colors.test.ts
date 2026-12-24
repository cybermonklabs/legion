import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  collectTypeScriptSources,
  dynamicClassOffenders,
  rawColorOffenders,
} from "@legion/design/checks";

/**
 * The mechanical half of the dark-mode palette contract: `classes.ts` and `shell-classes.ts` are
 * the only places a component-facing color className gets built, and `palette.test.ts` verifies
 * every role they export. Neither guarantees anything about the *components* unless nothing
 * outside `theme/` can write a color utility literal directly — this test is that guarantee. A
 * component that writes `className="bg-white ..."` instead of importing `surfaceBg` from
 * `shell-classes.ts` compiles fine and fails only here. Scans every `.ts`/`.tsx` source file in
 * `web/src` (outside `theme/`) and every `.ts` file in `e2e/` — Playwright specs and helpers are
 * just as capable of writing a raw Tailwind color utility (e.g. as a `page.locator` selector or
 * a `toHaveClass` pattern) as a component is.
 */

const WEB_SRC_ROOT = join(import.meta.dir, "..");
const E2E_ROOT = join(import.meta.dir, "..", "..", "..", "e2e");

const SCANNED_FILES = [
  ...collectTypeScriptSources(WEB_SRC_ROOT, "web/src", "theme"),
  ...collectTypeScriptSources(E2E_ROOT, "e2e", "theme"),
];

describe("no raw Tailwind color utilities outside theme/", () => {
  test("scans a non-trivial number of source files", () => {
    // A regression guard on the scan itself: if this collapsed to 0, every check below would
    // vacuously pass without covering anything.
    expect(SCANNED_FILES.length).toBeGreaterThan(20);
  });

  test.each(SCANNED_FILES)("%s has no raw color utility literal", (_relativePath, file) => {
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
  test("neither module of classes glues a hyphen directly onto a template expression", () => {
    const offenders = ["classes.ts", "shell-classes.ts"].flatMap((file) =>
      dynamicClassOffenders(readFileSync(join(WEB_SRC_ROOT, "theme", file), "utf8")).map(
        (offender) => ({ file, ...offender })
      )
    );
    expect(offenders).toEqual([]);
  });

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
