import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { templateExpressions } from "./css-source";
import { isColorUtilityMatch, RAW_COLOR_PATTERN } from "./raw-color-pattern";

const RAW_COLOR_SCAN = new RegExp(RAW_COLOR_PATTERN, `${RAW_COLOR_PATTERN.flags}g`);

function* colorUtilityMatches(source: string): Iterable<RegExpExecArray> {
  for (const match of source.matchAll(RAW_COLOR_SCAN)) {
    if (isColorUtilityMatch(match)) yield match;
  }
}

const WEB_SRC_ROOT = join(import.meta.dir, "..");
const E2E_ROOT = join(import.meta.dir, "..", "..", "..", "e2e");

function collectSourceFiles(dir: string, root: string): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (dir === root && entry.name === "theme") {
      continue;
    }
    const entryPath = join(dir, entry.name);
    if (entry.isDirectory()) {
      files.push(...collectSourceFiles(entryPath, root));
      continue;
    }
    const isSource = entry.name.endsWith(".ts") || entry.name.endsWith(".tsx");
    const isUnitTest = entry.name.endsWith(".test.ts") || entry.name.endsWith(".test.tsx");
    if (isSource && !isUnitTest) {
      files.push(entryPath);
    }
  }
  return files;
}

const SCANNED_FILES = [
  ...collectSourceFiles(WEB_SRC_ROOT, WEB_SRC_ROOT).map(
    (file) => [join("web/src", file.slice(WEB_SRC_ROOT.length + 1)), file] as const
  ),
  ...collectSourceFiles(E2E_ROOT, E2E_ROOT).map(
    (file) => [join("e2e", file.slice(E2E_ROOT.length + 1)), file] as const
  ),
];

interface Offender {
  readonly line: number;
  readonly text: string;
}

function lineAt(source: string, offset: number): number {
  let line = 1;
  for (let at = source.indexOf("\n"); at !== -1 && at < offset; at = source.indexOf("\n", at + 1)) {
    line++;
  }
  return line;
}

const SPLIT_STRING_JOIN = /\\\r?\n|["'`]\s*\+\s*["'`]/g;

function rawColorOffenders(source: string): Offender[] {
  const found = Array.from(colorUtilityMatches(source), (match) => ({
    offset: match.index,
    text: match[0],
  }));
  const cuts: { readonly at: number; readonly length: number }[] = [];
  let joined = "";
  let from = 0;
  for (const join of source.matchAll(SPLIT_STRING_JOIN)) {
    joined += source.slice(from, join.index);
    cuts.push({ at: joined.length, length: join[0].length });
    from = join.index + join[0].length;
  }
  if (cuts.length > 0) {
    joined += source.slice(from);
    for (const match of colorUtilityMatches(joined)) {
      const end = match.index + match[0].length;
      if (cuts.some(({ at }) => match.index < at && at < end)) {
        const cut = cuts.filter(({ at }) => at <= match.index);
        found.push({
          offset: match.index + cut.reduce((sum, { length }) => sum + length, 0),
          text: match[0],
        });
      }
    }
  }
  return found
    .sort((a, b) => a.offset - b.offset)
    .map(({ offset, text }) => ({ line: lineAt(source, offset), text }));
}

describe("no raw Tailwind color utilities outside theme/", () => {
  test("scans a non-trivial number of source files", () => {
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

function dynamicClassOffenders(source: string): Offender[] {
  return templateExpressions(source).flatMap(({ start, end }) => {
    const before = source[start - 1] === "-";
    const after = source[end] === "-";
    if (!before && !after) {
      return [];
    }
    const expression = source.slice(start, end).replace(/\s+/g, " ");
    return [
      {
        line: lineAt(source, before ? start - 1 : start),
        text: `${before ? "-" : ""}${expression}${after ? "-" : ""}`,
      },
    ];
  });
}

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
