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

const TEXT_ROLE = "--color-ink-primary: var(--color-slate-900);";

const CHANGED_TEXT_ROLE = "--color-ink-primary: var(--color-slate-50);";

export interface ConsumerCopy {
  readonly root: string;
  readonly theme: string;
  readonly out: string;
}

export function copyConsumerTo(dir: string, transformTheme?: (css: string) => string): ConsumerCopy {
  const root = join(dir, "consumer");
  mkdirSync(root, { recursive: true });
  copyFileSync(join(PACKAGE, "package.json"), join(dir, "package.json"));
  const src = join(PACKAGE, "src");
  const themeInput = join(src, "theme.css");
  const theme = join(dir, "src/theme.css");
  cpSync(
    src,
    join(dir, "src"),
    transformTheme === undefined
      ? { recursive: true }
      : { recursive: true, filter: (file) => file !== themeInput }
  );
  if (transformTheme !== undefined) {
    writeFileSync(theme, transformTheme(readFileSync(themeInput, "utf8")), {
      flag: "wx",
      mode: statSync(themeInput).mode & 0o777,
    });
  }
  symlinkSync(join(PACKAGE, "node_modules"), join(dir, "node_modules"), "dir");
  for (const file of RUNTIME_FILES) {
    cpSync(join(CONSUMER, file), join(root, file), { recursive: true });
  }
  return { root, theme, out: join(dir, "dist") };
}

function withProbeFont(copy: ConsumerCopy, font: string): ConsumerCopy {
  mkdirSync(join(copy.root, "public"));
  writeFileSync(join(copy.root, "public/probe.bdf"), font);
  return copy;
}

function changedTextRole(source: string): string {
  const changed = source.replace(TEXT_ROLE, CHANGED_TEXT_ROLE);
  if (changed === source) throw new Error(`src/theme.css does not declare ${TEXT_ROLE}`);
  return changed;
}

function staticTheme(source: string): string {
  const changed = source.replace(/^@theme \{/gm, "@theme static {");
  if (changed === source) throw new Error("src/theme.css has no @theme block");
  return changed;
}

const VARIANTS: Readonly<Record<string, (dir: string) => ConsumerCopy>> = {
  clean: (dir) => withProbeFont(copyConsumerTo(dir), PROBE_FONT),
  "static-theme": (dir) => withProbeFont(copyConsumerTo(dir, staticTheme), PROBE_FONT),
  contrast: (dir) => copyConsumerTo(dir, changedTextRole),
  font: (dir) => withProbeFont(copyConsumerTo(dir), CHANGED_PROBE_FONT),
};

if (import.meta.main) {
  const [out] = process.argv.slice(2);
  if (out === undefined) throw new Error("usage: bun scripts/instrument-builds.ts <out>");
  const scratch = mkdtempSync(join(tmpdir(), "design-instrument-builds-"));
  try {
    for (const [name, stage] of Object.entries(VARIANTS)) {
      const copy = stage(join(scratch, name));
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
