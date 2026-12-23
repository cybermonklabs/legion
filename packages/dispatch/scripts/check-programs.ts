import { readFileSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import * as ts from "typescript";

import { BAZEL_PACKAGES, bazelSteps } from "../web/scripts/census/bazel-steps";
import { withoutGitVariables } from "../web/scripts/census/git";

const packages = ["packages/dispatch/", "packages/proof-editor/"];

export interface ParsedProgram {
  readonly config: string;
  readonly roots: readonly string[];
  readonly references: readonly string[];
  readonly options: ts.CompilerOptions;
  readonly refusals: readonly string[];
}

const formatHost: ts.FormatDiagnosticsHost = {
  getCanonicalFileName: (fileName) => fileName,
  getCurrentDirectory: ts.sys.getCurrentDirectory,
  getNewLine: () => "\n",
};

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

function run(argv: readonly string[], cwd: string, env: Record<string, string>): string {
  const ran = Bun.spawnSync([...argv], { cwd, env, stdout: "pipe", stderr: "pipe" });
  if (!ran.success) {
    throw new Error(`${argv.join(" ")} exited ${ran.exitCode}: ${ran.stderr.toString().trim()}`);
  }
  return ran.stdout.toString();
}

function projectFile(cwd: string, project: string): string {
  const path = resolve(cwd, project);
  return statSync(path, { throwIfNoEntry: false })?.isDirectory()
    ? join(path, "tsconfig.json")
    : path;
}

function editorProgram(root: string): string {
  const editor = join(root, "packages/proof-editor");
  let text: string | undefined;
  try {
    text = readFileSync(join(editor, "package.json"), "utf8");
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
  return project === undefined ? join(editor, "tsconfig.json") : projectFile(editor, project);
}

interface Compiled {
  readonly project: string;
  readonly target: string;
}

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

function tscArguments(words: readonly string[]): readonly string[] | null {
  if (words[0] === "tsc") return words.slice(1);
  let at: number;
  if (words[0] === "npx") at = 1;
  else if (words[0] === "bunx") at = words[1] === "--bun" ? 2 : 1;
  else if (words[0] === "bun" && words[1] === "x") at = words[2] === "--bun" ? 3 : 2;
  else return null;
  return words[at] === "tsc" ? words.slice(at + 1) : null;
}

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

function ciCompiled(root: string, say: (line: string) => void): Compiled[] {
  const { steps, missing } = bazelSteps(root);
  for (const pkg of missing) {
    say(`UNKNOWN: ${pkg} has no BUILD.bazel, so the census reads none of its CI targets`);
  }
  const compiled: Compiled[] = [];
  const compile = (cwd: string, args: readonly string[], target: string): void => {
    if (args.some((arg) => arg.toLowerCase() === "--nocheck")) return;
    if (args.includes("-b") || args.includes("--build")) {
      if (args.includes("--clean")) return;
      const named = args.filter((arg) => !arg.startsWith("-"));
      const walked = new Set<string>();
      const walk = (config: string): void => {
        if (walked.has(config)) return;
        walked.add(config);
        const parsed = parseProgram(config);
        const stands = parsed.references.length === 0 || parsed.roots.length > 0;
        if (stands && parsed.options.noCheck !== true) compiled.push({ project: config, target });
        for (const reference of parsed.references) walk(reference);
      };
      for (const project of named.length > 0 ? named : ["."]) walk(projectFile(cwd, project));
      return;
    }
    if (args.some((arg) => arg === "--showConfig" || arg === "--listFilesOnly")) return;
    const flag = args.findIndex((arg) => arg === "-p" || arg === "--project");
    if (flag === -1 && args.some((arg) => !arg.startsWith("-"))) return;
    const project = projectFile(cwd, flag === -1 ? "." : (args[flag + 1] ?? "."));
    if (parseProgram(project).options.noCheck !== true) compiled.push({ project, target });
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
      editorProgram(root),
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
    say("UNKNOWN: git ls-files lists no TypeScript file of the two packages");
  say(
    `tracked TypeScript files of the two packages: ${tracked.length}, ` +
      `in a program: ${tracked.filter((file) => holders.has(file)).length}`,
    false
  );
  for (const file of tracked) {
    const by = holders.get(file) ?? [];
    if (by.length === 0) say(`in no program: ${file}`);
    if (by.length > 1) say(`in ${by.length} programs: ${file} (${by.join(", ")})`);
  }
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
