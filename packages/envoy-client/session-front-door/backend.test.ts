import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { frontDoorScope, mint, replaceCredential } from "./front-door-fixture";
import {
  loadProvider,
  SessionLeaseLostError,
  SessionWriteConflictError,
  testHost,
} from "./host-fixture";

const fixture = frontDoorScope("store-backend");
const ID = "actor-fixture";
const ROOT = `/sessions/2026-01-01T00-00-00-000Z_${ID}`;
const PATH = `${ROOT}.jsonl`;
const MISSING = `${ROOT}/missing.jsonl`;
const page = 4 * 1024 * 1024;
const title = { title: "kept", source: "user" as const, updatedAt: "2026-01-02T03:04:05Z" };
const digest = (value: string) => createHash("sha256").update(value).digest("hex");
const missing = () => Response.json({ code: "NOT_FOUND" }, { status: 404 });

type Body = Record<string, unknown>;
type Override = (op: string, body: Body) => Response | undefined;

async function storageFixture(override?: Override) {
  const files = new Map<string, { content: Buffer; mtimeMs: number; title?: typeof title }>();
  const staged = new Map<string, Buffer[]>();
  const opIds = new Set<string>();
  const assigned = new Set<string>();
  const calls: { op: string; body: Body }[] = [];
  let holder = "";
  const door = fixture.serve(async (request, credential) => {
    const op = new URL(request.url).pathname.slice(4);
    if (op === "upload") {
      const params = JSON.parse(
        Buffer.from(request.headers.get("Omp-Op-Params") ?? "", "base64url").toString()
      ) as { uploadId: string; offset: number };
      const data = Buffer.from(await request.arrayBuffer());
      const parts = staged.get(params.uploadId) ?? [];
      expect(data.length).toBeLessThanOrEqual(page);
      expect(params.offset).toBe(parts.reduce((sum, part) => sum + part.length, 0));
      parts.push(data);
      staged.set(params.uploadId, parts);
      calls.push({ op, body: { ...params, length: data.length } });
      return Response.json({ size: params.offset + data.length });
    }
    const body = (await request.json()) as Body;
    calls.push({ op, body });
    const path = body.path as string;
    const file = files.get(path);
    const content = file?.content ?? Buffer.alloc(0);
    const named =
      typeof body.uploadId === "string"
        ? Buffer.concat(staged.get(body.uploadId) ?? [])
        : Buffer.from(String(body.content ?? ""));
    if (body.uploadId !== undefined) expect(body.length).toBe(named.length);
    const expected = body.expectedSize;
    if (op === "append") {
      const { opId } = body;
      expect(opId).toBe(
        digest(`${path}\0${expected}\0${createHash("sha256").update(named).digest("hex")}`)
      );
      if (
        holder &&
        body.holder === holder &&
        assigned.has(path) &&
        expected === content.length &&
        !opIds.has(String(opId))
      ) {
        files.set(path, {
          content: Buffer.concat([content, named]),
          mtimeMs: body.mtimeMs as number,
          title: file?.title,
        });
        opIds.add(String(opId));
      }
    }
    const planted = override?.(op, body);
    if (planted) return planted;
    switch (op) {
      case "claim":
        holder = body.holder as string;
        return Response.json({});
      case "release":
        holder = "";
        return Response.json({});
      case "reserve":
        if (body.holder !== holder || !holder)
          return Response.json({ code: "LEASE_LOST", sessionId: ID }, { status: 409 });
        assigned.add(path);
        return Response.json({});
      case "append":
        if (opIds.has(String(body.opId)))
          return Response.json({ endSize: files.get(path)?.content.length });
        return Response.json(
          {
            code: "SIZE_CONFLICT",
            expectedSize: expected,
            actualSize: file?.content.length ?? null,
          },
          { status: 409 }
        );
      case "write":
        expect(assigned.has(path) && body.holder === holder).toBe(true);
        if (expected !== undefined && expected !== (file?.content.length ?? null))
          return Response.json(
            {
              code: "SIZE_CONFLICT",
              expectedSize: expected,
              actualSize: file?.content.length ?? null,
            },
            { status: 409 }
          );
        files.set(path, {
          content: named,
          mtimeMs: body.mtimeMs as number,
          title: body.title as typeof title,
        });
        return Response.json({});
      case "index":
      case "find-by-id": {
        if (body.id && body.id !== credential.session)
          return Response.json({ code: "SESSION_FORBIDDEN" }, { status: 403 });
        const scope = body.scope as { dirs: string[]; paths: string[] } | undefined;
        return Response.json({
          entries: [...files]
            .filter(
              ([path]) =>
                !scope ||
                scope.paths.includes(path) ||
                scope.dirs.some((dir) => path.startsWith(dir))
            )
            .map(([path, file]) => ({ path, size: file.content.length, mtimeMs: file.mtimeMs })),
        });
      }
      case "title":
        if (!file) return missing();
        files.set(path, {
          ...file,
          title: body.title as typeof title,
          mtimeMs: body.mtimeMs as number,
        });
        return Response.json({});
      case "move": {
        const src = files.get(body.src as string);
        if (!src) return missing();
        expect(assigned.has(body.dst as string)).toBe(true);
        if (files.has(body.dst as string) && body.noReplace)
          return Response.json(
            { code: "SIZE_CONFLICT", expectedSize: null, actualSize: 0 },
            { status: 409 }
          );
        files.set(body.dst as string, src);
        files.delete(body.src as string);
        return Response.json({});
      }
      case "remove":
        for (const path of body.paths as string[]) files.delete(path);
        return Response.json({});
      case "truncate":
        if (!file) return missing();
        files.set(path, { ...file, content: Buffer.alloc(0) });
        return Response.json({});
      case "read":
      case "slices":
      case "from": {
        if (!file) return missing();
        const metadata = {
          path,
          found: true,
          size: content.length,
          mtimeMs: file.mtimeMs,
          title: file.title?.title,
          titleSource: file.title?.source,
          titleUpdatedAt: file.title?.updatedAt,
        };
        if (op === "read")
          return Response.json({ ...metadata, content: content.subarray(0, page).toString() });
        if (op === "slices")
          return Response.json({
            ...metadata,
            head: content.subarray(0, Number(body.prefixBytes)).toString("base64"),
            tail: content
              .subarray(Math.max(0, content.length - Number(body.suffixBytes)))
              .toString("base64"),
          });
        const window =
          file.title && body.titled
            ? (body.titled as { start: number; maxBytes?: number })
            : { start: Number(body.offset), maxBytes: body.maxBytes as number | undefined };
        return Response.json({
          ...metadata,
          text: content
            .subarray(window.start, window.start + Math.min(page, window.maxBytes ?? page))
            .toString("base64"),
        });
      }
      default:
        throw new Error(`Unexpected operation: ${op}`);
    }
  });
  const env = door.environment(ID);
  const createStorage = await loadProvider();
  const storage = await createStorage(testHost(env), { ca: door.ca });
  return { storage, door, env, calls, files, createStorage };
}

test("provider rereads both files and retries a mismatched pair once", async () => {
  const { storage, door, env } = await storageFixture();
  const latest = mint(ID);
  const transitional = mint(ID);
  door.minted.set(transitional.token, transitional);
  door.minted.set(latest.token, latest);
  replaceCredential(env.DISPATCH_BROKER_TOKEN_FILE, transitional.token);
  door.onInvalid(() => {
    replaceCredential(env.DISPATCH_BROKER_TOKEN_FILE, latest.token);
    replaceCredential(env.DISPATCH_BROKER_DPOP_KEY_FILE, latest.key);
  });
  expect(await storage.loadIndex()).toEqual([]);
  expect(door.attempts).toEqual([transitional.token, latest.token]);
  door.onInvalid(() => {});
  replaceCredential(env.DISPATCH_BROKER_TOKEN_FILE, transitional.token);
  await expect(storage.loadIndex()).rejects.toMatchObject({ code: "PROOF_INVALID" });
  expect(door.attempts.slice(2)).toEqual([transitional.token, transitional.token]);
});

test("provider rereads a revoked token on the next request without retrying TOKEN_NOT_ACTIVE", async () => {
  const { storage, door, env } = await storageFixture();
  const [old] = door.minted.values();
  door.minted.delete(old.token);
  await expect(storage.loadIndex()).rejects.toMatchObject({ code: "TOKEN_NOT_ACTIVE" });
  expect(door.attempts).toEqual([old.token]);
  const updated = mint(ID);
  door.minted.set(updated.token, updated);
  replaceCredential(env.DISPATCH_BROKER_TOKEN_FILE, updated.token);
  replaceCredential(env.DISPATCH_BROKER_DPOP_KEY_FILE, updated.key);
  expect(await storage.loadIndex()).toEqual([]);
  expect(door.attempts).toEqual([old.token, updated.token]);
});

test("provider refuses plaintext, untrusted certificates, redirects and a missing credential file", async () => {
  const target = fixture.serve(() => Response.json({}));
  const { storage, door, env, createStorage } = await storageFixture((op) =>
    op === "index"
      ? new Response(null, { status: 307, headers: { Location: `${target.url}/v1/index` } })
      : undefined
  );
  for (const url of [
    "http://127.0.0.1",
    "http://localhost",
    "ftp://sessions.example",
    "https://user@sessions.example",
  ]) {
    await expect(
      createStorage(testHost({ ...env, OMP_SESSION_FRONT_DOOR_URL: url }))
    ).rejects.toThrow(/HTTPS/);
  }
  const untrusted = await createStorage(testHost(env));
  await expect(untrusted.loadIndex()).rejects.toMatchObject({
    code: "ERR_SESSION_STORE_UNAVAILABLE",
  });
  expect(door.received()).toBe(0);
  await expect(storage.loadIndex()).rejects.toMatchObject({
    code: "ERR_SESSION_STORE_UNAVAILABLE",
  });
  expect(door.attempts).toHaveLength(1);
  expect(target.received()).toBe(0);
  await expect(createStorage(testHost({ ...env, DISPATCH_BROKER_TOKEN_FILE: "" }))).rejects.toThrow(
    /DISPATCH_BROKER_TOKEN_FILE/
  );
  const missing = await createStorage(
    testHost({ ...env, DISPATCH_BROKER_TOKEN_FILE: `${env.HOME}/missing` }),
    { ca: door.ca }
  );
  await expect(missing.loadIndex()).rejects.toThrow("Cannot read the session token or proof key");
  expect(door.attempts).toHaveLength(1);
});

test("reserves a transcript, crosses a chunk boundary and preserves titles and UTF-8 bytes", async () => {
  const { storage, files, calls } = await storageFixture();
  const release = await storage.acquireSessionClaim?.(ID, PATH);
  expect(release).toBeInstanceOf(Function);
  try {
    const text = `\ufeff${"a".repeat(page - 3)}é\n`;
    await storage.writeFull(PATH, text, 42, title, null);
    expect(
      calls.filter(({ op }) => op === "upload").map(({ body }) => [body.offset, body.length])
    ).toEqual([
      [0, page],
      [page, 3],
    ]);
    const read = await storage.readFull(PATH);
    expect(read).toEqual({ text, mtimeMs: 42, title });
    const titled = await storage.readFrom(PATH, 1, 2, { start: page, maxBytes: 3 });
    expect(titled?.bytes).toEqual(Buffer.from("é\n"));
    expect(await storage.readSlices(PATH, 4, 3)).toEqual(["a", "é\n", title]);
    expect((await storage.readSlices(PATH, 4, 0, true))[0]).toBe("\ufeffa");
    expect(await storage.readFull(MISSING)).toBeNull();
    expect(await storage.readRange(MISSING, 0, 1)).toBeNull();
    expect(await storage.findPathsById(ID)).toMatchObject([{ path: PATH }]);
    expect(await storage.findPathsById("another-session")).toEqual([]);
    expect(await storage.findPathsById("a\0b")).toEqual([]);
    expect(await storage.loadIndex({ paths: [MISSING], dirs: [ROOT] })).toMatchObject([
      { path: PATH },
    ]);
    const moved = `${ROOT}/moved.jsonl`;
    await storage.move(PATH, moved, 50, true);
    expect(files.has(PATH)).toBe(false);
    await storage.updateSessionTitle(moved, { ...title, title: "" }, 51);
    expect((await storage.readFull(moved))?.title?.title).toBe("");
    await storage.truncate(moved, 52);
    expect(files.get(moved)?.content.length).toBe(0);
    await storage.remove([moved], `${ROOT}/`);
    expect(files.size).toBe(0);
  } finally {
    release?.();
    await storage.drain();
  }
});

test("retries a lost append reply with the same operation ID and never appends twice", async () => {
  let failures = 2;
  const { storage, files, calls } = await storageFixture((op) => {
    if (op === "append" && failures-- > 0) return new Response("broken reply");
    return undefined;
  });
  const release = await storage.acquireSessionClaim?.(ID, PATH);
  try {
    await storage.writeFull(PATH, "one\n", 1);
    await storage.appendBatch(PATH, ["two\n", "three\n"], 2, 4);
    expect(files.get(PATH)?.content.toString()).toBe("one\ntwo\nthree\n");
    const sent = calls.filter(({ op }) => op === "append");
    expect(sent).toHaveLength(3);
    expect(new Set(sent.map(({ body }) => body.opId)).size).toBe(1);
    await expect(storage.append(PATH, "stale\n", 3, 0)).rejects.toBeInstanceOf(
      SessionWriteConflictError
    );
    expect(calls.filter(({ op }) => op === "append")).toHaveLength(4);
  } finally {
    release?.();
    await storage.drain();
  }
});

test("bounded append retries keep host outage and lease-loss errors distinct", async () => {
  const { storage, door, calls } = await storageFixture((op, body) => {
    if (op === "append") return new Response("lost");
    if (op === "title")
      return Response.json({ code: "LEASE_LOST", sessionId: ID }, { status: 409 });
    if (op === "read" && typeof body.path === "string") {
      const code = Number(body.path.split("/").at(-1));
      if ([502, 503, 504].includes(code)) return new Response("gateway", { status: code });
    }
    return undefined;
  });
  const release = await storage.acquireSessionClaim?.(ID, PATH);
  try {
    await expect(storage.append(PATH, "append\n", 1, 0)).rejects.toMatchObject({
      code: "ERR_SESSION_STORE_UNAVAILABLE",
    });
    expect(calls.filter(({ op }) => op === "append")).toHaveLength(4);
    for (const status of [502, 503, 504])
      await expect(storage.readFull(`${ROOT}/${status}`)).rejects.toMatchObject({
        code: "ERR_SESSION_STORE_UNAVAILABLE",
      });
    await expect(storage.updateSessionTitle(PATH, title, 2)).rejects.toBeInstanceOf(
      SessionLeaseLostError
    );
    door.stop();
    await expect(storage.loadIndex()).rejects.toMatchObject({
      code: "ERR_SESSION_STORE_UNAVAILABLE",
    });
  } finally {
    release?.();
    await storage.drain();
  }
});

test("maps missing and no-replace outcomes without reviving the old transcript size limit", async () => {
  const { storage, createStorage, door, env } = await storageFixture((op) =>
    op === "index" ? Response.json({ code: "TOO_LARGE" }, { status: 413 }) : undefined
  );
  const { storeUnavailable: _old, ...oldHost } = testHost(env);
  await expect(
    createStorage(oldHost as ReturnType<typeof testHost>, { ca: door.ca })
  ).rejects.toThrow("storeUnavailable");
  const release = await storage.acquireSessionClaim?.(ID, PATH);
  try {
    await expect(storage.updateSessionTitle(MISSING, title, 2)).rejects.toMatchObject({
      code: "ENOENT",
      path: MISSING,
    });
    await storage.writeFull(PATH, "abc", 2, undefined, null);
    await expect(storage.writeFull(PATH, "bad", 3, undefined, 0)).rejects.toMatchObject({
      expectedSize: 0,
      actualSize: 3,
    });
    await expect(storage.writeFull(PATH, "bad", 3, undefined, null)).rejects.toMatchObject({
      expectedSize: null,
      actualSize: 3,
    });
    const existing = `${ROOT}/exists.jsonl`;
    await storage.writeFull(existing, "", 1);
    await expect(storage.move(PATH, existing, 4, true)).rejects.toMatchObject({
      code: "EEXIST",
      path: existing,
    });
    await expect(storage.loadIndex()).rejects.toMatchObject({ code: "TOO_LARGE", status: 413 });
  } finally {
    release?.();
    await storage.drain();
  }
});

test("malformed conflict sizes do not become host write conflicts", async () => {
  const planted = [
    { actualSize: 4 },
    { expectedSize: 0 },
    { expectedSize: -1, actualSize: 0 },
    { expectedSize: 0, actualSize: "0" },
  ];
  const { storage } = await storageFixture((op) =>
    op === "write"
      ? Response.json({ code: "SIZE_CONFLICT", ...planted.shift() }, { status: 409 })
      : undefined
  );
  const release = await storage.acquireSessionClaim?.(ID, PATH);
  try {
    for (let row = 0; row < 4; row++) {
      const refusal = await storage.writeFull(PATH, "bad", 1).catch((error: unknown) => error);
      expect(refusal).not.toBeInstanceOf(SessionWriteConflictError);
      expect(refusal).toMatchObject({ message: "The store reported invalid conflict sizes." });
    }
  } finally {
    release?.();
    await storage.drain();
  }
});

test("a byte window does not replace a lone non-UTF-8 byte", async () => {
  const { storage } = await storageFixture((op) =>
    op === "from" ? Response.json({ found: true, size: 2, text: "gA==" }) : undefined
  );
  expect(await storage.readRange(PATH, 0, 1)).toEqual(Buffer.from([0x80]));
  expect((await storage.readFrom(PATH, 0, 1, { start: 0, maxBytes: 1 }))?.bytes).toEqual(
    Buffer.from([0x80])
  );
});
