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
 *  in `.ts`, `.tsx` or `.d.ts`, and each difference between the programs and the `dispatch_ui`
 *  entries of `.github/scripts/ci_ts_programs.py`'s `PROGRAMS`. It exits 1 on any such line. A
 *  read that comes back empty or refused - a program with no root file, a project file the parse
 *  refuses (a missing one among them), no tracked file, an empty CI table, a git or python3 that
 *  fails - prints UNKNOWN and exits 1 too, since a census over nothing proves nothing. There is
 *  always a program to read: the solution stands for the package's where it has no references,
 *  and each other package's `tsconfig.json` where its script names no project. It type-checks
 *  nothing, so it takes seconds. */

import { readFileSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import * as ts from "typescript";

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

/** Every `dispatch_ui` project of the CI table, as written there. `python3` reads it from
 *  `ci_ts_programs.py` itself, so no parse of Python here can read it otherwise than CI does. */
function ciTable(root: string): string[] {
  const printed = run(
    [
      "python3",
      "-c",
      "import json, ci_ts_programs\n" +
        "print(json.dumps([project for gate, project, _ in ci_ts_programs.PROGRAMS" +
        ' if gate == "dispatch_ui"]))',
    ],
    root,
    {
      ...withoutGitVariables(process.env),
      PYTHONDONTWRITEBYTECODE: "1",
      PYTHONPATH: join(root, ".github/scripts"),
    }
  );
  const table: unknown = JSON.parse(printed);
  if (
    !Array.isArray(table) ||
    !table.every((project): project is string => typeof project === "string")
  ) {
    throw new Error(`the CI table printed no list of projects: ${printed.trim()}`);
  }
  return table;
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

  const table = ciTable(root);
  if (table.length === 0) say("UNKNOWN: the CI table lists no dispatch_ui program");
  const listed = new Map<string, { written: string; times: number }>();
  for (const written of table) {
    const project = name(projectFile(root, written));
    const before = listed.get(project);
    listed.set(project, { written: before?.written ?? written, times: (before?.times ?? 0) + 1 });
  }
  for (const config of programs) {
    if (!listed.has(name(config))) say(`a program the CI table does not list: ${name(config)}`);
  }
  for (const [project, { written, times }] of listed) {
    const shown = written === project ? project : `${written} (${project})`;
    if (!programs.some((config) => name(config) === project)) {
      say(`a CI table entry that is no program: ${shown}`);
    }
    if (times > 1) say(`a CI table entry listed ${times} times: ${shown}`);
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
