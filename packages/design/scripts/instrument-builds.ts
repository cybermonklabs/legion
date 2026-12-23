import {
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
import { join, resolve } from "node:path";
import { build } from "vite";

// The consumer page's builds that consumer/instruments.test.ts reads, each under `<out>/<name>`:
// `clean`, the page with the probe font in public/; `contrast`, the page with the theme's light
// text role changed; `font`, the page with a changed probe font. Bazel builds them in an action
// (//packages/design:dist), so no build runs inside the test's own time. Outside Bazel, run
// `bun scripts/instrument-builds.ts dist` in packages/design before the test.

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

/** A copy of the consumer page under `dir`, as a package of its own: the runtime files, the
 *  package's manifest and sources, and its node_modules linked. */
export function copyConsumerTo(dir: string): ConsumerCopy {
  const root = join(dir, "consumer");
  mkdirSync(root, { recursive: true });
  copyFileSync(join(PACKAGE, "package.json"), join(dir, "package.json"));
  cpSync(join(PACKAGE, "src"), join(dir, "src"), { recursive: true });
  symlinkSync(join(PACKAGE, "node_modules"), join(dir, "node_modules"), "dir");
  for (const file of RUNTIME_FILES) {
    cpSync(join(CONSUMER, file), join(root, file), { recursive: true });
  }
  return { root, theme: join(dir, "src/theme.css"), out: join(dir, "dist") };
}

function withProbeFont({ root }: ConsumerCopy, font: string): void {
  mkdirSync(join(root, "public"));
  writeFileSync(join(root, "public/probe.bdf"), font);
}

function withChangedTextRole({ theme }: ConsumerCopy): void {
  const source = readFileSync(theme, "utf8");
  const changed = source.replace(TEXT_ROLE, CHANGED_TEXT_ROLE);
  if (changed === source) throw new Error(`${theme} does not declare ${TEXT_ROLE}`);
  writeFileSync(theme, changed);
}

const VARIANTS: Readonly<Record<string, (copy: ConsumerCopy) => void>> = {
  clean: (copy) => withProbeFont(copy, PROBE_FONT),
  contrast: withChangedTextRole,
  font: (copy) => withProbeFont(copy, CHANGED_PROBE_FONT),
};

if (import.meta.main) {
  const [out] = process.argv.slice(2);
  if (out === undefined) throw new Error("usage: bun scripts/instrument-builds.ts <out>");
  const scratch = mkdtempSync(join(tmpdir(), "design-instrument-builds-"));
  try {
    for (const [name, change] of Object.entries(VARIANTS)) {
      const copy = copyConsumerTo(join(scratch, name));
      change(copy);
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
