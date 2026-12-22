import { expect, test } from "bun:test";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";
import { type HostGate, hostGate, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { stackBucket, stackBucketsVariable, startStacks } from "../harness-pool";
import {
  harnessPorts,
  refuseStackConflicts,
  stackConflicts,
  stackIndex,
  stacksVariable,
  stackValue,
  withoutHarnessPort,
} from "../harness-ports";
import { rowLimit, runBounded } from "./bounded-subprocess";

const psqlModule = fileURLToPath(new URL("../psql.ts", import.meta.url));
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

// Every child this file starts reads this home rather than the caller's, so no cache,
// configuration or credential of the developer's own can change what a case here proves.
const home = temporaryDirectory("harness-stacks-home");

/** Two stacks as `e2e/global-setup.ts` writes them: one record per stack, each holding that
 *  stack's own variables. */
const manifest = JSON.stringify([
  { DATABASE_URL: "postgres://stack-0", FAKE_ENVOY_PORT: "9100" },
  { DATABASE_URL: "postgres://stack-1", FAKE_ENVOY_PORT: "9101", PLAIN_HTTP_PORT: "9301" },
]);

function run(argv: string[], env: Record<string, string>) {
  return runBounded({
    argv,
    bound: "short",
    cwd: dispatchPackage,
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      // The child writes under its temporary directory, which on a machine whose TMPDIR names
      // the only writable volume is not /tmp.
      TMPDIR: tmpdir(),
      ...env,
    },
    from: import.meta.url,
  });
}

test("a worker reads the manifest record its own index selects", () => {
  // Worker 1 is the manifest's second record, under every name that record holds.
  const worker = { [stacksVariable]: manifest, TEST_PARALLEL_INDEX: "1" };
  expect(stackValue(worker, "FAKE_ENVOY_PORT")).toBe("9101");
  expect(stackValue(worker, "DATABASE_URL")).toBe("postgres://stack-1");
  // A process with no index of its own is stack 0, which is the config's own evaluation,
  // `globalSetup` itself and every listener the pool starts.
  expect(stackValue({ [stacksVariable]: manifest }, "FAKE_ENVOY_PORT")).toBe("9100");
  // A plain variable with no manifest at all resolves itself: a run against servers a person
  // started, a deployed run, and every process the pool hands a stack's values to.
  expect(stackValue({ FAKE_ENVOY_PORT: "9100" }, "FAKE_ENVOY_PORT")).toBe("9100");
  // The manifest wins over the plain name where its record holds the variable, and the plain
  // name answers where the record does not.
  const both = { ...worker, DISPATCH_E2E_PORT: "9200", FAKE_ENVOY_PORT: "9999" };
  expect(stackValue(both, "FAKE_ENVOY_PORT")).toBe("9101");
  expect(stackValue(both, "DISPATCH_E2E_PORT")).toBe("9200");
  // An index the manifest holds no record for falls through to the plain name rather than
  // refusing: those names are stack 0's.
  expect(stackValue({ ...both, TEST_PARALLEL_INDEX: "7" }, "FAKE_ENVOY_PORT")).toBe("9999");
});

test("a malformed manifest is refused by name, whatever shape it has", () => {
  for (const given of ["{", "{}", '"one"', "[1]", '[{"FAKE_ENVOY_PORT":9100}]', "[[]]"]) {
    expect(() => stackValue({ [stacksVariable]: given }, "FAKE_ENVOY_PORT")).toThrow(
      `${stacksVariable} must hold this run's stacks as JSON`
    );
  }
  // An empty value is an unset one: nothing started a pool, so the plain names answer.
  expect(stackValue({ [stacksVariable]: "", FAKE_ENVOY_PORT: "9100" }, "FAKE_ENVOY_PORT")).toBe(
    "9100"
  );
});

test("the stack index is Playwright's own, validated", () => {
  expect(stackIndex({})).toBe(0);
  expect(stackIndex({ TEST_PARALLEL_INDEX: "" })).toBe(0);
  expect(stackIndex({ TEST_PARALLEL_INDEX: "3" })).toBe(3);
  for (const value of ["-1", "one", " 2", "2.5", "01"]) {
    expect(() => stackIndex({ TEST_PARALLEL_INDEX: value })).toThrow(
      `TEST_PARALLEL_INDEX must be the stack's index, a number from 0 up, not ${JSON.stringify(value)}`
    );
  }
});

test("a spec that starts a listener of its own clears the port under both of its names", () => {
  const env = {
    [stacksVariable]: manifest,
    FAKE_ENVOY_PORT: "9100",
    PLAIN_HTTP_PORT: "9300",
    TEST_PARALLEL_INDEX: "1",
  };
  // Both names gone, so the child binds port 0 rather than the port the harness listener holds,
  // and the other listeners' ports reach it untouched.
  const cleared = withoutHarnessPort("fakeEnvoy", env);
  expect(harnessPorts(cleared).fakeEnvoy.port).toBe(0);
  expect(harnessPorts(cleared).plainHttp.port).toBe(9301);
  expect(cleared.TEST_PARALLEL_INDEX).toBe("1");
  // Only this process's own record is rewritten: the child is still part of this run, and the
  // other stacks' servers are still up.
  expect(stackValue({ ...cleared, TEST_PARALLEL_INDEX: "0" }, "FAKE_ENVOY_PORT")).toBe("9100");
  // A run of one stack names the port once, under the plain name, and stack 0 is what a process
  // with no index resolves.
  const one = { FAKE_ENVOY_PORT: "9100" };
  expect(harnessPorts(withoutHarnessPort("fakeEnvoy", one)).fakeEnvoy.port).toBe(0);
});

test("harnessPorts resolves the stack's ports and keeps both of its refusals", () => {
  const ports = JSON.stringify([
    { FAKE_ENVOY_PORT: "9100" },
    { DISPATCH_E2E_PORT: "9201", FAKE_ENVOY_PORT: "9101" },
  ]);
  const worker = { [stacksVariable]: ports, DISPATCH_E2E_PORT: "9200", TEST_PARALLEL_INDEX: "1" };
  expect(harnessPorts(worker).fakeEnvoy.port).toBe(9101);
  expect(harnessPorts(worker).dispatch.port).toBe(9201);
  // Stack 1 names no plain-HTTP port, so it falls back to the plain name, unset here.
  expect(harnessPorts(worker).plainHttp.port).toBe(0);
  // Stack 0 names no Dispatch port, so it reads the one DISPATCH_E2E_PORT names.
  expect(harnessPorts({ ...worker, TEST_PARALLEL_INDEX: "0" }).dispatch.port).toBe(9200);
  const malformed = JSON.stringify([{}, { FAKE_ENVOY_PORT: "0x2249" }]);
  expect(() => harnessPorts({ ...worker, [stacksVariable]: malformed })).toThrow(
    "FAKE_ENVOY_PORT must be a port number"
  );
  const duplicated = JSON.stringify([{}, { DISPATCH_E2E_PORT: "9101", FAKE_ENVOY_PORT: "9101" }]);
  expect(() => harnessPorts({ ...worker, [stacksVariable]: duplicated })).toThrow(
    "DISPATCH_E2E_PORT and FAKE_ENVOY_PORT name port 9101"
  );
});

// What a run of more than one stack refuses before it starts anything, and why the list is
// exactly these. Each variable names a thing ONE stack owns, so a run that honoured it would
// hand every stack the one database, the one set of servers or the one port - and the rows
// would then delete each other's fixtures, because e2e/test.ts truncates that database before
// every row, and fail as though the product were broken. `DISPATCH_E2E_REUSE_SERVERS` is the
// one that goes unnoticed without a row here: `globalSetup` returns on it before it starts
// anything, so a `--workers 4 DISPATCH_E2E_REUSE_SERVERS=1` that is not refused puts four
// workers on one server in silence.
test("a run of more than one stack refuses every variable one stack owns, by name", () => {
  const refused: Record<string, string> = {
    DATABASE_URL: "postgres://localhost/dispatch",
    // A bus run gives each stack a JetStream server of its own (e2e/harness-bus.ts): one bus
    // named for the run would hand every stack's fake listener the other stacks' frames.
    DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:4222",
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_REUSE_SERVERS: "1",
    PLAYWRIGHT_BASE_URL: "https://dispatch.example",
    // One harness port, which is refused for its own reason: a port is one listener's.
    FAKE_ENVOY_PORT: "9100",
  };
  for (const [variable, value] of Object.entries(refused)) {
    expect(stackConflicts({ [variable]: value })).toEqual([variable]);
    expect(() => refuseStackConflicts(2, { [variable]: value })).toThrow(
      new RegExp(`2 Playwright workers run 2 stacks.*${variable} must not be set`, "s")
    );
    // One worker is one stack, and one stack is what every one of these belongs to.
    expect(() => refuseStackConflicts(1, { [variable]: value })).not.toThrow();
  }
  // `DISPATCH_E2E_PROCESSES=1` is what one stack runs, so it is no conflict.
  expect(stackConflicts({ DISPATCH_E2E_PROCESSES: "1" })).toEqual([]);
});

test("a run of more than one stack that sets none of them is not refused", () => {
  expect(stackConflicts({ HOME: home, TMPDIR: tmpdir() })).toEqual([]);
  expect(() => refuseStackConflicts(2, { HOME: home, TMPDIR: tmpdir() })).not.toThrow();
});

test("a run of more than one stack refuses to start without a Postgres provider", async () => {
  // Each stack runs a Postgres of its own, because e2e/reset.ts truncates its database before
  // every row. The refusal comes before a server starts, and it leaves nothing behind: the run
  // directory it made is removed with everything else the failed start held.
  await expect(startStacks(2, { env: {} })).rejects.toThrow(
    "2 Playwright workers run 2 stacks, each with a Postgres of its own"
  );
});

/** A file store on a port the kernel chose that answers each request with the status `answer`
 *  gives its method, and records each request as its method and path. */
function fileStore(answer: (method: string) => number) {
  const requests: string[] = [];
  const server = Bun.serve({
    fetch(request) {
      requests.push(`${request.method} ${new URL(request.url).pathname}`);
      return new Response(null, { status: answer(request.method) });
    },
    hostname: "127.0.0.1",
    port: 0,
  });
  return {
    env: {
      DISPATCH_E2E_FILE_STORE_ENDPOINT: `http://127.0.0.1:${server.port}`,
      DISPATCH_E2E_FILE_STORE_BUCKET: "lane",
    },
    requests,
    stop: () => server.stop(true),
  };
}

test("a stack takes the bucket its caller lists for it once a HeadBucket answers 200, and makes none", async () => {
  const store = fileStore((method) => (method === "HEAD" ? 200 : 500));
  try {
    const env = { ...store.env, [stackBucketsVariable]: "first,second" };
    expect(await stackBucket(1, 2, env)).toBe("second");
    expect(store.requests).toEqual(["HEAD /second"]);
  } finally {
    await store.stop();
  }
});

test("a stack refuses a listed bucket a HeadBucket does not find, by its name and the status", async () => {
  const store = fileStore((method) => (method === "HEAD" ? 404 : 200));
  try {
    const env = { ...store.env, [stackBucketsVariable]: "first,second" };
    await expect(stackBucket(0, 2, env)).rejects.toThrow(
      `stack 0's bucket first, which ${stackBucketsVariable} names, with 404`
    );
    expect(store.requests).toEqual(["HEAD /first"]);
  } finally {
    await store.stop();
  }
});

test("a run of more stacks than its caller lists buckets for is refused by the list's name", async () => {
  const store = fileStore(() => 200);
  try {
    const env = { ...store.env, [stackBucketsVariable]: "first,second" };
    await expect(stackBucket(0, 3, env)).rejects.toThrow(
      `${stackBucketsVariable} names 2 buckets (first,second) for 3 stacks`
    );
    expect(store.requests).toEqual([]);
  } finally {
    await store.stop();
  }
});

test("with no list, a stack makes a bucket of its own and refuses one that exists", async () => {
  const store = fileStore((method) => (method === "PUT" ? 200 : 500));
  try {
    expect(await stackBucket(1, 2, store.env)).toBe("lane-worker-1");
    expect(store.requests).toEqual(["PUT /lane-worker-1"]);
  } finally {
    await store.stop();
  }
  // SeaweedFS answers a PutBucket of a bucket that exists with 409 BucketAlreadyExists.
  const made = fileStore((method) => (method === "PUT" ? 409 : 200));
  try {
    await expect(stackBucket(0, 2, made.env)).rejects.toThrow(
      "refused stack 0's bucket lane-worker-0: 409"
    );
    expect(made.requests).toEqual(["PUT /lane-worker-0"]);
  } finally {
    await made.stop();
  }
});

test("one stack keeps its caller's bucket and asks the file store nothing", async () => {
  const store = fileStore(() => 200);
  try {
    expect(await stackBucket(0, 1, { ...store.env, [stackBucketsVariable]: "first" })).toBe(
      undefined
    );
    expect(store.requests).toEqual([]);
  } finally {
    await store.stop();
  }
});

// The database a stack reads is the psql it starts, so the case that proves which one it picked
// needs psql and a live database to answer. Without psql, a program, it would prove nothing and
// skips on any host. With psql and no server named it skips outside CI and fails under
// GITHUB_ACTIONS, naming the variable (hostGate), as e2e/__tests__/replace-blocks-guard.test.ts's
// rows that need a server do: the CI target that runs this file starts its own Postgres
// (//packages/dispatch:bun_test_harness_cached's postgres_bun service). The case runs `select 1`
// and writes nothing, so it runs on the server's own database rather than one of its own.
const live = (process.env.LEGION_TEST_PG_DSN ?? "").trim();
const withoutPsql = skipWithout("psql");
const postgres = hostGate({
  reason:
    withoutPsql || live !== ""
      ? ""
      : "LEGION_TEST_PG_DSN names no Postgres server this run may read.",
});
const databaseTest: HostGate["test"] = withoutPsql ? test.skip : postgres.test;

databaseTest(
  "psql reads its own stack's database",
  async () => {
    // A process of its own per case, which imports e2e/psql.ts in the environment under test: it
    // resolves the database once, when it starts its psql.
    const resolve = [
      process.execPath,
      "-e",
      `await (await import(${JSON.stringify(psqlModule)})).sql("select 1")`,
    ];
    const dead = "postgres://postgres@127.0.0.1:1/never-opened?sslmode=disable";
    const stacks = JSON.stringify([{ DATABASE_URL: dead }, { DATABASE_URL: live }]);
    // Stack 1's database answers; the plain name, which stack 1 must not read, is a dead port.
    const stack = await run(resolve, {
      DATABASE_URL: dead,
      [stacksVariable]: stacks,
      TEST_PARALLEL_INDEX: "1",
    });
    expect(`${stack.stderr}${stack.stdout}`).toBe("");
    expect(stack.code).toBe(0);
    // The same environment without the worker's index is stack 0, whose record names the dead one.
    const plain = await run(resolve, { DATABASE_URL: live, [stacksVariable]: stacks });
    expect(plain.code).not.toBe(0);
  },
  rowLimit("short", "short")
);

test(
  "psql names both variables when neither its stack nor the plain name has a database",
  async () => {
    const refused = await run(
      [
        process.execPath,
        "-e",
        `await (await import(${JSON.stringify(psqlModule)})).sql("select 1")`,
      ],
      { [stacksVariable]: JSON.stringify([{}, {}]), TEST_PARALLEL_INDEX: "1" }
    );
    expect(refused.code).not.toBe(0);
    expect(`${refused.stderr}${refused.stdout}`).toContain(
      "PLAYWRIGHT_DATABASE_URL or DATABASE_URL must name the database for this e2e run"
    );
  },
  rowLimit("short")
);
