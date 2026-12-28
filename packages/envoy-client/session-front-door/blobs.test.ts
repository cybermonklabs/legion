import { expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { frontDoorScope } from "./front-door-fixture";
import { fakePostmortem, loadProvider, testHost } from "./host-fixture";

const fixture = frontDoorScope("store-blobs");
const SESSION = "blobs-actor";
const ROOT = `/sessions/2026-01-01T00-00-00-000Z_${SESSION}`;
const PATH = `${ROOT}.jsonl`;
const PAGE = 4 * 1024 * 1024;
const hashOf = (data: Buffer) => createHash("sha256").update(data).digest("hex");
const naming = (...hashes: string[]) =>
  `${hashes.map((hash) => `blob:sha256:${hash}`).join("\n")}\n`;
type Body = Record<string, unknown>;

function storeFixture() {
  const uploads = new Map<string, Buffer[]>();
  const blobs = new Map<string, Buffer>();
  const refs = new Map<string, Set<string>>();
  const files = new Map<string, string>();
  const calls: { op: string; body: Body }[] = [];
  let blobError: { status: number; code: string } | undefined;
  let clipRead = false;
  let sweepOnWrite = false;
  const refused = (status: number, code: string) => Response.json({ code }, { status });
  const owned = (hash: string) => [...refs.values()].some((hashes) => hashes.has(hash));
  const door = fixture.serve(async (request) => {
    const op = new URL(request.url).pathname.slice(4);
    if (op === "upload") {
      const encoded = request.headers.get("Omp-Op-Params") ?? "";
      expect(encoded).toMatch(/^[A-Za-z0-9_-]+$/);
      expect(request.headers.get("content-type")).toBe("application/octet-stream");
      const { uploadId, offset } = JSON.parse(Buffer.from(encoded, "base64url").toString()) as {
        uploadId: string;
        offset: number;
      };
      const bytes = Buffer.from(await request.arrayBuffer());
      const parts = uploads.get(uploadId) ?? [];
      expect(bytes.length).toBeLessThanOrEqual(PAGE);
      expect(offset).toBe(parts.reduce((size, part) => size + part.length, 0));
      parts.push(bytes);
      uploads.set(uploadId, parts);
      calls.push({ op, body: { uploadId, offset, bytes: bytes.length } });
      return Response.json({ size: offset + bytes.length });
    }
    const body = (await request.json()) as Body;
    calls.push({ op, body });
    const path = body.path as string;
    const hash = body.hash as string;
    const hashes = (body.hashes ?? []) as string[];
    switch (op) {
      case "slices":
        return refused(404, "NOT_FOUND");
      case "index":
        return Response.json({ entries: [] });
      case "claim":
      case "release":
      case "reserve":
        return Response.json({});
      case "blob-store": {
        if (blobError) return refused(blobError.status, blobError.code);
        const parts = uploads.get(body.uploadId as string);
        if (!parts) return refused(404, "NOT_FOUND");
        const data = Buffer.concat(parts);
        if (hashOf(data) !== hash || body.size !== data.length) return refused(400, "BAD_REQUEST");
        blobs.set(hash, data);
        return Response.json({});
      }
      case "blob-reference": {
        if (!owned(hash)) {
          const parts = uploads.get(body.uploadId as string);
          if (body.uploadId && !parts) return refused(404, "NOT_FOUND");
          if (!parts || hashOf(Buffer.concat(parts)) !== hash)
            return refused(409, "BLOB_PROOF_REQUIRED");
        }
        if (!blobs.has(hash)) return refused(409, "BLOBS_GONE");
        const named = refs.get(path) ?? new Set<string>();
        named.add(hash);
        refs.set(path, named);
        return Response.json({});
      }
      case "blob-sizes":
        return Response.json({
          sizes: Object.fromEntries(
            hashes
              .filter((hash) => owned(hash) && blobs.has(hash))
              .map((hash) => [hash, blobs.get(hash)?.length])
          ),
        });
      case "blob-referenced":
        return Response.json({ hashes: hashes.filter(owned) });
      case "blob-read": {
        const blob = blobs.get(hash);
        const offset = body.offset as number;
        const length = body.length as number;
        if (!blob || !owned(hash)) return refused(404, "NOT_FOUND");
        expect(length).toBeLessThanOrEqual(PAGE);
        const data = blob.subarray(offset, offset + Math.max(0, length - Number(clipRead)));
        return Response.json({ data: data.toString("base64") });
      }
      case "write":
      case "append": {
        const required = (body.requireBlobs ?? []) as string[];
        if (sweepOnWrite && required.length > 0) {
          sweepOnWrite = false;
          for (const hash of required) blobs.delete(hash);
        }
        if (required.some((hash) => !blobs.has(hash))) return refused(409, "BLOBS_GONE");
        const content = `${op === "append" ? (files.get(path) ?? "") : ""}${body.content}`;
        const named = [...content.matchAll(/blob:sha256:([0-9a-f]{64})/g)].map((match) => match[1]);
        refs.set(path, new Set(named.filter((hash) => owned(hash) && blobs.has(hash))));
        files.set(path, content);
        return Response.json({ endSize: Buffer.byteLength(content) });
      }
      default:
        throw new Error(`Unexpected operation: ${op}`);
    }
  });
  return {
    uploads,
    blobs,
    refs,
    files,
    calls,
    refuse(status?: number, code?: string) {
      blobError = status && code ? { status, code } : undefined;
    },
    shortenPage() {
      clipRead = true;
    },
    sweepBeforeWrite() {
      sweepOnWrite = true;
    },
    async storage(local = new Map<string, Buffer>()) {
      const host = testHost(door.environment(SESSION), fakePostmortem(), local);
      const create = await loadProvider();
      const storage = await create(host, { ca: door.ca });
      const release = await storage.acquireSessionClaim?.(SESSION, PATH);
      expect(release).toBeInstanceOf(Function);
      if (!storage.blobTier) throw new Error("No blob tier returned.");
      return {
        storage,
        host,
        tier: storage.blobTier,
        async close() {
          release?.();
          await storage.drain();
        },
      };
    },
  };
}

function image(text: string = randomUUID()) {
  const bytes = Buffer.from(`image ${text}`);
  return { bytes, hash: hashOf(bytes) };
}

test("upload stages raw 4 MiB chunks before the transcript can reference verified bytes", async () => {
  const f = storeFixture();
  const { storage, tier, close } = await f.storage();
  try {
    const bytes = Buffer.alloc(PAGE * 2 + 1, 0x41);
    bytes.fill(0x42, PAGE, PAGE * 2);
    bytes[bytes.length - 1] = 0x43;
    const hash = hashOf(bytes);
    tier.store(hash, bytes, "image/png");
    await storage.writeFull(PATH, naming(hash), 1);
    expect(
      f.calls.filter(({ op }) => op === "upload").map(({ body }) => [body.offset, body.bytes])
    ).toEqual([
      [0, PAGE],
      [PAGE, PAGE],
      [PAGE * 2, 1],
    ]);
    expect(
      f.calls
        .filter(({ op }) => ["blob-store", "blob-reference", "write"].includes(op))
        .map(({ op }) => op)
    ).toEqual(["blob-store", "blob-reference", "write"]);
    expect(f.calls.find(({ op }) => op === "write")?.body.requireBlobs).toEqual([hash]);
    expect(hashOf(f.blobs.get(hash) ?? Buffer.alloc(0))).toBe(hash);
    expect(f.refs.get(PATH)).toEqual(new Set([hash]));
  } finally {
    await close();
  }
});

test("restore writes the last byte, refuses a foreign image and fails a deliberately short page", async () => {
  const f = storeFixture();
  const { tier, close } = await f.storage();
  try {
    const bytes = Buffer.alloc(PAGE * 2 + 1, 0x41);
    bytes.fill(0x42, PAGE, PAGE * 2);
    bytes[bytes.length - 1] = 0x43;
    const hash = hashOf(bytes);
    const foreign = image("foreign");
    f.blobs.set(hash, bytes);
    f.blobs.set(foreign.hash, foreign.bytes);
    f.refs.set(PATH, new Set([hash]));
    const path = join(fixture.directories(), "restored");
    expect(await tier.readToFile?.(hash, path)).toBe(bytes.length);
    expect(hashOf(await readFile(path))).toBe(hash);
    expect(
      f.calls.filter(({ op }) => op === "blob-read").map(({ body }) => [body.offset, body.length])
    ).toEqual([
      [0, PAGE],
      [PAGE, PAGE],
      [PAGE * 2, 1],
    ]);
    await expect(tier.readToFile?.(foreign.hash, path)).rejects.toMatchObject({ status: 404 });
    expect(
      f.calls.filter(({ op }) => op === "blob-read").some(({ body }) => body.hash === foreign.hash)
    ).toBe(false);
    f.shortenPage();
    await expect(tier.readToFile?.(hash, path)).rejects.toThrow("incomplete image page");
  } finally {
    await close();
  }
});

test("legacy hosts receive exactly the requested owned images, and sizes are batched", async () => {
  const f = storeFixture();
  const { tier, close } = await f.storage();
  try {
    const owned = Array.from({ length: 101 }, (_, index) => image(String(index)));
    const foreign = image("foreign");
    for (const { hash, bytes } of [...owned, foreign]) f.blobs.set(hash, bytes);
    f.refs.set(PATH, new Set(owned.map(({ hash }) => hash)));
    const read = new Map<string, Buffer>();
    await tier.read([...owned.map(({ hash }) => hash), foreign.hash], async (hash, bytes) => {
      read.set(hash, bytes);
    });
    expect(read).toEqual(new Map(owned.map(({ hash, bytes }) => [hash, bytes])));
    expect(
      f.calls
        .filter(({ op }) => op === "blob-sizes")
        .map(({ body }) => (body.hashes as string[]).length)
    ).toEqual([100, 2]);
    expect(await tier.referenced?.([owned[0].hash, foreign.hash])).toEqual(
      new Set([owned[0].hash])
    );
    await expect(tier.sweep(new Set(), 0, false)).rejects.toThrow("omp gc --blobs");
  } finally {
    await close();
  }
});

test("a failed image upload does not write its transcript, and the queued bytes land later", async () => {
  const f = storeFixture();
  const { storage, tier, close } = await f.storage();
  const { bytes, hash } = image();
  try {
    f.refuse(503, "STORE_UNAVAILABLE");
    tier.store(hash, bytes, undefined);
    await expect(storage.writeFull(PATH, naming(hash), 1)).rejects.toMatchObject({
      code: "ERR_SESSION_STORE_UNAVAILABLE",
    });
    expect(f.files.get(PATH)).toBeUndefined();
    f.refuse();
    await storage.writeFull(PATH, naming(hash), 2);
    expect(f.files.get(PATH)).toBe(naming(hash));
    expect(f.refs.get(PATH)).toEqual(new Set([hash]));
  } finally {
    await close();
  }
});

test("images whose proof expired or whose row was swept are re-uploaded only from matching local bytes", async () => {
  const f = storeFixture();
  const { bytes, hash } = image();
  const other = image();
  const { tier, storage, close } = await f.storage(
    new Map([
      [hash, bytes],
      [other.hash, Buffer.from("wrong")],
    ])
  );
  try {
    tier.store(hash, bytes, undefined);
    await storage.drain();
    f.uploads.clear();
    f.blobs.delete(hash);
    await storage.writeFull(PATH, "plain\n", 1);
    await storage.appendBatch(PATH, [naming(hash), naming(other.hash)], 2, 6);
    expect(f.refs.get(PATH)).toEqual(new Set([hash]));
    expect(f.blobs.get(hash)).toEqual(bytes);
    expect(f.blobs.has(other.hash)).toBe(false);
    expect(f.calls.filter(({ op }) => op === "blob-store").map(({ body }) => body.hash)).toEqual([
      hash,
      hash,
    ]);
  } finally {
    await close();
  }
});

test("a row swept between linking and writing is restored from local bytes before the write retries", async () => {
  const f = storeFixture();
  const { bytes, hash } = image();
  const { tier, storage, close } = await f.storage(new Map([[hash, bytes]]));
  try {
    tier.store(hash, bytes, undefined);
    f.sweepBeforeWrite();
    await storage.writeFull(PATH, naming(hash), 1);
    expect(f.calls.filter(({ op }) => op === "write")).toHaveLength(2);
    expect(f.files.get(PATH)).toBe(naming(hash));
    expect(f.blobs.get(hash)).toEqual(bytes);
    expect(f.refs.get(PATH)).toEqual(new Set([hash]));
  } finally {
    await close();
  }
});

test("a real size refusal warns once, while an unrelated 413 remains an error", async () => {
  const f = storeFixture();
  const { tier, storage, host, close } = await f.storage();
  try {
    const { hash, bytes } = image();
    f.refuse(413, "TOO_LARGE");
    tier.store(hash, bytes, undefined);
    await storage.writeFull(PATH, naming(hash), 1);
    await storage.writeFull(PATH, naming(hash), 2);
    expect(f.refs.get(PATH)).toEqual(new Set());
    expect(host.warned).toHaveLength(1);
    expect(host.warned[0]).toContain(hash);
    const other = image();
    f.refuse(413, "UNRELATED");
    tier.store(other.hash, other.bytes, undefined);
    await expect(storage.writeFull(PATH, naming(other.hash), 3)).rejects.toMatchObject({
      code: "UNRELATED",
      status: 413,
    });
    expect(host.warned).toHaveLength(1);
  } finally {
    await close();
  }
});
