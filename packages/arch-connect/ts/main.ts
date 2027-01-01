import { spawnSync } from "node:child_process";
import { mkdtempSync, renameSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";
import ts from "typescript";
import { analyze, type Row } from "./analyze";
import { commandWords, pathWord } from "./command";
import {
  findEntries,
  markedEnds,
  parse5Scripts,
  placement,
  placementProgram,
  type Unresolved,
} from "./placement";
import { compilerSetup, rowRoots } from "./project";

const how: Record<Row["kind"], string> = {
  http: "TypeScript call signatures identify fetch and client helpers. Path evaluation preserves whether substitutions are encoded, and OpenAPI supplies Dispatch operation tags.",
  websocket:
    "TypeScript identifies WebSocket constructors and evaluates the URL argument and its path builder.",
  nats: "TypeScript identifies NATS methods and subject arguments. Compatible subscriptions with statically identified callbacks or async readers supply TypeScript endpoints.",
  jetstream: "TypeScript identifies JetStream methods and evaluates subjects or filters.",
  "nats-kv":
    "TypeScript identifies key-value methods and evaluates their keys and bucket arguments.",
  process:
    "TypeScript identifies subprocess launches and evaluates the executable and its subcommand.",
  stream:
    "TypeScript identifies launcher socket requests, Codex lifecycle stdin readers, and stdout receipt writes.",
};

function git(repo: string, args: string[]): string {
  const result = spawnSync("git", ["-C", repo, ...args], { encoding: "utf8" });
  if (result.status !== 0) throw new Error(result.error?.message ?? result.stderr.trim());
  return result.stdout.trim();
}

async function extract(repo: string, commit: string): Promise<string> {
  const root = mkdtempSync(join(tmpdir(), "arch-connect-ts-source."));
  const top = new Set(git(repo, ["ls-tree", "--name-only", commit]).split("\n"));
  const paths = ["packages", "plugins", "package.json"].filter((path) => top.has(path));
  const archive = Bun.spawn(["git", "-C", repo, "archive", commit, ...paths], {
    stdout: "pipe",
    stderr: "inherit",
  });
  const unpack = Bun.spawn(["tar", "-x", "-C", root], { stdin: archive.stdout, stderr: "inherit" });
  const [gitExit, tarExit] = await Promise.all([archive.exited, unpack.exited]);
  if (gitExit || tarExit)
    throw new Error(`git archive returned ${gitExit}, tar returned ${tarExit}`);
  console.log(`Source archive: ${root}`);
  return root;
}

const invocation = process.argv.slice(2);
const { values } = parseArgs({
  args: invocation,
  options: {
    repo: { type: "string" },
    revision: { type: "string" },
    out: { type: "string" },
    dependencies: { type: "string" },
    placement: { type: "string" },
  },
});
if (!values.repo || !values.revision || !values.out || !values.dependencies) {
  throw new Error(
    "Usage: bun run main.ts --repo <checkout> --revision <git revision> --dependencies <offline node_modules> --out <JSON file> [--placement <JSON file>]"
  );
}
const repo = resolve(values.repo);
const commit = git(repo, [
  "rev-parse",
  "--verify",
  "--end-of-options",
  `${values.revision}^{commit}`,
]);
const root = await extract(repo, commit);
const dependencies = resolve(values.dependencies);
const setup = compilerSetup(root, dependencies);
const html = values.placement ? await parse5Scripts(dependencies) : undefined;
const unresolved: Unresolved[] = [];
const entries = html ? findEntries(root, html.scripts, unresolved) : [];
const program = placementProgram(
  [...rowRoots(root), ...entries.map((entry) => join(root, entry.file))],
  setup.options,
  setup.host,
  root
);
const rows = analyze(program, root);
if (!rows.length) throw new Error("The pinned archive produced no TypeScript crossings");
const kinds: Partial<Record<Row["kind"], { rows: number; open: number; how: string }>> = {};
for (const row of rows) {
  const count = (kinds[row.kind] ??= { rows: 0, open: 0, how: how[row.kind] });
  count.rows++;
  if ("open" in row.to) count.open++;
}
const generator = {
  command: commandWords(["bun", "run", "packages/arch-connect/ts/main.ts"], invocation),
  version:
    (git(import.meta.dir, ["log", "-1", "--format=%H", "--", "."]) || "uncommitted") +
    (git(import.meta.dir, ["status", "--porcelain", "--untracked-files=all", "--", "."])
      ? "+uncommitted changes"
      : ""),
  typescript: ts.version,
  dependencies: pathWord(dependencies),
};
const output = resolve(values.out);
const temp = join(root, "legion.generated.ts.json");
writeFileSync(
  temp,
  JSON.stringify({ format: "legion-connections/2", commit, generator, kinds, rows }, null, 2) + "\n"
);
renameSync(temp, output);
for (const [kind, stat] of Object.entries(kinds)) {
  console.log(`${kind}: ${stat.rows} rows, ${stat.open} open ends`);
}
if (values.placement && html) {
  const placed = placement(program, root, setup.resolved, entries, unresolved);
  const pruned = markedEnds(placed.pruned, rows);
  const target = resolve(values.placement);
  const temp = join(root, "placement.ts.json");
  writeFileSync(
    temp,
    JSON.stringify(
      {
        format: "legion-placement/1",
        commit,
        generator: { ...generator, parse5: html.version },
        ...placed,
        pruned,
      },
      null,
      2
    ) + "\n"
  );
  renameSync(temp, target);
  console.log(
    `placement: ${placed.counts.programs} programs (${placed.counts.production} production), ` +
      `${placed.counts.placed} of ${placed.counts.files} files placed, ${placed.counts.not_reached} reached by no entry; ` +
      `${placed.counts.functions_placed} of ${placed.counts.functions} functions placed, ${placed.counts.over_reach} over-reach, ` +
      `${placed.counts.function_key_collisions} key collisions, ${Object.keys(pruned).length} row-end functions some program reaches and does not run`
  );
}
