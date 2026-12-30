import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { everyFile, root } from "../../shared/package-files.fixture";

/**
 * Modules that read the document once, when they load: Base UI's layout effect and Floating UI's
 * client check keep a no-op when there is no document, and React DOM's client keeps its own check.
 * `bun test` shares loaded modules between files, so the first file that loads one decides it for
 * every file after it, whichever registers a DOM (`registerDom` in web/test/dom.ts).
 */
const readsDocumentOnLoad =
  /^(?:@base-ui\/|@floating-ui\/react|react-dom\/client$|@testing-library\/react$)/;
const isScript = (path: string) => /\.[cm]?[jt]sx?$/.test(path);
const loaderOf = (path: string) =>
  path.endsWith("x") ? "tsx" : path.endsWith(".ts") ? "ts" : "js";

function staticImports(file: string): { specifier: string; next?: string }[] {
  const scanned = new Bun.Transpiler({ loader: loaderOf(file) }).scanImports(
    readFileSync(file, "utf8")
  );
  return scanned
    .filter(({ kind }) => kind === "import-statement")
    .map(({ path: specifier }) => {
      if (!specifier.startsWith(".") && !specifier.startsWith("@legion/")) return { specifier };
      const next = Bun.resolveSync(specifier, dirname(file));
      return isScript(next) ? { specifier, next } : { specifier };
    });
}

/** Each chain of static imports, through the package and the workspace's packages, from `start`
 * to a module that reads the document when it loads. */
function documentReads(start: string): string[] {
  const chains: string[] = [];
  const first = join(root, start);
  const via = new Map<string, string[]>([[first, [start]]]);
  const pending = [first];
  for (let file = pending.shift(); file !== undefined; file = pending.shift()) {
    const chain = via.get(file) ?? [];
    for (const { specifier, next } of staticImports(file)) {
      if (readsDocumentOnLoad.test(specifier)) chains.push([...chain, specifier].join(" -> "));
      else if (next !== undefined && !via.has(next)) {
        via.set(next, [...chain, relative(root, next)]);
        pending.push(next);
      }
    }
  }
  return chains;
}

test("no test file loads a module that reads the document when it loads before its DOM", () => {
  const tests = everyFile().filter((path) => /\.test\.tsx?$/.test(path));
  expect(tests).toContain(relative(root, import.meta.path));
  const early = Object.fromEntries(
    tests.flatMap((path) => {
      const [chain] = documentReads(path);
      return chain === undefined ? [] : [[path, chain]];
    })
  );
  expect(early).toEqual({});
});

test("the scan follows a page module through the design system and passes over a later import", () => {
  expect(
    documentReads("web/src/receipt.tsx").some((chain) =>
      /^web\/src\/receipt\.tsx -> .* -> @base-ui\//.test(chain)
    )
  ).toBe(true);
  expect(documentReads("web/test/dom.ts")).toEqual([]);
});
