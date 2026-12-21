import { spawnSync } from "node:child_process";
import { closeSync, openSync } from "node:fs";
import { resolve } from "node:path";
import * as ts from "typescript";

const dispatch = resolve("packages/dispatch");
const config = resolve(dispatch, "web/tsconfig.app.json");
const diagnosticsHost: ts.FormatDiagnosticsHost = {
  getCanonicalFileName: (file) => file,
  getCurrentDirectory: () => dispatch,
  getNewLine: () => ts.sys.newLine,
};

function report(diagnostics: readonly ts.Diagnostic[]): boolean {
  if (diagnostics.length === 0) return true;
  process.stderr.write(ts.formatDiagnostics(diagnostics, diagnosticsHost));
  return false;
}

let builder: ts.EmitAndSemanticDiagnosticsBuilderProgram | undefined;
let compilerOptions: string | undefined;
let nextVersion = 0;
const sources = new Map<
  string,
  { source: ts.SourceFile; parseOptions: ts.CreateSourceFileOptions }
>();

function typecheck(): boolean {
  const project = ts.getParsedCommandLineOfConfigFile(
    config,
    { noEmit: true },
    {
      ...ts.sys,
      getCurrentDirectory: () => dispatch,
      onUnRecoverableConfigFileDiagnostic: (diagnostic) => report([diagnostic]),
    }
  );
  if (!project || !report(ts.getConfigFileParsingDiagnostics(project))) return false;

  const options = JSON.stringify(project.options);
  if (options !== compilerOptions) {
    sources.clear();
    builder = undefined;
    compilerOptions = options;
  }
  const host = ts.createCompilerHost(project.options);
  host.getCurrentDirectory = () => dispatch;
  host.getSourceFile = (fileName, targetOrOptions, onError, shouldCreateNewSourceFile) => {
    let text: string | undefined;
    try {
      text = host.readFile(fileName);
    } catch (error) {
      onError?.(String(error));
      return undefined;
    }
    if (text === undefined) return undefined;

    const parseOptions =
      typeof targetOrOptions === "number" ? { languageVersion: targetOrOptions } : targetOrOptions;
    const cached = sources.get(fileName);
    // With unchanged compiler options, the external-module indicator uses the same policy.
    // Check the file's implied format too, since a package.json change can alter it.
    if (
      !shouldCreateNewSourceFile &&
      cached &&
      cached.source.text === text &&
      cached.parseOptions.languageVersion === parseOptions.languageVersion &&
      cached.parseOptions.impliedNodeFormat === parseOptions.impliedNodeFormat &&
      cached.parseOptions.jsDocParsingMode === parseOptions.jsDocParsingMode
    ) {
      return cached.source;
    }
    const source = Object.assign(ts.createSourceFile(fileName, text, parseOptions), {
      version: String(++nextVersion),
    });
    sources.set(fileName, { source, parseOptions });
    return source;
  };

  // Do not pass an old Program to createProgram: files and package metadata can be
  // added, removed or replaced by a patch. Resolve the current tree's imports anew.
  const program = ts.createProgram({
    rootNames: project.fileNames,
    options: project.options,
    projectReferences: project.projectReferences,
    host,
  });
  builder = ts.createEmitAndSemanticDiagnosticsBuilderProgram(program, host, builder);
  // Same diagnostic phases as `tsc -p web/tsconfig.app.json --noEmit`, including
  // declaration diagnostics for the composite app project. No build-info file is needed.
  return (
    report(builder.getSyntacticDiagnostics()) &&
    report([...builder.getOptionsDiagnostics(), ...builder.getGlobalDiagnostics()]) &&
    report(builder.getSemanticDiagnostics()) &&
    (!(project.options.declaration || project.options.composite) ||
      report(builder.getDeclarationDiagnostics()))
  );
}

function patch(file: string, direction: "--forward" | "--reverse", quiet = false): boolean {
  const input = openSync(file, "r");
  try {
    const result = spawnSync("patch", ["--batch", direction, "--fuzz=0", "-p1"], {
      stdio: [input, quiet ? "ignore" : "inherit", "inherit"],
    });
    if (result.error) console.error(result.error);
    return result.status === 0;
  } finally {
    closeSync(input);
  }
}

function main(directory: string, total: string, shard: string, shards: string, faults: string[]) {
  for (const file of faults) {
    if (!patch(file, "--forward")) {
      console.error(
        `planted fault ${file} does not apply to this tree: rewrite the patch against the code it mutates`
      );
      return 1;
    }
    let passed = false;
    let reversed = false;
    console.log(`apply-planted-faults.sh: type-checking ${file}`);
    const started = performance.now();
    try {
      passed = typecheck();
    } finally {
      console.log(
        `apply-planted-faults.sh: ${file} typecheck ${(performance.now() - started).toFixed(0)} ms`
      );
      reversed = patch(file, "--reverse", !passed);
    }
    if (!reversed) {
      console.error(
        `planted fault ${file} applied and does not reverse, so the faults cannot be read one at a time`
      );
      return 1;
    }
    if (!passed) {
      console.error(
        `planted fault ${file} leaves a tree the app program does not type-check: a fault the compiler refuses fails its row for the wrong reason`
      );
      return 1;
    }
  }
  console.log(
    `apply-planted-faults.sh: shard ${shard} of ${shards}: ${faults.length} of the ${total} planted fault(s) under ${directory} apply, type-check and reverse`
  );
  return 0;
}

const [, , directory, total, shard, shards, ...faults] = process.argv;
process.exitCode = main(directory, total, shard, shards, faults);
