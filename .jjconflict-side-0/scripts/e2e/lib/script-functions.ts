import { accessSync, constants, mkdirSync, readFileSync, realpathSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories";

export function scriptFunctions(...paths: string[]): (name: string) => string {
  const scripts = paths.map((path) => readFileSync(path, "utf8"));
  const shown = paths.map((path) => relative(dirname(import.meta.dir), path)).join(" or ");
  return (name) => {
    const definition = new RegExp(`^${name}\\(\\) \\{(?:.*\\}$|[\\s\\S]*?\\n\\}$)`, "m");
    for (const script of scripts) {
      const found = definition.exec(script);
      if (found !== null) return found[0];
    }
    throw new Error(`${shown} defines no ${name}()`);
  };
}

export function scriptAssignments(path: string): (name: string) => string {
  const script = readFileSync(path, "utf8");
  const shown = relative(dirname(import.meta.dir), path);
  return (name) => {
    const found = new RegExp(`^${name}=(?:'[\\s\\S]*?'|\\(\\n[\\s\\S]*?\\n\\)|.*)$`, "m").exec(
      script
    );
    if (found === null) throw new Error(`${shown} assigns no ${name}`);
    return found[0];
  };
}

const definition = /^([A-Za-z_][A-Za-z0-9_]*)\(\) \{/gm;
const sourced =
  /^\s*\. ".*?\/(packages\/[A-Za-z0-9_.-]+\/scripts\/lib\/[A-Za-z0-9_.-]+\.sh|lib\/[A-Za-z0-9_.-]+\.sh)"\s*$/gm;
const repositoryRoot = join(import.meta.dir, "..", "..", "..");

export function sourcedLibraries(...paths: string[]): string[] {
  const read = new Set<string>();
  const pending = [...paths];
  for (let path = pending.pop(); path !== undefined; path = pending.pop()) {
    if (read.has(path)) continue;
    read.add(path);
    for (const found of readFileSync(path, "utf8").matchAll(sourced)) {
      const library = found[1];
      pending.push(
        library.startsWith("packages/")
          ? join(repositoryRoot, library)
          : join(import.meta.dir, library.slice("lib/".length))
      );
    }
  }
  return [...read];
}

export function nameMissingHelpers(...paths: string[]): string {
  const names = new Set<string>();
  for (const path of sourcedLibraries(...paths)) {
    for (const found of readFileSync(path, "utf8").matchAll(definition)) names.add(found[1]);
  }
  return `exec {harness_stderr}>&2
command_not_found_handle() {
  case " ${[...names].join(" ")} " in
    *" $1 "*) printf 'harness: no definition for %s\\n' "$1" >&"$harness_stderr" ;;
  esac
  return 127
}`;
}

export function expectNoMissingHelpers(...outputs: string[]): void {
  const named = outputs.flatMap((out) =>
    [...out.matchAll(/harness: no definition for (\S+)/g)].map((found) => found[1])
  );
  const missing = [...new Set(named)];
  if (missing.length > 0) {
    throw new Error(
      `the harness neither extracts nor stubs ${missing.join(", ")}, which the functions it ` +
        "extracts call: add each one beside them"
    );
  }
}

export function shellQuote(text: string): string {
  return `'${text.replaceAll("'", "'\\''")}'`;
}

const plainPath = /^[A-Za-z0-9_./-]+$/;

export function plainPathDirectories(prefix: string): TemporaryDirectoryMaker {
  const bases: [string, () => string][] = [
    ["os.tmpdir()", () => realpathSync(tmpdir())],
    [
      "scripts/e2e/.cache/test-paths",
      () => join(realpathSync(join(import.meta.dir, "..")), ".cache", "test-paths"),
    ],
  ];
  const answers: string[] = [];
  for (const [name, resolve] of bases) {
    try {
      const root = resolve();
      if (!plainPath.test(root)) {
        answers.push(`${name} is ${root}, which holds a character other than [A-Za-z0-9_./-]`);
        continue;
      }
      mkdirSync(root, { recursive: true });
      accessSync(root, constants.W_OK | constants.X_OK);
      return temporaryDirectories(prefix, { root });
    } catch (error) {
      answers.push(
        `${name} takes no directory: ${error instanceof Error ? error.message : String(error)}`
      );
    }
  }
  throw new Error(
    `no base for the ${prefix} directories holds only [A-Za-z0-9_./-] and takes a directory: ${answers.join("; ")}`
  );
}
