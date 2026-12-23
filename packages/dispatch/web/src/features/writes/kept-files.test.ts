import { afterAll, afterEach, expect, test } from "bun:test";
import { File as PlatformFile } from "node:buffer";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

import { indexedDbFiles } from "./kept-files";

const DATABASE = "dispatch-kept-files";
const STORE = "files";
const VERSION = 1;
const KEY_PATH = "key";

const pageFile = globalThis.File;
globalThis.File = PlatformFile as unknown as typeof File;
afterAll(() => {
  globalThis.File = pageFile;
});

const files = indexedDbFiles();

const BYTES = Uint8Array.of(0x6b, 0x65, 0x70, 0x74, 0x00, 0xff);
const NAME = "kept-upload.txt";
const TYPE = "application/octet-stream";
const LAST_MODIFIED = 1_700_000_000_000;

const upload = (): File => new File([BYTES], NAME, { lastModified: LAST_MODIFIED, type: TYPE });

async function bytesOf(file: File): Promise<number[]> {
  return [...new Uint8Array(await file.arrayBuffer())];
}

function slowUpload(): { file: File; release: () => void } {
  const read = upload();
  const { promise, resolve } = Promise.withResolvers<void>();
  const file = {
    arrayBuffer: async () => {
      await promise;
      return await read.arrayBuffer();
    },
    lastModified: LAST_MODIFIED,
    name: NAME,
    type: TYPE,
  } as unknown as File;
  return { file, release: resolve };
}

function settled<T>(request: IDBRequest<T>): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
  return promise;
}

async function connection(): Promise<IDBDatabase> {
  const open = indexedDB.open(DATABASE, VERSION);
  open.onupgradeneeded = () => {
    open.result.createObjectStore(STORE, { keyPath: KEY_PATH });
  };
  return await settled<IDBDatabase>(open);
}

async function keepRow(row: object): Promise<void> {
  const database = await connection();
  try {
    const transaction = database.transaction(STORE, "readwrite");
    transaction.objectStore(STORE).put(row);
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    transaction.oncomplete = () => resolve();
    transaction.onerror = () => reject(transaction.error);
    transaction.onabort = () => reject(transaction.error);
    await promise;
  } finally {
    database.close();
  }
}

async function rowOf(key: string): Promise<Record<string, unknown> | undefined> {
  const database = await connection();
  try {
    return await settled<Record<string, unknown> | undefined>(
      database.transaction(STORE, "readonly").objectStore(STORE).get(key)
    );
  } finally {
    database.close();
  }
}

afterEach(async () => {
  await files.keepOnly(undefined);
});

test("a kept file comes back with its name, type, bytes and last-modified time", async () => {
  await files.put("k1", "alice", upload());

  const back = await files.get("k1");

  expect(back).toBeInstanceOf(File);
  expect(back?.name).toBe(NAME);
  expect(back?.type).toBe(TYPE);
  expect(back?.lastModified).toBe(LAST_MODIFIED);
  expect(back?.size).toBe(BYTES.length);
  expect(back === undefined ? null : await bytesOf(back)).toEqual([...BYTES]);
});

test("the row it writes holds the bytes, not a File", async () => {
  await files.put("k2", "alice", upload());

  const row = await rowOf("k2");

  expect(row?.bytes).toBeInstanceOf(ArrayBuffer);
  expect(row?.file).toBeUndefined();
  expect([...new Uint8Array(row?.bytes as ArrayBuffer)]).toEqual([...BYTES]);
  expect(row?.key).toBe("k2");
  expect(row?.login).toBe("alice");
  expect(row?.name).toBe(NAME);
  expect(row?.type).toBe(TYPE);
  expect(row?.lastModified).toBe(LAST_MODIFIED);
  expect(typeof row?.at).toBe("number");
});

test("a row kept in the shape before this version comes back as its file", async () => {
  await keepRow({ at: Date.now(), file: upload(), key: "k3", login: "alice" });

  const back = await files.get("k3");

  expect(back).toBeInstanceOf(File);
  expect(back?.name).toBe(NAME);
  expect(back?.type).toBe(TYPE);
  expect(back === undefined ? null : await bytesOf(back)).toEqual([...BYTES]);
});

test("a row of neither shape is nothing to resume with", async () => {
  await keepRow({ at: Date.now(), key: "k4", login: "alice", name: NAME, type: TYPE });

  expect(await files.get("k4")).toBeUndefined();
  expect(await files.get("never-kept")).toBeUndefined();
});

test("keepOnly keeps the login's own rows from within the day, in either shape", async () => {
  const now = Date.now();
  const stale = now - IDEMPOTENCY_KEY_TTL_MS - 1;
  await files.put("mine", "alice", upload());
  await keepRow({ at: stale, file: upload(), key: "old", login: "alice" });
  await keepRow({ at: now, file: upload(), key: "mine-before", login: "alice" });
  await keepRow({ at: now, file: upload(), key: "theirs", login: "bob" });

  await files.keepOnly("alice", now);

  expect(await files.get("mine")).toBeInstanceOf(File);
  expect(await files.get("mine-before")).toBeInstanceOf(File);
  expect(await files.get("old")).toBeUndefined();
  expect(await files.get("theirs")).toBeUndefined();
});

test("a file let go is not there to resume with", async () => {
  await files.put("k5", "alice", upload());

  await files.delete("k5");

  expect(await files.get("k5")).toBeUndefined();
  expect(await rowOf("k5")).toBeUndefined();
});

test("a file let go while its put is reading the bytes is not written back", async () => {
  const { file, release } = slowUpload();
  const kept = files.put("k6", "alice", file);

  await files.delete("k6");
  release();

  expect(await kept).toBe(false);
  expect(await rowOf("k6")).toBeUndefined();
  expect(await files.get("k6")).toBeUndefined();
});

test("a put of another person's file, still reading its bytes, is not written back", async () => {
  const { file, release } = slowUpload();
  const kept = files.put("k7", "bob", file);

  await files.keepOnly("alice");
  release();

  expect(await kept).toBe(false);
  expect(await rowOf("k7")).toBeUndefined();
  expect(await files.get("k7")).toBeUndefined();
});

test("a put of the signed-in person's file is kept across the sweep", async () => {
  const { file, release } = slowUpload();
  const kept = files.put("k8", "alice", file);

  await files.keepOnly("alice");
  release();

  expect(await kept).toBe(true);
  expect(await files.get("k8")).toBeInstanceOf(File);
});

test("a page with no IndexedDB answers that it kept nothing, having read no bytes", async () => {
  const database = globalThis.indexedDB;
  let read = false;
  const file = {
    arrayBuffer: async () => {
      read = true;
      return new ArrayBuffer(0);
    },
    lastModified: LAST_MODIFIED,
    name: NAME,
    type: TYPE,
  } as unknown as File;
  // @ts-expect-error a browser that has none leaves the property undefined.
  globalThis.indexedDB = undefined;
  try {
    expect(await files.put("k9", "alice", file)).toBe(false);
    expect(read).toBe(false);
  } finally {
    globalThis.indexedDB = database;
  }
});
