/**
 * The census group `scripts`: each script of packages/dispatch and packages/proof-editor has
 * a place.
 *
 * The items are each tracked file of the two packages with a directory named `scripts` or `tools`
 * in its path, and each key of `scripts` in their two package.json files. The group prints each
 * item with every place it finds, in the order of the four kinds, and has a hit for each item
 * with none:
 *
 * 1. A CI step runs it: a `run:` of a workflow under .github/workflows, with the text of each
 *    shell script under .github/scripts that the step runs, or the command of a test target of
 *    the two packages' BUILD.bazel files (../bazel-steps.ts reads them: every test target is in a
 *    unit of some job, so a job runs it), with the same scripts. A file item's path, from the
 *    repository root or from the step's directory, is the first argument of a runner, or the step
 *    runs `bun run <name>` in the package's directory, or it runs the package script's own
 *    command there.
 * 2. Another item that has a place runs it: a package script's command, a line of a shell file,
 *    or a command passed to a spawn or exec call, runs it; or a TypeScript file loads it through
 *    an import, `new URL("<relative>", import.meta.url)` or `join`/`resolve` from its own
 *    directory; or the file reads the item's directory, imports its entries and keeps the item's
 *    name. This kind is applied until no item gets a new place.
 * 3. A test that CI runs imports it or names its path in a string, or loads it through tracked
 *    support modules in the test directories, following relative runtime imports and re-exports.
 *    Runtime imports/re-exports and `new URL` or `join`/`resolve` paths from a support module's
 *    own directory place items; other string literals do not. Constructed paths do not establish
 *    support-import edges.
 * 4. A guide of its package (README.md, AGENTS.md or docs/*.md), or a rule of the testing guide
 *    (each docs/testing/*.md file), names its command: `bun run <name>`, a runner with the
 *    file's path, or `bun run` of a package script whose command runs the file.
 *
 * Every command the group reads is split into the program it starts and that program's
 * arguments by the shell's rules, through the wrappers `exec`, `env`, `timeout`, `nice` and
 * `time` and the script of .github/scripts that runs the command it is given. A run is
 * only the program `bun` with the arguments `run <name>`, or a runner (`bun`, `bash`, `sh`,
 * `node` or `python3`) with the item's path as its first argument. The group follows no variable
 * and evaluates one value only: in a shell file it reads, `$(dirname "${BASH_SOURCE[0]}")` at the
 * start of a word, before the file's first `cd`, is the file's own directory, so the word is a
 * path from the repository root. Any other word that holds an expansion names nothing, and after
 * a `cd` to such a word a command's relative paths name nothing either.
 *
 * The group is scoped: with `--paths <prefix>` it reports only the items under those prefixes, a
 * package script under its package.json, and fails where they cover none. It reads kinds 1, 2 and
 * 4 whole. Of kind 3 it parses only the tests and support modules that can place a reported item
 * or an item that runs one: those whose path or text names that item's file, or a support module
 * that loads one, the way a specifier, a built path or a literal names a file, with the text read
 * both as written and with its string escapes decoded.
 */
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import ts from "typescript";
import { BAZEL_PACKAGES, bazelSteps } from "../bazel-steps";
import type { CensusGroup, CensusHit } from "../census";

const PACKAGES = ["packages/dispatch", "packages/proof-editor"];
const TEST_DIRECTORIES = [
  "packages/dispatch/web/src/",
  "packages/dispatch/e2e/__tests__/",
  "packages/proof-editor/src/tests/",
  "packages/proof-editor/tests/",
];
const TEST_FILE = /\.test\.tsx?$/;
/** A guide's path below its package. */
const GUIDE = /(^|\/)(README|AGENTS)\.md$|(^|\/)docs\/[^/]+\.md$/;
/** The rules of the testing guide, which both packages follow. */
const SHARED_GUIDE_RULES = /^docs\/testing\/[^/]+\.md$/;
const WORKFLOW = /^\.github\/workflows\/[^/]+\.ya?ml$/;
const CI_SCRIPTS = ".github/scripts/";
/** The script of .github/scripts that runs a command it is given:
 *  `bun_test_run.py <name> <command> …`. */
const BUN_TEST_RUN = ".github/scripts/bun_test_run.py";
const SHELL_SHEBANG = /^#![^\n]*\b(?:ba)?sh\b/;
const SCRIPT_FILE = /\.[cm]?[jt]sx?$/;

/** The programs whose first argument is a file they run. */
const RUNNERS = new Set(["bun", "bash", "sh", "node", "python3"]);
/** The words that run the command after their own options. */
const WRAPPERS = new Set(["exec", "env", "timeout", "nice", "time"]);
/** The shell's words that may stand before a command's first word. */
const KEYWORDS = new Set([
  "if",
  "then",
  "else",
  "elif",
  "fi",
  "do",
  "done",
  "while",
  "until",
  "!",
  "{",
  "}",
  "esac",
]);
const ASSIGNMENT = /^[A-Za-z_][A-Za-z0-9_]*\+?=/;
/** A shell file's own directory: `$(dirname "${BASH_SOURCE[0]}")`, perhaps with `--`. */
const OWN_DIRECTORY = /\$\(dirname (?:-- )?"\$\{BASH_SOURCE\[0\]\}"\)/y;
const REDIRECT = /\d*(<<<|<<-|<<|<>|<&|>>|>&|>\||<|>)/y;
/** A word that names a path below the workspace, which is the repository root in CI. */
const WORKSPACE_PATH = /^"?\$\{?GITHUB_WORKSPACE\}?\/([^"$`\\\s]+)"?$/;

const SPAWN_CALLS = new Set([
  "Bun.spawn",
  "Bun.spawnSync",
  "spawn",
  "spawnSync",
  "execFile",
  "exec",
]);
const DIRECTORY_READS = new Set(["readdir", "readdirSync", "opendir", "opendirSync"]);
/** The commands that move the shell to another directory. */
const DIRECTORY_CHANGES = new Set(["cd", "pushd", "popd"]);

const NO_PLACE =
  "no CI step or test target runs it, no item with a place runs it, no test names it, and no guide of its package names its command";

/** A word of a command: its text as written, and its value with the quotes taken off, or null
 *  where it holds an expansion. `fromRoot` marks a value that starts with the directory of the
 *  shell file the word is in, so it is a path from the repository root. */
type Word = { raw: string; text: string | null; fromRoot?: true };
/** A simple command: the `NAME=value` words before it, its other words, and the directory a
 *  `cd` before it moved to, from where its text runs, or from the repository root where it starts
 *  with `/` (a `cd` from the file's own directory moved there): null where that directory is no
 *  literal path, so the command's relative paths name nothing. */
type Command = { assigns: string[]; words: Word[]; moved: string | null };

/** The index just past the bracket that closes the one at `at`. */
function closingIndex(source: string, at: number, open: string, close: string): number {
  let depth = 0;
  for (let index = at; index < source.length; index++) {
    const char = source[index];
    if (char === "\\") index++;
    else if (char === "'") {
      index = source.indexOf("'", index + 1);
      if (index < 0) return source.length;
    } else if (char === open) depth++;
    else if (char === close && --depth === 0) return index + 1;
  }
  return source.length;
}

/** `path`, from the repository root, with its `.` and `..` parts resolved: "" for the root, null
 *  where it leaves the repository. */
function inRepository(path: string): string | null {
  const normal = posix.normalize(path).replace(/(.)\/$/, "$1");
  if (normal === ".") return "";
  return normal === ".." || normal.startsWith("../") || normal.startsWith("/") ? null : normal;
}

/** Where a `cd` to `target` moves a shell that is at `moved`, in the form of `Command.moved`. */
function movedTo(moved: string | null, target: Word | undefined): string | null {
  const text = target?.text;
  if (text === undefined || text === null) return null;
  if (target?.fromRoot) {
    const path = inRepository(text);
    return path === null ? null : `/${path}`;
  }
  if (moved === null || !/^[^/~]/.test(text)) return null;
  if (!moved.startsWith("/")) return posix.join(moved, text);
  const path = inRepository(posix.join(moved.slice(1), text));
  return path === null ? null : `/${path}`;
}

/** The simple commands of a shell text, the commands of its substitutions included. `start` is
 *  where the text runs, from the directory its outermost text runs in. `own` is the directory,
 *  from the repository root, of the shell file the text is in, or null for a text of no file. */
function shellCommands(
  source: string,
  start: string | null = "",
  own: string | null = null
): Command[] {
  const commands: Command[] = [];
  let words: Word[] = [];
  let heredocs: { delimiter: string; tabs: boolean }[] = [];
  let moved = start;
  // The file's own directory names a path only until the shell moves: a relative BASH_SOURCE is
  // from the directory the file was started in.
  let ownDir = own;
  let at = 0;

  const endCommand = (): void => {
    let first = 0;
    while (first < words.length && KEYWORDS.has(words[first].raw)) first++;
    let program = first;
    while (program < words.length && ASSIGNMENT.test(words[program].raw)) program++;
    if (program < words.length) {
      const assigns = words.slice(first, program).map((word) => word.raw);
      commands.push({ assigns, words: words.slice(program), moved });
    }
    if (DIRECTORY_CHANGES.has(words[program]?.raw ?? "")) {
      moved = movedTo(
        moved,
        words.slice(program + 1).find((word) => !word.raw.startsWith("-"))
      );
      ownDir = null;
    }
    words = [];
  };

  /** Moves past the lines of each here-document that the line just ended opened. */
  const skipHeredocs = (): void => {
    for (const { delimiter, tabs } of heredocs) {
      while (at < source.length) {
        const end = source.indexOf("\n", at);
        const stop = end < 0 ? source.length : end;
        const line = source.slice(at, stop);
        at = stop + 1;
        if ((tabs ? line.replace(/^\t+/, "") : line) === delimiter) break;
      }
    }
    heredocs = [];
  };

  /** Moves past an expansion or a substitution, and reads a substitution's commands. */
  const skipExpansion = (): void => {
    const next = source[at + 1];
    if (source[at] === "`") {
      const end = source.indexOf("`", at + 1);
      const stop = end < 0 ? source.length : end;
      commands.push(...shellCommands(source.slice(at + 1, stop), moved, ownDir));
      at = stop + 1;
    } else if (next === "(") {
      const end = closingIndex(source, at + 1, "(", ")");
      commands.push(...shellCommands(source.slice(at + 2, end - 1), moved, ownDir));
      at = end;
    } else if (next === "{") {
      at = closingIndex(source, at + 1, "{", "}");
    } else if (next !== undefined && "@*#?$!-".includes(next)) {
      at += 2;
    } else {
      at++;
      while (at < source.length && /\w/.test(source[at])) at++;
    }
  };

  const readWord = (): Word => {
    const start = at;
    let text = "";
    let literal = true;
    let fromRoot = false;
    /** Moves past `$(dirname "${BASH_SOURCE[0]}")` at `at`, where it starts the word's value and
     *  the file's own directory still names a path, and takes that directory as the value. */
    const readOwnDirectory = (): boolean => {
      if (ownDir === null || text !== "" || !literal) return false;
      OWN_DIRECTORY.lastIndex = at;
      if (!OWN_DIRECTORY.test(source)) return false;
      at = OWN_DIRECTORY.lastIndex;
      text = ownDir;
      fromRoot = true;
      return true;
    };
    while (at < source.length) {
      const char = source[at];
      const next = source[at + 1];
      if (char === "\\") {
        if (next !== "\n") text += next ?? "";
        at += 2;
      } else if (char === "'") {
        const end = source.indexOf("'", at + 1);
        const stop = end < 0 ? source.length : end;
        text += source.slice(at + 1, stop);
        at = stop + 1;
      } else if (char === '"') {
        at++;
        while (at < source.length && source[at] !== '"') {
          const inner = source[at];
          const escaped = source[at + 1];
          if (inner === "\\" && escaped !== undefined && '$`"\\\n'.includes(escaped)) {
            if (escaped !== "\n") text += escaped;
            at += 2;
          } else if (inner === "$" || inner === "`") {
            if (inner === "`" || !readOwnDirectory()) {
              literal = false;
              skipExpansion();
            }
          } else {
            text += inner;
            at++;
          }
        }
        at++;
      } else if (char === "$" || char === "`" || ((char === "<" || char === ">") && next === "(")) {
        if (char !== "$" || !readOwnDirectory()) {
          literal = false;
          skipExpansion();
        }
      } else if (/[ \t\r\n;&|()<>]/.test(char)) {
        // A word ends only where the loop below moves on: at a space, a tab, a carriage return, a
        // newline, `;&|()`, or a `<` or `>`, which it reads as a redirect. Bash ends a word at no
        // other character, so a form feed, a vertical tab, a no-break space or a byte-order mark is
        // part of the word.
        break;
      } else {
        text += char;
        at++;
      }
    }
    const raw = source.slice(start, at);
    if (!literal) return { raw, text: null };
    return fromRoot ? { raw, text, fromRoot: true } : { raw, text };
  };

  while (at < source.length) {
    const turn = at;
    const char = source[at];
    REDIRECT.lastIndex = at;
    const redirect = source[at + 1] === "(" ? null : REDIRECT.exec(source);
    if (char === "\\" && source[at + 1] === "\n") {
      at += 2;
    } else if (char === " " || char === "\t" || char === "\r") {
      at++;
    } else if (char === "#") {
      const end = source.indexOf("\n", at);
      at = end < 0 ? source.length : end;
    } else if (char === "\n") {
      endCommand();
      at++;
      skipHeredocs();
    } else if (";&|()".includes(char)) {
      endCommand();
      at++;
    } else if (redirect) {
      at = REDIRECT.lastIndex;
      while (source[at] === " " || source[at] === "\t") at++;
      const target = readWord();
      const operator = redirect[1];
      if (operator === "<<" || operator === "<<-") {
        heredocs.push({ delimiter: target.text ?? target.raw, tabs: operator === "<<-" });
      }
    } else {
      words.push(readWord());
    }
    // Every branch above moves on; a stalled one fails here by name, not as a loop filling memory.
    if (at <= turn) {
      const code = source.codePointAt(turn)?.toString(16).toUpperCase().padStart(4, "0");
      const character = `${JSON.stringify(source[turn])} (U+${code})`;
      throw new Error(`the census's shell lexer stopped moving at index ${turn}, on ${character}`);
    }
  }
  endCommand();
  return commands;
}

/** The repository paths a word names, from each of `dirs`. */
function namedPaths(word: Word, dirs: readonly string[]): string[] {
  const workspace = WORKSPACE_PATH.exec(word.raw);
  if (workspace) return [posix.normalize(workspace[1])];
  const text = word.text;
  if (text === null || text === "" || text.startsWith("/")) return [];
  if (word.fromRoot) {
    const path = inRepository(text);
    return path === null ? [] : [path];
  }
  return dirs.map((dir) => posix.join(dir, text));
}

/** The directories a command's relative paths are from: each of `dirs`, past the `cd`s before
 *  the command. */
function commandDirs(command: Command, dirs: readonly string[]): string[] {
  const moved = command.moved;
  if (moved === null) return [];
  if (moved.startsWith("/")) return [moved.slice(1)];
  return dirs.map((dir) => (moved === "" ? dir : posix.join(dir, moved)));
}

/** A command's words from the program it starts: past the wrappers, each with its own options,
 *  `NAME=value` words (for `env`) and duration (for `timeout`), and past the two scripts of
 *  .github/scripts that run a command they are given, to where their usage puts the command. */
function programWords(command: Command, dirs: readonly string[]): Word[] {
  const here = commandDirs(command, dirs);
  let rest = command.words;
  while (rest.length > 0) {
    const wrapper = rest[0].raw;
    if (WRAPPERS.has(wrapper)) {
      let next = 1;
      const isOption = (word: Word): boolean =>
        word.raw.startsWith("-") || (wrapper === "env" && ASSIGNMENT.test(word.raw));
      while (next < rest.length && isOption(rest[next])) next++;
      if (wrapper === "timeout") next++;
      rest = rest.slice(next);
      continue;
    }
    const script = namedPaths(rest[0], here);
    if (script.includes(BUN_TEST_RUN)) rest = rest.slice(2);
    else return rest;
  }
  return rest;
}

/** Whether a step's command holds a package script's command: from the same directory, with the
 *  same `NAME=value` words and the same program, then the script's arguments, perhaps followed
 *  by more. */
function holds(step: Command, script: Command, dirs: readonly string[]): boolean {
  const stepWords = programWords(step, dirs);
  return (
    step.moved === script.moved &&
    script.assigns.every((assign) => step.assigns.includes(assign)) &&
    programWords(script, dirs).every((word, index) => stepWords[index]?.raw === word.raw)
  );
}

/** What a TypeScript file loads, names and runs. */
type TypeScriptReads = {
  /** The reference paths used by items and tests: relative import/re-export specifiers other
   *  than whole `import type`/`export type` declarations, resolved from the file's directory as
   *  written and with `.ts` and `.tsx` added, and paths built by `new URL` with `import.meta.url`
   *  or `join`/`resolve` from the file's own directory. Inline type-only bindings stay references. */
  loaded: string[];
  /** Relative runtime import/re-export paths, resolved as in `loaded`, to follow support modules.
   *  Type-only bindings and constructed paths do not establish import edges. */
  runtimeImports: string[];
  /** Runtime import/re-export paths and the constructed URL/join/resolve paths in `loaded`,
   *  used only to place items from reached support modules, never arbitrary string literals. */
  runtimeLoaded: string[];
  literals: string[];
  /** The commands passed directly to a spawn or exec call. */
  commands: Command[];
  /** Each directory that a string among a directory read's arguments names. */
  directories: string[];
  /** The suffixes of the file's `.endsWith("<suffix>")` calls. */
  suffixes: string[];
  dynamicImport: boolean;
};

/** `name` for an identifier, `owner.name` for a property of an identifier, `.name` for a
 *  property of any other expression. */
function nameOf(expression: ts.Expression): string {
  if (ts.isIdentifier(expression)) return expression.text;
  if (!ts.isPropertyAccessExpression(expression)) return "";
  const owner = ts.isIdentifier(expression.expression) ? expression.expression.text : "";
  return `${owner}.${expression.name.text}`;
}

function isImportMeta(node: ts.Node, properties: readonly string[]): boolean {
  return (
    ts.isPropertyAccessExpression(node) &&
    ts.isMetaProperty(node.expression) &&
    node.expression.keywordToken === ts.SyntaxKind.ImportKeyword &&
    properties.includes(node.name.text)
  );
}

/** The path that `new URL("<relative>", import.meta.url)`, or `join` or `resolve` of the file's
 *  own directory and string literals, builds. */
function builtPath(node: ts.Node, dir: string): string | null {
  if (ts.isNewExpression(node) && nameOf(node.expression) === "URL") {
    const [relative, base] = node.arguments ?? [];
    if (relative && base && ts.isStringLiteralLike(relative) && isImportMeta(base, ["url"])) {
      return posix.join(dir, relative.text);
    }
  }
  if (ts.isCallExpression(node) && /(^|\.)(join|resolve)$/.test(nameOf(node.expression))) {
    const [first, ...rest] = node.arguments;
    const ownDirectory =
      first !== undefined &&
      (isImportMeta(first, ["dir", "dirname"]) ||
        (ts.isIdentifier(first) && first.text === "__dirname"));
    if (ownDirectory && rest.every(ts.isStringLiteralLike)) {
      return posix.join(dir, ...rest.map((part) => part.text));
    }
  }
  return null;
}

function wordOf(node: ts.Expression): Word {
  return ts.isStringLiteralLike(node)
    ? { raw: node.text, text: node.text }
    : { raw: "", text: null };
}

/** The commands of a spawn or exec call: a string `exec` runs in a shell, an argument array, or
 *  a program and its argument array. */
function spawnCommands(call: ts.CallExpression, name: string): Command[] {
  const [first, second] = call.arguments;
  if (first && ts.isArrayLiteralExpression(first)) {
    return [{ assigns: [], words: first.elements.map(wordOf), moved: "" }];
  }
  if (!first || !ts.isStringLiteralLike(first)) return [];
  if (name === "exec") return shellCommands(first.text);
  const rest = second && ts.isArrayLiteralExpression(second) ? second.elements.map(wordOf) : [];
  return [{ assigns: [], words: [wordOf(first), ...rest], moved: "" }];
}

/** The text of `Bun.$`'s template, each interpolation an expansion. */
function templateText(template: ts.TemplateLiteral): string {
  if (ts.isNoSubstitutionTemplateLiteral(template)) return template.text;
  return (
    template.head.text + template.templateSpans.map((span) => `$_${span.literal.text}`).join("")
  );
}

function readTypeScript(path: string, text: string): TypeScriptReads {
  const dir = posix.dirname(path);
  const kind = path.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, false, kind);
  const reads: TypeScriptReads = {
    loaded: [],
    runtimeImports: [],
    runtimeLoaded: [],
    literals: [],
    commands: [],
    directories: [],
    suffixes: [],
    dynamicImport: false,
  };
  const addImport = (specifier: ts.Node | undefined, runtime = true): void => {
    if (specifier && ts.isStringLiteralLike(specifier) && /^\.\.?\//.test(specifier.text)) {
      const target = posix.join(dir, specifier.text);
      const tsPath = `${target}.ts`;
      const tsxPath = `${target}.tsx`;
      reads.loaded.push(target, tsPath, tsxPath);
      if (runtime) {
        reads.runtimeImports.push(target, tsPath, tsxPath);
        reads.runtimeLoaded.push(target, tsPath, tsxPath);
      }
    }
  };
  /** Each string among a directory read's arguments, from the file's directory, and each path
   *  built there, with no trailing `/`. */
  const addDirectories = (node: ts.Node): void => {
    const named = ts.isStringLiteralLike(node) ? posix.join(dir, node.text) : builtPath(node, dir);
    if (named !== null) reads.directories.push(named.replace(/\/+$/, ""));
    ts.forEachChild(node, addDirectories);
  };
  const visit = (node: ts.Node): void => {
    if (ts.isStringLiteralLike(node)) reads.literals.push(node.text);
    if (ts.isImportDeclaration(node) && !node.importClause?.isTypeOnly) {
      const bindings = node.importClause?.namedBindings;
      addImport(
        node.moduleSpecifier,
        node.importClause?.name !== undefined ||
          !bindings ||
          !ts.isNamedImports(bindings) ||
          bindings.elements.length === 0 ||
          bindings.elements.some((binding) => !binding.isTypeOnly)
      );
    }
    if (ts.isExportDeclaration(node) && !node.isTypeOnly) {
      const clause = node.exportClause;
      addImport(
        node.moduleSpecifier,
        !clause ||
          !ts.isNamedExports(clause) ||
          clause.elements.length === 0 ||
          clause.elements.some((binding) => !binding.isTypeOnly)
      );
    }
    const built = builtPath(node, dir);
    if (built !== null) {
      reads.loaded.push(built);
      reads.runtimeLoaded.push(built);
    }
    if (ts.isCallExpression(node)) {
      const name = nameOf(node.expression);
      const method = name.slice(name.lastIndexOf(".") + 1);
      const [first] = node.arguments;
      if (node.expression.kind === ts.SyntaxKind.ImportKeyword) {
        reads.dynamicImport = true;
        addImport(first);
      } else if (SPAWN_CALLS.has(name)) {
        reads.commands.push(...spawnCommands(node, name));
      } else if (DIRECTORY_READS.has(method)) {
        node.arguments.forEach(addDirectories);
      } else if (
        method === "endsWith" &&
        name.includes(".") &&
        first &&
        ts.isStringLiteralLike(first)
      ) {
        reads.suffixes.push(first.text);
      }
    }
    if (ts.isTaggedTemplateExpression(node) && nameOf(node.tag) === "Bun.$") {
      reads.commands.push(...shellCommands(templateText(node.template)));
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return reads;
}

/** The package a path is in. */
function packageOf(path: string): string {
  const found = PACKAGES.find((pkg) => path.startsWith(`${pkg}/`));
  if (found === undefined) throw new Error(`${path} is in neither package`);
  return found;
}

function scriptItem(pkg: string, name: string): string {
  return `${pkg}/package.json script ${name}`;
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** The name a specifier, a built path or a literal names `path` by: its file name, less the `.ts`
 *  or `.tsx` a specifier may leave out. */
function specifierName(path: string): string {
  return posix.basename(path).replace(/\.tsx?$/, "");
}

/** A backslash escape a string or template literal can hold: `\x` and two hex digits, `\u` with
 *  braces or four hex digits, a legacy octal escape, a line continuation, or any other character
 *  escaped. */
const STRING_ESCAPE =
  /\\(?:x([0-9a-fA-F]{2})|u\{([0-9a-fA-F]+)\}|u([0-9a-fA-F]{4})|([0-3][0-7]{0,2}|[4-7][0-7]?)|(\r\n|[\n\r\u2028\u2029])|([\s\S]))/g;
const SINGLE_ESCAPES: Readonly<Record<string, string>> = {
  b: "\b",
  f: "\f",
  n: "\n",
  r: "\r",
  t: "\t",
  v: "\v",
};

/** `text` with each escape of `STRING_ESCAPE` decoded as TypeScript decodes it in a literal. */
function unescaped(text: string): string {
  return text.replace(STRING_ESCAPE, (raw, hex, braced, unicode, octal, continuation, other) => {
    if (hex !== undefined) return String.fromCharCode(Number.parseInt(hex, 16));
    if (unicode !== undefined) return String.fromCharCode(Number.parseInt(unicode, 16));
    if (braced !== undefined) {
      const point = Number.parseInt(braced, 16);
      return point <= 0x10ffff ? String.fromCodePoint(point) : raw;
    }
    if (octal !== undefined) return String.fromCharCode(Number.parseInt(octal, 8));
    if (continuation !== undefined) return "";
    return SINGLE_ESCAPES[other] ?? other;
  });
}

/** Whether one of a file's spellings names one of `names` where a specifier, a built path or a
 *  literal would: right after a `/`, a quote or a backtick. */
function namesOneOf(
  names: ReadonlySet<string>,
  spelled: (path: string) => readonly string[]
): (path: string) => boolean {
  if (names.size === 0) return () => false;
  const pattern = new RegExp(`[/"'\`](?:${[...names].map(escapeRegExp).join("|")})`);
  return (path) => spelled(path).some((spelling) => pattern.test(spelling));
}

/** `bun run <name>` as whole words. */
function bunRunPattern(name: string): RegExp {
  return new RegExp(`\\bbun\\s+run\\s+${escapeRegExp(name)}(?![\\w:-])`);
}

/** A runner with a file's path, from its package or the repository root, as its first argument. */
function runnerPattern(path: string, pkg: string): RegExp {
  const paths = [path.slice(pkg.length + 1), path].map(escapeRegExp).join("|");
  const runners = [...RUNNERS].join("|");
  return new RegExp(`\\b(?:${runners})\\s+(?:\\./)?(?:${paths})(?![\\w./-])`);
}

function trackedFiles(repoRoot: string): string[] {
  const git = Bun.spawnSync(["git", "ls-files", "-z"], { cwd: repoRoot });
  if (git.exitCode !== 0) throw new Error(`git ls-files failed: ${git.stderr.toString()}`);
  return git.stdout.toString().split("\0").filter(Boolean);
}

type Step = { name?: unknown; run?: unknown; "working-directory"?: unknown };
type Defaults = { run?: { "working-directory"?: unknown } };
type Job = { defaults?: Defaults; steps?: Step[] };
type Workflow = { defaults?: Defaults; jobs?: Record<string, Job> };

/** The first of a step's, its job's and its workflow's working directories, from the root. */
function stepDirectory(...candidates: unknown[]): string {
  const dir = candidates.find((candidate) => typeof candidate === "string");
  return typeof dir === "string"
    ? posix.normalize(dir).replace(/\/+$/, "").replace(/^\.$/, "")
    : "";
}

/** A word of a target's command as the shell would read it back: as it is where it holds only
 *  characters the shell takes literally, else in single quotes. */
function shellWord(word: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(word) ? word : `'${word.replaceAll("'", `'\\''`)}'`;
}

const group: CensusGroup = {
  name: "scripts",
  scoped: true,
  async run(repoRoot, { paths }) {
    const texts = new Map<string, string>();
    const read = (path: string): string => {
      const text = texts.get(path) ?? readFileSync(join(repoRoot, path), "utf8");
      texts.set(path, text);
      return text;
    };
    /** A file the shell runs: by its `.sh` name, else by its shebang. */
    const isShellFile = (path: string): boolean =>
      path.endsWith(".sh") || SHELL_SHEBANG.test(read(path));
    const tracked = trackedFiles(repoRoot);
    const trackedSet = new Set(tracked);

    const fileItems = tracked.filter(
      (path) =>
        PACKAGES.some((pkg) => path.startsWith(`${pkg}/`)) &&
        posix
          .dirname(path)
          .split("/")
          .some((part) => part === "scripts" || part === "tools")
    );
    const fileItemSet = new Set(fileItems);
    const scripts = new Map<string, { pkg: string; name: string; commands: Command[] }>();
    for (const pkg of PACKAGES) {
      const manifest = JSON.parse(read(`${pkg}/package.json`)) as {
        scripts?: Record<string, string>;
      };
      for (const [name, command] of Object.entries(manifest.scripts ?? {})) {
        scripts.set(scriptItem(pkg, name), { pkg, name, commands: shellCommands(command) });
      }
    }
    const items = [...fileItems, ...scripts.keys()];
    const reported = items.filter((item) => {
      const script = scripts.get(item);
      const path = script === undefined ? item : `${script.pkg}/package.json`;
      return (
        paths.length === 0 ||
        paths.some((prefix) =>
          prefix.endsWith("/")
            ? path.startsWith(prefix)
            : path === prefix || path.startsWith(`${prefix}/`)
        )
      );
    });
    if (paths.length > 0 && reported.length === 0) {
      throw new Error(`no item is under --paths ${paths.join(" ")}`);
    }

    const places = new Map(items.map((item) => [item, new Set<string>()]));
    const addPlace = (item: string, place: string): boolean => {
      const found = places.get(item);
      if (found === undefined || found.has(place)) return false;
      found.add(place);
      return true;
    };
    /** Each item's targets: the items it runs (kind 2). */
    const runs = new Map<string, Set<string>>();
    const addRun = (runner: string, target: string): void => {
      if (runner === target) return;
      const targets = runs.get(runner) ?? new Set<string>();
      targets.add(target);
      runs.set(runner, targets);
    };

    /** The items a command runs: a file item that a runner's first argument names from one of
     *  `dirs`, and each package script that `bun run <name>` names in a directory the command
     *  may run in: each of `starts`, where its shell may start, past the `cd`s before it. */
    const ran = (
      command: Command,
      dirs: readonly string[],
      starts: readonly string[]
    ): string[] => {
      const [program, first, name] = programWords(command, dirs);
      if (program === undefined || first === undefined) return [];
      const found = RUNNERS.has(program.raw)
        ? namedPaths(first, commandDirs(command, dirs)).filter((path) => fileItemSet.has(path))
        : [];
      if (program.raw === "bun" && first.text === "run" && name?.text) {
        for (const cwd of new Set(commandDirs(command, starts))) {
          const script = scriptItem(cwd, name.text);
          if (PACKAGES.includes(cwd) && scripts.has(script)) found.push(script);
        }
      }
      return found;
    };

    /** The shell script under .github/scripts that a command runs: its program, or the first
     *  argument of `bash` or `sh`. */
    const ciScript = (command: Command, dirs: readonly string[]): string | null => {
      const [program, first] = programWords(command, dirs);
      const target = program?.raw === "bash" || program?.raw === "sh" ? first : program;
      if (target === undefined) return null;
      const path = namedPaths(target, commandDirs(command, dirs)).find(
        (candidate) => candidate.startsWith(CI_SCRIPTS) && trackedSet.has(candidate)
      );
      if (path === undefined || path.endsWith(".py")) return null;
      return isShellFile(path) ? path : null;
    };

    /** Each shell script of .github/scripts, read into commands once for each directory a step
     *  runs it from. */
    const scriptCommands = new Map<string, Command[]>();
    const commandsOf = (path: string, moved: string | null): Command[] => {
      const key = `${moved ?? "\0"}\n${path}`;
      const found =
        scriptCommands.get(key) ?? shellCommands(read(path), moved, posix.dirname(path));
      scriptCommands.set(key, found);
      return found;
    };

    // Kind 1: each step with a `run:`, and each test target's command, and each shell script of
    // .github/scripts it runs, in turn. `where` names the step: its workflow and name, or its
    // BUILD.bazel and label.
    const placeStep = (where: string, dir: string, run: string): void => {
      const dirs = dir === "" ? [""] : [dir, ""];
      const sources: { script: string | null; commands: Command[] }[] = [
        { script: null, commands: shellCommands(run) },
      ];
      const followed = new Set<string>();
      for (let index = 0; index < sources.length; index++) {
        const { script, commands } = sources[index];
        const place = `kind 1: ${where}${script === null ? "" : `, ${script}`}`;
        for (const command of commands) {
          for (const item of ran(command, dirs, [dir])) addPlace(item, place);
          const next = ciScript(command, dirs);
          if (next !== null && !followed.has(next)) {
            followed.add(next);
            sources.push({ script: next, commands: commandsOf(next, command.moved) });
          }
        }
        for (const [item, own] of scripts) {
          if (own.pkg !== dir || own.commands.length === 0) continue;
          const held = commands.some((_, start) =>
            own.commands.every((part, offset) => {
              const command = commands[start + offset];
              return command !== undefined && holds(command, part, dirs);
            })
          );
          if (held) addPlace(item, place);
        }
      }
    };
    for (const path of tracked.filter((file) => WORKFLOW.test(file))) {
      const workflow = Bun.YAML.parse(read(path)) as Workflow | null;
      for (const job of Object.values(workflow?.jobs ?? {})) {
        for (const step of job.steps ?? []) {
          if (typeof step.run !== "string") continue;
          const dir = stepDirectory(
            step["working-directory"],
            job.defaults?.run?.["working-directory"],
            workflow?.defaults?.run?.["working-directory"]
          );
          const name = typeof step.name === "string" ? step.name : `Run ${step.run.split("\n")[0]}`;
          placeStep(`${path}, "${name}"`, dir, step.run);
        }
      }
    }
    // The Bazel form's steps: a test target of the two packages runs its command from its
    // directory, as a step's `run:` runs from its working directory.
    const { steps, missing } = bazelSteps(repoRoot);
    for (const pkg of BAZEL_PACKAGES) if (!missing.includes(pkg)) read(`${pkg}/BUILD.bazel`);
    for (const step of steps) {
      placeStep(
        `${step.build}, ${step.label}`,
        step.directory,
        step.words.map(shellWord).join(" ")
      );
    }

    // Kind 2: what each item runs. A package script's paths are from its package; a file's,
    // from its package or the repository root.
    for (const [item, script] of scripts) {
      const dirs = [script.pkg];
      for (const command of script.commands) {
        for (const target of ran(command, dirs, dirs)) addRun(item, target);
      }
    }
    for (const path of fileItems) {
      const pkg = packageOf(path);
      const dirs = [pkg, ""];
      const commands: Command[] = [];
      if (SCRIPT_FILE.test(path)) {
        const reads = readTypeScript(path, read(path));
        const loaded = [...reads.loaded];
        // A file of a directory it reads, which it imports when its name passes the filter.
        if (reads.dynamicImport) {
          const kept = fileItems.filter(
            (file) =>
              reads.directories.includes(posix.dirname(file)) &&
              reads.suffixes.some((suffix) => file.endsWith(suffix))
          );
          loaded.push(...kept);
        }
        for (const target of loaded) if (fileItemSet.has(target)) addRun(path, target);
        commands.push(...reads.commands);
      } else if (isShellFile(path)) {
        commands.push(...shellCommands(read(path), "", posix.dirname(path)));
      }
      for (const command of commands) {
        for (const target of ran(command, dirs, dirs)) addRun(path, target);
      }
    }

    const tests = tracked.filter(
      (path) => TEST_FILE.test(path) && TEST_DIRECTORIES.some((dir) => path.startsWith(dir))
    );
    /** A module a test loads at runtime whose own loads place items, so kind 3 follows it. */
    const isSupport = (path: string): boolean =>
      trackedSet.has(path) &&
      SCRIPT_FILE.test(path) &&
      !TEST_FILE.test(path) &&
      !fileItemSet.has(path) &&
      TEST_DIRECTORIES.some((dir) => path.startsWith(dir));
    const supportReads = new Map<string, TypeScriptReads>();
    const supportOf = (path: string): TypeScriptReads => {
      const support = supportReads.get(path) ?? readTypeScript(path, read(path));
      supportReads.set(path, support);
      return support;
    };
    let placing = tests;
    let follows = isSupport;
    if (paths.length > 0) {
      // Kind 2 places a reported item from each item that runs it, so those need kind 3 too.
      const needed = new Set(reported);
      for (let grew = true; grew; ) {
        grew = false;
        for (const [runner, targets] of runs) {
          if (needed.has(runner) || ![...targets].some((target) => needed.has(target))) continue;
          needed.add(runner);
          grew = true;
        }
      }
      const placed = new Set([...needed].filter((item) => fileItemSet.has(item)));
      const names = new Set([...placed].map(specifierName));
      // A file's path counts, since a specifier of `..` alone names a file by a directory of the
      // path it is written in. A literal spells a path with its characters or with escapes, and
      // the parse reads the path the escapes spell, so a text with a backslash counts decoded too.
      const spellings = new Map<string, readonly string[]>();
      const spelled = (path: string): readonly string[] => {
        const found = spellings.get(path);
        if (found !== undefined) return found;
        const text = read(path);
        const spelling = text.includes("\\") ? [path, text, unescaped(text)] : [path, text];
        spellings.set(path, spelling);
        return spelling;
      };
      // A support module counts once its parse shows it loads a placed file or imports a support
      // module that counts.
      const relevant = new Set<string>();
      const supports = tracked.filter(isSupport);
      let naming = namesOneOf(names, spelled);
      for (let grew = true; grew; naming = namesOneOf(names, spelled)) {
        grew = false;
        for (const path of supports) {
          if (relevant.has(path) || !naming(path)) continue;
          const support = supportOf(path);
          if (
            support.runtimeLoaded.some((target) => placed.has(target)) ||
            support.runtimeImports.some((target) => relevant.has(target))
          ) {
            relevant.add(path);
            names.add(specifierName(path));
            grew = true;
          }
        }
      }
      placing = tests.filter(naming);
      follows = (path) => relevant.has(path);
    }
    for (const test of placing) {
      const pkg = packageOf(test);
      const reads = readTypeScript(test, read(test));
      const named = [
        ...reads.loaded,
        ...reads.literals.flatMap((literal) => [
          posix.join(pkg, literal),
          posix.normalize(literal),
          ...(/^\.\.?\//.test(literal) ? [posix.join(posix.dirname(test), literal)] : []),
        ]),
      ];
      for (const path of named) if (fileItemSet.has(path)) addPlace(path, `kind 3: ${test}`);
      const sources = [reads];
      const followed = new Set<string>();
      for (let index = 0; index < sources.length; index++) {
        for (const path of sources[index].runtimeImports) {
          if (followed.has(path) || !follows(path)) continue;
          followed.add(path);
          const support = supportOf(path);
          for (const target of support.runtimeLoaded) {
            if (fileItemSet.has(target)) addPlace(target, `kind 3: ${test}`);
          }
          sources.push(support);
        }
      }
    }

    // Kind 4: a guide of the item's package names its command.
    const sharedGuides = tracked.filter((path) => SHARED_GUIDE_RULES.test(path));
    for (const pkg of PACKAGES) {
      const guides = tracked.filter(
        (path) => path.startsWith(`${pkg}/`) && GUIDE.test(path.slice(pkg.length + 1))
      );
      guides.push(...sharedGuides);
      const ownScripts = [...scripts].filter(([, script]) => script.pkg === pkg);
      for (const guide of guides) {
        const text = read(guide);
        const named = ownScripts.filter(([, script]) => bunRunPattern(script.name).test(text));
        for (const [item] of named) addPlace(item, `kind 4: ${guide}`);
        for (const path of fileItems.filter((file) => file.startsWith(`${pkg}/`))) {
          const byScript = named.some(([item]) => runs.get(item)?.has(path));
          if (byScript || runnerPattern(path, pkg).test(text)) addPlace(path, `kind 4: ${guide}`);
        }
      }
    }

    // Kind 2, until no item gets a new place: a runner gives a place once it has one.
    for (let grew = true; grew; ) {
      grew = false;
      for (const [runner, targets] of runs) {
        if (places.get(runner)?.size === 0) continue;
        for (const target of targets) grew = addPlace(target, `kind 2: ${runner}`) || grew;
      }
    }

    const hits: CensusHit[] = [];
    for (const item of reported) {
      const found = [...(places.get(item) ?? [])].sort();
      console.log(`${item}: ${found.length > 0 ? found.join("; ") : "none"}`);
      if (found.length > 0) continue;
      const script = scripts.get(item);
      hits.push(
        script === undefined
          ? { path: item, detail: `has no place: ${NO_PLACE}` }
          : {
              path: `${script.pkg}/package.json`,
              detail: `script ${script.name} has no place: ${NO_PLACE}`,
            }
      );
    }
    return {
      filesRead: texts.size,
      hits,
      counts: {
        items: reported.length,
        placed: reported.length - hits.length,
        unplaced: hits.length,
      },
    };
  },
};

export default group;
