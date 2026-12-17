/**
 * The census group `design`: the design rules of `@legion/design/checks` over the app's source,
 * which `bun run census:ui` runs.
 *
 * It reads the scripts (`.ts`, `.tsx`) and stylesheets (`.css`) git tracks under
 * packages/dispatch/web/src, packages/proof-editor/src and packages/design/src, but no test file:
 * a name with `.test.`, `.spec.`, `.e2e.` or `fixture`, or a file under a directory `__tests__`,
 * `tests`, `fixtures` or `__fixtures__`. Their classes compile against the app's stylesheet,
 * packages/dispatch/web/src/styles.css, and a value may name the tokens that file and the
 * package's theme, packages/design/src/theme.css, declare.
 *
 * The pending list is the lines of the files of packages/dispatch/web/scripts/design-pending, one
 * entry each: a path from the repository's root, a directory ending in `/` or one file. A finding
 * in a file an entry covers is printed under each entry that covers it and fails nothing; every
 * other finding is a hit. A missing or empty pending directory holds no entry. The group is
 * scoped: with `--paths <prefix>` it reads only the files under those prefixes, and every finding
 * there is a hit, pending or not.
 *
 * It prints the pending findings, then the files that draw the package's card header, row and
 * tooltip, then, where a held path has a finding, how to fix it, and counts each rule's findings
 * and each pending entry's.
 */

import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { designRuleNames, designViolations, themeTokens } from "@legion/design/checks";
import ts from "typescript";

import type { CensusGroup, CensusHit } from "../census";
import { git } from "../git";

const ROOTS = ["packages/dispatch/web/src", "packages/proof-editor/src", "packages/design/src"];
const STYLESHEET = "packages/dispatch/web/src/styles.css";
const THEME = "packages/design/src/theme.css";
const PENDING = "packages/dispatch/web/scripts/design-pending";
const MARK = "design-allow";
/** The package's compositions and control whose callers the browser checks read from the census. */
const DRAWN = ["CardHeader", "Row", "Tooltip"];

/** What the group prints when a held path has a finding: how to fix it, where the reader is. */
const FIX_ADVICE =
  "fix: write each held finding with a class of the scale its rule names; a deliberate exception " +
  "is `// design-allow <rule>: <reason>` on the line above it, which the reviewer reads. The " +
  "pending list (web/scripts/design-pending) only shrinks: nobody adds an entry, and an entry " +
  "goes once `bun run census:ui -- --paths <entry>` prints no finding for it";

const SOURCE = /\.(tsx?|css)$/;
const TEST_NAME = /\.(test|spec|e2e)\.|fixture/;
const TEST_DIRECTORIES = new Set(["__tests__", "tests", "fixtures", "__fixtures__"]);

/** Whether `entry`, a directory ending in `/` or a path, covers `path`. */
const covers = (entry: string, path: string) =>
  entry.endsWith("/") ? path.startsWith(entry) : path === entry || path.startsWith(`${entry}/`);

/** Whether `path` is a source file the group reads, not a test's. */
function isSource(path: string): boolean {
  const parts = path.split("/");
  return (
    SOURCE.test(path) &&
    !TEST_NAME.test(parts.at(-1) ?? "") &&
    !parts.slice(0, -1).some((part) => TEST_DIRECTORIES.has(part))
  );
}

/** Each entry of the pending list, with the name of the file that holds it, in the files' order. */
function pendingEntries(root: string): { file: string; entry: string }[] {
  let names: string[];
  try {
    names = readdirSync(join(root, PENDING));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }
  return names
    .filter((name) => name.endsWith(".txt"))
    .sort()
    .flatMap((file) =>
      readFileSync(join(root, PENDING, file), "utf8")
        .split("\n")
        .map((line) => line.trim())
        .filter((entry) => entry !== "")
        .map((entry) => ({ file, entry }))
    );
}

/** For each name of DRAWN, the files that import it from `@legion/design` and draw it as JSX. */
function drawnBy(files: readonly { path: string; text: string }[]): Map<string, string[]> {
  const callers = new Map(DRAWN.map((name) => [name, [] as string[]]));
  for (const file of files) {
    if (!file.path.endsWith(".tsx") || !file.text.includes("@legion/design")) continue;
    const source = ts.createSourceFile(file.path, file.text, ts.ScriptTarget.Latest, true);
    const locals = new Map<string, string>();
    for (const statement of source.statements) {
      if (
        !ts.isImportDeclaration(statement) ||
        !ts.isStringLiteral(statement.moduleSpecifier) ||
        !statement.moduleSpecifier.text.startsWith("@legion/design")
      ) {
        continue;
      }
      const bindings = statement.importClause?.namedBindings;
      if (bindings === undefined || !ts.isNamedImports(bindings)) continue;
      for (const element of bindings.elements) {
        const imported = (element.propertyName ?? element.name).text;
        if (DRAWN.includes(imported)) locals.set(element.name.text, imported);
      }
    }
    const drawn = new Set<string>();
    const visit = (node: ts.Node) => {
      if (
        (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
        ts.isIdentifier(node.tagName)
      ) {
        const imported = locals.get(node.tagName.text);
        if (imported !== undefined) drawn.add(imported);
      }
      ts.forEachChild(node, visit);
    };
    if (locals.size > 0) visit(source);
    for (const name of drawn) callers.get(name)?.push(file.path);
  }
  return callers;
}

const group: CensusGroup = {
  name: "design",
  scoped: true,
  async run(repoRoot, { paths }) {
    const listed = await git(["ls-files", "-z", "--", ...ROOTS], repoRoot);
    const files = listed
      .split("\0")
      .filter(
        (path) =>
          isSource(path) && (paths.length === 0 || paths.some((prefix) => covers(prefix, path)))
      )
      .map((path) => ({ path, text: readFileSync(join(repoRoot, path), "utf8") }));
    if (files.length === 0) return { filesRead: 0, hits: [], counts: {} };

    const theme = themeTokens(
      readFileSync(join(repoRoot, THEME), "utf8"),
      readFileSync(join(repoRoot, STYLESHEET), "utf8")
    );
    const violations = await designViolations(files, theme, join(repoRoot, STYLESHEET));
    const entries = paths.length > 0 ? [] : pendingEntries(repoRoot);

    const hits: CensusHit[] = [];
    for (const violation of violations) {
      if (entries.some(({ entry }) => covers(entry, violation.file))) continue;
      hits.push({
        path: violation.file,
        detail: `line ${violation.line}: ${violation.rule}: ${violation.text}: ${violation.says}`,
      });
    }
    const counts: Record<string, number> = {};
    for (const name of [...(await designRuleNames()), MARK]) {
      counts[`rule ${name}`] = violations.filter(({ rule }) => rule === name).length;
    }
    for (const { file, entry } of entries) {
      const covered = violations.filter((violation) => covers(entry, violation.file));
      for (const { file: path, line, rule, text } of covered) {
        console.log(`pending ${entry} ${path}: line ${line}: ${rule}: ${text}`);
      }
      counts[`pending ${file} ${entry}`] = covered.length;
    }
    for (const [name, callers] of drawnBy(files)) {
      console.log(`callers of ${name}: ${callers.length > 0 ? callers.join(", ") : "none"}`);
    }
    if (hits.length > 0) console.log(FIX_ADVICE);
    return { filesRead: files.length, hits, counts };
  },
};

export default group;
