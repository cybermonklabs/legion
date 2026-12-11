/** `bun scripts/check-programs.ts [--repo <dir>]`: the census that holds every tracked TypeScript
 *  file of `packages/dispatch`, `packages/proof-editor` and `packages/design` in exactly one program
 *  that CI checks. `bun run check:programs` runs it from the package. The repository is `--repo`,
 *  else the one `git rev-parse --show-toplevel` names from the working directory.
 *
 *  The programs are the references of `packages/dispatch/tsconfig.json`, each resolved as tsc
 *  resolves a reference, or that file itself where it has none, and the project file that the
 *  `typecheck` script of the proof editor, of the design package and of its independent consumer
 *  (`packages/design/consumer`) each hands tsc with `-p` or `--project`, or the package's
 *  `tsconfig.json` where its script names none. Each program's root files are TypeScript's own
 *  parse of its project file, `getParsedCommandLineOfConfigFile(...).fileNames`: the files tsc
 *  compiles as roots, with `include` and `exclude` expanded and nothing compiled. Not
 *  `tsc --showConfig`, whose `files` leaves out a file one include pattern matches when another
 *  pattern of the same project starts with `../` (tsc 5.9.3), and not `tsc --listFilesOnly`, which
 *  also lists each file a program reaches through a package import, so the editor's and the design
 *  package's sources would read as in two programs. The parse keeps the `.ts` of two files that
 *  differ only in their extension and drops the other, which is why such a pair is a finding of its
 *  own. Only `.ts`, `.tsx` and `.d.ts` roots inside the checked packages count: a JSON root, or the
 *  repository's `scripts/third-party-notices.ts` that the scripts program lists, is no file this
 *  census holds. The design package's program leaves `consumer/**` to the consumer's, so each of
 *  their files has one owner.
 *
 *  It prints each program with its count of root files, the count of tracked files and how many
 *  of them are in a program, then a line for each tracked file in no program, each tracked file
 *  in two or more programs, each pair of tracked files in one directory whose names differ only
 *  in `.ts`, `.tsx` or `.d.ts`, and each difference between the programs and the projects CI
 *  compiles (`ciCompiled`): a program no CI target compiles, a project a CI target compiles that
 *  is no program, and a program the CI targets compile more than once. It exits 1 on any such
 *  line. A read that comes back empty or refused - a program with no root file, a project file
 *  the parse refuses (a missing one among them), no tracked file, no project CI compiles, a
 *  package with no BUILD.bazel, a target whose command the reader cannot read, a script a target
 *  runs that its manifest does not hold, a git that fails - prints UNKNOWN and exits 1 too, since
 *  a census over nothing proves nothing. There is always a program to read: the solution stands
 *  for the package's where it has no references, and each other package's `tsconfig.json` where
 *  its script names no project. It type-checks nothing, so it takes seconds. */

import { readFileSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import * as ts from "typescript";

import { BAZEL_PACKAGES, bazelSteps } from "../web/scripts/census/bazel-steps";
import { withoutGitVariables } from "../web/scripts/census/git";

/** The packages whose tracked TypeScript files the census holds, repository-relative. */
const packages = ["packages/dispatch/", "packages/proof-editor/", "packages/design/"];

/** The packages whose one program is the project their `typecheck` script names, in the order
 *  the census reads them: the proof editor, the design package and its independent consumer. */
const scriptPrograms = ["packages/proof-editor", "packages/design", "packages/design/consumer"];

/** What TypeScript's parse of one project file gives. */
export interface ParsedProgram {
  /** The project file, an absolute path. */
  readonly config: string;
  /** Every root file the parse lists, absolute: what tsc compiles as this program's roots. */
  readonly roots: readonly string[];
  /** The project file each reference names, absolute, as tsc resolves a reference: a path to a
   *  directory names the `tsconfig.json` in it. */
  readonly references: readonly string[];
  /** The compiler options, with every `extends` read. */
  readonly options: ts.CompilerOptions;
  /** Each diagnostic of the parse, as tsc prints it; empty where it took the file whole. */
  readonly refusals: readonly string[];
}

const formatHost: ts.FormatDiagnosticsHost = {
  getCanonicalFileName: (fileName) => fileName,
  getCurrentDirectory: ts.sys.getCurrentDirectory,
  getNewLine: () => "\n",
};

/** TypeScript's parse of the project file `config`, an absolute path. A file the parse cannot
 *  read at all lists no root, no reference and no option, and says why in `refusals`. */
export function parseProgram(config: string): ParsedProgram {
  const unrecoverable: ts.Diagnostic[] = [];
  const parsed = ts.getParsedCommandLineOfConfigFile(
    config,
    {},
    {
      useCaseSensitiveFileNames: ts.sys.useCaseSensitiveFileNames,
      readDirectory: ts.sys.readDirectory,
      fileExists: ts.sys.fileExists,
      readFile: ts.sys.readFile,
      getCurrentDirectory: ts.sys.getCurrentDirectory,
      onUnRecoverableConfigFileDiagnostic: (diagnostic) => unrecoverable.push(diagnostic),
    }
  );
  return {
    config,
    roots: parsed?.fileNames ?? [],
    references: (parsed?.projectReferences ?? []).map((reference) =>
      ts.resolveProjectReferencePath(reference)
    ),
    options: parsed?.options ?? {},
    refusals: [...unrecoverable, ...(parsed?.errors ?? [])].map((diagnostic) =>
      ts.formatDiagnostic(diagnostic, formatHost).trimEnd()
    ),
  };
}

/** Runs `argv` in `cwd` and answers its stdout, or throws with its exit status and stderr. */
function run(argv: readonly string[], cwd: string, env: Record<string, string>): string {
  const ran = Bun.spawnSync([...argv], { cwd, env, stdout: "pipe", stderr: "pipe" });
  if (!ran.success) {
    throw new Error(`${argv.join(" ")} exited ${ran.exitCode}: ${ran.stderr.toString().trim()}`);
  }
  return ran.stdout.toString();
}

/** The project file `tsc -p <project>` reads from `cwd`: a directory names its `tsconfig.json`. */
function projectFile(cwd: string, project: string): string {
  const path = resolve(cwd, project);
  return statSync(path, { throwIfNoEntry: false })?.isDirectory()
    ? join(path, "tsconfig.json")
    : path;
}

/** The program of the package at `dir`, repository-relative: the project its `typecheck` script
 *  hands tsc after `-p` or `--project`, else its `tsconfig.json`. */
function scriptProgram(root: string, dir: string): string {
  const at = join(root, dir);
  let text: string | undefined;
  try {
    text = readFileSync(join(at, "package.json"), "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  const manifest: unknown = text === undefined ? undefined : JSON.parse(text);
  const scripts =
    typeof manifest === "object" && manifest !== null && "scripts" in manifest
      ? manifest.scripts
      : undefined;
  const typecheck =
    typeof scripts === "object" && scripts !== null && "typecheck" in scripts
      ? scripts.typecheck
      : undefined;
  const words = typeof typecheck === "string" ? typecheck.split(/\s+/) : [];
  const flag = words.findIndex((word) => word === "-p" || word === "--project");
  const project = flag === -1 ? undefined : words[flag + 1];
  return project === undefined ? join(at, "tsconfig.json") : projectFile(at, project);
}

/** A project file a CI target compiles, absolute, and the target's label. */
interface Compiled {
  readonly project: string;
  readonly target: string;
}

/** The words of each simple command of a package script, split at `&&`, `||`, `;` and `|` and
 *  each part at its blanks, less the `NAME=value` words before its program. The census follows no
 *  quote and no variable: a script is read word by word, as it is written. */
function scriptCommands(text: string): string[][] {
  return text
    .split(/&&|\|\||;|\|/)
    .map((part) => {
      const words = part
        .trim()
        .split(/\s+/)
        .filter((word) => word !== "");
      const program = words.findIndex((word) => !/^[A-Za-z_][A-Za-z0-9_]*=/.test(word));
      return program === -1 ? [] : words.slice(program);
    })
    .filter((words) => words.length > 0);
}

/** The arguments a command hands tsc, or null where its program is no tsc: `tsc`, `bunx tsc`,
 *  `npx tsc` or `bun x tsc`. */
function tscArguments(words: readonly string[]): readonly string[] | null {
  if (words[0] === "tsc") return words.slice(1);
  if ((words[0] === "bunx" || words[0] === "npx") && words[1] === "tsc") return words.slice(2);
  if (words[0] === "bun" && words[1] === "x" && words[2] === "tsc") return words.slice(3);
  return null;
}

/** The `scripts` of the manifest in `dir`, or null where it has none. */
function manifestScripts(dir: string): Record<string, unknown> | null {
  let text: string;
  try {
    text = readFileSync(join(dir, "package.json"), "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return null;
    throw error;
  }
  const manifest: unknown = JSON.parse(text);
  const scripts =
    typeof manifest === "object" && manifest !== null && "scripts" in manifest
      ? manifest.scripts
      : undefined;
  return typeof scripts === "object" && scripts !== null
    ? (scripts as Record<string, unknown>)
    : null;
}

/** The project files CI compiles: each `tsc` that a test target of the checked BUILD.bazel
 *  files runs, in its own command or in the package scripts that command runs with
 *  `bun run <name>`, from the target's directory. `web/scripts/census/bazel-steps.ts` reads the
 *  targets, and says why CI runs every one of them. A `tsc -b` (`--build`) compiles each project
 *  it names, else the `tsconfig.json` of its directory, and each project those reference, in
 *  turn; a solution among them, a project with references and no root file of its own, stands
 *  for its references alone. A `tsc -b --clean` deletes outputs and compiles nothing. Any other
 *  `tsc` compiles the project of its `-p` (`--project`), else the `tsconfig.json` of its
 *  directory, but where it names files of its own, `--showConfig` or `--listFilesOnly`. A
 *  `bun run` whose next word is an option is followed no further. Each package with no
 *  BUILD.bazel, and each script a target runs that its manifest does not hold, is said as
 *  UNKNOWN through `say`. */
function ciCompiled(root: string, say: (line: string) => void): Compiled[] {
  const { steps, missing } = bazelSteps(root);
  for (const pkg of missing) {
    say(`UNKNOWN: ${pkg} has no BUILD.bazel, so the census reads none of its CI targets`);
  }
  const compiled: Compiled[] = [];
  const compile = (cwd: string, args: readonly string[], target: string): void => {
    if (args.includes("-b") || args.includes("--build")) {
      if (args.includes("--clean")) return;
      const named = args.filter((arg) => !arg.startsWith("-"));
      const walked = new Set<string>();
      const walk = (config: string): void => {
        if (walked.has(config)) return;
        walked.add(config);
        const parsed = parseProgram(config);
        if (parsed.references.length === 0 || parsed.roots.length > 0) {
          compiled.push({ project: config, target });
        }
        for (const reference of parsed.references) walk(reference);
      };
      for (const project of named.length > 0 ? named : ["."]) walk(projectFile(cwd, project));
      return;
    }
    if (args.some((arg) => arg === "--showConfig" || arg === "--listFilesOnly")) return;
    const flag = args.findIndex((arg) => arg === "-p" || arg === "--project");
    if (flag === -1 && args.some((arg) => !arg.startsWith("-"))) return;
    compiled.push({
      project: projectFile(cwd, flag === -1 ? "." : (args[flag + 1] ?? ".")),
      target,
    });
  };
  const follow = (
    dir: string,
    words: readonly string[],
    target: string,
    ran: Set<string>
  ): void => {
    if (words[0] === "bun" && words[1] === "run") {
      const name = words[2];
      if (name === undefined || name.startsWith("-") || ran.has(`${dir}\0${name}`)) return;
      ran.add(`${dir}\0${name}`);
      const text = manifestScripts(join(root, dir))?.[name];
      if (typeof text !== "string") {
        say(
          `UNKNOWN: ${target} runs \`bun run ${name}\`, and ${dir || "."}/package.json holds no such script`
        );
        return;
      }
      for (const command of scriptCommands(text)) follow(dir, command, target, ran);
      return;
    }
    const args = tscArguments(words);
    if (args !== null) compile(join(root, dir), args, target);
  };
  for (const step of steps) follow(step.directory, step.words, step.label, new Set());
  return compiled;
}

/** Runs the census over the repository at `root`, prints its lines, and answers the exit
 *  status: 0 where it printed no finding and no UNKNOWN, else 1. */
function checkPrograms(root: string): number {
  let failed = false;
  const say = (line: string, finding = true): void => {
    console.log(line);
    failed ||= finding;
  };
  const name = (path: string): string => relative(root, path);

  const solution = parseProgram(join(root, "packages/dispatch/tsconfig.json"));
  if (solution.references.length > 0) {
    for (const refusal of solution.refusals) say(`UNKNOWN: ${refusal}`);
  }
  const programs = [
    ...new Set([
      ...(solution.references.length > 0 ? solution.references : [solution.config]),
      ...scriptPrograms.map((dir) => scriptProgram(root, dir)),
    ]),
  ];

  const holders = new Map<string, string[]>();
  for (const config of programs) {
    const program = config === solution.config ? solution : parseProgram(config);
    const roots = program.roots
      .map(name)
      .filter(
        (file) =>
          packages.some((dir) => file.startsWith(dir)) &&
          (file.endsWith(".ts") || file.endsWith(".tsx"))
      );
    say(`program ${name(config)}, root files: ${roots.length}`, false);
    for (const refusal of program.refusals) say(`UNKNOWN: ${refusal}`);
    if (roots.length === 0) say(`UNKNOWN: ${name(config)} has 0 root files`);
    for (const file of roots) holders.set(file, [...(holders.get(file) ?? []), name(config)]);
  }

  const tracked = run(
    ["git", "ls-files", "-z", "--", ...packages.flatMap((dir) => [`${dir}*.ts`, `${dir}*.tsx`])],
    root,
    withoutGitVariables(process.env)
  )
    .split("\0")
    .filter((file) => file !== "");
  if (tracked.length === 0)
    say("UNKNOWN: git ls-files lists no TypeScript file of the checked packages");
  say(
    `tracked TypeScript files of the checked packages: ${tracked.length}, ` +
      `in a program: ${tracked.filter((file) => holders.has(file)).length}`,
    false
  );
  for (const file of tracked) {
    const by = holders.get(file) ?? [];
    if (by.length === 0) say(`in no program: ${file}`);
    if (by.length > 1) say(`in ${by.length} programs: ${file} (${by.join(", ")})`);
  }
  // Files of one directory whose names differ only in the extension tsc chooses between, keyed
  // by the path without that extension.
  const stems = new Map<string, string[]>();
  for (const file of tracked) {
    const extension = [".d.ts", ".tsx", ".ts"].find((ending) => file.endsWith(ending)) ?? "";
    const stem = file.slice(0, file.length - extension.length);
    for (const other of stems.get(stem) ?? []) say(`one base name: ${other} and ${file}`);
    stems.set(stem, [...(stems.get(stem) ?? []), file]);
  }

  const compiled = ciCompiled(root, say);
  if (compiled.length === 0) {
    say(
      `UNKNOWN: no CI target of ${BAZEL_PACKAGES.map((pkg) => `${pkg}/BUILD.bazel`).join(" or ")}` +
        " compiles a TypeScript project"
    );
  }
  const compilers = new Map<string, string[]>();
  for (const { project, target } of compiled) {
    compilers.set(name(project), [...(compilers.get(name(project)) ?? []), target]);
  }
  for (const config of programs) {
    if (!compilers.has(name(config))) say(`a program no CI target compiles: ${name(config)}`);
  }
  for (const [project, targets] of compilers) {
    if (!programs.some((config) => name(config) === project)) {
      say(`a project a CI target compiles that is no program: ${project} (${targets.join(", ")})`);
    }
    if (targets.length > 1) {
      say(
        `a project the CI targets compile ${targets.length} times: ${project} (${targets.join(", ")})`
      );
    }
  }
  return failed ? 1 : 0;
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({ options: { repo: { type: "string" } } });
    const root =
      values.repo === undefined
        ? run(
            ["git", "rev-parse", "--show-toplevel"],
            process.cwd(),
            withoutGitVariables(process.env)
          ).trim()
        : resolve(values.repo);
    process.exit(checkPrograms(root));
  } catch (error) {
    console.log(`UNKNOWN: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
