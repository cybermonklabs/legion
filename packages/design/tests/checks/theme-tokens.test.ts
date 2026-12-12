import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  checkThemeTokens,
  createTokenCheck,
  tokenSourceFiles,
} from "../../src/checks/theme-tokens";
import { packageApp } from "./package-app";

const scratch = temporaryDirectories("design-undeclared-role");

const { scanSource, report, cssColourHits, cssReport, kindCounts } = createTokenCheck({
  themeFiles: ["theme/classes.ts", "theme/shell-classes.ts"],
  literalFiles: ["theme/palette.ts", "theme/tokens.ts", "checks/css-colors.ts"],
});
function found(
  kind: "dark" | "literal" | "palette",
  source: string,
  file = "features/fixture.tsx"
): string[] {
  return scanSource(file, source)[kind].map(({ text }) => text);
}

test("an undeclared consumer role is refused without mistaking non-colour utilities for roles", async () => {
  const root = scratch();
  const source = join(root, "src");
  mkdirSync(source);
  const file = join(source, "sample.tsx");
  writeFileSync(
    file,
    'export const Sample = () => <div className="bg-missing-consumer-role bg-cover text-sm border-2 bg-surface" />;'
  );
  const findings = await checkThemeTokens({ ...packageApp, sourceRoots: [source], minimums: {} });
  expect(findings).toEqual([
    {
      file,
      message: expect.stringContaining("undeclared colour token bg-missing-consumer-role"),
    },
  ]);
});

test("app text and shadow tokens compile while an undeclared colour role is refused", async () => {
  const root = scratch();
  const source = join(root, "src");
  mkdirSync(source);
  const file = join(source, "sample.tsx");
  const stylesheet = join(root, "styles.css");
  writeFileSync(
    stylesheet,
    `@import ${JSON.stringify(relative(root, packageApp.stylesheet))};\n@theme { --text-page-title: 1.5rem; --shadow-card: 0 1px 2px #0002; }`
  );
  writeFileSync(
    file,
    'export const Sample = () => <div className="text-page-title shadow-card bg-missing-consumer-role" />;'
  );
  expect(
    await checkThemeTokens({ ...packageApp, sourceRoots: [source], stylesheet, minimums: {} })
  ).toEqual([
    {
      file: stylesheet,
      message: expect.stringContaining("@theme: --shadow-card #0002"),
    },
    {
      file,
      message: "1: undeclared colour token bg-missing-consumer-role",
    },
  ]);
});

describe("the dark: matcher", () => {
  test.each([
    ['const surface = "bg-white dark:bg-slate-950";', ["dark:bg-slate-950"]],
    ['const markdown = "prose prose-sm dark:prose-invert";', ["dark:prose-invert"]],
    [
      'const hover = "not-refused:hover:border-sky-500 dark:not-refused:hover:border-sky-400";',
      ["dark:not-refused:hover:border-sky-400"],
    ],
    ['const wide = "md:dark:text-slate-100";', ["md:dark:text-slate-100"]],
    ['const light = "not-dark:bg-white";', ["not-dark:bg-white"]],
  ])("refuses the variant in %s", (source, expected) => {
    expect(found("dark", source)).toEqual(expected);
  });

  test.each([
    "export interface ColorPair { readonly dark: Swatch; }",
    "function pair(light: Swatch, dark: Swatch): ColorPair { return { dark, light }; }",
    'registerText("primary", { dark: P.WHITE, light: P.WHITE }, SURFACE);',
    "const CHART_COLORS = { dark: { axis: axisColour } };",
    'const comment = "bg-white"; // dark:bg-slate-900',
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literal this is.
    "const style = `--code-light:${a};--code-dark:${b}`;",
  ])("reads no variant in %s", (source) => {
    expect(found("dark", source)).toEqual([]);
  });
});

describe("the literal colour matcher", () => {
  test.each([
    ["const axis = { axisLine: '#334155' };", ["#334155"]],
    ['const COLOR_PALETTE = ["#38bdf8"];', ["#38bdf8"]],
    ['const presence = ["#0284c7"];', ["#0284c7"]],
    ['const box = "shadow-[0_2px_12px_rgba(28,25,23,0.07)]";', ["rgba(28,25,23,0.07)"]],
    ['const scrim = "bg-[rgba(28,25,23,0.25)]";', ["rgba(28,25,23,0.25)"]],
    [
      'const fade = "[mask-image:linear-gradient(to_right,#000_calc(100%-32px),#0000)]";',
      ["#000", "#0000"],
    ],
    ['const four = "#abcd";', ["#abcd"]],
    ['const eight = "#12345678";', ["#12345678"]],
    ['const rgb = "rgb(15 23 43)";', ["rgb(15 23 43)"]],
    ['const hsl = "hsl(222 47% 11%)";', ["hsl(222 47% 11%)"]],
    ['const oklch = "oklch(0.7 0.1 240)";', ["oklch(0.7 0.1 240)"]],
    [
      `const tick = "url(\\"data:image/svg+xml,%3Csvg%3E%3Cpath fill='%230f172b'/%3E%3C/svg%3E\\")";`,
      ["%230f172b"],
    ],
  ])("refuses the colour in %s", (source, expected) => {
    expect(found("literal", source)).toEqual(expected);
  });

  test.each([
    'const queue = "https://github.com/sjawhar/legion#2519";',
    'const anchor = "dispatch://INFRA-7105/spec#b-shared-ui";',
    "class Cache { #refetch = 0; read() { return this.#refetch; } }",
    "const COLOUR_VALUE = /^\\[(?:#|rgba?\\(|hsla?\\(|oklch\\()/;",
    "const colors = pageColor(name);",
    "const known = Bun.color(keyword, 'hex') !== null;",
    "const issue = 1; // #1234 (#4189)",
  ])("reads no colour in %s", (source) => {
    expect(found("literal", source)).toEqual([]);
  });

  test("palette.ts, tokens.ts and css-colors.ts may write colours", () => {
    const source = 'export const WHITE = "#ffffff";';
    expect(found("literal", source, "theme/palette.ts")).toEqual([]);
    expect(found("literal", source, "theme/tokens.ts")).toEqual([]);
    expect(found("literal", source, "checks/css-colors.ts")).toEqual([]);
    expect(found("literal", source, "theme/contrast.ts")).toEqual(["#ffffff"]);
  });
});

describe("the palette utility matcher of the modules of classes", () => {
  test.each([
    "bg-white",
    "text-sky-600",
    "bg-slate-950/50",
    "hover:border-sky-400!",
    "bg-[#fff]",
    "bg-[rgba(28,25,23,0.25)]",
    "bg-[var(--color-surface)]",
    "bg-(--color-surface)",
    "text-black",
  ])("refuses %s", (utility) => {
    expect(found("palette", `export const planted = "${utility}";`, "theme/classes.ts")).toEqual([
      utility,
    ]);
  });

  test.each([
    "bg-surface",
    "text-ink-primary",
    "bg-backdrop/50",
    "border-transparent",
    "text-transparent",
    "bg-transparent",
    "text-current",
    "forced-colors:aria-pressed:outline-[CanvasText]",
    "shadow-[0_2px_12px_var(--color-composer-shadow)]",
    "[mask-image:linear-gradient(to_right,black_calc(100%-32px),transparent)]",
  ])("allows %s", (utility) => {
    expect(
      found("palette", `export const allowed = "${utility}";`, "theme/shell-classes.ts")
    ).toEqual([]);
  });

  test("reads a module of classes only", () => {
    expect(found("palette", 'const label = "text-sky-600";', "features/fixture.tsx")).toEqual([]);
  });
});

describe("the styles.css token guard", () => {
  test.each([
    [".planted-rule { color: #0f172b; }", [".planted-rule"]],
    [":root { color: #0f172b; }", [":root"]],
    [
      "@media (prefers-color-scheme: dark) { :root { color: #f1f5f9; } }",
      ["@media (prefers-color-scheme: dark) { :root }"],
    ],
    [
      "@media (prefers-color-scheme: dark) { .dispatch-doc .milkdown th { background-color: #1d293d; } }",
      ["@media (prefers-color-scheme: dark) { .dispatch-doc .milkdown th }"],
    ],
    ["@theme { --not-a-color-token: #0f172b; }", ["@theme"]],
    [
      "@media (width < 80rem) { .wide :is(a, b) { border-color: rgb(15 23 42 / 0.08); } }",
      ["@media (width < 80rem) { .wide :is(a, b) }"],
    ],
    [
      `.box { background-image: url("data:image/svg+xml,%3Csvg%3E%3Cpath fill='%230f172b'/%3E%3C/svg%3E"); }`,
      [".box"],
    ],
  ])("refuses %s", (css, selectors) => {
    expect(cssColourHits(css).map(({ selector }) => selector)).toEqual(selectors);
  });

  test.each([
    "@theme { --color-surface: #ffffff; /* page-paper */ }",
    "@theme static { --color-chart-axis: #cbd5e1; /* slate-300-v3 */ }",
    "@media (prefers-color-scheme: dark) { :root { --color-surface: #020618; /* slate-950 */ } }",
    `.box { mask-image: url("data:image/svg+xml,%3Csvg%3E%3Cpath fill='white'/%3E%3C/svg%3E"); }`,
    ":root { color: var(--color-root-ink); background: var(--color-root-canvas); }",
  ])("allows %s", (css) => {
    expect(cssColourHits(css)).toEqual([]);
  });

  test("names the line of each colour", () => {
    const css = [
      "@theme {",
      "  --color-surface: #ffffff;",
      "}",
      "",
      ".planted-rule {",
      "  color: #0f172b;",
      "}",
    ].join("\n");
    expect(cssReport(cssColourHits(css))).toEqual(["styles.css:6 .planted-rule: color #0f172b"]);
  });
});

describe("an offence of a module of classes is named by its declaration", () => {
  test("names the theme export of a dark: variant", () => {
    const scan = scanSource("theme/classes.ts", 'export const onlyDark = "dark:hidden";\n');
    expect(kindCounts(scan)).toEqual({ dark: 1, literal: 0, palette: 0 });
    expect(scan.dark.map(({ declaration }) => declaration)).toEqual(["onlyDark"]);
    expect(report("dark", scan.dark)).toEqual([
      "theme/classes.ts: 1 dark: variant",
      "theme/classes.ts › onlyDark: 1: 1:dark:hidden",
    ]);
  });

  test("names the theme export of a literal colour", () => {
    const scan = scanSource("theme/shell-classes.ts", 'export const onlyHex = "#0284c7";\n');
    expect(kindCounts(scan)).toEqual({ dark: 0, literal: 1, palette: 0 });
    expect(scan.literal.map(({ declaration }) => declaration)).toEqual(["onlyHex"]);
    expect(report("literal", scan.literal)).toEqual([
      "theme/shell-classes.ts: 1 literal colour value",
      "theme/shell-classes.ts › onlyHex: 1: 1:#0284c7",
    ]);
  });

  test("names the theme export of a palette utility", () => {
    const scan = scanSource("theme/shell-classes.ts", 'export const onlyShade = "text-sky-600";\n');
    expect(kindCounts(scan)).toEqual({ dark: 0, literal: 0, palette: 1 });
    expect(scan.palette.map(({ declaration }) => declaration)).toEqual(["onlyShade"]);
    expect(report("palette", scan.palette)).toEqual([
      "theme/shell-classes.ts: 1 palette colour utility",
      "theme/shell-classes.ts › onlyShade: 1: 1:text-sky-600",
    ]);
  });

  test("counts an offence in a private table and names its declaration", () => {
    const scan = scanSource(
      "theme/classes.ts",
      'const privateTable = { a: "dark:hidden" };\nexport const reader = privateTable.a;\n'
    );
    expect(kindCounts(scan)).toEqual({ dark: 1, literal: 0, palette: 0 });
    expect(scan.dark.map(({ declaration }) => declaration)).toEqual([
      "privateTable (not exported)",
    ]);
    expect(report("dark", scan.dark)).toEqual([
      "theme/classes.ts: 1 dark: variant",
      "theme/classes.ts › privateTable (not exported): 1: 1:dark:hidden",
    ]);
  });
});
test("the package's sources and stylesheet use theme tokens", async () => {
  expect(await checkThemeTokens(packageApp)).toEqual([]);
});

test("shared files cannot satisfy an app's theme-token scan minimum", async () => {
  const app = { ...packageApp, sourceRoots: [], minimums: { themeTokens: 20 } };
  expect(tokenSourceFiles(app).length).toBeGreaterThan(20);
  expect(await checkThemeTokens(app)).toContainEqual({
    file: packageApp.sourceRoots[0],
    message: "Expected more than 20 source files; read 0.",
  });
});
