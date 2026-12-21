import { describe, expect, test } from "bun:test";
import { createHash, generateKeyPairSync, randomUUID, sign } from "node:crypto";
import { dpopKeyOf, newDpopKey } from "@legion/cipher-client/dpop";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { natsBrokerStandIns } from "../src/__tests__/broker-stand-ins";
import { frontDoor } from "./front-door-fixture";
import {
  FakeIndexedSessionStorage,
  loadProvider,
  SessionWriteConflictError,
  testHost,
} from "./host-fixture";

const { servers, stubBroker, podEnvironment } = natsBrokerStandIns("front-door-backend");

type Title = { title?: string; source?: "auto" | "user"; updatedAt: string };
type Body = Record<string, unknown>;
type Call = { op: string; body: Body };
type Route = (op: string, body: Body, request: Request) => Response | Promise<Response>;

async function client(route: Route) {
  const broker = stubBroker(3600);
  const calls: Call[] = [];
  const door = frontDoor(broker, servers, async (request) => {
    const op = new URL(request.url).pathname;
    const body = (await request.json()) as Body;
    calls.push({ op, body });
    return route(op, body, request);
  });
  const createStorage = await loadProvider();
  const storage = await createStorage(
    testHost({ ...podEnvironment(broker.url), OMP_SESSION_FRONT_DOOR_URL: door.url })
  );
  expect(storage).toBeInstanceOf(FakeIndexedSessionStorage);
  expect(storage.initialized).toBe(true);
  return { broker, calls, storage };
}

function only(calls: Call[], op: string) {
  return calls.filter((call) => call.op === `/v1/${op}`).map((call) => call.body);
}

const title: Title = { title: "A session", source: "user", updatedAt: "2026-01-02T03:04:05Z" };

describe("front-door backend", () => {
  test("refuses a front door URL that is not https before it trades for a token", async () => {
    const broker = stubBroker(3600);
    const createStorage = await loadProvider();
    for (const url of [
      "http://sessions.internal.example",
      "ftp://sessions.internal.example",
      // A name that only starts like a loopback address is resolved by DNS, so it may be anywhere.
      "http://127.example.com",
      // Plain http only to the three names a stand-in on this machine answers on, as slack-post's rule.
      "http://127.0.0.2",
    ]) {
      await expect(
        createStorage(testHost({ ...podEnvironment(broker.url), OMP_SESSION_FRONT_DOOR_URL: url }))
      ).rejects.toThrow(/https/);
    }
    expect(broker.state.trades).toBe(0);
    // Every other row reaches its stand-in over http to 127.0.0.1: plain http stays on this machine.
  });

  test("initializes, writes, reads, and indexes a UTF-8 session with title metadata", async () => {
    let stored: Body | undefined;
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/write") {
        stored = body;
        return Response.json({});
      }
      if (op === "/v1/read") {
        if (!stored || body.path !== stored.path) return Response.json({ found: false });
        return Response.json({
          found: true,
          content: stored.content,
          size: 7,
          mtimeMs: stored.mtimeMs,
          title: title.title,
          titleSource: title.source,
          titleUpdatedAt: title.updatedAt,
        });
      }
      if (op === "/v1/index")
        return Response.json({
          entries: stored
            ? [
                {
                  path: stored.path,
                  size: 7,
                  mtimeMs: stored.mtimeMs,
                  title: "A session",
                  titleSource: "user",
                  titleUpdatedAt: "2026-01-02T03:04:05Z",
                },
              ]
            : [],
        });
      throw new Error(`unexpected operation ${op}`);
    });
    await storage.writeFull("/sessions/one.jsonl", "café!\n", 1234, title, null);
    expect(only(calls, "write")).toEqual([
      {
        path: "/sessions/one.jsonl",
        content: "café!\n",
        mtimeMs: 1234,
        title,
        expectedSize: null,
      },
    ]);
    const read = await storage.readFull("/sessions/one.jsonl");
    expect(read).toMatchObject({ text: "café!\n", title, mtimeMs: 1234 });
    expect(await storage.readFull("/sessions/missing.jsonl")).toBeNull();
    const scope = { dirs: ["/sessions/"], paths: ["/elsewhere/a.jsonl"] };
    // omp's index entry is path, size and time; it reads a title only from a read.
    expect([...(await storage.loadIndex(scope))]).toMatchObject([
      { path: "/sessions/one.jsonl", size: 7, mtimeMs: 1234 },
    ]);
    expect(only(calls, "index").at(-1)).toEqual({ scope });
    const prefixScope = { dirs: ["/sessions/one"], paths: [] };
    await storage.loadIndex(prefixScope);
    expect(only(calls, "index").at(-1)).toEqual({ scope: prefixScope });
    expect(only(calls, "read")).toEqual([
      { path: "/sessions/one.jsonl" },
      { path: "/sessions/missing.jsonl" },
    ]);
  });

  test("decodes byte slices, preserves a requested BOM, and reads both kinds of window", async () => {
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/slices") {
        if (body.path === "/missing") return Response.json({ found: false });
        return Response.json({
          found: true,
          size: 9,
          head: Buffer.from("\ufeffhi").toString("base64"),
          tail: Buffer.from("é!").toString("base64"),
          title: title.title,
          titleSource: title.source,
          titleUpdatedAt: title.updatedAt,
        });
      }
      if (op === "/v1/from") {
        if (body.path === "/missing") return Response.json({ found: false });
        // As the release's readFrom answers: a negative offset with a byte limit reads no bytes.
        const text = body.offset === -4 ? "" : "é";
        return Response.json({
          found: true,
          size: 9,
          text: Buffer.from(text).toString("base64"),
          ...(body.offset === -4
            ? {}
            : { title: title.title, titleSource: title.source, titleUpdatedAt: title.updatedAt }),
        });
      }
      throw new Error(`unexpected operation ${op}`);
    });
    expect(await storage.readSlices("/s", 5, 3)).toEqual(["hi", "é!", title]);
    expect(await storage.readSlices("/s", 5, 3, true)).toEqual(["\ufeffhi", "é!", title]);
    await expect(storage.readSlices("/missing", 1, 1)).rejects.toMatchObject({
      code: "ENOENT",
      path: "/missing",
      fromHost: true,
    });
    expect(only(calls, "slices")).toEqual([
      { path: "/s", prefixBytes: 5, suffixBytes: 3 },
      { path: "/s", prefixBytes: 5, suffixBytes: 3 },
      { path: "/missing", prefixBytes: 1, suffixBytes: 1 },
    ]);
    const negative = await storage.readFrom("/s", -4, 4, { start: 0, maxBytes: 4 });
    expect(negative && { ...negative, bytes: [...negative.bytes] }).toEqual({
      bytes: [],
      size: 9,
      title: undefined,
    });
    const titled = await storage.readFrom("/s", 2, 2, { start: 2048, maxBytes: 2 });
    expect(titled && { ...titled, bytes: [...titled.bytes] }).toEqual({
      bytes: [195, 169],
      size: 9,
      title,
    });
    expect(
      await storage.readFrom("/missing", 0, undefined, { start: 0, maxBytes: undefined })
    ).toBeNull();
    expect(only(calls, "from")).toEqual([
      { path: "/s", offset: -4, maxBytes: 4, titled: { start: 0, maxBytes: 4 } },
      { path: "/s", offset: 2, maxBytes: 2, titled: { start: 2048, maxBytes: 2 } },
      { path: "/missing", offset: 0, titled: { start: 0 } },
    ]);
    if (storage.backend.readRange) {
      const bytes = await storage.backend.readRange("/s", 2, 2);
      expect(bytes && [...bytes]).toEqual([195, 169]);
      const request = only(calls, "from").at(-1);
      expect(request).toMatchObject({
        path: "/s",
        offset: 2,
        maxBytes: 2,
        titled: { start: 2, maxBytes: 2 },
      });
    }
  });

  test("preserves a lone invalid UTF-8 byte in from and range reads", async () => {
    const { calls, storage } = await client((op) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/from") return Response.json({ found: true, size: 2, text: "gA==" });
      throw new Error(`unexpected operation ${op}`);
    });
    const from = await storage.readFrom("/s", 1, 1, { start: 1, maxBytes: 1 });
    expect(from && { ...from, bytes: [...from.bytes] }).toEqual({
      bytes: [128],
      size: 2,
      title: undefined,
    });
    if (!storage.backend.readRange) throw new Error("backend has no readRange");
    const range = await storage.backend.readRange("/s", 1, 1);
    expect(range && [...range]).toEqual([128]);
    expect(only(calls, "from")).toEqual([
      { path: "/s", offset: 1, maxBytes: 1, titled: { start: 1, maxBytes: 1 } },
      { path: "/s", offset: 1, maxBytes: 1, titled: { start: 1, maxBytes: 1 } },
    ]);
  });

  test("batches appends, updates title metadata, and forwards moves and removals", async () => {
    let content = "one\n";
    let metadata: Title | undefined;
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/append") {
        content += (body.lines as string[]).join("");
        return Response.json({});
      }
      if (op === "/v1/title") {
        metadata = body.title as Title;
        return Response.json({});
      }
      if (op === "/v1/read")
        return Response.json({
          found: true,
          content,
          size: Buffer.byteLength(content),
          mtimeMs: 900,
          ...(metadata
            ? {
                title: metadata.title,
                titleSource: metadata.source,
                titleUpdatedAt: metadata.updatedAt,
              }
            : {}),
        });
      if (["/v1/move", "/v1/remove", "/v1/truncate"].includes(op)) return Response.json({});
      throw new Error(`unexpected operation ${op}`);
    });
    await storage.appendBatch("/s", ["two\n", "three\n"], 800, 4);
    await storage.append("/s", "four\n", 850, 14);
    await storage.updateSessionTitle("/s", title, 900);
    expect(await storage.readFull("/s")).toMatchObject({ text: "one\ntwo\nthree\nfour\n", title });
    expect(only(calls, "append")).toEqual([
      { path: "/s", lines: ["two\n", "three\n"], mtimeMs: 800, expectedSize: 4 },
      { path: "/s", lines: ["four\n"], mtimeMs: 850, expectedSize: 14 },
    ]);
    expect(only(calls, "title")).toEqual([{ path: "/s", title, mtimeMs: 900 }]);
    const clear = { title: "", updatedAt: "2026-01-02T03:05:00Z" };
    await storage.updateSessionTitle("/s", clear, 901);
    expect(await storage.readFull("/s")).toMatchObject({
      text: "one\ntwo\nthree\nfour\n",
      title: clear,
    });
    expect(only(calls, "title")).toEqual([
      { path: "/s", title, mtimeMs: 900 },
      { path: "/s", title: clear, mtimeMs: 901 },
    ]);
    await storage.move("/s", "/d", 901, true);
    await storage.move("/s", "/d2", 903);
    await storage.move("/s", "/d3", 904, false);
    await storage.truncate("/d", 902);
    await storage.remove(["/d"], "/old/");
    expect(only(calls, "move")).toEqual([
      { src: "/s", dst: "/d", mtimeMs: 901, noReplace: true },
      { src: "/s", dst: "/d2", mtimeMs: 903 },
      { src: "/s", dst: "/d3", mtimeMs: 904, noReplace: false },
    ]);
    expect(only(calls, "truncate")).toEqual([{ path: "/d", mtimeMs: 902 }]);
    expect(only(calls, "remove")).toEqual([{ paths: ["/d"], dir: "/old/" }]);
  });

  test("id lookups fold ASCII only and decline invalid ids and noncanonical prefixes", async () => {
    const row = { path: "/sessions/one.jsonl", size: 21, mtimeMs: 1000 };
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/find-by-id")
        return Response.json({ entries: body.id === "abÉ" ? [row] : [] });
      if (op === "/v1/find-by-id-prefix")
        return Response.json({ entries: body.prefix === "abcd1234-" ? [row] : [] });
      throw new Error(`unexpected operation ${op}`);
    });
    expect(await storage.findPathsById("ABÉ")).toEqual([row]);
    expect(only(calls, "find-by-id")).toEqual([{ id: "abÉ" }]);
    for (const invalid of ["", "a\0b", "\ud800", "a".repeat(256)]) {
      expect(await storage.findPathsById(invalid)).toEqual([]);
    }
    expect(only(calls, "find-by-id")).toEqual([{ id: "abÉ" }]);
    expect(await storage.findPathsByIdPrefix("abcd1234-")).toEqual([row]);
    for (const invalid of ["", "ABCD", "abcd-", "abcd1234a", "g", "f".repeat(37)]) {
      expect(await storage.findPathsByIdPrefix(invalid)).toBeUndefined();
    }
    expect(only(calls, "find-by-id-prefix")).toEqual([{ prefix: "abcd1234-" }]);
  });

  test("maps missing, existing destination, and write conflicts to host errors", async () => {
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/title")
        return Response.json(
          { code: "ENOENT", message: "missing", path: "/lost" },
          { status: 404 }
        );
      if (op === "/v1/move" && body.src === "/lost-src")
        return Response.json(
          { code: "ENOENT", message: "missing", path: "/lost-src" },
          { status: 404 }
        );
      if (op === "/v1/move")
        return Response.json(
          { code: "EEXIST", message: "exists", path: "/taken" },
          { status: 409 }
        );
      if (op === "/v1/write")
        return Response.json(
          {
            code: "CONFLICT",
            message: "changed",
            expectedSize: 10,
            actualSize: body.path === "/missing" ? null : 42,
          },
          { status: 409 }
        );
      throw new Error(`unexpected operation ${op}`);
    });
    await expect(storage.updateSessionTitle("/lost", title, 4)).rejects.toMatchObject({
      code: "ENOENT",
      path: "/lost",
      fromHost: true,
    });
    await expect(storage.move("/src", "/taken", 5, true)).rejects.toMatchObject({
      code: "EEXIST",
      path: "/taken",
      fromHost: true,
    });
    await expect(storage.move("/lost-src", "/destination", 5)).rejects.toMatchObject({
      code: "ENOENT",
      path: "/lost-src",
      fromHost: true,
    });
    const conflict = await storage
      .writeFull("/src", "changed", 6, undefined, 10)
      .catch((error: unknown) => error);
    expect(conflict).toBeInstanceOf(SessionWriteConflictError);
    expect(conflict).toMatchObject({ path: "/src", expectedSize: 10, actualSize: 42 });
    const missing = await storage
      .writeFull("/missing", "changed", 6, undefined, 10)
      .catch((error: unknown) => error);
    expect(missing).toBeInstanceOf(SessionWriteConflictError);
    expect(missing).toMatchObject({ path: "/missing", expectedSize: 10, actualSize: null });
    expect(only(calls, "write")).toEqual([
      { path: "/src", content: "changed", mtimeMs: 6, expectedSize: 10 },
      { path: "/missing", content: "changed", mtimeMs: 6, expectedSize: 10 },
    ]);
  });

  test("forwards zero guards and preserves zero and null conflict sizes without retrying", async () => {
    const sizes: Record<string, Body> = {
      "/zero-write": { expectedSize: 0, actualSize: 3 },
      "/zero-append": { expectedSize: 0, actualSize: 0 },
      "/null-write": { expectedSize: null, actualSize: 0 },
      "/null-append": { expectedSize: 0, actualSize: null },
    };
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/write" || op === "/v1/append")
        return Response.json(
          { code: "CONFLICT", message: "changed", ...sizes[body.path as string] },
          { status: 409 }
        );
      throw new Error(`unexpected operation ${op}`);
    });
    const write = await storage
      .writeFull("/zero-write", "new", 10, undefined, 0)
      .catch((error: unknown) => error);
    expect(write).toBeInstanceOf(SessionWriteConflictError);
    expect(write).toMatchObject({ path: "/zero-write", expectedSize: 0, actualSize: 3 });
    const append = await storage
      .append("/zero-append", "line\n", 11, 0)
      .catch((error: unknown) => error);
    expect(append).toBeInstanceOf(SessionWriteConflictError);
    expect(append).toMatchObject({ path: "/zero-append", expectedSize: 0, actualSize: 0 });
    const nullWrite = await storage
      .writeFull("/null-write", "new", 12, undefined, null)
      .catch((error: unknown) => error);
    expect(nullWrite).toBeInstanceOf(SessionWriteConflictError);
    expect(nullWrite).toMatchObject({ path: "/null-write", expectedSize: null, actualSize: 0 });
    const nullAppend = await storage
      .append("/null-append", "line\n", 13, 0)
      .catch((error: unknown) => error);
    expect(nullAppend).toBeInstanceOf(SessionWriteConflictError);
    expect(nullAppend).toMatchObject({ path: "/null-append", expectedSize: 0, actualSize: null });
    expect(only(calls, "write")).toEqual([
      { path: "/zero-write", content: "new", mtimeMs: 10, expectedSize: 0 },
      { path: "/null-write", content: "new", mtimeMs: 12, expectedSize: null },
    ]);
    expect(only(calls, "append")).toEqual([
      { path: "/zero-append", lines: ["line\n"], mtimeMs: 11, expectedSize: 0 },
      { path: "/null-append", lines: ["line\n"], mtimeMs: 13, expectedSize: 0 },
    ]);
    expect(calls.filter((call) => call.op !== "/v1/index")).toHaveLength(4);
  });

  test("rejects malformed conflict sizes rather than constructing host conflicts", async () => {
    const sizes: Record<string, Body> = {
      "/missing-expected": { actualSize: 4 },
      "/missing-actual": { expectedSize: 0 },
      "/nonnumeric-expected": { expectedSize: "0", actualSize: 4 },
      "/nonnumeric-actual": { expectedSize: 0, actualSize: "4" },
    };
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/write" || op === "/v1/append")
        return Response.json(
          { code: "CONFLICT", message: "changed", ...sizes[body.path as string] },
          { status: 409 }
        );
      throw new Error(`unexpected operation ${op}`);
    });
    for (const path of Object.keys(sizes)) {
      for (const operation of [
        () => storage.writeFull(path, "new", 10, undefined, 0),
        () => storage.append(path, "line\n", 10, 0),
      ]) {
        const error = await operation().catch((failure: unknown) => failure);
        expect(error).toBeInstanceOf(Error);
        expect(error).not.toBeInstanceOf(SessionWriteConflictError);
        expect((error as Error).message).toMatch(/invalid|omitted|missing/i);
      }
    }
    expect(only(calls, "write")).toEqual([
      { path: "/missing-expected", content: "new", mtimeMs: 10, expectedSize: 0 },
      { path: "/missing-actual", content: "new", mtimeMs: 10, expectedSize: 0 },
      { path: "/nonnumeric-expected", content: "new", mtimeMs: 10, expectedSize: 0 },
      { path: "/nonnumeric-actual", content: "new", mtimeMs: 10, expectedSize: 0 },
    ]);
    expect(only(calls, "append")).toEqual([
      { path: "/missing-expected", lines: ["line\n"], mtimeMs: 10, expectedSize: 0 },
      { path: "/missing-actual", lines: ["line\n"], mtimeMs: 10, expectedSize: 0 },
      { path: "/nonnumeric-expected", lines: ["line\n"], mtimeMs: 10, expectedSize: 0 },
      { path: "/nonnumeric-actual", lines: ["line\n"], mtimeMs: 10, expectedSize: 0 },
    ]);
    expect(calls.filter((call) => call.op !== "/v1/index")).toHaveLength(8);
  });

  test("a store or front door that is down is omp's store outage, on reads and writes", async () => {
    // omp's session manager keeps a closing session's entries through an outage only when the
    // error's code is one it counts as an outage, as the SQL store's connection errors are.
    const outage = { code: "ERR_SESSION_STORE_UNAVAILABLE" };
    const answers: Record<string, Response> = {
      "/read-503": Response.json(
        { code: "STORE_UNAVAILABLE", message: "store unavailable" },
        { status: 503 }
      ),
      "/write-503": Response.json(
        { code: "STORE_UNAVAILABLE", message: "store unavailable" },
        { status: 503 }
      ),
      "/write-502": new Response("bad gateway", { status: 502 }),
      "/write-504": new Response("gateway timeout", { status: 504 }),
    };
    const { calls, storage } = await client((op, body) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      const answer = answers[body.path as string];
      if (answer) return answer;
      throw new Error(`unexpected operation ${op}`);
    });
    const refusal = await storage.readFull("/read-503").catch((error: unknown) => error);
    expect(refusal).toMatchObject(outage);
    expect((refusal as Error).cause).toMatchObject({ status: 503, code: "STORE_UNAVAILABLE" });
    for (const path of ["/write-503", "/write-502", "/write-504"]) {
      await expect(storage.writeFull(path, "new", 10)).rejects.toMatchObject(outage);
    }
    expect(calls.filter((call) => call.op !== "/v1/index")).toHaveLength(4);
    // A front door that cannot be reached at all.
    servers.at(-1)?.stop(true);
    const down = await storage.readFull("/s").catch((error: unknown) => error);
    expect(down).toMatchObject(outage);
    expect((down as Error).cause).toBeInstanceOf(Error);
    expect(((down as Error).cause as Error).message).toStartWith("TRANSPORT_ERROR");
  });

  test("a secrets broker that cannot be reached is omp's store outage, and a final refusal is not", async () => {
    let doorCalls = 0;
    const broker = stubBroker(3600);
    const door = frontDoor(broker, servers, async (request) => {
      doorCalls++;
      await request.arrayBuffer();
      return Response.json({ entries: [] });
    });
    const createStorage = await loadProvider();
    // A broker that is gone: its port refuses connections, so no token can be traded.
    const gone = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response() });
    const gonePort = gone.port;
    gone.stop(true);
    const down = await createStorage(
      testHost({
        ...podEnvironment(`http://127.0.0.1:${gonePort}`),
        OMP_SESSION_FRONT_DOOR_URL: door.url,
      })
    );
    const outage = await down.writeFull("/s", "x\n", 10).catch((error: unknown) => error);
    expect(outage).toMatchObject({ code: "ERR_SESSION_STORE_UNAVAILABLE" });
    const transport = (outage as Error).cause as Error;
    expect(transport.message).toStartWith("TRANSPORT_ERROR");
    expect((transport.cause as Error).name).toBe("TradeRetryingError");

    // A broker that refuses the identity for good is no outage: no later trade cures it.
    const refusing = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        await request.arrayBuffer();
        return Response.json(
          {
            error: "invalid_grant",
            error_description: "no entry lists the account this token names",
          },
          { status: 400 }
        );
      },
    });
    servers.push(refusing);
    const refused = await createStorage(
      testHost({
        ...podEnvironment(`http://127.0.0.1:${refusing.port}`),
        OMP_SESSION_FRONT_DOOR_URL: door.url,
      })
    );
    const final = await refused.writeFull("/s", "x\n", 10).catch((error: unknown) => error);
    expect(final).toBeInstanceOf(Error);
    expect(final).not.toMatchObject({ code: "ERR_SESSION_STORE_UNAVAILABLE" });
    expect(doorCalls).toBe(0);
  });

  test("refuses a host that lacks a member it uses, naming it, before it trades or calls", async () => {
    const broker = stubBroker(3600);
    let doorCalls = 0;
    const door = frontDoor(broker, servers, async (request) => {
      doorCalls++;
      await request.arrayBuffer();
      return Response.json({ entries: [] });
    });
    const createStorage = await loadProvider();
    const env = { ...podEnvironment(broker.url), OMP_SESSION_FRONT_DOOR_URL: door.url };
    // The upstream-bound build of omp's module loading hands over no storeUnavailable.
    const { storeUnavailable: _, ...older } = testHost(env);
    await expect(createStorage(older as ReturnType<typeof testHost>)).rejects.toThrow(
      /storeUnavailable/
    );
    const noWarn = { ...testHost(env), logger: {} };
    await expect(createStorage(noWarn as ReturnType<typeof testHost>)).rejects.toThrow(
      /logger\.warn/
    );
    expect(broker.state.trades).toBe(0);
    expect(doorCalls).toBe(0);
  });

  test("a session file over the store's limit is a refusal naming the file; a listing bound is a plain refusal", async () => {
    const big = "/sessions/2026-12-20T10-00-00-000Z_big.jsonl";
    const fileTooLarge = () =>
      Response.json(
        { code: "FILE_TOO_LARGE", message: "FILE_TOO_LARGE", path: big },
        { status: 413 }
      );
    const { storage } = await client((op) => {
      if (op === "/v1/read" || op === "/v1/append") return fileTooLarge();
      if (op === "/v1/index") {
        return Response.json({ code: "TOO_MANY_ROWS", message: "TOO_MANY_ROWS" }, { status: 413 });
      }
      throw new Error(`unexpected operation ${op}`);
    });
    const read = await storage.readFull(big).catch((error: unknown) => error);
    expect(read).toBeInstanceOf(Error);
    expect((read as Error).message).toContain(big);
    expect((read as Error).message).toContain("64 MiB");
    expect((read as Error).cause).toMatchObject({ status: 413, code: "FILE_TOO_LARGE" });
    const append = await storage
      .appendBatch(big, ['{"more":true}\n'], 10)
      .catch((error: unknown) => error);
    expect((append as Error).message).toContain(big);
    const listing = await storage
      .loadIndex({ dirs: ["/sessions/"], paths: [] })
      .catch((error: unknown) => error);
    expect(listing).toMatchObject({ status: 413, code: "TOO_MANY_ROWS" });
  });

  test("refuses a redirect, and sends nothing where it points", async () => {
    let elsewhere = 0;
    const other = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        elsewhere++;
        await request.arrayBuffer();
        return Response.json({});
      },
    });
    servers.push(other);
    const { storage } = await client((op) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/write") {
        return new Response(null, {
          status: 307,
          headers: { Location: `http://127.0.0.1:${other.port}/v1/write` },
        });
      }
      throw new Error(`unexpected operation ${op}`);
    });
    await expect(storage.writeFull("/s", "the transcript", 10)).rejects.toThrow();
    expect(elsewhere).toBe(0);
  });

  test("does not retry a conflicted append batch as individual writes", async () => {
    const { calls, storage } = await client((op) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/append")
        return Response.json(
          { code: "CONFLICT", message: "changed", expectedSize: 4, actualSize: 9 },
          { status: 409 }
        );
      if (op === "/v1/read")
        return Response.json({ found: true, content: "old\n", size: 4, mtimeMs: 1 });
      throw new Error(`unexpected operation ${op}`);
    });
    const conflict = await storage
      .appendBatch("/s", ["one\n", "two\n"], 2, 4)
      .catch((error: unknown) => error);
    expect(conflict).toBeInstanceOf(SessionWriteConflictError);
    expect(conflict).toMatchObject({ path: "/s", expectedSize: 4, actualSize: 9 });
    expect(await storage.readFull("/s")).toMatchObject({ text: "old\n", title: undefined });
    expect(only(calls, "append")).toEqual([
      { path: "/s", lines: ["one\n", "two\n"], mtimeMs: 2, expectedSize: 4 },
    ]);
  });

  test("drops a revoked token after TOKEN_NOT_ACTIVE and trades again on the next call", async () => {
    const presentations: string[] = [];
    const { broker, storage } = await client((op, _body, request) => {
      if (op === "/v1/index") return Response.json({ entries: [] });
      if (op === "/v1/read") {
        presentations.push(request.headers.get("Authorization") ?? "");
        return Response.json({ found: true, content: "ok", size: 2, mtimeMs: 1 });
      }
      throw new Error(`unexpected operation ${op}`);
    });
    expect(await storage.readFull("/s")).toMatchObject({ text: "ok", title: undefined });
    const revoked = presentations[0].slice("DPoP ".length);
    expect(broker.state.minted.some((item) => item.value === revoked)).toBe(true);
    broker.state.revoked.add(revoked);
    await expect(storage.readFull("/s")).rejects.toThrow();
    expect(await storage.readFull("/s")).toMatchObject({ text: "ok", title: undefined });
    expect(presentations).toHaveLength(2);
    expect(presentations[0]).toBe(`DPoP ${revoked}`);
    expect(presentations[1]).not.toBe(presentations[0]);
  });
});

describe("front-door proof fixture controls", () => {
  test("accepts a valid proof and refuses bad target, token hash, method, key, signature, age and replay", async () => {
    const broker = stubBroker(3600);
    const pair = generateKeyPairSync("ec", { namedCurve: "P-256" });
    const key = dpopKeyOf(pair.privateKey, "fixture control");
    const exchangeUrl = `${broker.url}/v1/oauth/token`;
    const trade = await fetch(exchangeUrl, {
      method: "POST",
      headers: { DPoP: await key.proof({ method: "POST", url: exchangeUrl }) },
      body: new URLSearchParams({ session: "ses_front_door_control" }),
    });
    expect(trade.status).toBe(200);
    const { access_token: token } = (await trade.json()) as { access_token: string };
    const door = frontDoor(broker, servers, async (request) =>
      Response.json({ body: await request.text() })
    );
    const url = `${door.url}/v1/read`;
    const send = (proof: string) =>
      fetch(url, {
        method: "POST",
        headers: { Authorization: `DPoP ${token}`, DPoP: proof },
        body: "unconsumed",
      });
    const other = await newDpopKey();
    const valid = await key.proof({ method: "POST", url, accessToken: token });
    const damaged = valid.split(".");
    damaged[2] = `${damaged[2][0] === "A" ? "B" : "A"}${damaged[2].slice(1)}`;
    const encode = (value: unknown) => Buffer.from(JSON.stringify(value)).toString("base64url");
    const header = encode({ typ: "dpop+jwt", alg: "ES256", jwk: key.publicJwk });
    const claims = encode({
      jti: randomUUID(),
      htm: "POST",
      htu: url,
      iat: Math.floor(Date.now() / 1000) - 120,
      ath: createHash("sha256").update(token).digest("base64url"),
    });
    const data = `${header}.${claims}`;
    const stale = `${data}.${sign("sha256", Buffer.from(data), { key: pair.privateKey, dsaEncoding: "ieee-p1363" }).toString("base64url")}`;
    const wrong = [
      await key.proof({
        method: "POST",
        url: `http://elsewhere.example/v1/read`,
        accessToken: token,
      }),
      await key.proof({ method: "POST", url, accessToken: fixtureSecret("wrong") }),
      await key.proof({ method: "POST", url }),
      await key.proof({ method: "GET", url, accessToken: token }),
      await other.proof({ method: "POST", url, accessToken: token }),
      damaged.join("."),
      stale,
    ];
    for (const proof of wrong) {
      const response = await send(proof);
      expect(response.status).toBe(401);
      expect(await response.json()).toMatchObject({ code: "PROOF_INVALID" });
    }
    const accepted = await send(valid);
    expect(accepted.status).toBe(200);
    expect(await accepted.json()).toEqual({ body: "unconsumed" });
    const replay = await send(valid);
    expect(replay.status).toBe(401);
    expect(await replay.json()).toMatchObject({ code: "PROOF_INVALID" });
    broker.state.revoked.add(token);
    const revoked = await send(await key.proof({ method: "POST", url, accessToken: token }));
    expect(revoked.status).toBe(401);
    expect(await revoked.json()).toMatchObject({ code: "TOKEN_NOT_ACTIVE" });
  });
});
