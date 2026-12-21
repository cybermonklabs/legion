import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmodSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { signedIn, stubIssuer, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { SUBJECT_TOKEN_TYPE_PERSON } from "@legion/cipher-client/wire";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { settled, timeLeft } from "@legion/test-fixtures/wait";
import { natsBrokerStandIns } from "../src/__tests__/broker-stand-ins";
import { frontDoor } from "./front-door-fixture";

const { podEnvironment, servers, stubBroker, tempDir } = natsBrokerStandIns("session-import");
const entry = join(import.meta.dir, "import.ts");

type ImportFile = {
  path: string;
  file: string;
  mtimeMs: number;
  title?: string;
  titleSource?: "auto" | "user";
  titleUpdatedAt?: string;
};

type Manifest = { url: string; files: ImportFile[]; blobsDir?: string };

/**
 * Run the real entry with `input` (a manifest, or raw text) on stdin, while the broker and front
 * door serve this process. Without `brokerUrl` the child has no broker identity to trade.
 */
async function runImport(
  input: Manifest | string,
  brokerUrl: string | undefined,
  overrides: Readonly<Record<string, string>> = {}
) {
  const command = process.env.LEGION_TEST_OMP_SESSION_IMPORT;
  const child = Bun.spawn(command ? [command] : [process.execPath, entry], {
    env: {
      PATH: process.env.PATH ?? "",
      ...(brokerUrl === undefined ? {} : podEnvironment(brokerUrl)),
      ...bunCacheOff,
      AGENT_SECRETS_SESSION: "ses-import-test",
      ...overrides,
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
    // A real child must be stopped if it hangs; a fake clock cannot stop an OS process.
    signal: AbortSignal.timeout(timeLeft()),
  });
  child.stdin.write(typeof input === "string" ? input : JSON.stringify(input));
  child.stdin.end();
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { stdout, stderr, code };
}

/** The import said it sent nothing: exit non-zero, `NOT_SENT` on stdout, no request at the door. */
function expectNotSent(result: { stdout: string; code: number }, requests: number) {
  expect(requests).toBe(0);
  expect(result.code).not.toBe(0);
  expect(JSON.parse(result.stdout)).toEqual({
    code: "NOT_SENT",
    message: expect.stringMatching(/\S/),
  });
}

const sha256 = (text: string) => createHash("sha256").update(text, "utf8").digest("hex");

describe("omp-session-import", () => {
  test("sends the manifest and exact file bytes, then prints the front door's answer", async () => {
    const broker = stubBroker(600);
    const directory = tempDir();
    const firstText = "雪 A\nβ";
    const secondText = "🙂end";
    const files: ImportFile[] = [
      {
        path: "/sessions/first.jsonl",
        file: join(directory, "first 雪.jsonl"),
        mtimeMs: 1717171717000,
        title: "Renamed 雪",
        titleSource: "user",
        titleUpdatedAt: "2026-01-02T03:04:05.000Z",
      },
      {
        path: "/sessions/second.jsonl",
        file: join(directory, "second.jsonl"),
        mtimeMs: 1717171718000,
      },
      {
        path: "/sessions/empty.jsonl",
        file: join(directory, "empty.jsonl"),
        mtimeMs: 1717171719000,
      },
    ];
    writeFileSync(files[0].file, firstText, "utf8");
    writeFileSync(files[1].file, secondText, "utf8");
    writeFileSync(files[2].file, "", "utf8");

    const answer = {
      files: [
        { path: "/sessions/first.jsonl", storedBytes: 8, sha256: sha256(firstText) },
        { path: "/sessions/second.jsonl", storedBytes: 7, sha256: sha256(secondText) },
        { path: "/sessions/empty.jsonl", storedBytes: 0, sha256: sha256("") },
      ],
    };
    const requests: { method: string; path: string; contentType: string | null; body: Buffer }[] =
      [];
    const door = frontDoor(broker, servers, async (request) => {
      requests.push({
        method: request.method,
        path: new URL(request.url).pathname,
        contentType: request.headers.get("Content-Type"),
        body: Buffer.from(await request.arrayBuffer()),
      });
      return Response.json(answer);
    });

    const result = await runImport({ url: door.url, files }, broker.url);

    expect(result.code).toBe(0);
    expect(result.stderr).toBe("");
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expect(requests).toHaveLength(1);
    const request = requests[0];
    expect(request.method).toBe("POST");
    expect(request.path).toBe("/v1/import");
    expect(request.contentType).toBe("application/x-ndjson");
    const newline = request.body.indexOf(0x0a);
    expect(newline).toBeGreaterThan(0);
    expect(JSON.parse(request.body.subarray(0, newline).toString("utf8"))).toEqual({
      files: [
        {
          path: "/sessions/first.jsonl",
          size: 8,
          mtimeMs: 1717171717000,
          title: "Renamed 雪",
          titleSource: "user",
          titleUpdatedAt: "2026-01-02T03:04:05.000Z",
        },
        { path: "/sessions/second.jsonl", size: 7, mtimeMs: 1717171718000 },
        { path: "/sessions/empty.jsonl", size: 0, mtimeMs: 1717171719000 },
      ],
    });
    // The first file does not end in a newline: an inserted separator or final byte is observable.
    expect(request.body.subarray(newline + 1)).toEqual(Buffer.from("雪 A\nβ🙂end", "utf8"));
  });

  test.each([
    { name: "an empty FIFO", content: "" },
    { name: "a FIFO with extra bytes", content: "late 雪 bytes\n" },
  ])("starts uploading $name before the source reaches EOF", async ({ content }) => {
    const broker = stubBroker(600);
    const file = join(tempDir(), "delayed.fifo");
    expect(Bun.spawnSync(["mkfifo", file]).exitCode).toBe(0);
    const answer = {
      files: [{ path: "/sessions/delayed.jsonl", storedBytes: 0, sha256: sha256("") }],
    };
    const manifestSeen = Promise.withResolvers<Buffer>();
    const chunkSeen = Promise.withResolvers<Buffer>();
    const expectedBytes = Buffer.from(content, "utf8");
    let uploaded: Buffer | undefined;
    const door = frontDoor(broker, servers, async (request) => {
      try {
        if (!request.body) throw new Error("import request has no body");
        const reader = request.body.getReader();
        let prefix = Buffer.alloc(0);
        while (true) {
          const part = await reader.read();
          if (part.done) throw new Error("import ended before its manifest newline");
          prefix = Buffer.concat([prefix, part.value]);
          const newline = prefix.indexOf(0x0a);
          if (newline < 0) continue;
          manifestSeen.resolve(prefix.subarray(0, newline));
          const chunks = [prefix.subarray(newline + 1)];
          while (true) {
            const data = await reader.read();
            if (data.done) break;
            chunks.push(Buffer.from(data.value));
            const received = Buffer.concat(chunks);
            if (expectedBytes.length > 0 && received.length >= expectedBytes.length) {
              chunkSeen.resolve(received);
            }
          }
          uploaded = Buffer.concat(chunks);
          // stat reports zero for a FIFO; bytes beyond that declared size are invalid.
          if (uploaded.length > 0) {
            return Response.json(
              { code: "BAD_REQUEST", message: "bytes beyond the manifest size" },
              { status: 400 }
            );
          }
          return Response.json(answer);
        }
      } catch (error) {
        manifestSeen.reject(error);
        return Response.json({ code: "TEST_ERROR", message: String(error) }, { status: 500 });
      }
    });
    const doorServer = servers[servers.length - 1];
    const command = process.env.LEGION_TEST_OMP_SESSION_IMPORT;
    const child = Bun.spawn(command ? [command] : [process.execPath, entry], {
      env: {
        PATH: process.env.PATH ?? "",
        ...podEnvironment(broker.url),
        ...bunCacheOff,
        AGENT_SECRETS_SESSION: "ses-import-test",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      signal: AbortSignal.timeout(timeLeft()),
    });
    let writer: Pick<Bun.Subprocess, "exitCode" | "exited" | "kill"> | undefined;
    const result = Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]).then(([stdout, stderr, code]) => ({ stdout, stderr, code }));
    try {
      child.stdin.write(
        JSON.stringify({
          url: door.url,
          files: [{ path: "/sessions/delayed.jsonl", file, mtimeMs: 42 }],
        })
      );
      child.stdin.end();
      const line = await settled(
        "the front door to receive the manifest before the FIFO writer starts",
        Promise.race([
          manifestSeen.promise,
          result.then(({ code, stderr }) => {
            throw new Error(`import exited before the manifest arrived (${code}): ${stderr}`);
          }),
        ])
      );
      expect(JSON.parse(line.toString("utf8"))).toEqual({
        files: [{ path: "/sessions/delayed.jsonl", size: 0, mtimeMs: 42 }],
      });

      // Keep the FIFO open until the stand-in observes the chunk, not just until it is written.
      const source = Bun.spawn(
        [
          "sh",
          "-c",
          'set -e; exec 3>"$1"; printf %s "$2" >&3; IFS= read -r release; exec 3>&-',
          "sh",
          file,
          content,
        ],
        {
          stdin: "pipe",
          stdout: "ignore",
          stderr: "pipe",
          signal: AbortSignal.timeout(timeLeft()),
        }
      );
      writer = source;
      if (expectedBytes.length > 0) {
        const received = await settled(
          "the front door to receive the FIFO bytes before its writer closes",
          Promise.race([
            chunkSeen.promise,
            result.then(({ code, stderr }) => {
              throw new Error(`import exited before the chunk arrived (${code}): ${stderr}`);
            }),
          ])
        );
        expect(received).toEqual(expectedBytes);
        expect(source.exitCode).toBeNull();
      }
      source.stdin.write("\n");
      source.stdin.end();
      const [sourceResult, importResult] = await settled(
        "the FIFO writer and import to finish",
        Promise.all([Promise.all([new Response(source.stderr).text(), source.exited]), result])
      );
      expect(sourceResult).toEqual(["", 0]);
      expect(uploaded).toEqual(expectedBytes);
      if (expectedBytes.length > 0) {
        expect(importResult.code).not.toBe(0);
        expect(importResult.stderr).toContain("BAD_REQUEST");
        expect(importResult.stdout).toBe("");
      } else {
        expect(importResult.code).toBe(0);
        expect(importResult.stderr).toBe("");
        expect(JSON.parse(importResult.stdout)).toEqual(answer);
      }
    } finally {
      if (writer?.exitCode === null) writer.kill("SIGKILL");
      if (child.exitCode === null) child.kill("SIGKILL");
      doorServer.stop(true);
      const doorIndex = servers.indexOf(doorServer);
      if (doorIndex >= 0) servers.splice(doorIndex, 1);
      await settled(
        "the import and FIFO writer to stop",
        Promise.all([child.exited, ...(writer ? [writer.exited] : [])])
      );
    }
  });

  test("reports the front door's EEXIST refusal and exits nonzero", async () => {
    const broker = stubBroker(600);
    const file = join(tempDir(), "existing.jsonl");
    writeFileSync(file, "existing content", "utf8");
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json({ code: "EEXIST", message: "path already exists" }, { status: 409 });
    });

    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/existing.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );

    expect(requests).toBe(1);
    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("EEXIST");
    expect(result.stdout).toBe("");
  });

  test("prints NOT_SENT and sends nothing for a manifest it cannot read", async () => {
    const broker = stubBroker(600);
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json({ files: [] });
    });
    const file = join(tempDir(), "kept.jsonl");
    writeFileSync(file, "kept", "utf8");
    const files = [{ path: "/sessions/kept.jsonl", file, mtimeMs: 42 }];
    for (const input of [
      "not a manifest",
      JSON.stringify({ files }),
      JSON.stringify({ url: "not a url", files }),
      JSON.stringify({ url: door.url, files: [{ path: "/sessions/kept.jsonl", file }] }),
      // A file's stat gives fractional milliseconds; the store takes whole ones only.
      JSON.stringify({
        url: door.url,
        files: [{ path: "/sessions/kept.jsonl", file, mtimeMs: 1797813222417.331 }],
      }),
    ]) {
      expectNotSent(await runImport(input, broker.url), requests);
    }
    expect(broker.state.trades).toBe(0);
  });

  test("prints NOT_SENT and sends nothing for a file it cannot open", async () => {
    const broker = stubBroker(600);
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json({ files: [] });
    });
    const directory = tempDir();
    const kept = join(directory, "kept.jsonl");
    writeFileSync(kept, "kept", "utf8");
    const absent = join(directory, "absent.jsonl");
    const closed = join(directory, "closed.jsonl");
    writeFileSync(closed, "closed", "utf8");
    chmodSync(closed, 0o000);
    const planted = [absent];
    // A process with CAP_DAC_OVERRIDE (root) reads a file of mode 000, so that plant cannot fail there.
    if (process.getuid?.() !== 0) planted.push(closed);
    for (const file of planted) {
      const manifest = {
        url: door.url,
        files: [
          { path: "/sessions/kept.jsonl", file: kept, mtimeMs: 42 },
          { path: "/sessions/planted.jsonl", file, mtimeMs: 43 },
        ],
      };
      const result = await runImport(manifest, broker.url);
      expectNotSent(result, requests);
      expect(JSON.parse(result.stdout).message).toContain(file);
    }
  });

  test("prints NOT_SENT and sends nothing without a broker identity to trade", async () => {
    const broker = stubBroker(600);
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json({ files: [] });
    });
    const file = join(tempDir(), "kept.jsonl");
    writeFileSync(file, "kept", "utf8");
    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/kept.jsonl", file, mtimeMs: 42 }] },
      undefined
    );
    expectNotSent(result, requests);
    expect(broker.state.trades).toBe(0);
  });

  test("prints NOT_SENT and trades nothing for a front door URL that is not https", async () => {
    const broker = stubBroker(600);
    const file = join(tempDir(), "kept.jsonl");
    writeFileSync(file, "kept", "utf8");
    const result = await runImport(
      {
        url: "http://sessions.internal.example",
        files: [{ path: "/sessions/kept.jsonl", file, mtimeMs: 42 }],
      },
      broker.url
    );
    expectNotSent(result, 0);
    expect(JSON.parse(result.stdout).message).toContain("https");
    expect(broker.state.trades).toBe(0);
  });

  test("prints NOT_SENT and sends nothing when the broker refuses the trade for good", async () => {
    const broker = stubBroker(600);
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json({ files: [] });
    });
    // A refusal the client never trades again on, unlike a pod's registration still pending.
    let trades = 0;
    const refusing = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        await request.arrayBuffer();
        trades++;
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
    const file = join(tempDir(), "kept.jsonl");
    writeFileSync(file, "kept", "utf8");
    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/kept.jsonl", file, mtimeMs: 42 }] },
      `http://127.0.0.1:${refusing.port}`
    );
    expectNotSent(result, requests);
    expect(trades).toBeGreaterThan(0);
    expect(JSON.parse(result.stdout).message).toContain("no entry lists the account");
  });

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
          return Response.json({ code: "TOO_LARGE", message: "blob too large" }, { status: 413 });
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

  test("reports an unknown outcome when the connection drops after the upload", async () => {
    const broker = stubBroker(600);
    const file = join(tempDir(), "uncertain.jsonl");
    writeFileSync(file, "upload already received", "utf8");
    const requests: Buffer[] = [];
    let doorServer: (typeof servers)[number];
    const door = frontDoor(broker, servers, async (request) => {
      requests.push(Buffer.from(await request.arrayBuffer()));
      // Drop the active connection after receiving the body, before sending any response.
      doorServer.stop(true);
      servers.splice(servers.indexOf(doorServer), 1);
      return new Response();
    });
    doorServer = servers[servers.length - 1];

    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/uncertain.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );

    expect(requests).toHaveLength(1);
    const newline = requests[0].indexOf(0x0a);

    expect(newline).toBeGreaterThan(0);
    expect(requests[0].subarray(newline + 1)).toEqual(Buffer.from("upload already received"));
    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("TRANSPORT_ERROR");
    expect(result.stderr).toMatch(/outcome.*unknown|unknown.*outcome/is);
    expect(result.stdout).toBe("");
  });

  test("trades the signed-in person's identity and uses their box key", async () => {
    const broker = stubBroker(600);
    const trades: URLSearchParams[] = [];
    // Record the exchange before forwarding it to the broker used by the proof-checking door.
    const proxy = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const body = await request.text();
        const path = new URL(request.url).pathname;
        if (path === "/v1/oauth/token") trades.push(new URLSearchParams(body));
        return fetch(`${broker.url}${path}`, {
          method: request.method,
          headers: request.headers,
          ...(request.method === "GET" || request.method === "HEAD" ? {} : { body }),
        });
      },
    });
    servers.push(proxy);
    const person = "ada@example.com";
    const clientId = "example-device-client";
    const issuer = await stubIssuer({ clientId, person });
    servers.push(issuer);
    const signIn = await signedIn(person, { client_id: clientId });
    const directory = tempDir();
    const signins = join(directory, "signins");
    await writeSignIn(signins, signIn);
    const secret = join(directory, "client-secret");
    writeFileSync(secret, `secret-${crypto.randomUUID()}\n`, { mode: 0o600 });
    const file = join(directory, "person.jsonl");
    writeFileSync(file, "person's session", "utf8");
    const answer = {
      files: [
        { path: "/sessions/person.jsonl", storedBytes: 16, sha256: sha256("person's session") },
      ],
    };
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json(answer);
    });

    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/person.jsonl", file, mtimeMs: 42 }] },
      `http://127.0.0.1:${proxy.port}`,
      {
        AGENT_SECRETS_SIGNIN_DIR: signins,
        AGENT_SECRETS_SIGNIN_ISSUER: issuer.url,
        AGENT_SECRETS_SIGNIN_CLIENT_ID: clientId,
        AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secret,
      }
    );

    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expect(requests).toBe(1);
    expect(trades).toHaveLength(1);
    expect(trades[0].get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_PERSON);
    expect(trades[0].get("subject_token")).toBe(issuer.idTokens[0]);
    expect(broker.state.minted.map((token) => token.jkt)).toEqual([signIn.thumbprint]);
  });
});
