#!/usr/bin/env bun
// Writes Legion's configuration reference, <content dir>/legion/reference/config.md, in two
// halves. The keys of `legion.yaml`: the loader's key table (packages/daemon/internal/config/
// keytable.go), read through `legion config reference --json`, which prints it from the binary.
// The example files: every example under deploy/kubernetes, rendered whole, comments included,
// since the comments are the documentation. A checkout build reads the ones git tracks, so nothing
// an operator keeps untracked in a checkout reaches the page; the Bazel build reads its action's
// copy, which holds only the files //:deploy_kubernetes declares. A deploy/kubernetes holding no
// example fails the build rather than writing half a page.
// Contract: scripts/generate.ts.
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fence, inline, writePage } from "./lib/markdown.ts";
import { capitalized, REQUIRED, readTable } from "./lib/reference.ts";

const REPO_ROOT = resolve(import.meta.dir, "../../..");
const EXAMPLES_DIR = "deploy/kubernetes";

/** One nested key of a top-level key, as `legion config reference --json` prints it: `path` is the
 *  mapping an operator writes it under, with `<KEY>`, `<APP>`, `<POD>` and `<NAME>` for a name the
 *  operator chooses and `[]` for a sequence entry, so `path` and `name` joined with a dot are the
 *  key as it is written. */
interface NestedKey {
  path: string;
  name: string;
  default: string;
  required: string;
  description: string;
}

interface ConfigKey {
  name: string;
  default: string;
  required: string;
  description: string;
  nested: NestedKey[];
}

function written(row: Record<string, unknown>, group: string): string {
  if (typeof row.name !== "string" || row.name === "") return JSON.stringify(row);
  return group === "" ? row.name : `${group}.${row.name}`;
}

/** Refuses a row the page cannot render honestly, naming the key: a `required` outside the
 *  vocabulary, and a missing name, line of prose or default, each of which would reach the table
 *  as a cell saying nothing. The default alone may be empty, which is a key with nothing in its
 *  place. */
function checkRow(row: Record<string, unknown>, where: string): void {
  for (const field of ["name", "description"]) {
    if (typeof row[field] !== "string" || row[field] === "") {
      throw new Error(`key ${where} has no ${field}`);
    }
  }
  if (typeof row.default !== "string") {
    throw new Error(`key ${where} has a default that is not text`);
  }
  if (typeof row.required !== "string" || !REQUIRED.test(row.required)) {
    throw new Error(`key ${where} has required ${JSON.stringify(row.required)}`);
  }
}

function readKeys(): ConfigKey[] {
  const keys = readTable("legion", ["config", "reference", "--json"], "keys", []);
  for (const key of keys) {
    checkRow(key, written(key, ""));
    if (!Array.isArray(key.nested)) {
      throw new Error(`key ${written(key, "")} has no list of nested keys`);
    }
    for (const nested of key.nested as Record<string, unknown>[]) {
      if (typeof nested.path !== "string" || nested.path === "") {
        throw new Error(
          `a nested key of ${written(key, "")} has no path: ${JSON.stringify(nested)}`
        );
      }
      checkRow(nested, written(nested, nested.path));
    }
  }
  return keys as unknown as ConfigKey[];
}

function code(text: string): string {
  return inline(`\`${text}\``, true);
}

function row(name: string, key: ConfigKey | NestedKey): string {
  const required = capitalized(key.required, true);
  return `| ${name} | ${key.default === "" ? "—" : inline(key.default, true)} | ${required} | ${inline(key.description, true)} |`;
}

function renderKeys(keys: ConfigKey[]): string {
  const nested = keys.reduce((count, key) => count + key.nested.length, 0);
  const lines = [
    "## Keys",
    "",
    `The daemon reads one file, \`legion.yaml\`, whose ${keys.length} top-level keys are below, each followed by the keys of the mappings it carries (${nested} in all). A nested key is written as the table names it: \`runtime.kubernetes.image\` is \`image\` under \`kubernetes\` under \`runtime\`, a \`<KEY>\`, \`<APP>\`, \`<POD>\` or \`<NAME>\` segment is a name you choose, and \`[]\` is an entry of a sequence. **Default** is what the daemon does when the key is absent, and an em dash is a key with nothing in its place.`,
    "",
    "| Key | Default | Required | What it does |",
    "| --- | --- | --- | --- |",
  ];
  for (const key of keys) {
    lines.push(row(`**${code(key.name)}**`, key));
    for (const nested of key.nested) {
      lines.push(row(code(`${nested.path}.${nested.name}`), nested));
    }
  }
  lines.push("");
  return lines.join("\n");
}

/** Every example under deploy/kubernetes. A checkout build asks git for the ones its index tracks;
 *  the Bazel build (DOCS_EXAMPLES_DECLARED=1, scripts/bazel-build.sh) lists its copy, which holds
 *  the declared files alone. Git's pathspec `*` matches across `/`, as the glob's `**` does, so
 *  each pattern reaches every directory below. Both lists are sorted by path. */
function exampleFiles(): string[] {
  const suffixes = ["example", "yml", "yaml"];
  let files: string[];
  if (process.env.DOCS_EXAMPLES_DECLARED === "1") {
    const glob = new Bun.Glob(`${EXAMPLES_DIR}/**/*.{${suffixes.join(",")}}`);
    files = [...glob.scanSync({ cwd: REPO_ROOT, dot: true })].sort();
  } else {
    const patterns = suffixes.map((suffix) => `${EXAMPLES_DIR}/*.${suffix}`);
    const run = Bun.spawnSync(["git", "ls-files", "--", ...patterns], {
      cwd: REPO_ROOT,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (run.exitCode !== 0) {
      throw new Error(`git ls-files exited ${run.exitCode}:\n${run.stderr.toString()}`);
    }
    files = run.stdout.toString().split("\n").filter(Boolean);
  }
  if (files.length === 0) {
    throw new Error(`${EXAMPLES_DIR} holds no example file`);
  }
  return files;
}

function renderExamples(files: string[]): string {
  const lines = [
    "## The example files",
    "",
    "Each file below is rendered whole from the repository when the site was built; its comments are",
    "its documentation. [Running Legion](/legion/legion/running-legion/) says which file goes where and in what",
    "order an operator sets them up.",
    "",
  ];
  for (const file of files) {
    const text = readFileSync(join(REPO_ROOT, file), "utf8");
    const ticks = fence(text);
    // A file whose last line has no newline still closes its fence on a line of its own.
    const contents = text === "" || text.endsWith("\n") ? text : `${text}\n`;
    lines.push(`## \`${file}\``, "", `${ticks}yaml`, `${contents}${ticks}`, "");
  }
  return lines.join("\n");
}

writePage({
  path: "legion/reference/config.md",
  title: "Configuration reference",
  description:
    "Every key of legion.yaml, nested keys included, and the annotated example files Legion ships for an operator, rendered from the repository when the site was built.",
  sources: ["packages/daemon/internal/config/keytable.go", EXAMPLES_DIR],
  body: () => `${renderKeys(readKeys())}\n${renderExamples(exampleFiles())}`,
});
