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

const home = temporaryDirectory("harness-stacks-home");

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
      TMPDIR: tmpdir(),
      ...env,
    },
    from: import.meta.url,
  });
}

test("a worker reads the manifest record its own index selects", () => {
  const worker = { [stacksVariable]: manifest, TEST_PARALLEL_INDEX: "1" };
  expect(stackValue(worker, "FAKE_ENVOY_PORT")).toBe("9101");
  expect(stackValue(worker, "DATABASE_URL")).toBe("postgres://stack-1");
  expect(stackValue({ [stacksVariable]: manifest }, "FAKE_ENVOY_PORT")).toBe("9100");
  expect(stackValue({ FAKE_ENVOY_PORT: "9100" }, "FAKE_ENVOY_PORT")).toBe("9100");
  const both = { ...worker, DISPATCH_E2E_PORT: "9200", FAKE_ENVOY_PORT: "9999" };
  expect(stackValue(both, "FAKE_ENVOY_PORT")).toBe("9101");
  expect(stackValue(both, "DISPATCH_E2E_PORT")).toBe("9200");
  expect(stackValue({ ...both, TEST_PARALLEL_INDEX: "7" }, "FAKE_ENVOY_PORT")).toBe("9999");
});

test("a malformed manifest is refused by name, whatever shape it has", () => {
  for (const given of ["{", "{}", '"one"', "[1]", '[{"FAKE_ENVOY_PORT":9100}]', "[[]]"]) {
    expect(() => stackValue({ [stacksVariable]: given }, "FAKE_ENVOY_PORT")).toThrow(
      `${stacksVariable} must hold this run's stacks as JSON`
    );
  }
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
  const cleared = withoutHarnessPort("fakeEnvoy", env);
  expect(harnessPorts(cleared).fakeEnvoy.port).toBe(0);
  expect(harnessPorts(cleared).plainHttp.port).toBe(9301);
  expect(cleared.TEST_PARALLEL_INDEX).toBe("1");
  expect(stackValue({ ...cleared, TEST_PARALLEL_INDEX: "0" }, "FAKE_ENVOY_PORT")).toBe("9100");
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
  expect(harnessPorts(worker).plainHttp.port).toBe(0);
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

test("a run of more than one stack refuses every variable one stack owns, by name", () => {
  const refused: Record<string, string> = {
    DATABASE_URL: "postgres://localhost/dispatch",
    DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:4222",
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_REUSE_SERVERS: "1",
    PLAYWRIGHT_BASE_URL: "https://dispatch.example",
    FAKE_ENVOY_PORT: "9100",
  };
  for (const [variable, value] of Object.entries(refused)) {
    expect(stackConflicts({ [variable]: value })).toEqual([variable]);
    expect(() => refuseStackConflicts(2, { [variable]: value })).toThrow(
      new RegExp(`2 Playwright workers run 2 stacks.*${variable} must not be set`, "s")
    );
    expect(() => refuseStackConflicts(1, { [variable]: value })).not.toThrow();
  }
  expect(stackConflicts({ DISPATCH_E2E_PROCESSES: "1" })).toEqual([]);
});

test("a run of more than one stack that sets none of them is not refused", () => {
  expect(stackConflicts({ HOME: home, TMPDIR: tmpdir() })).toEqual([]);
  expect(() => refuseStackConflicts(2, { HOME: home, TMPDIR: tmpdir() })).not.toThrow();
});

test("a run of more than one stack refuses to start without a Postgres provider", async () => {
  await expect(startStacks(2, { env: {} })).rejects.toThrow(
    "2 Playwright workers run 2 stacks, each with a Postgres of its own"
  );
});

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
    const resolve = [
      process.execPath,
      "-e",
      `await (await import(${JSON.stringify(psqlModule)})).sql("select 1")`,
    ];
    const dead = "postgres://postgres@127.0.0.1:1/never-opened?sslmode=disable";
    const stacks = JSON.stringify([{ DATABASE_URL: dead }, { DATABASE_URL: live }]);
    const stack = await run(resolve, {
      DATABASE_URL: dead,
      [stacksVariable]: stacks,
      TEST_PARALLEL_INDEX: "1",
    });
    expect(`${stack.stderr}${stack.stdout}`).toBe("");
    expect(stack.code).toBe(0);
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
