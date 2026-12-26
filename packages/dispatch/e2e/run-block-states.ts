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
import { createRequire } from "node:module";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";

import * as api from "./api";
import type { Stack } from "./harness-pool";
import { dumpSnapshot, loadSnapshot, pgClientDirectory } from "./harness-postgres";
import { harnessProcessCount } from "./harness-processes";
import { databaseUrl } from "./psql";
import {
  type BlockSeed,
  blockKey,
  blockStatesVariable,
  type RunStatesAnswer,
  type SeededIds,
  stackBlockStates,
} from "./reset";

type RunStates = Readonly<Record<string, SeededIds>>;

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
const loadSeedModule = createRequire(import.meta.url);

const seedingVariable = "DISPATCH_E2E_SEEDING_BLOCK_STATES";

const lastSeedBegun = "last seed begun";

interface Seeded {
  readonly stack: number;
  readonly ids: SeededIds;
}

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

export async function seedRunBlockStates(
  stacks: readonly Stack[],
  argv: readonly string[],
  testDir: string
): Promise<(() => Promise<void>) | undefined> {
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
  const seeding = seedAndLoad(stacks, bin, modules, out, free, lastBegun).catch(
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

export interface Answering {
  readonly address: string;
  readonly close: () => void;
}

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

interface Loaded {
  readonly began: number;
  readonly took: number;
}

async function seedAndLoad(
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
  const manifest: Record<string, SeededIds> = {};
  const loads: { readonly into: number; readonly loaded: Promise<Loaded> }[] = [];
  const load = (schema: string): void => {
    if (schema in manifest) return;
    const { ids, stack } = JSON.parse(readFileSync(join(out, `${schema}.json`), "utf8")) as Seeded;
    manifest[schema] = ids;
    for (const other of stacks) {
      if (other.index === stack) continue;
      const began = Date.now();
      loads.push({
        into: other.index,
        loaded: loadSnapshot(bin, urlOf(other), schema, join(out, `${schema}.dump`)).then(() => ({
          began: began - started,
          took: Date.now() - began,
        })),
      });
    }
  };
  const said: string[] = [];
  const seeding = await Promise.allSettled(
    stacks.map((stack, share) =>
      seedOneShare(stack, share, stacks.length, modules, out, said, (schema) => {
        if (schema === lastSeedBegun) lastBegun.get(stack.index)?.resolve();
        else load(schema);
      })
    )
  );
  for (const stack of lastBegun.values()) stack.resolve();
  const seededAt = Date.now();
  const unfinished = stacks.filter((_, share) => !existsSync(join(out, `share-${share}.done`)));
  const refused = seeding.find((result) => result.status === "rejected");
  if (refused !== undefined || unfinished.length > 0) {
    await Promise.allSettled(loads.map((each) => each.loaded));
    if (refused !== undefined) throw (refused as PromiseRejectedResult).reason;
    throw new Error(
      `${named}: the seeding process of stack ${unfinished.map((stack) => stack.index).join(", ")} exited 0 before it finished its share of ${modules.join(", ")}; the seeding processes wrote:\n${said.join("\n") || "nothing"}`
    );
  }
  for (const file of readdirSync(out).filter((name) => name.endsWith(".json"))) {
    load(file.slice(0, -".json".length));
  }
  if (Object.keys(manifest).length === 0) {
    for (const line of said) console.error(line);
    throw new Error(
      `${named}: the stacks seeded no state of ${modules.join(", ")}${said.length === 0 ? ", and no seeding process wrote to stderr" : ""}`
    );
  }
  const freeAt: number[] = [];
  const freeing = stacks.map((stack) =>
    Promise.all(loads.filter((each) => each.into === stack.index).map((each) => each.loaded)).then(
      () => {
        freeAt.push(Date.now() - started);
        free.get(stack.index)?.resolve(manifest);
      },
      (error: unknown) => free.get(stack.index)?.reject(error)
    )
  );
  const settled = await Promise.allSettled(loads.map((each) => each.loaded));
  await Promise.all(freeing);
  const failed = settled.find((result) => result.status === "rejected");
  if (failed !== undefined) throw (failed as PromiseRejectedResult).reason;
  for (const line of said) console.error(line);
  const done = settled.map((result) => (result as PromiseFulfilledResult<Loaded>).value);
  const range = (values: readonly number[]): string =>
    values.length === 0 ? "none" : `${Math.min(...values)} to ${Math.max(...values)} ms`;
  console.error(
    `${named}: seeded ${Object.keys(manifest).length} block states once (${modules.length} spec seed modules) in ${seededAt - started} ms, and loaded each into ${stacks.length - 1} other stacks by ${Date.now() - started} ms (${done.length} loads, begun from ${range(done.map((each) => each.began))} after the seeding began, ${range(done.map((each) => each.took))} each); each stack free from ${range(freeAt)} after the seeding began`
  );
}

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

function importRunSeeds(path: string): readonly BlockSeed[] {
  const { runSeeds } = loadSeedModule(path) as { runSeeds?: readonly BlockSeed[] };
  if (!Array.isArray(runSeeds)) throw new Error(`${path} exports no runSeeds list`);
  return runSeeds;
}

function ownShare(seeds: readonly BlockSeed[], share: number, shares: number): BlockSeed[] {
  const distinct = new Map(seeds.map((seed) => [blockKey(seed).schema, seed]));
  return [...distinct.values()].filter((_, at) => at % shares === share);
}

async function seedInThisStack(
  out: string,
  share: number,
  shares: number,
  modules: readonly string[]
): Promise<void> {
  const bin = pgClientDirectory();
  if (bin === undefined) throw new Error(`${named}: no Postgres binaries to dump a snapshot with`);
  const stack = Number(process.env.TEST_PARALLEL_INDEX ?? "0");
  const seeds: BlockSeed[] = [];
  for (const path of modules) seeds.push(...importRunSeeds(path));
  const own = ownShare(seeds, share, shares);
  if (own.length === 0) {
    console.error(
      `${named}: stack ${stack} has no state to seed: its share ${share} of ${shares} of ${seeds.length} seeds; started as ${process.argv[1]}, this module ${self}, modules ${modules.join(", ")}`
    );
    writeSync(1, `${lastSeedBegun}\n`);
  }
  const states = stackBlockStates(api, (_title, body) => body());
  const dumps: Promise<void>[] = [];
  for (const [at, seed] of own.entries()) {
    const { schema, title } = blockKey(seed);
    const begun = Date.now();
    if (at === own.length - 1) writeSync(1, `${lastSeedBegun}\n`);
    const ids = await states.state(seed);
    console.error(`${named}: stack ${stack} seeded ${title} in ${Date.now() - begun} ms`);
    const dumped = (async () => {
      const begun = Date.now();
      await dumpSnapshot(bin, databaseUrl(), schema, join(out, `${schema}.dump`));
      writeFileSync(join(out, `${schema}.json`), JSON.stringify({ ids, stack } satisfies Seeded));
      console.error(`${named}: stack ${stack} dumped ${schema} in ${Date.now() - begun} ms`);
      writeSync(1, `${schema}\n`);
    })();
    dumped.catch(() => undefined);
    dumps.push(dumped);
  }
  await Promise.all(dumps);
  writeFileSync(join(out, `share-${share}.done`), `${dumps.length}\n`);
}

if (process.env[seedingVariable] === "1") {
  const [out, share, shares, ...modules] = process.argv.slice(2);
  setInterval(() => {}, 60_000);
  seedInThisStack(out, Number(share), Number(shares), modules).then(
    () => process.exit(0),
    (error: unknown) => {
      console.error(error);
      process.exit(1);
    }
  );
}
