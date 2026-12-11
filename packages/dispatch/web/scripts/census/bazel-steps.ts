/** The test targets of `packages/dispatch` and `packages/proof-editor` that run a command of the
 *  two packages, read out of their `BUILD.bazel` files: each call of the Bun macros
 *  `bun_script_test` and `bun_test` (`bazel/bun/defs.bzl`) and of `harness_test`
 *  (`bazel/sh/defs.bzl`) but one tagged `manual`.
 *
 *  CI runs each of them: every test target of the graph is held by a unit of some job, which the
 *  every-test-target-in-a-unit case of `.github/scripts/ci-bazel-jobs.test.sh` holds, so a job runs
 *  the target where a change reaches it. So a target here is a CI step of the Bazel form, as a
 *  workflow step's `run:` is one, and the census reads both: the `scripts` group's first kind of
 *  place, and `scripts/check-programs.ts`'s programs CI compiles.
 *
 *  The reader takes a target's command from seven of its attributes, each written as a literal:
 *  `name`, `script`, `directory` and `src` a string (`script` may be `None`), `bun_args`,
 *  `command` and `tags` a list of strings. Any other form of one of those seven (a variable, a
 *  concatenation, a `glob`, a call inside a list comprehension) is refused by name: the reader
 *  evaluates no Starlark, and a command it cannot read would make the census pass over a step it
 *  never saw. It reads no other attribute. The command is the macro's own, restated from
 *  `bazel/bun/defs.bzl` and `bazel/sh/defs.bzl`:
 *
 *  - `bun_script_test`: `command` where given, else `bun run <script, else name> <bun_args...>`.
 *  - `bun_test`: `bun run <script> <bun_args...>`, `script` being `test` where not given, and
 *    `bun test <bun_args...>` where `script = None`.
 *  - `harness_test`: `bash <package>/<src>` from the repository root, where src is a file of the
 *    package; a src of another package (`//...`) runs no command of the two packages, so the
 *    reader takes none from it.
 *
 *  The Bun macros run from `directory` where given (a path from the repository's root, `.` the
 *  root itself), else from the directory of their `BUILD.bazel`. */
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";

/** The two packages whose `BUILD.bazel` files the reader reads, repository-relative. */
export const BAZEL_PACKAGES = ["packages/dispatch", "packages/proof-editor"] as const;

/** The macros whose calls are targets the reader reads (bazel/bun/defs.bzl, bazel/sh/defs.bzl). */
const MACROS = ["bun_script_test", "bun_test", "harness_test"] as const;
type Macro = (typeof MACROS)[number];

/** The attributes the reader takes a command from; it reads no other. */
const READ = new Set(["name", "script", "directory", "src", "bun_args", "command", "tags"]);

/** One target: where it stands, the command it runs and the directory it runs that from. */
export interface BazelStep {
  /** The `BUILD.bazel` file, repository-relative. */
  readonly build: string;
  /** The target's label, `//<package>:<name>`. */
  readonly label: string;
  /** The directory the command runs from, repository-relative; `""` is the root. */
  readonly directory: string;
  /** The command's words, as the macro passes them. */
  readonly words: readonly string[];
}

/** What the reader read: the targets, and each package whose `BUILD.bazel` it found none of. */
export interface BazelSteps {
  readonly steps: readonly BazelStep[];
  readonly missing: readonly string[];
}

/** A Starlark value the reader takes: a string, `None`, or a list of strings. */
type Literal = string | null | readonly string[];

/** Whether `value` is a list: `Array.isArray` narrows no readonly array out of a union. */
function isList(value: Literal | undefined): value is readonly string[] {
  return Array.isArray(value);
}

/** The text of `source` with each comment blanked out, its strings left whole, so an index into
 *  one is an index into the other. */
function withoutComments(source: string): string {
  let out = "";
  let quote: string | null = null;
  for (let index = 0; index < source.length; index++) {
    const char = source[index];
    if (quote !== null) {
      out += char;
      if (char === "\\" && index + 1 < source.length) out += source[++index];
      else if (char === quote) quote = null;
    } else if (char === "#") {
      while (index < source.length && source[index] !== "\n") {
        out += " ";
        index++;
      }
      if (index < source.length) out += "\n";
    } else {
      if (char === '"' || char === "'") quote = char;
      out += char;
    }
  }
  return out;
}

/** The index of the bracket that closes the one at `at` in `source`, which holds no comment. */
function closing(source: string, at: number): number {
  let depth = 0;
  for (let index = at; index < source.length; index++) {
    const char = source[index];
    if (char === '"' || char === "'") {
      for (index++; index < source.length && source[index] !== char; index++) {
        if (source[index] === "\\") index++;
      }
    } else if (char === "(" || char === "[" || char === "{") depth++;
    else if ((char === ")" || char === "]" || char === "}") && --depth === 0) return index;
  }
  throw new Error(`a bracket at ${at} is never closed`);
}

/** The top-level arguments of a call's text between its parentheses, split at their commas. */
function callArguments(text: string): string[] {
  const parts: string[] = [];
  let start = 0;
  for (let index = 0; index < text.length; index++) {
    const char = text[index];
    if (char === '"' || char === "'") {
      for (index++; index < text.length && text[index] !== char; index++) {
        if (text[index] === "\\") index++;
      }
    } else if (char === "(" || char === "[" || char === "{") {
      index = closing(text, index);
    } else if (char === ",") {
      parts.push(text.slice(start, index));
      start = index + 1;
    }
  }
  parts.push(text.slice(start));
  return parts.map((part) => part.trim()).filter((part) => part !== "");
}

/** The value of one plain string literal, `"..."` or `'...'` with no prefix and no third quote,
 *  else undefined. */
function stringLiteral(text: string): string | undefined {
  const match = /^(["'])((?:\\.|(?!\1)[^\\\n])*)\1$/s.exec(text);
  if (match === null || text.startsWith('"""') || text.startsWith("'''")) return undefined;
  return match[2].replace(/\\(.)/g, (_, escaped: string) =>
    escaped === "n" ? "\n" : escaped === "t" ? "\t" : escaped
  );
}

/** The literal `text` writes, or undefined where it writes anything else. */
function literal(text: string): Literal | undefined {
  if (text === "None") return null;
  const string = stringLiteral(text);
  if (string !== undefined) return string;
  if (!text.startsWith("[") || closing(text, 0) !== text.length - 1) return undefined;
  const items = callArguments(text.slice(1, -1)).map(stringLiteral);
  return items.every((item): item is string => item !== undefined) ? items : undefined;
}

/** The target one call of `macro` writes, or what the reader refuses in it. */
function readCall(
  build: string,
  pkg: string,
  macro: Macro,
  text: string
): BazelStep | null | { refused: string } {
  const values = new Map<string, Literal>();
  for (const argument of callArguments(text)) {
    const match = /^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*([\s\S]*)$/.exec(argument);
    if (match === null) return { refused: `${macro} takes a positional argument, ${argument}` };
    const [, key, value] = match;
    if (!READ.has(key)) continue;
    const read = literal(value.trim());
    if (read === undefined) return { refused: `${macro}'s ${key} is no literal: ${value.trim()}` };
    values.set(key, read);
  }
  const name = values.get("name");
  if (typeof name !== "string") return { refused: `${macro} has no string name` };
  const refuse = (what: string) => ({ refused: `${macro} ${name}: ${what}` });
  const tags = values.get("tags") ?? [];
  if (!isList(tags)) return refuse("its tags are no list");
  if (tags.includes("manual")) return null;
  const directory = macro === "harness_test" ? "" : (values.get("directory") ?? pkg);
  if (typeof directory !== "string") return refuse("its directory is no string");
  const bunArgs = values.get("bun_args") ?? [];
  if (!isList(bunArgs)) return refuse("its bun_args are no list");
  const script = values.get("script");
  if (isList(script)) return refuse("its script is no string");
  let words: readonly string[];
  if (macro === "bun_script_test") {
    const command = values.get("command");
    if (command !== undefined && command !== null) {
      if (!isList(command)) return refuse("its command is no list");
      if (script !== undefined || bunArgs.length > 0) {
        return refuse("command replaces script and bun_args, and it names them too");
      }
      words = command;
    } else {
      words = ["bun", "run", typeof script === "string" ? script : name, ...bunArgs];
    }
  } else if (macro === "harness_test") {
    const src = values.get("src");
    if (typeof src !== "string" || src.startsWith("//")) return null;
    words = ["bash", posix.join(pkg, src)];
  } else {
    if (values.has("command")) return refuse("bun_test takes no command");
    const bunScript: string | null = values.has("script") ? (script ?? null) : "test";
    words =
      bunScript === null ? ["bun", "test", ...bunArgs] : ["bun", "run", bunScript, ...bunArgs];
  }
  return {
    build,
    label: `//${pkg}:${name}`,
    directory: directory === "." ? "" : directory.replace(/\/+$/, ""),
    words,
  };
}

/** The targets of the two packages' `BUILD.bazel` files in the repository at `repoRoot`. A
 *  package with no `BUILD.bazel` is in `missing`; a target the reader cannot read throws, naming
 *  its file and what it refused. */
export function bazelSteps(repoRoot: string): BazelSteps {
  const steps: BazelStep[] = [];
  const missing: string[] = [];
  const refused: string[] = [];
  for (const pkg of BAZEL_PACKAGES) {
    const build = `${pkg}/BUILD.bazel`;
    let source: string;
    try {
      source = withoutComments(readFileSync(join(repoRoot, build), "utf8"));
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      missing.push(pkg);
      continue;
    }
    const call = new RegExp(`(?<![A-Za-z0-9_."'])(${MACROS.join("|")})\\s*\\(`, "g");
    for (const found of source.matchAll(call)) {
      const open = (found.index ?? 0) + found[0].length - 1;
      const read = readCall(
        build,
        pkg,
        found[1] as Macro,
        source.slice(open + 1, closing(source, open))
      );
      if (read === null) continue;
      if ("refused" in read) refused.push(`${build}: ${read.refused}`);
      else steps.push(read);
    }
  }
  if (refused.length > 0) {
    throw new Error(`the Bazel targets cannot be read: ${refused.join("; ")}`);
  }
  return { steps, missing };
}
