import {
  copyFileSync,
  cpSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { build } from "vite";

const PACKAGE = join(import.meta.dir, "..");
const CONSUMER = join(PACKAGE, "consumer");
const RUNTIME_FILES = ["consumer.css", "index.html", "main.tsx", "pages"];

export const BUILDS = join(PACKAGE, "dist");

export const PROBE_FONT = [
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

export const CHANGED_PROBE_FONT = PROBE_FONT.replace("\n7E\n", "\n66\n");

const TEXT_ROLE = "--color-text: var(--color-slate-900);";

const CHANGED_TEXT_ROLE = "--color-text: var(--color-slate-50);";

export interface ConsumerCopy {
  readonly root: string;
  readonly theme: string;
  readonly out: string;
}

export function copyConsumerTo(dir: string, { contrast = false } = {}): ConsumerCopy {
  const root = join(dir, "consumer");
  mkdirSync(root, { recursive: true });
  copyFileSync(join(PACKAGE, "package.json"), join(dir, "package.json"));
  const src = join(PACKAGE, "src");
  const themeInput = join(src, "theme.css");
  const theme = join(dir, "src/theme.css");
  cpSync(
    src,
    join(dir, "src"),
    contrast ? { recursive: true, filter: (file) => file !== themeInput } : { recursive: true }
  );
  if (contrast) writeContrastTheme(themeInput, theme);
  symlinkSync(join(PACKAGE, "node_modules"), join(dir, "node_modules"), "dir");
  for (const file of RUNTIME_FILES) {
    cpSync(join(CONSUMER, file), join(root, file), { recursive: true });
  }
  return { root, theme, out: join(dir, "dist") };
}

function withProbeFont({ root }: ConsumerCopy, font: string): void {
  mkdirSync(join(root, "public"));
  writeFileSync(join(root, "public/probe.bdf"), font);
}

function writeContrastTheme(input: string, output: string): void {
  const source = readFileSync(input, "utf8");
  const changed = source.replace(TEXT_ROLE, CHANGED_TEXT_ROLE);
  if (changed === source) throw new Error(`${input} does not declare ${TEXT_ROLE}`);
  writeFileSync(output, changed, { flag: "wx", mode: statSync(input).mode & 0o777 });
}

const VARIANTS = ["clean", "contrast", "font"] as const;

if (import.meta.main) {
  const [out] = process.argv.slice(2);
  if (out === undefined) throw new Error("usage: bun scripts/instrument-builds.ts <out>");
  const scratch = mkdtempSync(join(tmpdir(), "design-instrument-builds-"));
  try {
    for (const name of VARIANTS) {
      const copy = copyConsumerTo(join(scratch, name), { contrast: name === "contrast" });
      if (name !== "contrast") withProbeFont(copy, name === "font" ? CHANGED_PROBE_FONT : PROBE_FONT);
      await build({
        configFile: join(CONSUMER, "vite.config.ts"),
        root: copy.root,
        build: { outDir: resolve(out, name), emptyOutDir: true },
        logLevel: "silent",
      });
    }
  } finally {
    rmSync(scratch, { force: true, recursive: true });
  }
}
