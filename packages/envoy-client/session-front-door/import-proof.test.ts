import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmodSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { natsBrokerStandIns } from "../src/__tests__/broker-stand-ins";
import { frontDoor } from "./front-door-fixture";
import { importRunner } from "./import-fixture";

const { podEnvironment, servers, stubBroker, tempDir } = natsBrokerStandIns("session-import-proof");
const runImport = importRunner(podEnvironment);

// The rounds an import goes through when the store asks proof of the images its files name, and
// what the importer reports of each when a round fails.
describe("omp-session-import image proof", () => {
  /**
   * A front door, with its own broker, whose nth import asks proof of the hashes `refusals[n - 1]`
   * names (once they run out, it stores the import), and whose `blob-store` takes blobs of at most
   * `limit` bytes whose bytes hash to their key, as the store does. It keeps every request it took.
   */
  function provingDoor(refusals: string[][], limit: number) {
    const broker = stubBroker(600);
    const taken: { op: string; body: Buffer }[] = [];
    let imports = 0;
    const door = frontDoor(broker, servers, async (request) => {
      const op = new URL(request.url).pathname.slice("/v1/".length);
      const body = Buffer.from(await request.arrayBuffer());
      taken.push({ op, body });
      if (op === "blob-store") {
        const [blob] = JSON.parse(body.toString("utf8")).blobs as { hash: string; data: string }[];
        const data = Buffer.from(blob?.data ?? "", "base64");
        if (data.length > limit) {
          return Response.json(
            { code: "BLOB_TOO_LARGE", message: "blob too large" },
            { status: 413 }
          );
        }
        if (createHash("sha256").update(data).digest("hex") !== blob?.hash) {
          return Response.json(
            { code: "BAD_REQUEST", message: "bytes miss their key" },
            { status: 400 }
          );
        }
        return Response.json({});
      }
      const asked = refusals[imports++];
      if (asked) {
        return Response.json(
          { code: "BLOB_PROOF_REQUIRED", message: "prove the blobs", hashes: asked },
          { status: 409 }
        );
      }
      return Response.json({
        files: [{ path: "/sessions/images.jsonl", storedBytes: 1, sha256: "x" }],
      });
    });
    const manifestLines = () =>
      taken
        .filter(({ op }) => op === "import")
        .map(({ body }) => JSON.parse(body.subarray(0, body.indexOf(0x0a)).toString("utf8")));
    return { broker, door, taken, manifestLines };
  }

  function images(directory: string) {
    const held = Buffer.from("an image this box holds");
    const missing = Buffer.from("an image this box no longer holds");
    const hash = (data: Buffer) => createHash("sha256").update(data).digest("hex");
    const blobsDir = join(directory, "blobs");
    mkdirSync(blobsDir);
    writeFileSync(join(blobsDir, hash(held)), held);
    const file = join(directory, "images.jsonl");
    writeFileSync(
      file,
      `{"images":["blob:sha256:${hash(held)}","blob:sha256:${hash(missing)}"]}\n`
    );
    return { held, heldHash: hash(held), missingHash: hash(missing), blobsDir, file };
  }

  test("proves the blobs it finds in blobsDir, then sends the import again naming the rest unproven", async () => {
    const { held, heldHash, missingHash, blobsDir, file } = images(tempDir());
    const { broker, door, taken, manifestLines } = provingDoor([[heldHash, missingHash]], 1024);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).toBe(0);
    expect(result.stderr).toBe("");
    expect(JSON.parse(result.stdout)).toMatchObject({
      files: [{ path: "/sessions/images.jsonl" }],
    });
    expect(taken.map(({ op }) => op)).toEqual(["import", "blob-store", "import"]);
    expect(JSON.parse(taken[1]?.body.toString("utf8") ?? "")).toEqual({
      blobs: [{ hash: heldHash, data: held.toString("base64") }],
    });
    const [first, second] = manifestLines();
    expect(first.allowUnproven).toBeUndefined();
    expect(second).toMatchObject({ allowUnproven: [missingHash] });
    // The files are read again for the second import, byte for byte.
    const bodies = taken.filter(({ op }) => op === "import").map(({ body }) => body);
    const content = (body: Buffer) => body.subarray(body.indexOf(0x0a) + 1);
    expect(content(bodies[1] ?? Buffer.alloc(0))).toEqual(content(bodies[0] ?? Buffer.alloc(0)));
  });

  test("without blobsDir it sends the import again naming every refused blob unproven", async () => {
    const { heldHash, missingHash, file } = images(tempDir());
    const { broker, door, taken, manifestLines } = provingDoor([[heldHash, missingHash]], 1024);
    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).toBe(0);
    expect(taken.map(({ op }) => op)).toEqual(["import", "import"]);
    expect(manifestLines()[1]).toMatchObject({ allowUnproven: [heldHash, missingHash] });
  });

  test("names on stderr a blob the store refuses for its size, and imports without it", async () => {
    const { held, heldHash, missingHash, blobsDir, file } = images(tempDir());
    const { broker, door, manifestLines } = provingDoor([[heldHash, missingHash]], held.length - 1);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).toBe(0);
    expect(result.stderr).toBe(
      `omp-session-import: Session image ${heldHash} (${held.length} bytes) is larger than the session store takes, so it is not stored there and will not be restored when this session is resumed on another machine.\n`
    );
    expect(manifestLines()[1]).toMatchObject({ allowUnproven: [heldHash, missingHash] });
  });

  test("a second proof refusal of the same images ends the import with PARTIAL, naming its code", async () => {
    const { heldHash, missingHash, blobsDir, file } = images(tempDir());
    const asked = [heldHash, missingHash];
    const { broker, door, taken } = provingDoor([asked, asked], 1024);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).not.toBe(0);
    expect(JSON.parse(result.stdout)).toEqual({
      code: "PARTIAL",
      message: expect.stringContaining("BLOB_PROOF_REQUIRED"),
      refusedImports: 1,
      storedImages: [heldHash],
      unknownImages: [],
      lastImport: "refused",
      refusalCode: "BLOB_PROOF_REQUIRED",
    });
    expect(result.stderr).toContain("BLOB_PROOF_REQUIRED");
    expect(taken.map(({ op }) => op)).toEqual(["import", "blob-store", "import"]);
  });

  test("sends the import again while each refusal names images not yet tried", async () => {
    const { held, heldHash, missingHash, blobsDir, file } = images(tempDir());
    // A store that refuses a file at a time names one file's images in each refusal.
    const { broker, door, taken, manifestLines } = provingDoor([[heldHash], [missingHash]], 1024);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).toBe(0);
    expect(taken.map(({ op }) => op)).toEqual(["import", "blob-store", "import", "import"]);
    expect(JSON.parse(taken[1]?.body.toString("utf8") ?? "")).toEqual({
      blobs: [{ hash: heldHash, data: held.toString("base64") }],
    });
    expect(manifestLines().map((line) => line.allowUnproven)).toEqual([
      undefined,
      [],
      [missingHash],
    ]);
  });

  test("a refusal naming anything but image hashes ends the import, and reads no file by it", async () => {
    const { blobsDir, file } = images(tempDir());
    const { broker, door, taken } = provingDoor([["../outside"]], 1024);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).not.toBe(0);
    expect(result.stdout).toBe("");
    expect(result.stderr).toContain("BLOB_PROOF_REQUIRED");
    expect(taken.map(({ op }) => op)).toEqual(["import"]);
  });

  test("an image in blobsDir it cannot read as a file is named unproven", async () => {
    const { heldHash, missingHash, blobsDir, file } = images(tempDir());
    // A FIFO in the image's place: a read of it would wait for a writer that never comes.
    const fifo = join(blobsDir, heldHash);
    rmSync(fifo);
    expect(Bun.spawnSync(["mkfifo", fifo]).exitCode).toBe(0);
    const { broker, door, taken, manifestLines } = provingDoor([[heldHash, missingHash]], 1024);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).toBe(0);
    expect(taken.map(({ op }) => op)).toEqual(["import", "import"]);
    expect(manifestLines()[1]).toMatchObject({ allowUnproven: [heldHash, missingHash] });
  });

  test("an image in blobsDir whose bytes miss its name is named unproven and never sent", async () => {
    const { heldHash, missingHash, blobsDir, file } = images(tempDir());
    writeFileSync(join(blobsDir, heldHash), "bytes some other image left in its place");
    const { broker, door, taken, manifestLines } = provingDoor([[heldHash, missingHash]], 1024);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).toBe(0);
    expect(taken.map(({ op }) => op)).toEqual(["import", "import"]);
    expect(manifestLines()[1]).toMatchObject({ allowUnproven: [heldHash, missingHash] });
  });

  // A process with CAP_DAC_OVERRIDE (root) reads a file of mode 000, so that plant cannot fail there.
  test.skipIf(process.getuid?.() === 0)(
    "a failure before a later round sends prints PARTIAL with the image an earlier round stored",
    async () => {
      const broker = stubBroker(600);
      const directory = tempDir();
      const blobsDir = join(directory, "blobs");
      mkdirSync(blobsDir);
      const hash = (data: Buffer) => createHash("sha256").update(data).digest("hex");
      const [a, b] = [Buffer.from("image a"), Buffer.from("image b, not on this box")];
      writeFileSync(join(blobsDir, hash(a)), a);
      const file = join(directory, "images.jsonl");
      writeFileSync(file, `{"images":["blob:sha256:${hash(a)}","blob:sha256:${hash(b)}"]}\n`);
      const ops: string[] = [];
      let imports = 0;
      const door = frontDoor(broker, servers, async (request) => {
        const op = new URL(request.url).pathname.slice("/v1/".length);
        await request.arrayBuffer();
        ops.push(op);
        if (op === "blob-store") return Response.json({});
        imports++;
        // Round 2's refusal names b, which this box lacks; round 3 then cannot open the transcript.
        if (imports === 2) chmodSync(file, 0o000);
        return Response.json(
          {
            code: "BLOB_PROOF_REQUIRED",
            message: "prove",
            hashes: [imports === 1 ? hash(a) : hash(b)],
          },
          { status: 409 }
        );
      });
      const result = await runImport(
        { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
        broker.url
      );
      expect(ops).toEqual(["import", "blob-store", "import"]);
      expect(result.code).not.toBe(0);
      // The store holds image a, so the caller must not read this import as one that sent nothing.
      expect(JSON.parse(result.stdout)).toEqual({
        code: "PARTIAL",
        message: expect.stringContaining(file),
        refusedImports: 2,
        storedImages: [hash(a)],
        unknownImages: [],
        lastImport: "not sent",
      });
    }
  );

  // A process with CAP_DAC_OVERRIDE (root) reads a file of mode 000, so that plant cannot fail there.
  test.skipIf(process.getuid?.() === 0)(
    "a failure before a later round sends prints PARTIAL, not NOT_SENT, though no image was stored",
    async () => {
      const { heldHash, missingHash, file } = images(tempDir());
      const broker = stubBroker(600);
      const ops: string[] = [];
      const door = frontDoor(broker, servers, async (request) => {
        ops.push(new URL(request.url).pathname.slice("/v1/".length));
        await request.arrayBuffer();
        // Round 2 then cannot open the transcript.
        chmodSync(file, 0o000);
        return Response.json(
          { code: "BLOB_PROOF_REQUIRED", message: "prove", hashes: [heldHash, missingHash] },
          { status: 409 }
        );
      });
      // Without blobsDir nothing is uploaded; only the refused import's bytes reached the store.
      const result = await runImport(
        { url: door.url, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
        broker.url
      );
      expect(ops).toEqual(["import"]);
      expect(result.code).not.toBe(0);
      expect(JSON.parse(result.stdout)).toEqual({
        code: "PARTIAL",
        message: expect.stringContaining(file),
        refusedImports: 1,
        storedImages: [],
        unknownImages: [],
        lastImport: "not sent",
      });
    }
  );

  test("a failure after an image reached the store prints PARTIAL, naming the image it cannot vouch for", async () => {
    const broker = stubBroker(600);
    const directory = tempDir();
    const blobsDir = join(directory, "blobs");
    mkdirSync(blobsDir);
    const hash = (data: Buffer) => createHash("sha256").update(data).digest("hex");
    const [a, b] = [Buffer.from("image a"), Buffer.from("image b")];
    for (const data of [a, b]) writeFileSync(join(blobsDir, hash(data)), data);
    const file = join(directory, "images.jsonl");
    writeFileSync(file, `{"images":["blob:sha256:${hash(a)}","blob:sha256:${hash(b)}"]}\n`);
    const ops: string[] = [];
    let doorServer: (typeof servers)[number];
    const door = frontDoor(broker, servers, async (request) => {
      const op = new URL(request.url).pathname.slice("/v1/".length);
      const body = Buffer.from(await request.arrayBuffer());
      ops.push(op);
      if (op === "import") {
        return Response.json(
          { code: "BLOB_PROOF_REQUIRED", message: "prove", hashes: [hash(a), hash(b)] },
          { status: 409 }
        );
      }
      const [blob] = JSON.parse(body.toString("utf8")).blobs as { hash: string }[];
      if (blob?.hash === hash(a)) return Response.json({});
      // The connection drops on b's upload, after a's bytes are stored.
      doorServer.stop(true);
      servers.splice(servers.indexOf(doorServer), 1);
      return new Response();
    });
    doorServer = servers[servers.length - 1];
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(ops).toEqual(["import", "blob-store", "blob-store"]);
    expect(result.code).not.toBe(0);
    expect(JSON.parse(result.stdout)).toEqual({
      code: "PARTIAL",
      message: expect.stringContaining("TRANSPORT_ERROR"),
      refusedImports: 1,
      storedImages: [hash(a)],
      unknownImages: [hash(b)],
      lastImport: "not sent",
    });
  });

  // A 502 or 504 comes from the load balancer in front of the front door, which may have passed the
  // whole request on to a store that committed it.
  test("a 502 or 504 to the first import is an unknown outcome, not a refusal", async () => {
    for (const status of [502, 504]) {
      const broker = stubBroker(600);
      const door = frontDoor(broker, servers, async (request) => {
        await request.arrayBuffer();
        return new Response("gateway", { status });
      });
      const file = join(tempDir(), "kept.jsonl");
      writeFileSync(file, "kept", "utf8");
      const result = await runImport(
        { url: door.url, files: [{ path: "/sessions/kept.jsonl", file, mtimeMs: 42 }] },
        broker.url
      );
      expect(result.code).not.toBe(0);
      expect(result.stdout).toBe("");
      expect(result.stderr).toContain(`HTTP_${status}`);
      expect(result.stderr).toContain("import outcome unknown");
    }
  });

  test("after a proof round, a 502 on an upload and a 504 on the import are unknown, not refused", async () => {
    const hash = (data: Buffer) => createHash("sha256").update(data).digest("hex");
    const [a, b] = [Buffer.from("image a"), Buffer.from("image b")];
    const run = async (
      answer: (op: string, blob: string | undefined, imports: number) => Response
    ) => {
      const broker = stubBroker(600);
      const directory = tempDir();
      const blobsDir = join(directory, "blobs");
      mkdirSync(blobsDir);
      for (const data of [a, b]) writeFileSync(join(blobsDir, hash(data)), data);
      const file = join(directory, "images.jsonl");
      writeFileSync(file, `{"images":["blob:sha256:${hash(a)}","blob:sha256:${hash(b)}"]}\n`);
      let imports = 0;
      const door = frontDoor(broker, servers, async (request) => {
        const op = new URL(request.url).pathname.slice("/v1/".length);
        const body = Buffer.from(await request.arrayBuffer());
        if (op === "import") imports++;
        const blob =
          op === "blob-store"
            ? (JSON.parse(body.toString("utf8")).blobs as { hash: string }[])[0]?.hash
            : undefined;
        return answer(op, blob, imports);
      });
      return runImport(
        { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
        broker.url
      );
    };
    const proof = () =>
      Response.json(
        { code: "BLOB_PROOF_REQUIRED", message: "prove", hashes: [hash(a), hash(b)] },
        { status: 409 }
      );
    const upload = await run((op, blob) =>
      op === "import"
        ? proof()
        : blob === hash(a)
          ? Response.json({})
          : new Response("x", { status: 502 })
    );
    expect(upload.code).not.toBe(0);
    expect(JSON.parse(upload.stdout)).toMatchObject({
      code: "PARTIAL",
      storedImages: [hash(a)],
      unknownImages: [hash(b)],
      lastImport: "not sent",
    });
    const later = await run((op, _blob, imports) =>
      op === "blob-store"
        ? Response.json({})
        : imports === 1
          ? proof()
          : new Response("x", { status: 504 })
    );
    expect(later.code).not.toBe(0);
    const partial = JSON.parse(later.stdout);
    expect(partial).toMatchObject({
      code: "PARTIAL",
      storedImages: [hash(a), hash(b)],
      unknownImages: [],
      lastImport: "unknown",
    });
    expect(partial.refusalCode).toBeUndefined();
  });

  test("a 413 to a proof upload that is not about the image's size is a refusal, not the image notice", async () => {
    const { heldHash, missingHash, blobsDir, file } = images(tempDir());
    const broker = stubBroker(600);
    const door = frontDoor(broker, servers, async (request) => {
      const op = new URL(request.url).pathname.slice("/v1/".length);
      await request.arrayBuffer();
      if (op === "blob-store") {
        return Response.json({ code: "TOO_MANY_ROWS", message: "TOO_MANY_ROWS" }, { status: 413 });
      }
      return Response.json(
        { code: "BLOB_PROOF_REQUIRED", message: "prove", hashes: [heldHash, missingHash] },
        { status: 409 }
      );
    });
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).not.toBe(0);
    expect(result.stderr).not.toContain("larger than the session store takes");
    expect(JSON.parse(result.stdout)).toMatchObject({
      code: "PARTIAL",
      message: expect.stringContaining("TOO_MANY_ROWS"),
      storedImages: [],
      unknownImages: [],
      lastImport: "not sent",
    });
  });

  test("an import the store refuses for a file over its limit names the file", async () => {
    const broker = stubBroker(600);
    const door = frontDoor(broker, servers, async (request) => {
      await request.arrayBuffer();
      return Response.json(
        { code: "FILE_TOO_LARGE", message: "FILE_TOO_LARGE", path: "/sessions/big.jsonl" },
        { status: 413 }
      );
    });
    const file = join(tempDir(), "big.jsonl");
    writeFileSync(file, "big", "utf8");
    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/big.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).not.toBe(0);
    expect(result.stdout).toBe("");
    // The code first, as every refusal's line, so the importer's caller reads it as a refusal.
    expect(result.stderr).toStartWith(
      "omp-session-import: FILE_TOO_LARGE: session file /sessions/big.jsonl is over the session store's 64 MiB limit"
    );
  });

  test("an image in blobsDir over the store's 32 MiB limit is named on stderr and never sent", async () => {
    const directory = tempDir();
    const big = Buffer.alloc(32 * 1024 * 1024 + 1, 7);
    const bigHash = createHash("sha256").update(big).digest("hex");
    const blobsDir = join(directory, "blobs");
    mkdirSync(blobsDir);
    writeFileSync(join(blobsDir, bigHash), big);
    const file = join(directory, "images.jsonl");
    writeFileSync(file, `{"images":["blob:sha256:${bigHash}"]}\n`);
    const { broker, door, taken, manifestLines } = provingDoor([[bigHash]], 32 * 1024 * 1024);
    const result = await runImport(
      { url: door.url, blobsDir, files: [{ path: "/sessions/images.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );
    expect(result.code).toBe(0);
    expect(result.stderr).toBe(
      `omp-session-import: Session image ${bigHash} (${big.length} bytes) is larger than the session store takes, so it is not stored there and will not be restored when this session is resumed on another machine.\n`
    );
    expect(taken.map(({ op }) => op)).toEqual(["import", "import"]);
    expect(manifestLines()[1]).toMatchObject({ allowUnproven: [bigHash] });
  });
});
