import { readFileSync } from "node:fs";
import { join } from "node:path";

export const BAZEL_PACKAGES = ["packages/dispatch", "packages/proof-editor"] as const;

const MACROS = ["bun_script_test", "bun_test", "planted_fault_tests"] as const;
type Macro = (typeof MACROS)[number];

const READ = new Set(["name", "script", "directory", "bun_args", "command", "tags"]);

export interface BazelStep {
  readonly build: string;
  readonly label: string;
  readonly directory: string;
  readonly words: readonly string[];
}

export interface BazelSteps {
  readonly steps: readonly BazelStep[];
  readonly missing: readonly string[];
}

type Literal = string | null | readonly string[];

function isList(value: Literal | undefined): value is readonly string[] {
  return Array.isArray(value);
}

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

function stringLiteral(text: string): string | undefined {
  const match = /^(["'])((?:\\.|(?!\1)[^\\\n])*)\1$/s.exec(text);
  if (match === null || text.startsWith('"""') || text.startsWith("'''")) return undefined;
  return match[2].replace(/\\(.)/g, (_, escaped: string) =>
    escaped === "n" ? "\n" : escaped === "t" ? "\t" : escaped
  );
}

function literal(text: string): Literal | undefined {
  if (text === "None") return null;
  const string = stringLiteral(text);
  if (string !== undefined) return string;
  if (!text.startsWith("[") || closing(text, 0) !== text.length - 1) return undefined;
  const items = callArguments(text.slice(1, -1)).map(stringLiteral);
  return items.every((item): item is string => item !== undefined) ? items : undefined;
}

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
  const directory = values.get("directory") ?? pkg;
  if (typeof directory !== "string") return refuse("its directory is no string");
  const bunArgs = values.get("bun_args") ?? [];
  if (!isList(bunArgs)) return refuse("its bun_args are no list");
  const script = values.get("script");
  if (isList(script)) return refuse("its script is no string");
  let words: readonly string[];
  if (macro === "bun_script_test" || macro === "planted_fault_tests") {
    const command = values.get("command");
    if (command !== undefined && command !== null) {
      if (!isList(command)) return refuse("its command is no list");
      if (script !== undefined || bunArgs.length > 0) {
        return refuse("command replaces script and bun_args, and it names them too");
      }
      words = command;
    } else if (macro === "planted_fault_tests") {
      return refuse("it requires a command");
    } else {
      words = ["bun", "run", typeof script === "string" ? script : name, ...bunArgs];
    }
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
