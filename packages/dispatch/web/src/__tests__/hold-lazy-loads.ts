import { beforeAll } from "bun:test";
import { readFileSync } from "node:fs";
import { basename, dirname, extname, join } from "node:path";
import { plugin } from "bun";

const SOURCES = join(import.meta.dir, "..");

const LAZY_IMPORT = /(?<!typeof\s+)(?<![\w$.])import\(\s*(["'])([^"']+)\1\s*\)/g;

const SCRIPT_EXTENSIONS: ReadonlySet<string> = new Set([
  ".js",
  ".mjs",
  ".cjs",
  ".jsx",
  ".ts",
  ".mts",
  ".cts",
  ".tsx",
]);

function holdSeconds(text: string | undefined): string {
  if (text === undefined || text === "") return "1";
  if (!/^\d+$/.test(text)) {
    throw new Error(`DISPATCH_COLD_HOLD_MS is a whole number of milliseconds, not ${text}`);
  }
  return String(Number(text) / 1000);
}

function lazilyLoaded(): Set<string> {
  const held = new Set<string>();
  for (const relative of new Bun.Glob("**/*.{ts,tsx}").scanSync(SOURCES)) {
    if (basename(relative).includes(".test.") || relative.split("/").includes("__tests__")) {
      continue;
    }
    const file = join(SOURCES, relative);
    for (const [, , specifier] of readFileSync(file, "utf8").matchAll(LAZY_IMPORT)) {
      const path = Bun.resolveSync(specifier, dirname(file));
      if (SCRIPT_EXTENSIONS.has(extname(path))) held.add(path);
    }
  }
  if (held.size === 0) throw new Error(`no module under ${SOURCES} is loaded lazily`);
  return held;
}

const seconds = holdSeconds(process.env.DISPATCH_COLD_HOLD_MS);
const held = lazilyLoaded();
const paths = [...held].map((path) => path.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
const filter = new RegExp(`^(?:${paths.join("|")})$`);

beforeAll(() => {
  plugin({
    name: "hold lazy loads",
    setup(build) {
      build.onLoad({ filter }, async ({ path }) => {
        const status = await Bun.spawn(["sleep", seconds], { stdout: "ignore" }).exited;
        if (status !== 0) {
          throw new Error(`sleep ${seconds} exited ${status}, so ${path} was not held`);
        }
        return { contents: readFileSync(path, "utf8") };
      });
    },
  });
});
