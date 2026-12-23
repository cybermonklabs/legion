import { expect, test } from "bun:test";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { extname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { compile } from "@tailwindcss/node";
import { Scanner } from "@tailwindcss/oxide";
import { missingBuiltClasses } from "./classes-in-build-css";
import { COLOR_FAMILIES, rawColorOffenders } from "./raw-color-pattern";

const SRC = join(import.meta.dir, "../src");
const TAILWIND = fileURLToPath(import.meta.resolve("tailwindcss/index.css"));

/** The component files the package draws with: every script of `ui`, `forms` and
 *  `compositions` but their tests. */
function componentFiles(): string[] {
  return ["ui", "forms", "compositions"].flatMap((folder) =>
    readdirSync(join(SRC, folder))
      .filter((name) => /\.tsx?$/.test(name) && !/\.test\.tsx?$/.test(name))
      .map((name) => join(SRC, folder, name))
  );
}

/** The CSS Tailwind builds for a stylesheet whose sources are its own folder's and the ones its
 *  imports name, as an app's build does. */
async function buildCss(stylesheet: string, base: string, candidates: readonly string[] = []) {
  const compiler = await compile(stylesheet, { base, onDependency: () => {} });
  const root =
    compiler.root === "none"
      ? []
      : [{ base, negated: false, pattern: "**/*", ...(compiler.root ?? {}) }];
  const scanner = new Scanner({ sources: [...root, ...compiler.sources] });
  return compiler.build([...scanner.scan(), ...candidates]);
}

// An app outside the package draws the package's components but writes none of their classes
// itself: the package's theme must hand the app's build every class its components draw with.
test("an app that imports the package's theme builds every class the package's components write", async () => {
  const app = mkdtempSync(join(tmpdir(), "design-consumer-"));
  try {
    const stylesheet = `@import ${JSON.stringify(TAILWIND)};\n@import ${JSON.stringify(join(SRC, "theme.css"))};\n`;
    const scanner = new Scanner({ sources: [] });
    const written = new Set(
      componentFiles().flatMap((file) =>
        scanner
          .getCandidatesWithPositions({
            content: readFileSync(file, "utf8"),
            extension: extname(file).slice(1),
          })
          .map(({ candidate }) => candidate)
      )
    );
    const everyClass = await buildCss(stylesheet, app, [...written]);
    const classes = [...written].filter(
      (candidate) => missingBuiltClasses(everyClass, [candidate]).length === 0
    );
    const appCss = await buildCss(stylesheet, app);
    expect(missingBuiltClasses(appCss, classes)).toEqual([]);
  } finally {
    rmSync(app, { force: true, recursive: true });
  }
});

// A theme change recolours every component that names a token; a palette step keeps its own
// colour in every theme.
test("the package's components name each colour by a theme token, never a palette step", () => {
  const step = new RegExp(`-(?:${COLOR_FAMILIES.join("|")})-\\d+\\b`);
  const found = componentFiles().flatMap((file) =>
    rawColorOffenders(readFileSync(file, "utf8"))
      .filter(({ text }) => step.test(text))
      .map(({ line, text }) => `${relative(SRC, file)}:${line}: ${text}`)
  );
  expect(found).toEqual([]);
});
