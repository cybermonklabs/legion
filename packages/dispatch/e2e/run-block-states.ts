/**
 * A block's seeded state once in a run, before the first row (INFRA-8839 B0). A spec whose rows
 * read a state through `blockState` (e2e/test.ts) can list the states every run of it needs in a
 * module beside it, `<name>.seeds.ts` beside `<name>.e2e.ts`, as `runSeeds`. Before any row,
 * `seedRunBlockStates` (e2e/global-setup.ts) seeds each such state once, in one stack, through the
 * product API, as a worker's first row of the block would; the stack dumps its template, and each
 * other stack's Postgres restores the dump as a template of its own (`importBlockTemplate`,
 * e2e/harness-postgres.ts). Each worker then takes the state from its own stack's template
 * (`DatabaseCopies.adopt`): every row of the block, the first included, reads a fresh copy of it,
 * and no row seeds it. So the rows of such a spec run in any worker, as the project runs them.
 *
 * The seeds run in processes of this module's own, one per stack, because the product API's
 * module (e2e/api.ts) reads its stack's ports when it loads, and in this, the runner's, process it
 * loaded before the stacks started. Each is this module run by Bun, with the stack's index as its
 * `TEST_PARALLEL_INDEX`, as a worker of that stack runs, and `seedingVariable` set. The states are
 * spread over the stacks one by one, in the order the modules list them, so the stacks seed side
 * by side, and the copies of each state start as soon as its dump is written.
 *
 * It seeds nothing where the run's Postgres binaries are not on this side (`pgClientDirectory`): a
 * stack's dump must come from its server's own `pg_dump`. Each worker then seeds its blocks itself,
 * as before. A spec the command line names by any other form than its path, `e2e/<name>.e2e.ts`,
 * has its states seeded by its workers too; a command line that names no spec file runs every
 * spec, and so every `*.seeds.ts`.
 */

import { spawn } from "node:child_process";
import {
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath, pathToFileURL } from "node:url";

import * as api from "./api";
import type { Stack } from "./harness-pool";
import {
  dumpBlockTemplate,
  dumpProcessRows,
  type ImportSteps,
  importBlockTemplate,
  pgClientDirectory,
} from "./harness-postgres";
import { harnessProcessCount } from "./harness-processes";
import { databaseUrl } from "./psql";
import {
  type BlockSeed,
  blockKey,
  blockStatesVariable,
  processTables,
  type SeededIds,
  stackBlockStates,
} from "./reset";

const self = fileURLToPath(import.meta.url);
const named = "e2e/run-block-states.ts";

/** Set to `1` only in the environment `seedAndCopy` gives a stack's seeding process, which is this
 *  module run by Bun: where it is set, the module seeds (`seedInThisStack`). */
const seedingVariable = "DISPATCH_E2E_SEEDING_BLOCK_STATES";

/** What a stack's seeding process writes beside each template's dump: the stack it seeded in,
 *  and the ids the seed returned. */
interface Seeded {
  readonly stack: number;
  readonly ids: SeededIds;
}

/** The `*.seeds.ts` modules in `testDir` whose spec, `<name>.e2e.ts` beside it, the run's command
 *  line selects: every one where `argv` names no spec file, and otherwise each whose spec's
 *  absolute path a spec filter matches. Playwright reads each positional word as a regular
 *  expression against a file's absolute path, and the shard suite passes each spec as an escaped
 *  and anchored one, `(^|/)e2e/<name>\.e2e\.ts$` (.github/scripts/dispatch-browser-shard-suite.sh),
 *  so a word is a spec filter where, read without its backslashes and its closing `$`, it ends in
 *  `.e2e.ts`. */
function seedModules(argv: readonly string[], testDir: string): string[] {
  const filters = argv
    .filter((word) => word.replaceAll("\\", "").replace(/\$$/u, "").endsWith(".e2e.ts"))
    .map((word) => new RegExp(word, "u"));
  return readdirSync(testDir)
    .filter((name) => name.endsWith(".seeds.ts"))
    .map((name) => resolve(testDir, name))
    .filter((path) => {
      const spec = path.replace(/\.seeds\.ts$/u, ".e2e.ts");
      return (
        existsSync(spec) && (filters.length === 0 || filters.some((filter) => filter.test(spec)))
      );
    })
    .sort();
}

/**
 * Seeds each state the run's specs list (`seedModules`) once, the states spread over `stacks`, and
 * puts a copy of each in every other stack's Postgres, then writes `blockStatesVariable` for the
 * workers. It writes nothing, and the workers seed their blocks themselves, where the run has no
 * such module, no Postgres binaries on this side, or two Dispatch processes on a stack.
 */
export async function seedRunBlockStates(
  stacks: readonly Stack[],
  argv: readonly string[],
  testDir: string
): Promise<void> {
  // A second setup in this process (Playwright's UI mode) starts stacks of its own.
  delete process.env[blockStatesVariable];
  const bin = pgClientDirectory();
  const modules = seedModules(argv, testDir);
  if (bin === undefined || modules.length === 0 || stacks.length === 0 || harnessProcessCount === 2)
    return;
  const out = mkdtempSync(join(tmpdir(), "dispatch-e2e-block-states-"));
  try {
    await seedAndCopy(stacks, bin, modules, out);
  } finally {
    rmSync(out, { force: true, recursive: true });
  }
}

/** What one import of a template into a stack took (`importBlockTemplate`): when it began, in ms
 *  after the seeding began, how long it took, and each of its steps. */
interface Imported {
  readonly began: number;
  readonly took: number;
  readonly steps: ImportSteps;
}

/** `seedRunBlockStates`'s seeds and copies, with `out` the directory of the dumps. Each stack's
 *  seeding process takes every module, and seeds its own share of their states (`ownShare`). The
 *  copies of a state start as soon as its dump is written, while the stacks seed on, and each
 *  stack imports one template at a time (`queued`). */
async function seedAndCopy(
  stacks: readonly Stack[],
  bin: string,
  modules: readonly string[],
  out: string
): Promise<void> {
  const started = Date.now();
  const urlOf = (stack: Stack): string => {
    const url = stack.env.DATABASE_URL;
    if (url === undefined) throw new Error(`${named}: stack ${stack.index} has no DATABASE_URL`);
    return url;
  };
  // Each stack's own server-process rows, dumped once for every import into it. A stack that
  // imports nothing still has its dump waited on, after the imports, so its failure is raised.
  const rows = new Map(
    stacks.map((stack) => {
      const file = join(out, `stack-${stack.index}-process-rows.sql`);
      const begun = Date.now();
      const dumped = dumpProcessRows(bin, urlOf(stack), processTables, file).then(
        () => Date.now() - begun
      );
      dumped.catch(() => undefined);
      return [stack.index, { dumped, file }];
    })
  );
  const manifest: Record<string, SeededIds> = {};
  const imports: Promise<Imported>[] = [];
  // The last import queued into each stack, which the next one into it waits for.
  const queued = new Map<number, Promise<unknown>>();
  const copy = (template: string): void => {
    if (template in manifest) return;
    const { ids, stack } = JSON.parse(
      readFileSync(join(out, `${template}.json`), "utf8")
    ) as Seeded;
    manifest[template] = ids;
    for (const other of stacks) {
      if (other.index === stack) continue;
      const own = rows.get(other.index);
      if (own === undefined) throw new Error(`${named}: stack ${other.index} has no rows dump`);
      const imported = (queued.get(other.index) ?? own.dumped).then(async () => {
        const began = Date.now();
        const steps = await importBlockTemplate({
          bin,
          file: join(out, `${template}.dump`),
          processTables,
          rows: own.file,
          template,
          url: urlOf(other),
        });
        return { began: began - started, steps, took: Date.now() - began };
      });
      queued.set(other.index, imported.catch(() => undefined));
      imports.push(imported);
    }
  };
  // What each seeding process wrote to stderr: its seeds' times, and where it seeded nothing,
  // why (`seedInThisStack`).
  const said: string[] = [];
  try {
    await Promise.all(
      stacks.map((stack, share) =>
        seedOneShare(stack, share, stacks.length, modules, out, copy, said)
      )
    );
  } catch (error) {
    await Promise.allSettled(imports);
    throw error;
  }
  const seededAt = Date.now();
  // A seeding process that exited 0 without its `share-<n>.done` stopped part way through its
  // share, as one did when nothing held its event loop open (the comment at the end of this file).
  const unfinished = stacks.filter((_, share) => !existsSync(join(out, `share-${share}.done`)));
  if (unfinished.length > 0) {
    await Promise.allSettled(imports);
    throw new Error(
      `${named}: the seeding process of stack ${unfinished.map((stack) => stack.index).join(", ")} exited 0 before it finished its share of ${modules.join(", ")}; the seeding processes wrote:\n${said.join("\n") || "nothing"}`
    );
  }
  // A template whose line `copy` had not read when its process closed is copied now.
  for (const file of readdirSync(out).filter((name) => name.endsWith(".json"))) {
    copy(file.slice(0, -".json".length));
  }
  const settled = await Promise.allSettled(imports);
  const failed = settled.find((result) => result.status === "rejected");
  if (failed !== undefined) throw (failed as PromiseRejectedResult).reason;
  const rowsTook = await Promise.all([...rows.values()].map((own) => own.dumped));
  for (const line of said) console.error(line);
  // A seed module that left no state is a process that seeded nothing, never a run with nothing
  // to seed: the workers would then seed each block themselves, unseen.
  if (Object.keys(manifest).length === 0) {
    throw new Error(
      `${named}: the stacks seeded no state of ${modules.join(", ")}${said.length === 0 ? ", and no seeding process wrote to stderr" : ""}`
    );
  }
  process.env[blockStatesVariable] = JSON.stringify(manifest);
  const done = settled.map((result) => (result as PromiseFulfilledResult<Imported>).value);
  const range = (values: readonly number[]): string =>
    values.length === 0 ? "none" : `${Math.min(...values)} to ${Math.max(...values)} ms`;
  const steps = (Object.keys(done[0]?.steps ?? {}) as (keyof ImportSteps)[])
    .map((step) => `${step} ${range(done.map((each) => each.steps[step]))}`)
    .join(", ");
  console.error(
    `${named}: seeded ${Object.keys(manifest).length} block states once (${modules.length} spec seed modules) in ${seededAt - started} ms, and put a copy of each in ${stacks.length - 1} other stacks by ${Date.now() - started} ms (${done.length} restores, begun from ${range(done.map((each) => each.began))} after the seeding began, ${range(done.map((each) => each.took))} each: ${steps}; each stack's server rows dumped in ${range(rowsTook)})`
  );
}

/** Runs the seeding process of `stack`, its share `share` of `shares` (`seedInThisStack`), and
 *  gives `copy` each template whose dump it has written, as the process names it on its stdout. */
function seedOneShare(
  stack: Stack,
  share: number,
  shares: number,
  modules: readonly string[],
  out: string,
  copy: (template: string) => void,
  said: string[]
): Promise<void> {
  const command = [self, out, String(share), String(shares), ...modules];
  const { promise, reject, resolve } = Promise.withResolvers<void>();
  const child = spawn("bun", command, {
    env: { ...process.env, [seedingVariable]: "1", TEST_PARALLEL_INDEX: String(stack.index) },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stderr = "";
  child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    stderr += chunk;
  });
  let refused: unknown;
  createInterface({ input: child.stdout }).on("line", (template) => {
    try {
      copy(template);
    } catch (error) {
      refused ??= error;
      child.kill();
    }
  });
  child.on("error", reject);
  child.on("close", (code, signal) => {
    if (stderr.trim() !== "") said.push(stderr.trim());
    if (refused !== undefined) reject(refused);
    else if (code === 0) resolve();
    else {
      reject(
        new Error(
          `${named}: stack ${stack.index} could not seed its share of ${modules.join(", ")} (bun ${command.join(" ")} exited ${code ?? signal}): ${stderr}`
        )
      );
    }
  });
  return promise;
}

/** The `runSeeds` of the seed module `path` (`seedModules`): the module beside a spec the run's
 *  command line names, chosen at run time. e2e/browser-imports.ts accounts for this import by its
 *  function's name: the spec imports the module itself. */
async function importRunSeeds(path: string): Promise<readonly BlockSeed[]> {
  const { runSeeds } = (await import(pathToFileURL(path).href)) as {
    runSeeds?: readonly BlockSeed[];
  };
  if (!Array.isArray(runSeeds)) throw new Error(`${path} exports no runSeeds list`);
  return runSeeds;
}

/** The states of `seeds` that the stack seeding share `share` of `shares` seeds: every `shares`th
 *  of the distinct states, by their order in the modules, from the `share`th on. Two seeds with
 *  one key are one state (`blockKey`), seeded once. */
function ownShare(seeds: readonly BlockSeed[], share: number, shares: number): BlockSeed[] {
  const distinct = new Map(seeds.map((seed) => [blockKey(seed).template, seed]));
  return [...distinct.values()].filter((_, at) => at % shares === share);
}

/** This module run by Bun as a stack's seeding process (`seedAndCopy`): seeds its share of the
 *  states of `modules` (`ownShare`) in the stack `TEST_PARALLEL_INDEX` names, writes each
 *  template's dump and its `Seeded` record to `out` while it seeds the next, names each template
 *  on its stdout once both are written, and last writes `share-<share>.done`. It writes each
 *  seed's time to stderr, and where its share is empty, the paths it was started with and the
 *  modules. */
async function seedInThisStack(
  out: string,
  share: number,
  shares: number,
  modules: readonly string[]
): Promise<void> {
  const bin = pgClientDirectory();
  if (bin === undefined) throw new Error(`${named}: no Postgres binaries to dump a template with`);
  const stack = Number(process.env.TEST_PARALLEL_INDEX ?? "0");
  const states = stackBlockStates(api, (_title, body) => body());
  const seeds: BlockSeed[] = [];
  for (const path of modules) seeds.push(...(await importRunSeeds(path)));
  const own = ownShare(seeds, share, shares);
  if (own.length === 0) {
    console.error(
      `${named}: stack ${stack} has no state to seed: its share ${share} of ${shares} of ${seeds.length} seeds; started as ${process.argv[1]}, this module ${self}, modules ${modules.join(", ")}`
    );
  }
  const dumps: Promise<void>[] = [];
  for (const seed of own) {
    const { template, title } = blockKey(seed);
    const begun = Date.now();
    const ids = await states.state(seed);
    console.error(`${named}: stack ${stack} seeded ${title} in ${Date.now() - begun} ms`);
    // The copy a freeze starts beside holds the template, and a dump needs it alone.
    await states.settled();
    const dumped = (async () => {
      const begun = Date.now();
      await dumpBlockTemplate(bin, databaseUrl(), template, join(out, `${template}.dump`));
      writeFileSync(join(out, `${template}.json`), JSON.stringify({ ids, stack } satisfies Seeded));
      console.error(`${named}: stack ${stack} dumped ${template} in ${Date.now() - begun} ms`);
      // Written at once, so no exit loses it: the runner starts the template's copies on it.
      writeSync(1, `${template}\n`);
    })();
    dumped.catch(() => undefined);
    dumps.push(dumped);
  }
  await Promise.all(dumps);
  writeFileSync(join(out, `share-${share}.done`), `${dumps.length}\n`);
}

if (process.env[seedingVariable] === "1") {
  const [out, share, shares, ...modules] = process.argv.slice(2);
  // The harness's psql session (e2e/psql.ts) and its pipes are unref'd, so that it keeps no
  // finished worker alive. Here nothing else holds the event loop open, so at the seed's first wait
  // on psql Bun found the loop empty and ended the process with exit 0, its share unseeded and
  // nothing written (INFRA-8839 B0's runs bj-20261218t175502-3f498f81-9f47 and
  // bj-20261218t184030-05e54eae-fe52). This interval holds the loop
  // open until the seeds settle, and the process then exits itself.
  setInterval(() => {}, 60_000);
  seedInThisStack(out, Number(share), Number(shares), modules).then(
    () => process.exit(0),
    (error: unknown) => {
      console.error(error);
      process.exit(1);
    }
  );
}
