import { describe, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { natsBrokerStandIns } from "../src/__tests__/broker-stand-ins";
import { tooLargeNotice, unservedNotice } from "./blobs";
import { frontDoor } from "./front-door-fixture";
import { fakePostmortem, loadProvider, testHost } from "./host-fixture";

const { servers, stubBroker, podEnvironment } = natsBrokerStandIns("front-door-blobs");

type Body = Record<string, unknown>;
type Call = { op: string; body: Body; status: number; code?: string };

const sha256 = (data: Uint8Array) => createHash("sha256").update(data).digest("hex");
const NAMED = /blob:sha256:([0-9a-f]{64})/g;

/**
 * A front door over an in-memory blob table and its references, as section 3c of the contract
 * keeps them for one principal: `blob-store` checks the bytes' hash and records proof that the
 * principal holds them; a reference to a hash none of the principal's paths names needs that proof
 * (409 BLOB_PROOF_REQUIRED) unless the write allows it unproven; a write that requires a blob the
 * table lacks is refused (409 BLOBS_GONE); reads answer only blobs the principal's paths name.
 */
function blobStore() {
  const broker = stubBroker(3600);
  const blobs = new Map<string, Buffer>();
  const proofs = new Set<string>();
  const refs = new Map<string, Set<string>>();
  const files = new Map<string, string>();
  const calls: Call[] = [];
  let storeFailures = 0;
  /** The largest blob the store takes, and the most blobs one read answers (the rest come back unread). */
  let blobLimit = Number.POSITIVE_INFINITY;
  let readCap = Number.POSITIVE_INFINITY;
  /** The largest blob a read serves: a read asking for a larger one is refused whole (413). */
  let readLimit = Number.POSITIVE_INFINITY;
  /** A refusal the next write answers instead of its own, as a faulty or hostile store might. */
  let plantedRefusal: Body | undefined;
  /** A 413 code each upload and read answers, as a listing bound would: no image's size. */
  let otherTooLarge: string | undefined;
  const owned = (hash: string) => [...refs.values()].some((named) => named.has(hash));
  const answer = (call: Call, response: Response) => {
    call.status = response.status;
    calls.push(call);
    return response;
  };
  const refuse = (call: Call, status: number, code: string, extra: Body = {}) => {
    call.code = code;
    return answer(call, Response.json({ code, message: code, ...extra }, { status }));
  };
  const door = frontDoor(broker, servers, async (request) => {
    const op = new URL(request.url).pathname.slice("/v1/".length);
    const body = (await request.json()) as Body;
    const call: Call = { op, body, status: 0 };
    const hashes = (body.hashes ?? []) as string[];
    switch (op) {
      case "index":
        return answer(call, Response.json({ entries: [] }));
      case "blob-store": {
        if (storeFailures > 0) {
          storeFailures--;
          return refuse(call, 503, "STORE_UNAVAILABLE");
        }
        const sent = body.blobs as { hash: string; data: string }[];
        const decoded = sent.map(({ hash, data }) => ({ hash, data: Buffer.from(data, "base64") }));
        if (otherTooLarge) return refuse(call, 413, otherTooLarge);
        if (decoded.some(({ data }) => data.length > blobLimit))
          return refuse(call, 413, "BLOB_TOO_LARGE");
        if (decoded.some(({ hash, data }) => sha256(data) !== hash)) {
          return refuse(call, 400, "BAD_REQUEST");
        }
        for (const { hash, data } of decoded) {
          if (!blobs.has(hash)) blobs.set(hash, data);
          proofs.add(hash);
        }
        return answer(call, Response.json({}));
      }
      case "blob-sizes":
        return answer(
          call,
          Response.json({
            sizes: Object.fromEntries(
              hashes
                .filter((hash) => owned(hash) && blobs.has(hash))
                .map((hash) => [hash, blobs.get(hash)?.length])
            ),
          })
        );
      case "blob-read": {
        const held = hashes.filter((hash) => owned(hash) && blobs.has(hash));
        if (otherTooLarge) return refuse(call, 413, otherTooLarge);
        if (held.some((hash) => (blobs.get(hash)?.length ?? 0) > readLimit)) {
          return refuse(call, 413, "BLOB_TOO_LARGE");
        }
        return answer(
          call,
          Response.json({
            blobs: held
              .slice(0, readCap)
              .map((hash) => ({ hash, data: blobs.get(hash)?.toString("base64") })),
            unread: held.slice(readCap),
          })
        );
      }
      case "blob-referenced":
        return answer(call, Response.json({ hashes: hashes.filter(owned) }));
      case "blob-reference":
      case "write":
      case "append": {
        const path = body.path as string;
        if (plantedRefusal) {
          const { code, ...detail } = plantedRefusal;
          plantedRefusal = undefined;
          return refuse(call, 409, code as string, detail);
        }
        const text =
          op === "write"
            ? (body.content as string)
            : op === "append"
              ? (body.lines as string[]).join("")
              : "";
        const named =
          op === "blob-reference"
            ? hashes
            : [...text.matchAll(NAMED)].map((match) => match[1] ?? "");
        const required = (body.requireBlobs ?? []) as string[];
        // As the front door: a required blob the principal has neither proven nor referenced needs
        // proof first, whether or not its row is there; one it vouched for and lost is gone.
        const unvouched = required.filter((hash) => !owned(hash) && !proofs.has(hash));
        if (unvouched.length > 0) {
          return refuse(call, 409, "BLOB_PROOF_REQUIRED", { hashes: unvouched });
        }
        const gone = required.filter((hash) => !blobs.has(hash));
        if (gone.length > 0) return refuse(call, 409, "BLOBS_GONE", { hashes: gone });
        const allowed = new Set((body.allowUnproven ?? []) as string[]);
        const unproven = named.filter(
          (hash) => !owned(hash) && !proofs.has(hash) && !allowed.has(hash)
        );
        if (unproven.length > 0)
          return refuse(call, 409, "BLOB_PROOF_REQUIRED", { hashes: unproven });
        if (op === "write") files.set(path, text);
        if (op === "append") files.set(path, (files.get(path) ?? "") + text);
        // A full write replaces the path's references, as the release's does; the rest add to them.
        const pathRefs = op === "write" ? new Set<string>() : (refs.get(path) ?? new Set<string>());
        for (const hash of named) if (blobs.has(hash) && !allowed.has(hash)) pathRefs.add(hash);
        refs.set(path, pathRefs);
        return answer(call, Response.json({}));
      }
      default:
        throw new Error(`unexpected operation ${op}`);
    }
  });

  async function storage(localBlobs: ReadonlyMap<string, Buffer> = new Map()) {
    const createStorage = await loadProvider();
    const host = testHost(
      { ...podEnvironment(broker.url), OMP_SESSION_FRONT_DOOR_URL: door.url },
      fakePostmortem(),
      localBlobs
    );
    const storage = await createStorage(host);
    const tier = storage.blobTier;
    if (!tier) throw new Error("the provider's storage has no blob tier");
    return { storage, tier, host };
  }

  return {
    blobs,
    proofs,
    refs,
    files,
    calls,
    storage,
    failStores(count: number) {
      storeFailures = count;
    },
    refuseTooLarge(code: string) {
      otherTooLarge = code;
    },
    limitBlobs(bytes: number) {
      blobLimit = bytes;
    },
    capReads(count: number) {
      readCap = count;
    },
    limitReads(bytes: number) {
      readLimit = bytes;
    },
    refuseNextWrite(refusal: Body) {
      plantedRefusal = refusal;
    },
    /** The ops the store answered, in order, with their status and refusal code. */
    sequence() {
      return calls
        .filter((call) => call.op !== "index")
        .map(({ op, status, code }) => (code ? `${op} ${status} ${code}` : `${op} ${status}`));
    },
    bodies(op: string) {
      return calls.filter((call) => call.op === op).map((call) => call.body);
    },
  };
}

function image(text: string = randomUUID()) {
  const data = Buffer.from(`image ${text}`);
  return { data, hash: sha256(data) };
}

const naming = (...hashes: string[]) =>
  `${JSON.stringify({ type: "message", images: hashes.map((hash) => `blob:sha256:${hash}`) })}\n`;

describe("front-door blob tier", () => {
  test("a blob lands before the transcript write that names it, and the write requires it", async () => {
    const store = blobStore();
    const { storage, tier } = await store.storage();
    const { data, hash } = image();
    tier.store(hash, data, "image/png");
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    expect(store.sequence()).toEqual(["blob-store 200", "write 200"]);
    expect(store.bodies("blob-store")).toEqual([
      { blobs: [{ hash, data: data.toString("base64"), mimeType: "image/png" }] },
    ]);
    expect(store.bodies("write")[0]).toMatchObject({ requireBlobs: [hash] });
    expect(store.bodies("write")[0]?.allowUnproven).toBeUndefined();
    expect([...(store.refs.get("/sessions/a.jsonl") ?? [])]).toEqual([hash]);
  });

  test("an append batch requires the blobs every line names", async () => {
    const store = blobStore();
    const { storage, tier } = await store.storage();
    const first = image();
    const second = image();
    tier.store(first.hash, first.data, undefined);
    tier.store(second.hash, second.data, undefined);
    await storage.appendBatch("/sessions/a.jsonl", [naming(first.hash), naming(second.hash)], 1);
    expect(store.bodies("append")[0]).toMatchObject({ requireBlobs: [first.hash, second.hash] });
    expect(store.refs.get("/sessions/a.jsonl")).toEqual(new Set([first.hash, second.hash]));
  });

  test("a blob whose store keeps failing holds back each write naming it, and a drain lands it later", async () => {
    const store = blobStore();
    const { storage, tier } = await store.storage();
    const { data, hash } = image();
    // Three tries for the store's own land, three more for the write's.
    store.failStores(6);
    tier.store(hash, data, undefined);
    const refused = await storage
      .writeFull("/sessions/a.jsonl", naming(hash), 1)
      .catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(Error);
    expect((refused as Error).message).toContain(hash);
    expect(store.bodies("write")).toEqual([]);
    expect(store.bodies("blob-store")).toHaveLength(6);
    await storage.drain();
    expect(store.blobs.get(hash)).toEqual(data);
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 2);
    expect(store.files.get("/sessions/a.jsonl")).toBe(naming(hash));
  });

  test("bytes that do not hash to their reference are never stored, and the write lands without them", async () => {
    const store = blobStore();
    const { storage, tier } = await store.storage();
    const { hash } = image();
    tier.store(hash, Buffer.from("other bytes"), undefined);
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    expect(store.bodies("blob-store")).toEqual([]);
    // Neither queued nor on this machine: the retry names it unproven, and the store references nothing.
    expect(store.sequence()).toEqual(["write 409 BLOB_PROOF_REQUIRED", "write 200"]);
    expect(store.bodies("write")[0]?.requireBlobs).toBeUndefined();
    expect(store.bodies("write")[1]).toMatchObject({ allowUnproven: [hash] });
    expect(store.refs.get("/sessions/a.jsonl")).toEqual(new Set());
    expect(store.blobs.has(hash)).toBe(false);
  });

  test("a blob whose proof the store forgot is uploaded again from this machine, and the write retried", async () => {
    const store = blobStore();
    const { data, hash } = image();
    const { storage, tier } = await store.storage(new Map([[hash, data]]));
    tier.store(hash, data, "image/png");
    await storage.drain();
    // A restart of the front door forgets every proof, and no path of this principal names the blob yet.
    store.proofs.clear();
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    expect(store.sequence()).toEqual([
      "blob-store 200",
      "write 409 BLOB_PROOF_REQUIRED",
      "blob-store 200",
      "write 200",
    ]);
    expect(store.bodies("blob-store")[1]).toEqual({
      blobs: [{ hash, data: data.toString("base64"), mimeType: "image/png" }],
    });
    expect(store.bodies("write")[1]).toMatchObject({ requireBlobs: [hash], allowUnproven: [] });
    expect(store.refs.get("/sessions/a.jsonl")).toEqual(new Set([hash]));
  });

  test("bytes on this machine that miss their key are not sent as proof", async () => {
    const store = blobStore();
    const { hash } = image();
    const { storage } = await store.storage(new Map([[hash, Buffer.from("other bytes")]]));
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    expect(store.sequence()).toEqual(["write 409 BLOB_PROOF_REQUIRED", "write 200"]);
    expect(store.bodies("write")[1]).toMatchObject({ allowUnproven: [hash] });
  });

  test("a rewrite that no longer names a blob leaves it to be proved again at its next reference", async () => {
    const store = blobStore();
    const { data, hash } = image();
    const { storage, tier } = await store.storage(new Map([[hash, data]]));
    tier.store(hash, data, undefined);
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    await storage.writeFull("/sessions/a.jsonl", "{}\n", 2);
    expect(store.refs.get("/sessions/a.jsonl")).toEqual(new Set());
    store.proofs.clear();
    await storage.writeFull("/sessions/b.jsonl", naming(hash), 3);
    expect(store.sequence()).toEqual([
      "blob-store 200",
      "write 200",
      "write 200",
      "write 409 BLOB_PROOF_REQUIRED",
      "blob-store 200",
      "write 200",
    ]);
    expect(store.refs.get("/sessions/b.jsonl")).toEqual(new Set([hash]));
  });

  test("a required image the store no longer vouches for is proved from this machine, which lands it again", async () => {
    const store = blobStore();
    const { data, hash } = image();
    const { storage, tier } = await store.storage(new Map([[hash, data]]));
    tier.store(hash, data, undefined);
    await storage.drain();
    // The store forgets the proof and loses the row; no path of this principal names the image.
    store.proofs.clear();
    store.blobs.delete(hash);
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    expect(store.sequence()).toEqual([
      "blob-store 200",
      "write 409 BLOB_PROOF_REQUIRED",
      "blob-store 200",
      "write 200",
    ]);
    expect(store.bodies("write")[1]).toMatchObject({ requireBlobs: [hash], allowUnproven: [] });
    expect(store.blobs.get(hash)).toEqual(data);
    expect(store.refs.get("/sessions/a.jsonl")).toEqual(new Set([hash]));
  });

  test("a required image the store no longer vouches for and this machine lacks: the write lands without it", async () => {
    const store = blobStore();
    const { data, hash } = image();
    const { storage, tier } = await store.storage();
    tier.store(hash, data, undefined);
    await storage.drain();
    store.proofs.clear();
    store.blobs.delete(hash);
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    expect(store.sequence()).toEqual([
      "blob-store 200",
      "write 409 BLOB_PROOF_REQUIRED",
      "write 200",
    ]);
    // Required no more, and named unproven: as the release writes past a blob that is gone.
    expect(store.bodies("write")[1]?.requireBlobs).toBeUndefined();
    expect(store.bodies("write")[1]).toMatchObject({ allowUnproven: [hash] });
    expect(store.files.get("/sessions/a.jsonl")).toBe(naming(hash));
    expect(store.refs.get("/sessions/a.jsonl")).toEqual(new Set());
  });

  test("a blob a delete took after it landed is landed again from this machine, and the write retried", async () => {
    const store = blobStore();
    const { data, hash } = image();
    const { storage, tier } = await store.storage(new Map([[hash, data]]));
    tier.store(hash, data, undefined);
    await tier.reference("/sessions/a.jsonl", [hash]);
    // An operator's sweep deletes the row after this store landed it.
    store.blobs.delete(hash);
    await storage.writeFull("/sessions/b.jsonl", naming(hash), 1);
    expect(store.sequence()).toEqual([
      "blob-store 200",
      "blob-reference 200",
      "write 409 BLOBS_GONE",
      "blob-store 200",
      "write 200",
    ]);
    expect(store.bodies("write")[0]).toMatchObject({ requireBlobs: [hash] });
    expect(store.bodies("write")[1]?.requireBlobs).toBeUndefined();
    expect(store.blobs.get(hash)).toEqual(data);
  });

  test("references a session's blobs under the session's fence, once they land", async () => {
    const store = blobStore();
    const { tier } = await store.storage();
    const { data, hash } = image();
    const other = image();
    const path = `/sessions/2026-12-20T10-00-00-000Z_${randomUUID()}.jsonl`;
    tier.store(hash, data, undefined);
    await tier.reference(path, [hash]);
    expect(store.sequence()).toEqual(["blob-store 200", "blob-reference 200"]);
    const [reference] = store.bodies("blob-reference");
    expect(reference).toMatchObject({ path, hashes: [hash], requireBlobs: [hash] });
    expect(reference?.fence).toMatchObject({ leases: [{ claimed: false }] });
    expect(await tier.referenced?.([hash, other.hash])).toEqual(new Set([hash]));
  });

  test("reads the blobs a session names in the release's batches, asking again for those held back", async () => {
    const store = blobStore();
    const { tier } = await store.storage();
    const held = Array.from({ length: 101 }, (_, index) => image(`held ${index}`));
    for (const { data, hash } of held) store.blobs.set(hash, data);
    store.refs.set("/sessions/a.jsonl", new Set(held.map(({ hash }) => hash)));
    const foreign = image("another principal's");
    store.blobs.set(foreign.hash, foreign.data);
    store.capReads(60);
    const asked = [...held.map(({ hash }) => hash), foreign.hash];
    const sizes = await tier.sizes(asked);
    expect(sizes.size).toBe(101);
    expect(sizes.has(foreign.hash)).toBe(false);
    const read = new Map<string, Buffer>();
    await tier.read(asked, async (hash, data) => {
      read.set(hash, data);
    });
    expect(read).toEqual(new Map(held.map(({ hash, data }) => [hash, data])));
    expect(store.bodies("blob-sizes").map((body) => (body.hashes as string[]).length)).toEqual([
      100, 2, 100, 2,
    ]);
    const hashes = held.map(({ hash }) => hash);
    expect(store.bodies("blob-read")).toEqual([
      { hashes: hashes.slice(0, 100), maxBytes: 16 * 1024 * 1024 },
      { hashes: hashes.slice(60, 100), maxBytes: 16 * 1024 * 1024 },
      { hashes: hashes.slice(100), maxBytes: 16 * 1024 * 1024 },
    ]);
  });

  test("an older front door's TOO_LARGE on an upload or a read is still an image's size", async () => {
    const store = blobStore();
    const { data, hash } = image();
    const { storage, tier, host } = await store.storage();
    // Before BLOB_TOO_LARGE, the front door answered TOO_LARGE, which on these two is an image's size.
    store.refuseTooLarge("TOO_LARGE");
    tier.store(hash, data, undefined);
    await storage.writeFull("/sessions/a.jsonl", naming(hash), 1);
    expect(store.files.get("/sessions/a.jsonl")).toBe(naming(hash));
    const stored = image("stored before");
    store.blobs.set(stored.hash, stored.data);
    store.refs.set("/sessions/b.jsonl", new Set([stored.hash]));
    await tier.read([stored.hash], async () => {});
    expect(host.warned).toEqual([
      tooLargeNotice(hash, data.length),
      unservedNotice(stored.hash, stored.data.length),
    ]);
  });

  test("a 413 that is not about an image's size is a plain refusal, with no image notice", async () => {
    const store = blobStore();
    const { data, hash } = image();
    const { storage, tier, host } = await store.storage();
    store.refuseTooLarge("TOO_MANY_ROWS");
    tier.store(hash, data, undefined);
    // The image did not land, so no transcript naming it is written.
    await expect(storage.writeFull("/sessions/a.jsonl", naming(hash), 1)).rejects.toThrow(hash);
    expect(store.bodies("write")).toEqual([]);
    // Reads of a stored image refused so stop, rather than skip it as one too large to serve.
    store.blobs.set(hash, data);
    store.refs.set("/sessions/b.jsonl", new Set([hash]));
    await expect(tier.read([hash], async () => {})).rejects.toMatchObject({
      status: 413,
      code: "TOO_MANY_ROWS",
    });
    expect(host.warned).toEqual([]);
    expect(host.logged.filter((line) => line.message.includes("for its size"))).toEqual([]);
  });

  test("a blob the store refuses for its size is left out, its user told once, and the write goes on", async () => {
    const store = blobStore();
    const big = image("a large screenshot");
    const { storage, tier, host } = await store.storage(new Map([[big.hash, big.data]]));
    store.limitBlobs(big.data.length - 1);
    tier.store(big.hash, big.data, "image/png");
    await storage.writeFull("/sessions/a.jsonl", naming(big.hash), 1);
    await storage.writeFull("/sessions/b.jsonl", naming(big.hash), 2);
    // One try: a size refusal is not tried again, nor sent again as proof from this machine.
    expect(store.sequence()).toEqual([
      "blob-store 413 BLOB_TOO_LARGE",
      "write 409 BLOB_PROOF_REQUIRED",
      "write 200",
      "write 409 BLOB_PROOF_REQUIRED",
      "write 200",
    ]);
    expect(store.bodies("write")[1]).toMatchObject({ allowUnproven: [big.hash] });
    expect(store.refs.get("/sessions/a.jsonl")).toEqual(new Set());
    expect(host.warned).toEqual([
      `Session image ${big.hash} (${big.data.length} bytes) is larger than the session store takes, so it is not stored there and will not be restored when this session is resumed on another machine.`,
    ]);
    expect(host.logged).toEqual([
      {
        message: "The session store refused a session image for its size",
        fields: { hash: big.hash, bytes: big.data.length },
      },
    ]);
  });

  test("an image the front door will not read back for its size is skipped with one warning, and the rest are read", async () => {
    const store = blobStore();
    const { tier, host } = await store.storage();
    const small = [image("first"), image("second")];
    const big = image(`a large screenshot ${"x".repeat(200)}`);
    for (const { data, hash } of [...small, big]) store.blobs.set(hash, data);
    store.refs.set("/sessions/a.jsonl", new Set([...small, big].map(({ hash }) => hash)));
    store.limitReads(big.data.length - 1);
    const read = new Map<string, Buffer>();
    // A session's open and its later loads each read the session's images again.
    for (let load = 0; load < 2; load++) {
      await tier.read(
        [...small, big].map(({ hash }) => hash),
        async (hash, data) => {
          read.set(hash, data);
        }
      );
    }
    expect(read).toEqual(new Map(small.map(({ hash, data }) => [hash, data])));
    expect(host.warned).toEqual([
      `Session image ${big.hash} (${big.data.length} bytes) is larger than the session front door serves, so it is not restored on this machine.`,
    ]);
    expect(host.logged).toEqual([
      {
        message: "The session store refused to read a session image for its size",
        fields: { hash: big.hash, bytes: big.data.length },
      },
    ]);
  });

  test("a refusal naming anything but image hashes is not retried", async () => {
    const store = blobStore();
    const { storage } = await store.storage();
    const { hash } = image();
    store.refuseNextWrite({ code: "BLOB_PROOF_REQUIRED", hashes: ["../outside"] });
    const refused = await storage
      .writeFull("/sessions/a.jsonl", naming(hash), 1)
      .catch((error: unknown) => error);
    expect(refused).toMatchObject({ status: 409, code: "BLOB_PROOF_REQUIRED" });
    expect(store.sequence()).toEqual(["write 409 BLOB_PROOF_REQUIRED"]);
  });

  test("an image gone from the store and from this machine is logged, and the write lands without it", async () => {
    const store = blobStore();
    const { storage, tier, host } = await store.storage();
    const { data, hash } = image();
    tier.store(hash, data, undefined);
    await tier.reference("/sessions/a.jsonl", [hash]);
    store.blobs.delete(hash);
    await storage.writeFull("/sessions/b.jsonl", naming(hash), 1);
    expect(store.sequence()).toEqual([
      "blob-store 200",
      "blob-reference 200",
      "write 409 BLOBS_GONE",
      "write 200",
    ]);
    expect(host.logged).toEqual([
      {
        message:
          "Session images this transcript names are gone from the session store and from this machine",
        fields: { path: "/sessions/b.jsonl", hashes: [hash] },
      },
    ]);
    expect(store.refs.get("/sessions/b.jsonl")).toEqual(new Set());
  });

  test("a resume's restore gets back the image it lacks after repairing the one it holds", async () => {
    const store = blobStore();
    const { tier } = await store.storage();
    const here = image("held on this machine");
    const elsewhere = image("held only in the store");
    for (const { data, hash } of [here, elsewhere]) store.blobs.set(hash, data);
    store.refs.set("/sessions/a.jsonl", new Set([here.hash, elsewhere.hash]));
    // The steps of omp's restoreTierBlobs (session-loader.ts at the pinned release), in its order.
    const held = await tier.sizes([here.hash, elsewhere.hash]);
    expect([...held.keys()]).toEqual([here.hash, elsewhere.hash]);
    expect(await tier.repair([here.hash], async () => here.data)).toBe(0);
    const read = new Map<string, Buffer>();
    await tier.read([elsewhere.hash], async (hash, data) => {
      read.set(hash, data);
    });
    expect(read).toEqual(new Map([[elsewhere.hash, elsewhere.data]]));
  });

  test("leaves the operator's blob acts to the database: repair rewrites nothing, sweep refuses, the rest are absent", async () => {
    const store = blobStore();
    const { tier } = await store.storage();
    expect(await tier.repair([image().hash], async () => null)).toBe(0);
    await expect(tier.sweep(new Set(), 0, false)).rejects.toThrow("omp gc --blobs");
    expect(tier.referencesComplete).toBeUndefined();
    expect(tier.markReferencesComplete).toBeUndefined();
    expect(tier.backfillReferences).toBeUndefined();
    expect(store.calls.filter((call) => call.op !== "index")).toEqual([]);
  });
});
