/**
 * The census group `design`: the design rules of `@legion/design/checks` over the app's source,
 * which `bun run census:ui` runs.
 *
 * It reads the scripts (`.js`, `.jsx`, `.ts`, `.tsx`, with their `c` and `m` forms) and stylesheets
 * (`.css`) git tracks under packages/dispatch/web/src and packages/proof-editor/src that exist in
 * the working tree, but no test file: the spec leaves out only the foundation's own source,
 * packages/design/src, and test files. A test file is one the app's build leaves out as one
 * (web/tsconfig.app.json): a name with `.test.`, `.spec.`, `.e2e.`, `.coverage.`, `fixture` or
 * `-in-build`, or a file under a directory `__tests__`; and a file under a directory `fixtures`
 * or `__fixtures__`, which holds the data tests read and which the app never imports. Their classes compile against the app's
 * stylesheet, packages/dispatch/web/src/styles.css, which alone of them defines theme tokens, and
 * a value may name the tokens that file and the package's theme, packages/design/src/theme.css,
 * declare.
 *
 * The pending list is the lines of the files of packages/dispatch/web/design-pending, one
 * entry each: a path from the repository's root, a directory ending in `/` or one file. A finding
 * in a file an entry covers is printed under each entry that covers it and fails nothing; every
 * other finding is a hit. A missing or empty pending directory holds no entry. The group is
 * scoped: with `--paths <prefix>` it reads only the files under those prefixes, and every finding
 * there is a hit, pending or not.
 *
 * It prints the pending findings and the files that draw the package's card header, row and
 * tooltip, and counts each rule's findings and each pending entry's. After the hits it prints how
 * to fix them, and after a run that read no file, the roots a prefix must be under.
 */

import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { designRuleNames, designViolations, themeTokens } from "@legion/design/checks";
import ts from "typescript";

import type { CensusGroup, CensusHit } from "../census";
import { git } from "../git";

const ROOTS = ["packages/dispatch/web/src", "packages/proof-editor/src"];
const STYLESHEET = "packages/dispatch/web/src/styles.css";
const THEME = "packages/design/src/theme.css";
const PENDING = "packages/dispatch/web/design-pending";
const MARK = "design-allow";
/** The package's compositions and control whose callers the browser checks read from the census. */
const DRAWN = ["CardHeader", "Row", "Tooltip"];

/** What the group prints after its hits: how to fix them, where the reader of a failed run is. */
const FIX_ADVICE = [
  "fix: write each held finding with a class of the scale its rule names (the rule's words end each hit line), and choose between whole classes rather than building one",
  "fix: a deliberate exception is a comment `// design-allow <rule>: <reason>` on the line above the finding, which silences one finding of that rule and which the reviewer reads; the typography plugin's `prose` needs one at each use",
  "fix: the pending list (web/design-pending) only shrinks: nobody adds an entry, and an entry goes once `bun run census:ui -- --paths <entry>` prints no finding of its owner's",
];
const NOTHING_READ = `fix: a --paths prefix names files under the roots the group reads: ${ROOTS.join(", ")}`;

const SOURCE = /\.([cm]?[jt]sx?|css)$/;
const TEST_NAME = /\.(test|spec|e2e|coverage)\.|fixture|-in-build/;
const TEST_DIRECTORIES = new Set(["__tests__", "fixtures", "__fixtures__"]);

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

function componentAt(node: ts.Node): string | undefined {
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if (ts.isFunctionDeclaration(parent) && parent.name !== undefined) return parent.name.text;
    if (
      (ts.isArrowFunction(parent) || ts.isFunctionExpression(parent)) &&
      ts.isVariableDeclaration(parent.parent) &&
      ts.isIdentifier(parent.parent.name)
    ) {
      return parent.parent.name.text;
    }
  }
  return undefined;
}

function drawnBy(
  files: readonly { path: string; text: string }[],
  handHeaders: ReadonlyMap<string, ReadonlySet<number>>
) {
  const callers = new Map(DRAWN.map((name) => [name, [] as string[]]));
  const components = new Set<string>();
  for (const file of files) {
    const headers = handHeaders.get(file.path);
    if (
      !/\.[cm]?[jt]sx?$/.test(file.path) ||
      (headers === undefined && !file.text.includes("@legion/design"))
    ) {
      continue;
    }
    const source = ts.createSourceFile(file.path, file.text, ts.ScriptTarget.Latest, true);
    const locals = new Map<string, string>();
    const namespaces = new Set<string>();
    for (const statement of source.statements) {
      if (
        !ts.isImportDeclaration(statement) ||
        !ts.isStringLiteral(statement.moduleSpecifier) ||
        !/^@legion\/design(?:\/|$)/.test(statement.moduleSpecifier.text) ||
        statement.importClause?.isTypeOnly
      ) {
        continue;
      }
      const bindings = statement.importClause?.namedBindings;
      if (bindings === undefined) continue;
      if (ts.isNamespaceImport(bindings)) {
        namespaces.add(bindings.name.text);
        continue;
      }
      for (const element of bindings.elements) {
        if (element.isTypeOnly) continue;
        const imported = (element.propertyName ?? element.name).text;
        if (DRAWN.includes(imported)) locals.set(element.name.text, imported);
      }
    }
    const drawn = new Set<string>();
    const visit = (node: ts.Node) => {
      if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
        const line = source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
        if (headers?.has(line)) {
          const component = componentAt(node);
          components.add(
            `component with hand-drawn header: ${file.path}:${line}${component === undefined ? "" : ` ${component}`}`
          );
        }
        const tag = node.tagName;
        const imported = ts.isIdentifier(tag)
          ? locals.get(tag.text)
          : ts.isPropertyAccessExpression(tag) &&
              ts.isIdentifier(tag.expression) &&
              namespaces.has(tag.expression.text) &&
              DRAWN.includes(tag.name.text)
            ? tag.name.text
            : undefined;
        if (imported !== undefined) {
          drawn.add(imported);
          if (imported !== "Tooltip") {
            const component = componentAt(node);
            components.add(
              `component drawing ${imported}: ${file.path}:${line}${component === undefined ? "" : ` ${component}`}`
            );
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    if (locals.size > 0 || namespaces.size > 0 || headers !== undefined) visit(source);
    for (const name of drawn) callers.get(name)?.push(file.path);
  }
  return { callers, components };
}

const group: CensusGroup = {
  name: "design",
  scoped: true,
  async run(repoRoot, { paths }) {
    const listed = await git(["ls-files", "-z", "--", ...ROOTS], repoRoot);
    // A tracked file the working tree has deleted (git's index keeps it until the deletion is
    // staged, and jj's until `jj new`) is gone from the change, so it is not read.
    const files = listed
      .split("\0")
      .filter(
        (path) =>
          isSource(path) &&
          (paths.length === 0 || paths.some((prefix) => covers(prefix, path))) &&
          existsSync(join(repoRoot, path))
      )
      .map((path) => ({ path, text: readFileSync(join(repoRoot, path), "utf8") }));
    if (files.length === 0) return { filesRead: 0, hits: [], counts: {}, advice: [NOTHING_READ] };

    const theme = themeTokens(
      readFileSync(join(repoRoot, THEME), "utf8"),
      readFileSync(join(repoRoot, STYLESHEET), "utf8")
    );
    const violations = await designViolations(
      files,
      theme,
      join(repoRoot, STYLESHEET),
      [STYLESHEET],
      repoRoot
    );
    const entries = paths.length > 0 ? [] : pendingEntries(repoRoot);

    const handHeaders = new Map<string, Set<number>>();
    const hits: CensusHit[] = [];
    for (const violation of violations) {
      if (violation.rule === "handHeader") {
        const lines = handHeaders.get(violation.file) ?? new Set<number>();
        lines.add(violation.line);
        handHeaders.set(violation.file, lines);
      }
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
    const inventory = drawnBy(files, handHeaders);
    for (const [name, callers] of inventory.callers) {
      console.log(`callers of ${name}: ${callers.length > 0 ? callers.join(", ") : "none"}`);
    }
    for (const component of inventory.components) console.log(component);
    for (const { path, text } of files) {
      const mark =
        /^\s*(?:\/\/|(?:\{\s*)?\/\*)\s*design-allow handHeader:\s*(.+?)\s*(?:\*\/\s*\}?)?$/;
      text.split("\n").forEach((line, index) => {
        const reason = mark.exec(line)?.[1];
        if (reason !== undefined && /[\p{L}\p{N}]/u.test(reason)) {
          console.log(`unchanged header: ${path}:${index + 2} ${reason}`);
        }
      });
    }
    return { filesRead: files.length, hits, counts, advice: hits.length > 0 ? FIX_ADVICE : [] };
  },
};

export default group;
