import { afterAll, beforeAll, expect, test } from "bun:test";
import {
  appendFileSync,
  copyFileSync,
  cpSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { build } from "vite";

import {
  type BuiltColorValues,
  builtColorValues,
  collectTypeScriptSources,
  contrastRatioSrgb,
  duplicateControlFiles,
  fontSha256,
  missingBuiltClasses,
  missingBuiltColorTokens,
  type Rgb8,
  rawColorOffenders,
  readBuiltStyles,
  sourceTokenNames,
} from "../checks";

const PACKAGE = join(import.meta.dir, "..");
const RUNTIME_FILES = ["consumer.css", "index.html", "main.tsx", "pages"];
const PROBE_FONT = [
  "STARTFONT 2.1",
  "FONT -misc-Probe-medium-r-normal--8-80-75-75-c-80-iso10646-1",
  "SIZE 8 75 75",
  "FONTBOUNDINGBOX 8 8 0 0",
  "STARTPROPERTIES 2",
  "FONT_ASCENT 8",
  "FONT_DESCENT 0",
  "ENDPROPERTIES",
  "CHARS 1",
  "STARTCHAR A",
  "ENCODING 65",
  "SWIDTH 1000 0",
  "DWIDTH 8 0",
  "BBX 8 8 0 0",
  "BITMAP",
  "18",
  "24",
  "42",
  "42",
  "7E",
  "42",
  "42",
  "00",
  "ENDCHAR",
  "ENDFONT",
  "",
].join("\n");

interface ConsumerCopy {
  readonly root: string;
  readonly theme: string;
  readonly out: string;
}

let scratch: string;
let cleanCss: string;
let cleanFont: string;

function copyConsumer(name: string): ConsumerCopy {
  const pkg = join(scratch, name);
  const root = join(pkg, "consumer");
  mkdirSync(root, { recursive: true });
  copyFileSync(join(PACKAGE, "package.json"), join(pkg, "package.json"));
  cpSync(join(PACKAGE, "src"), join(pkg, "src"), { recursive: true });
  symlinkSync(join(PACKAGE, "node_modules"), join(pkg, "node_modules"), "dir");
  for (const file of RUNTIME_FILES) {
    cpSync(join(import.meta.dir, file), join(root, file), { recursive: true });
  }
  return { root, theme: join(pkg, "src/theme.css"), out: join(pkg, "dist") };
}

async function buildConsumer({ root, out }: ConsumerCopy): Promise<string> {
  await build({
    configFile: join(import.meta.dir, "vite.config.ts"),
    root,
    build: { outDir: out },
    logLevel: "silent",
  });
  return readBuiltStyles(out).css;
}

beforeAll(async () => {
  scratch = mkdtempSync(join(tmpdir(), "design-instruments-"));
  const consumer = copyConsumer("clean");
  mkdirSync(join(consumer.root, "public"));
  writeFileSync(join(consumer.root, "public/probe.bdf"), PROBE_FONT);
  cleanCss = await buildConsumer(consumer);
  cleanFont = join(consumer.out, "probe.bdf");
}, 60_000);

afterAll(() => {
  if (scratch !== undefined) rmSync(scratch, { force: true, recursive: true });
});

test("source selection: reports a raw colour in the consumer but never reads a sibling root", () => {
  const { root } = copyConsumer("raw-colour");
  const sources = () => collectTypeScriptSources(root, "consumer");
  const findings = () =>
    sources().flatMap(([file, path]) =>
      rawColorOffenders(readFileSync(path, "utf8")).map((hit) => ({ file, ...hit }))
    );
  expect(sources().map(([file]) => file)).toContain("consumer/pages/theme.tsx");
  expect(findings()).toEqual([]);

  const probe = 'export const Probe = () => <p className="bg-red-500" />;\n';
  writeFileSync(join(root, "../outside.tsx"), probe);
  expect(findings()).toEqual([]);
  rmSync(join(root, "../outside.tsx"));

  writeFileSync(join(root, "pages/raw-colour.tsx"), probe);
  expect(findings()).toEqual([
    { file: "consumer/pages/raw-colour.tsx", line: 1, text: "bg-red-500" },
  ]);
});

test("built-style checking: refuses a source class without a rule and a missing light theme token", async () => {
  const consumer = copyConsumer("built-style");
  const sourcePath = join(consumer.root, "pages/theme.tsx");
  const source = readFileSync(sourcePath, "utf8");
  expect(source).toContain('"bg-bg"');
  // This probe inventories every declaration, including app tokens the consumer does not use.
  const themeSource = readFileSync(consumer.theme, "utf8");
  const fullTheme = themeSource.replace(/^@theme \{/gm, "@theme static {");
  expect(fullTheme).not.toBe(themeSource);
  writeFileSync(consumer.theme, fullTheme);
  const built = await buildConsumer(consumer);
  expect(missingBuiltClasses(built, ["bg-bg"])).toEqual([]);
  const theme = sourceTokenNames(themeSource);
  expect(missingBuiltColorTokens(built, theme)).toEqual([]);

  const missing = "instrument-proof-unbuilt";
  appendFileSync(sourcePath, `\nexport const Probe = () => <aside className="${missing}" />;\n`);
  const use = readFileSync(sourcePath, "utf8").match(/<aside className="([^"]+)" \/>/)?.[1];
  expect(use).toBe(missing);
  if (use === undefined) throw new Error("the consumer source did not contain the planted class");
  expect(missingBuiltClasses(built, [use])).toEqual([missing]);
  writeFileSync(sourcePath, source);

  const declaration = /--color-bg:\s*var\(--color-canvas\)\s*;/;
  const linked = readBuiltStyles(consumer.out)
    .hrefs.map((href) => join(consumer.out, href))
    .find((path) => declaration.test(readFileSync(path, "utf8")));
  if (linked === undefined) throw new Error("the built consumer did not declare the light bg role");
  const sheet = readFileSync(linked, "utf8");
  writeFileSync(linked, sheet.replace(declaration, ""));
  expect(missingBuiltColorTokens(readBuiltStyles(consumer.out).css, theme)).toEqual([
    "--color-bg, of a @theme block, is not in the built @layer theme",
  ]);
  writeFileSync(linked, sheet);
}, 60_000);

function tokenRgb(css: BuiltColorValues, scheme: "light" | "dark", name: string): Rgb8 {
  for (const seen = new Set<string>(); !seen.has(name); ) {
    seen.add(name);
    const value = (scheme === "dark" ? css.dark.get(name) : undefined) ?? css.light.get(name);
    const alias = /^var\(\s*(--[\w-]+)\s*\)$/.exec(value ?? "")?.[1];
    if (alias !== undefined) {
      name = alias;
    } else {
      const rgb = value === undefined ? null : Bun.color(value, "[rgb]");
      if (rgb === null) throw new Error(`${scheme}: cannot resolve ${name} (${value})`);
      return rgb;
    }
  }
  throw new Error(`${scheme}: cyclic built token ${name}`);
}

test("token propagation: a rebuilt light text role loses contrast while the dark pair still passes", async () => {
  const clean = builtColorValues(cleanCss);
  const pairRatio = (tokens: BuiltColorValues, scheme: "light" | "dark") =>
    contrastRatioSrgb(
      tokenRgb(tokens, scheme, "--color-text"),
      tokenRgb(tokens, scheme, "--color-bg")
    );
  expect(clean.light.get("--color-text")).toBe("var(--color-ink-primary)");
  expect(pairRatio(clean, "light")).toBeGreaterThanOrEqual(4.5);
  expect(pairRatio(clean, "dark")).toBeGreaterThanOrEqual(4.5);

  const consumer = copyConsumer("contrast");
  const theme = readFileSync(consumer.theme, "utf8");
  const changed = theme.replace(
    "--color-ink-primary: var(--color-slate-900);",
    "--color-ink-primary: var(--color-slate-50);"
  );
  expect(changed).not.toBe(theme);
  writeFileSync(consumer.theme, changed);
  const rebuilt = builtColorValues(await buildConsumer(consumer));
  expect(rebuilt.light.get("--color-text")).toBe("var(--color-ink-primary)");
  expect(rebuilt.light.get("--color-ink-primary")).toBe("var(--color-slate-50)");
  expect(pairRatio(rebuilt, "light")).toBe(1);
  expect(pairRatio(rebuilt, "dark")).toBe(pairRatio(clean, "dark"));
}, 60_000);

test("duplicate control: names a second definition in a consumer source file", () => {
  const { root } = copyConsumer("duplicate-control");
  const control = "InstrumentProbeControl";
  const definition = "export function InstrumentProbeControl() { return <span>Probe</span>; }\n";
  const path = "src/InstrumentProbeControl.tsx";
  const controlFile = join(root, "..", path);
  writeFileSync(controlFile, definition);
  const sources = () =>
    collectTypeScriptSources(root, "consumer").map(([path, file]) => ({
      path,
      text: readFileSync(file, "utf8"),
    }));
  expect(sources().map(({ path }) => path)).toContain("consumer/main.tsx");
  expect(
    duplicateControlFiles(control, [{ path, text: readFileSync(controlFile, "utf8") }])
  ).toEqual([path]);
  expect(duplicateControlFiles(control, sources())).toEqual([]);
  writeFileSync(join(root, "pages/redefined.tsx"), definition);
  expect(duplicateControlFiles(control, sources())).toEqual(["consumer/pages/redefined.tsx"]);
});

test("font: the same consumer build ships different bytes after the font changes", async () => {
  const consumer = copyConsumer("font");
  const pinned = "3c4568e3482d5f2a40866b139a76be135c726c2d5e9c815f45279c0d95f0bc22";
  expect(fontSha256(cleanFont)).toBe(pinned);

  mkdirSync(join(consumer.root, "public"));
  const changed = PROBE_FONT.replace("\n7E\n", "\n66\n");
  expect(changed).not.toBe(PROBE_FONT);
  writeFileSync(join(consumer.root, "public/probe.bdf"), changed);
  await buildConsumer(consumer);
  const builtFont = join(consumer.out, "probe.bdf");
  expect(readFileSync(builtFont, "utf8")).toBe(changed);
  expect(fontSha256(builtFont)).not.toBe(pinned);
}, 60_000);
