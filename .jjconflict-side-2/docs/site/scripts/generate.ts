import { execFileSync, spawnSync } from "node:child_process";
import {
  accessSync,
  constants,
  existsSync,
  mkdirSync,
  readdirSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join, relative, resolve } from "node:path";

const siteDir = resolve(import.meta.dirname, "..");
const repoRoot = resolve(siteDir, "../..");
const contentDir = join(siteDir, "src/content/docs");
const generatorsDir = join(siteDir, "generators");
const GENERATOR_NAME = /^(?<section>[a-z]+)-(?<name>[a-z0-9][a-z0-9-]*)\.(?<ext>ts|sh)$/;
const REFERENCE_META = "hidden: true\n";

interface Generator {
  file: string;
  path: string;
  section: string;
  ext: string;
}

function fail(message: string): never {
  console.error(`docs generate: ${message}`);
  process.exit(1);
}

function isExecutable(path: string): boolean {
  try {
    accessSync(path, constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function pagesUnder(dir: string): Set<string> {
  if (!existsSync(dir)) return new Set();
  const entries = readdirSync(dir, { recursive: true, withFileTypes: true });
  return new Set(
    entries
      .filter((entry) => entry.isFile() && /\.mdx?$/.test(entry.name))
      .map((entry) => join(entry.parentPath, entry.name))
  );
}

function findGenerators(): Generator[] {
  const problems: string[] = [];
  const generators: Generator[] = [];
  for (const entry of readdirSync(generatorsDir, { withFileTypes: true })) {
    if (entry.isDirectory()) continue;
    const path = join(generatorsDir, entry.name);
    const match = GENERATOR_NAME.exec(entry.name);
    if (!match?.groups) {
      problems.push(`${entry.name} is not named <section>-<name>.ts or <section>-<name>.sh`);
      continue;
    }
    const { section, ext } = match.groups;
    const sectionDir = join(contentDir, section);
    if (!existsSync(sectionDir) || !statSync(sectionDir).isDirectory()) {
      problems.push(
        `${entry.name} names section "${section}", but ${relative(repoRoot, sectionDir)} is not a directory`
      );
      continue;
    }
    if (!isExecutable(path)) {
      problems.push(`${entry.name} is not executable (chmod +x it)`);
      continue;
    }
    generators.push({ file: entry.name, path, section, ext });
  }
  if (problems.length > 0) {
    fail(`generators/ has ${problems.length} problem(s):\n  ${problems.join("\n  ")}`);
  }
  return generators.sort((a, b) => a.file.localeCompare(b.file));
}

function run(command: string, args: string[], env: NodeJS.ProcessEnv = process.env): number {
  const result = spawnSync(command, args, { cwd: repoRoot, env, stdio: "inherit" });
  if (result.error) fail(`could not run ${command}: ${result.error.message}`);
  return result.status ?? 1;
}

const generators = findGenerators();

for (const entry of readdirSync(contentDir, { withFileTypes: true })) {
  if (entry.isDirectory()) {
    rmSync(join(contentDir, entry.name, "reference"), { recursive: true, force: true });
  }
}
for (const section of new Set(generators.map((generator) => generator.section))) {
  const referenceDir = join(contentDir, section, "reference");
  mkdirSync(referenceDir, { recursive: true });
  writeFileSync(join(referenceDir, "_meta.yml"), REFERENCE_META);
}

let binDir = process.env.DOCS_REFERENCE_BINARIES;
let brokerReference = process.env.DOCS_BROKER_REFERENCE;
if (!binDir && !brokerReference) {
  if (
    run("bazel", ["build", "//docs/site:reference_binaries", "//docs/site:broker_reference"]) !== 0
  ) {
    fail("could not build the reference inputs");
  }
  const bazelBin = execFileSync("bazel", ["info", "bazel-bin"], {
    cwd: repoRoot,
    encoding: "utf8",
  }).trim();
  binDir = join(bazelBin, "docs/site/reference_binaries");
  brokerReference = join(bazelBin, "docs/site/broker_reference");
}
if (!binDir || !brokerReference) fail("both reference input directories are required");
const env = {
  ...process.env,
  DOCS_BROKER_REFERENCE: brokerReference,
  PATH: `${binDir}:${process.env.PATH ?? ""}`,
};
for (const generator of generators) {
  const referenceDir = join(contentDir, generator.section, "reference");
  const before = pagesUnder(referenceDir);
  console.log(`docs generate: running generators/${generator.file}`);
  const status =
    generator.ext === "ts"
      ? run(process.execPath, [generator.path, contentDir], env)
      : run(generator.path, [contentDir], env);
  if (status !== 0) fail(`generators/${generator.file} failed (exit ${status})`);
  const written = [...pagesUnder(referenceDir)].filter((page) => !before.has(page));
  if (written.length === 0) {
    fail(
      `generators/${generator.file} exited 0 but wrote no page under ${relative(repoRoot, referenceDir)}/`
    );
  }
  for (const page of written) console.log(`  wrote ${relative(siteDir, page)}`);
}
console.log(`docs generate: ${generators.length} generator(s) ran`);
