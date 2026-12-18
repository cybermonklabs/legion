/**
 * A block's seeded state once in a run, beside the workers' start (INFRA-8839 B0). A spec whose
 * rows read a state through `blockState` (e2e/test.ts) can list the states every run of it needs
 * in a module beside it, `<name>.seeds.ts` beside `<name>.e2e.ts`, as `runSeeds`.
 * `seedRunBlockStates` (e2e/global-setup.ts) seeds each such state once, in one stack, through the
 * product API, as a worker's first row of the block would; the stack dumps its template, and each
 * other stack's Postgres loads the dump's rows into a copy of its own database as a template of its
 * own (`importBlockTemplate`, e2e/harness-postgres.ts). Each worker then takes the state from its
 * own stack's template (`DatabaseCopies.adopt`): every row of the block, the first included, reads
 * a fresh copy of it, and no row seeds it. So the rows of such a spec run in any worker, as the
 * project runs them.
 *
 * The setup returns once each stack has begun its last seed (`seedRunBlockStates`), so the workers
 * start and launch their browsers beside the last seeds and the copies. Each worker asks the run
 * for the states (`runBlockStates`, e2e/reset.ts), which answers once the worker's own stack holds
 * a copy of each and no seeding process uses it: a block's first row in the worker waits in its
 * seed phase, and any other row before its reset.
 * A setup that waited for the seeds put whole-text-input's first row 3.6 s later than at the base,
 * at the median of five runs (INFRA-8839 B0's runs bj-20261218t211833-59c81afe-e396 to
 * bj-20261218t211906-59c81afe-f69a).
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
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath, pathToFileURL } from "node:url";

import * as api from "./api";
import type { Stack } from "./harness-pool";
import {
  databaseCopies,
  dumpBlockTemplate,
  type ImportSteps,
  importBlockTemplate,
  pgClientDirectory,
  writeTemplateData,
} from "./harness-postgres";
import { harnessProcessCount } from "./harness-processes";
import { databaseUrl } from "./psql";
import {
  type BlockSeed,
  blockKey,
  blockStatesVariable,
  processTables,
  type RunStatesAnswer,
  type SeededIds,
  stackBlockStates,
} from "./reset";

/** The states the run seeded, by their templates' names, with the ids each seed returned. */
type RunStates = Readonly<Record<string, SeededIds>>;

/** Each stack's states once the run has left the stack with a copy of each (`seedAndCopy`), as
 *  `Promise.withResolvers` makes them. */
export type StacksFree = ReadonlyMap<
  number,
  {
    readonly promise: Promise<RunStates>;
    readonly resolve: (states: RunStates) => void;
    readonly reject: (reason: unknown) => void;
  }
>;

const self = fileURLToPath(import.meta.url);
const named = "e2e/run-block-states.ts";

/** Set to `1` only in the environment `seedAndCopy` gives a stack's seeding process, which is this
 *  module run by Bun: where it is set, the module seeds (`seedInThisStack`). */
const seedingVariable = "DISPATCH_E2E_SEEDING_BLOCK_STATES";

/** The copy of a stack's database that its seeding process makes before any seed, which holds the
 *  stack's own server-process rows: each import into the stack starts from it. */
const baseTemplate = "dispatch_e2e_block_base";

/** The line a stack's seeding process writes to stdout as it begins its last seed, or as it begins
 *  where it seeds none: no database's name, since it holds spaces. */
const lastSeedBegun = "last seed begun";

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
 * Starts the seeds of each state the run's specs list (`seedModules`), the states spread over
 * `stacks`, and the copies of each into every other stack's Postgres, and returns once each stack's
 * seeding process has begun its last seed, or ended, so the workers start beside the last seeds and
 * the copies; the workers ask for the states (`blockStatesVariable`). It returns the function that
 * waits for the seeding to end, stops answering and removes the dumps, and throws the seeding's
 * failure, with which each worker that asked has been answered too. It starts nothing, and the
 * workers seed their blocks themselves, where the run has no such module, no Postgres binaries on
 * this side, or two Dispatch processes on a stack.
 *
 * It returns at the last seed, not at the first: a worker starts in about 1.6 s, and each worker's
 * first row waits for the rest in its seed phase, so a return before every seed left four workers
 * of foot-sweep, whose seeding took 4.7 s, waiting 2.9 to 3.0 s each, and the seed share at 7.5%
 * (INFRA-8839 B0's run bj-20261218t224331-ee2d9134-b2fe, its first rows' `blockState wait` steps).
 */
export async function seedRunBlockStates(
  stacks: readonly Stack[],
  argv: readonly string[],
  testDir: string
): Promise<(() => Promise<void>) | undefined> {
  // A second setup in this process (Playwright's UI mode) starts stacks of its own.
  delete process.env[blockStatesVariable];
  const bin = pgClientDirectory();
  const modules = seedModules(argv, testDir);
  if (bin === undefined || modules.length === 0 || stacks.length === 0 || harnessProcessCount === 2)
    return undefined;
  const out = mkdtempSync(join(tmpdir(), "dispatch-e2e-block-states-"));
  const free: StacksFree = new Map(
    stacks.map((stack) => [
      stack.index,
      Promise.withResolvers<Readonly<Record<string, SeededIds>>>(),
    ])
  );
  for (const stack of free.values()) stack.promise.catch(() => undefined);
  const lastBegun = new Map(stacks.map((stack) => [stack.index, Promise.withResolvers<void>()]));
  const began = Date.now();
  const seeding = seedAndCopy(stacks, bin, modules, out, free, lastBegun).catch(
    (error: unknown) => {
      for (const stack of free.values()) stack.reject(error);
      throw error;
    }
  );
  seeding
    .finally(() => {
      for (const stack of lastBegun.values()) stack.resolve();
    })
    .catch(() => undefined);
  let answering: Answering;
  try {
    answering = await answerWorkers(free);
  } catch (error) {
    await seeding.catch(() => undefined);
    rmSync(out, { force: true, recursive: true });
    throw error;
  }
  process.env[blockStatesVariable] = answering.address;
  await Promise.all([...lastBegun.values()].map((stack) => stack.promise));
  console.error(
    `${named}: the setup returns ${Date.now() - began} ms after the seeding began, each stack's last seed begun`
  );
  return async () => {
    answering.close();
    try {
      await seeding;
    } finally {
      rmSync(out, { force: true, recursive: true });
    }
  };
}

/** Where `answerWorkers` answers, `<host>:<port>`, and the function that stops it answering. */
export interface Answering {
  readonly address: string;
  readonly close: () => void;
}

/** A server on the loopback interface that answers each worker that writes its stack's index and
 *  a line break (`runBlockStates`, e2e/reset.ts) with one line of JSON, `RunStatesAnswer`, once
 *  `free` gives that stack's states or the seeding's failure, and then ends the connection. It is
 *  unref'd: the workers it answers hold the runner open, not it. */
export async function answerWorkers(free: StacksFree): Promise<Answering> {
  const server = createServer((socket) => {
    socket.setEncoding("utf8");
    socket.on("error", () => undefined);
    let asked = "";
    const ask = (chunk: string): void => {
      asked += chunk;
      const end = asked.indexOf("\n");
      if (end < 0) return;
      socket.off("data", ask);
      const stack = asked.slice(0, end);
      const states = /^(0|[1-9][0-9]*)$/u.test(stack) ? free.get(Number(stack)) : undefined;
      (states?.promise ?? Promise.reject(new Error(`${named}: the run has no stack ${stack}`)))
        .then(
          (each): RunStatesAnswer => ({ states: each }),
          (error: unknown): RunStatesAnswer => ({
            error: error instanceof Error ? (error.stack ?? error.message) : String(error),
          })
        )
        .then((answer) => socket.end(`${JSON.stringify(answer)}\n`));
    };
    socket.on("data", ask);
  });
  server.unref();
  const { promise, reject, resolve } = Promise.withResolvers<void>();
  server.once("error", reject);
  server.listen(0, "127.0.0.1", () => resolve());
  await promise;
  const bound = server.address();
  if (bound === null || typeof bound === "string") {
    server.close();
    throw new Error(`${named}: the server for the workers is bound to ${String(bound)}, no port`);
  }
  return { address: `127.0.0.1:${bound.port}`, close: () => server.close() };
}

/** What one import of a template into a stack took (`importBlockTemplate`): when it began, in ms
 *  after the seeding began, how long it took and each of its steps, and how long the template's
 *  rows took to write (`writeTemplateData`), once for each template. */
interface Imported {
  readonly began: number;
  readonly took: number;
  readonly steps: ImportSteps;
  readonly data: number;
}

/** `seedRunBlockStates`'s seeds and copies, with `out` the directory of the dumps. Each stack's
 *  seeding process takes every module, seeds its own share of their states (`ownShare`), and
 *  copies its stack's database as the base of the imports into it. The copies of a state start as
 *  soon as its dump is written and each other stack's base is made, while the stacks seed on.
 *  `lastBegun` hears each process begin its last seed (`lastSeedBegun`). Each stack is free once
 *  every seeding process has ended and each import into it has: `free` then gives its states. */
async function seedAndCopy(
  stacks: readonly Stack[],
  bin: string,
  modules: readonly string[],
  out: string,
  free: StacksFree,
  lastBegun: ReadonlyMap<number, { readonly resolve: () => void }>
): Promise<void> {
  const started = Date.now();
  const urlOf = (stack: Stack): string => {
    const url = stack.env.DATABASE_URL;
    if (url === undefined) throw new Error(`${named}: stack ${stack.index} has no DATABASE_URL`);
    return url;
  };
  // Each stack's base, made once its seeding process names it, or exits 0 having made it.
  const bases = new Map(stacks.map((stack) => [stack.index, Promise.withResolvers<void>()]));
  for (const base of bases.values()) base.promise.catch(() => undefined);
  const manifest: Record<string, SeededIds> = {};
  const imports: { readonly into: number; readonly imported: Promise<Imported> }[] = [];
  const copy = (template: string): void => {
    if (template in manifest) return;
    const { ids, stack } = JSON.parse(
      readFileSync(join(out, `${template}.json`), "utf8")
    ) as Seeded;
    manifest[template] = ids;
    const begun = Date.now();
    const data = writeTemplateData(
      bin,
      join(out, `${template}.dump`),
      processTables,
      join(out, `${template}.sql`)
    ).then((written) => ({ took: Date.now() - begun, written }));
    data.catch(() => undefined);
    for (const other of stacks) {
      if (other.index === stack) continue;
      imports.push({
        imported: Promise.all([data, bases.get(other.index)?.promise]).then(async ([written]) => {
          const began = Date.now();
          const steps = await importBlockTemplate({
            base: baseTemplate,
            bin,
            data: written.written,
            template,
            url: urlOf(other),
          });
          return { began: began - started, data: written.took, steps, took: Date.now() - began };
        }),
        into: other.index,
      });
    }
  };
  // What each seeding process wrote to stderr: its base's and its seeds' times, and where it
  // seeded nothing, why (`seedInThisStack`).
  const said: string[] = [];
  const seeding = await Promise.allSettled(
    stacks.map((stack, share) =>
      seedOneShare(stack, share, stacks.length, modules, out, said, (database) => {
        if (database === lastSeedBegun) lastBegun.get(stack.index)?.resolve();
        else if (database === baseTemplate) bases.get(stack.index)?.resolve();
        else copy(database);
      })
    )
  );
  for (const stack of lastBegun.values()) stack.resolve();
  const seededAt = Date.now();
  // A seeding process that exited 0 without its `share-<n>.done` stopped part way through its
  // share, as one did when nothing held its event loop open (the comment at the end of this file).
  const unfinished = stacks.filter((_, share) => !existsSync(join(out, `share-${share}.done`)));
  const refused = seeding.find((result) => result.status === "rejected");
  if (refused !== undefined || unfinished.length > 0) {
    const stopped = new Error(`${named}: a seeding process stopped`);
    for (const base of bases.values()) base.reject(stopped);
    await Promise.allSettled(imports.map((each) => each.imported));
    if (refused !== undefined) throw (refused as PromiseRejectedResult).reason;
    throw new Error(
      `${named}: the seeding process of stack ${unfinished.map((stack) => stack.index).join(", ")} exited 0 before it finished its share of ${modules.join(", ")}; the seeding processes wrote:\n${said.join("\n") || "nothing"}`
    );
  }
  // Each process made its base, where its stack imports a state, before it exited; a line of it or
  // of a template that was not read before its process closed is taken now.
  for (const base of bases.values()) base.resolve();
  for (const file of readdirSync(out).filter((name) => name.endsWith(".json"))) {
    copy(file.slice(0, -".json".length));
  }
  // A seed module that left no state is a process that seeded nothing, never a run with nothing
  // to seed: the workers would then seed each block themselves, unseen.
  if (Object.keys(manifest).length === 0) {
    for (const line of said) console.error(line);
    throw new Error(
      `${named}: the stacks seeded no state of ${modules.join(", ")}${said.length === 0 ? ", and no seeding process wrote to stderr" : ""}`
    );
  }
  const freeAt: number[] = [];
  const freeing = stacks.map((stack) =>
    Promise.all(
      imports.filter((each) => each.into === stack.index).map((each) => each.imported)
    ).then(
      () => {
        freeAt.push(Date.now() - started);
        free.get(stack.index)?.resolve(manifest);
      },
      (error: unknown) => free.get(stack.index)?.reject(error)
    )
  );
  const settled = await Promise.allSettled(imports.map((each) => each.imported));
  await Promise.all(freeing);
  const failed = settled.find((result) => result.status === "rejected");
  if (failed !== undefined) throw (failed as PromiseRejectedResult).reason;
  for (const line of said) console.error(line);
  const done = settled.map((result) => (result as PromiseFulfilledResult<Imported>).value);
  const range = (values: readonly number[]): string =>
    values.length === 0 ? "none" : `${Math.min(...values)} to ${Math.max(...values)} ms`;
  const steps = (Object.keys(done[0]?.steps ?? {}) as (keyof ImportSteps)[])
    .map((step) => `${step} ${range(done.map((each) => each.steps[step]))}`)
    .join(", ");
  console.error(
    `${named}: seeded ${Object.keys(manifest).length} block states once (${modules.length} spec seed modules) in ${seededAt - started} ms, and put a copy of each in ${stacks.length - 1} other stacks by ${Date.now() - started} ms (${done.length} imports, begun from ${range(done.map((each) => each.began))} after the seeding began, ${range(done.map((each) => each.took))} each: ${steps}; each template's rows written in ${range(done.map((each) => each.data))}); each stack free from ${range(freeAt)} after the seeding began`
  );
}

/** Runs the seeding process of `stack`, its share `share` of `shares` (`seedInThisStack`), and
 *  gives `heard` each database it names on its stdout: its stack's base, then each template whose
 *  dump it has written. */
function seedOneShare(
  stack: Stack,
  share: number,
  shares: number,
  modules: readonly string[],
  out: string,
  said: string[],
  heard: (database: string) => void
): Promise<void> {
  const command = [self, out, String(share), String(shares), ...modules];
  const { promise, reject, resolve } = Promise.withResolvers<void>();
  // A seeding process is what the workers wait for, so it asks the run for no state of its own.
  const child = spawn("bun", command, {
    env: {
      ...process.env,
      [blockStatesVariable]: "",
      [seedingVariable]: "1",
      TEST_PARALLEL_INDEX: String(stack.index),
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stderr = "";
  child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    stderr += chunk;
  });
  let refused: unknown;
  createInterface({ input: child.stdout }).on("line", (database) => {
    try {
      heard(database);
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
 *  template's rows (`dumpBlockTemplate`) and its `Seeded` record to `out` while it seeds the next,
 *  and names each template on its stdout once both are written. Where another stack seeds a state,
 *  it copies the stack's database as its base (`baseTemplate`) and names that too. It writes
 *  `lastSeedBegun` to stdout as it begins its last seed, or at once where it seeds none. Last it
 *  writes `share-<share>.done`. It writes each step's time to stderr, and where its share is empty,
 *  the paths it was started with and the modules. */
async function seedInThisStack(
  out: string,
  share: number,
  shares: number,
  modules: readonly string[]
): Promise<void> {
  const bin = pgClientDirectory();
  if (bin === undefined) throw new Error(`${named}: no Postgres binaries to dump a template with`);
  const stack = Number(process.env.TEST_PARALLEL_INDEX ?? "0");
  const seeds: BlockSeed[] = [];
  for (const path of modules) seeds.push(...(await importRunSeeds(path)));
  const own = ownShare(seeds, share, shares);
  if (own.length === 0) {
    console.error(
      `${named}: stack ${stack} has no state to seed: its share ${share} of ${shares} of ${seeds.length} seeds; started as ${process.argv[1]}, this module ${self}, modules ${modules.join(", ")}`
    );
  }
  // The stack's database, held off its server as a freeze holds it, as the base of each import
  // into the stack: none where the stack seeds every state, and after its own seeds where it seeds
  // any, since it then has nothing to import before its own seeds are done. Its rows of every table
  // but `processTables` are replaced in each import, so they may be a seed's. Each line this
  // process writes to stdout is written at once, so no exit loses it.
  const copyBase = async (): Promise<void> => {
    const based = Date.now();
    await api.quiesceDocuments();
    await api.holdDatabase();
    try {
      await databaseCopies(databaseUrl()).snapshot(baseTemplate);
    } finally {
      await api.releaseDatabase();
    }
    console.error(`${named}: stack ${stack} copied its base in ${Date.now() - based} ms`);
    writeSync(1, `${baseTemplate}\n`);
  };
  const imports = new Set(seeds.map((seed) => blockKey(seed).template)).size > own.length;
  if (own.length === 0) writeSync(1, `${lastSeedBegun}\n`);
  if (imports && own.length === 0) await copyBase();
  const states = stackBlockStates(api, (_title, body) => body());
  const dumps: Promise<void>[] = [];
  for (const [at, seed] of own.entries()) {
    const { template, title } = blockKey(seed);
    const begun = Date.now();
    if (at === own.length - 1) writeSync(1, `${lastSeedBegun}\n`);
    const ids = await states.state(seed);
    console.error(`${named}: stack ${stack} seeded ${title} in ${Date.now() - begun} ms`);
    // The copy a freeze starts beside holds the template, and a dump needs it alone.
    await states.settled();
    const dumped = (async () => {
      const begun = Date.now();
      await dumpBlockTemplate(
        bin,
        databaseUrl(),
        template,
        join(out, `${template}.dump`),
        processTables
      );
      writeFileSync(join(out, `${template}.json`), JSON.stringify({ ids, stack } satisfies Seeded));
      console.error(`${named}: stack ${stack} dumped ${template} in ${Date.now() - begun} ms`);
      writeSync(1, `${template}\n`);
    })();
    dumped.catch(() => undefined);
    dumps.push(dumped);
  }
  if (imports && own.length > 0) await copyBase();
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
