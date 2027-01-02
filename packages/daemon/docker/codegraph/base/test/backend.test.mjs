// Rows for the object store: CRC32C, the GCS REST client against a fake GCS server, the metadata server, and the
// file:// backend, which must keep the same generations and preconditions.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { after, before, describe, test } from "node:test";
import { crc32c, crc32cBase64 } from "../lib/crc32c.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { createGcsBackend, metadataRegion, metadataToken } from "../lib/gcs.mjs";
import { PreconditionFailed, updateJson } from "../lib/store.mjs";
import { fakeGcs } from "./fake-gcs.mjs";
import { tmpdir } from "./helpers.mjs";

test("CRC32C matches the Castagnoli check values", () => {
  assert.equal(crc32c(Buffer.from("123456789")), 0xe3069283);
  assert.equal(crc32c(Buffer.alloc(32, 0)), 0x8a9136aa);
  assert.equal(crc32c(Buffer.alloc(32, 0xff)), 0x62a8ab43);
  const whole = crc32c(Buffer.from("hello world"));
  assert.equal(
    crc32c(Buffer.from(" world"), crc32c(Buffer.from("hello"))),
    whole,
    "streams in pieces"
  );
  assert.equal(crc32cBase64(0xe3069283), Buffer.from([0xe3, 0x06, 0x92, 0x83]).toString("base64"));
});

function backendContract(label, make) {
  describe(`${label} backend`, () => {
    let backend;
    let cleanup;
    let now;
    before(async () => ({ backend, cleanup, now } = await make()));
    after(async () => cleanup && (await cleanup()));

    test("creates an object only when ifGenerationMatch=0 finds none, and reads it at its generation", async () => {
      const first = await backend.upload(
        "b1",
        "v1/a.json",
        { data: Buffer.from("one") },
        { ifGenerationMatch: 0 }
      );
      assert.ok(first.generation > 0);
      assert.equal(first.size, 3);
      await assert.rejects(
        backend.upload("b1", "v1/a.json", { data: Buffer.from("two") }, { ifGenerationMatch: 0 }),
        PreconditionFailed
      );
      const stat = await backend.stat("b1", "v1/a.json");
      assert.equal(stat.generation, first.generation);
      assert.equal(stat.size, 3);
      assert.equal(stat.crc32c, crc32cBase64(crc32c(Buffer.from("one"))));
      assert.equal((await backend.read("b1", "v1/a.json")).data.toString(), "one");
    });

    test("replaces an object only at the generation the writer read, and keeps the old generation readable", async () => {
      const first = await backend.upload(
        "b1",
        "v1/b.json",
        { data: Buffer.from("one") },
        { ifGenerationMatch: 0 }
      );
      const second = await backend.upload(
        "b1",
        "v1/b.json",
        { data: Buffer.from("two") },
        { ifGenerationMatch: first.generation }
      );
      assert.ok(second.generation > first.generation);
      await assert.rejects(
        backend.upload(
          "b1",
          "v1/b.json",
          { data: Buffer.from("three") },
          { ifGenerationMatch: first.generation }
        ),
        PreconditionFailed
      );
      assert.equal(
        (await backend.read("b1", "v1/b.json", { generation: first.generation })).data.toString(),
        "one"
      );
      const live = await backend.read("b1", "v1/b.json");
      assert.equal(live.data.toString(), "two");
      assert.equal(live.generation, second.generation);
    });

    test("says null for a missing object and a missing generation", async () => {
      assert.equal(await backend.stat("b1", "v1/none.json"), null);
      assert.equal(await backend.read("b1", "v1/none.json"), null);
      const first = await backend.upload(
        "b1",
        "v1/c.json",
        { data: Buffer.from("x") },
        { ifGenerationMatch: 0 }
      );
      assert.equal(
        await backend.read("b1", "v1/c.json", { generation: first.generation + 999 }),
        null
      );
    });

    test("uploads and downloads a file, with the size and SHA-256 of what it wrote", async () => {
      const dir = tmpdir();
      const source = path.join(dir, "blob");
      const bytes = crypto.randomBytes(3 * 1024 * 1024 + 17);
      fs.writeFileSync(source, bytes);
      const put = await backend.upload(
        "b1",
        "v1/blob.zst",
        { file: source },
        { ifGenerationMatch: 0 }
      );
      assert.equal(put.size, bytes.length);
      const got = await backend.download(
        "b1",
        "v1/blob.zst",
        put.generation,
        path.join(dir, "out")
      );
      assert.equal(got.size, bytes.length);
      assert.equal(got.sha256, crypto.createHash("sha256").update(bytes).digest("hex"));
      assert.deepEqual(fs.readFileSync(path.join(dir, "out")), bytes);
    });

    test("deletes one generation", async () => {
      const first = await backend.upload(
        "b1",
        "v1/d.json",
        { data: Buffer.from("x") },
        { ifGenerationMatch: 0 }
      );
      await backend.remove("b1", "v1/d.json", { generation: first.generation });
      assert.equal(await backend.stat("b1", "v1/d.json"), null);
    });

    test("stats the generation it names: an older one while a newer one is live, and null once that one is deleted", async () => {
      const first = await backend.upload(
        "b1",
        "v1/g.json",
        { data: Buffer.from("one") },
        { ifGenerationMatch: 0 }
      );
      const second = await backend.upload(
        "b1",
        "v1/g.json",
        { data: Buffer.from("three") },
        { ifGenerationMatch: first.generation }
      );
      assert.deepEqual(await backend.stat("b1", "v1/g.json", { generation: first.generation }), {
        generation: first.generation,
        size: 3,
        crc32c: first.crc32c,
      });
      assert.equal((await backend.stat("b1", "v1/g.json")).generation, second.generation);
      await backend.remove("b1", "v1/g.json", { generation: first.generation });
      assert.equal(await backend.stat("b1", "v1/g.json", { generation: first.generation }), null);
      assert.equal(
        (await backend.stat("b1", "v1/g.json", { generation: second.generation })).generation,
        second.generation
      );
      assert.equal(
        await backend.stat("b1", "v1/none.json", { generation: first.generation }),
        null
      );
    });

    // Cloud Storage keeps noncurrent versions independently of any live version
    // (https://cloud.google.com/storage/docs/object-versioning): deleting the live version leaves no live object, and
    // the older version stays visible only to reads and listings that ask for versions.
    test("deleting the live version leaves no live object: the older version stays noncurrent, seen only by versioned reads and listings", async () => {
      const v1 = await backend.upload(
        "b1",
        "v1/live/a.json",
        { data: Buffer.from("one") },
        { ifGenerationMatch: 0 }
      );
      const v2 = await backend.upload(
        "b1",
        "v1/live/a.json",
        { data: Buffer.from("two") },
        { ifGenerationMatch: v1.generation }
      );
      await backend.remove("b1", "v1/live/a.json", { generation: v2.generation });
      assert.equal(
        await backend.read("b1", "v1/live/a.json"),
        null,
        "a plain read finds no live object"
      );
      assert.equal(
        await backend.stat("b1", "v1/live/a.json"),
        null,
        "a plain stat finds no live object"
      );
      assert.deepEqual(
        (await backend.list("b1", "v1/live/")).map((o) => o.name),
        [],
        "a plain listing omits the name"
      );
      assert.deepEqual(
        (await backend.list("b1", "v1/live/", { versions: true })).map((o) => [
          o.name,
          o.generation,
        ]),
        [["v1/live/a.json", v1.generation]],
        "a versioned listing still shows the older version"
      );
      const older = await backend.read("b1", "v1/live/a.json", { generation: v1.generation });
      assert.equal(older?.data.toString(), "one", "a read at the older generation returns it");
      // With no live object, a create (ifGenerationMatch=0) succeeds and its version is the live one.
      const v3 = await backend.upload(
        "b1",
        "v1/live/a.json",
        { data: Buffer.from("three") },
        { ifGenerationMatch: 0 }
      );
      assert.equal((await backend.read("b1", "v1/live/a.json"))?.data.toString(), "three");
      assert.deepEqual(
        (await backend.list("b1", "v1/live/", { versions: true })).map((o) => o.generation),
        [v1.generation, v3.generation]
      );
    });

    test("updateJson appends under a compare-and-swap and retries a write that lost the race", async () => {
      await updateJson(backend, "b1", "v1/index.json", (old) => ({
        entries: [...(old?.entries ?? []), "a"],
      }));
      let raced = false;
      const result = await updateJson(backend, "b1", "v1/index.json", async (old) => {
        if (!raced) {
          raced = true;
          // Another writer lands between this writer's read and its write.
          const current = await backend.read("b1", "v1/index.json");
          const other = { entries: [...JSON.parse(current.data).entries, "other"] };
          await backend.upload(
            "b1",
            "v1/index.json",
            { data: Buffer.from(JSON.stringify(other)) },
            { ifGenerationMatch: current.generation }
          );
        }
        return { entries: [...(old?.entries ?? []), "b"] };
      });
      assert.equal(result.attempts, 2);
      assert.deepEqual(JSON.parse((await backend.read("b1", "v1/index.json")).data).entries, [
        "a",
        "other",
        "b",
      ]);
    });

    test("updateJson gives up after 5 retries", async () => {
      let attempts = 0;
      await assert.rejects(
        updateJson(backend, "b1", "v1/contended.json", async () => {
          attempts++;
          const current = await backend.stat("b1", "v1/contended.json");
          await backend.upload(
            "b1",
            "v1/contended.json",
            { data: Buffer.from(`{"n":${attempts}}`) },
            { ifGenerationMatch: current ? current.generation : 0 }
          );
          return { mine: true };
        }),
        PreconditionFailed
      );
      assert.equal(attempts, 6, "the first try and 5 retries");
    });

    test("lists the objects under a prefix: the live version of each name, or every version, each with its creation time", async () => {
      const a1 = await backend.upload(
        "b1",
        "v1/list/a.json",
        { data: Buffer.from("a1") },
        { ifGenerationMatch: 0 }
      );
      const a2 = await backend.upload(
        "b1",
        "v1/list/a.json",
        { data: Buffer.from("a22") },
        { ifGenerationMatch: a1.generation }
      );
      const b = await backend.upload(
        "b1",
        "v1/list/sub/b.json",
        { data: Buffer.from("b") },
        { ifGenerationMatch: 0 }
      );
      // Names that the prefix does not cover: a longer sibling and another bucket.
      await backend.upload(
        "b1",
        "v1/listed/c.json",
        { data: Buffer.from("c") },
        { ifGenerationMatch: 0 }
      );
      await backend.upload(
        "b2",
        "v1/list/d.json",
        { data: Buffer.from("d") },
        { ifGenerationMatch: 0 }
      );
      assert.deepEqual(
        (await backend.list("b1", "v1/list/")).map((o) => [o.name, o.generation, o.size]),
        [
          ["v1/list/a.json", a2.generation, 3],
          ["v1/list/sub/b.json", b.generation, 1],
        ]
      );
      const all = await backend.list("b1", "v1/list/", { versions: true });
      assert.deepEqual(
        all.map((o) => [o.name, o.generation]),
        [
          ["v1/list/a.json", a1.generation],
          ["v1/list/a.json", a2.generation],
          ["v1/list/sub/b.json", b.generation],
        ]
      );
      for (const o of all)
        assert.ok(
          Number.isFinite(o.timeCreated) && Math.abs(o.timeCreated - now()) < 60_000,
          `${o.name}#${o.generation} was created at ${o.timeCreated}, not about ${now()}`
        );
      await backend.remove("b1", "v1/list/a.json", { generation: a1.generation });
      assert.deepEqual(
        (await backend.list("b1", "v1/list/", { versions: true })).map((o) => o.generation),
        [a2.generation, b.generation],
        "a deleted version is not listed"
      );
      assert.deepEqual(await backend.list("b1", "v1/none/"), []);
      assert.deepEqual(await backend.list("b9", "v1/"), [], "a bucket with no objects");
    });
  });
}

backendContract("file://", async () => ({
  backend: createFileBackend(tmpdir("cgb-buckets.")),
  now: Date.now,
}));

backendContract("GCS", async () => {
  const fake = fakeGcs();
  const endpoint = await fake.listen();
  return {
    backend: createGcsBackend({ endpoint, token: async () => fake.state.token }),
    cleanup: fake.close,
    now: fake.clock.now,
  };
});

describe("GCS client details", () => {
  let fake;
  let endpoint;
  before(async () => {
    fake = fakeGcs();
    endpoint = await fake.listen();
  });
  after(() => fake.close());

  test("a listing follows nextPageToken over every page, and a refused listing is an error", async () => {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    for (const n of [1, 2, 3, 4, 5])
      await backend.upload("b4", `v1/p/${n}`, { data: Buffer.from("x") }, { ifGenerationMatch: 0 });
    const seen = fake.state.requests.length;
    const got = await backend.list("b4", "v1/p/", { versions: true, pageSize: 2 });
    assert.deepEqual(
      got.map((o) => o.name),
      ["v1/p/1", "v1/p/2", "v1/p/3", "v1/p/4", "v1/p/5"]
    );
    const pages = fake.state.requests.slice(seen);
    assert.equal(pages.length, 3, `three pages: ${pages.join(" ")}`);
    assert.ok(
      pages.every((r) => r.startsWith("GET /storage/v1/b/b4/o?") && r.includes("versions=true")),
      pages.join(" ")
    );
    fake.failReads("b4", 403);
    try {
      await assert.rejects(backend.list("b4", "v1/p/"), /HTTP 403/);
    } finally {
      fake.failReads("b4", null);
    }
  });

  test("a media read with no x-goog-generation reads the object's generation first, pins the media read to it, and the next write names it", async () => {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    const first = await backend.upload(
      "b3",
      "v1/index.json",
      { data: Buffer.from('{"entries":["a"]}') },
      { ifGenerationMatch: 0 }
    );
    fake.state.noGeneration = true;
    const seen = fake.state.requests.length;
    try {
      const got = await backend.read("b3", "v1/index.json");
      assert.equal(got.generation, first.generation);
      assert.equal(got.data.toString(), '{"entries":["a"]}');
      assert.ok(
        fake.state.requests
          .slice(seen)
          .some((r) => r.includes(`generation=${first.generation}`) && r.includes("alt=media")),
        "the media read names the generation"
      );
      const written = await updateJson(backend, "b3", "v1/index.json", (old) => ({
        entries: [...old.entries, "b"],
      }));
      assert.equal(written.written, true);
      assert.equal(written.attempts, 1);
      const writes = fake.state.requests.slice(seen).filter((r) => r.startsWith("POST "));
      assert.deepEqual(
        writes.map((r) =>
          new URL(r.split(" ")[1], "http://x").searchParams.get("ifGenerationMatch")
        ),
        [String(first.generation)]
      );
    } finally {
      fake.state.noGeneration = false;
    }
  });

  test("a pinned media read returns the bytes of the generation it names when a writer lands in between", async () => {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    const first = await backend.upload(
      "b3",
      "v1/raced.json",
      { data: Buffer.from("one") },
      { ifGenerationMatch: 0 }
    );
    fake.state.noGeneration = true;
    let raced = null;
    fake.state.beforeMedia = async (_bucket, name, generation) => {
      if (name !== "v1/raced.json" || !generation || raced) return;
      // Another writer replaces the object after the metadata read and before the pinned media read.
      raced = await createGcsBackend({ endpoint, token: async () => fake.state.token }).upload(
        "b3",
        "v1/raced.json",
        { data: Buffer.from("two") },
        { ifGenerationMatch: first.generation }
      );
    };
    try {
      const got = await backend.read("b3", "v1/raced.json");
      assert.ok(raced, "CONTROL: the other writer landed between the two reads");
      assert.deepEqual(
        { data: got.data.toString(), generation: got.generation },
        { data: "one", generation: first.generation }
      );
    } finally {
      fake.state.noGeneration = false;
      fake.state.beforeMedia = null;
    }
  });

  test("refuses to send an upload whose ifGenerationMatch is not a generation", async () => {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    const seen = fake.state.requests.length;
    for (const bad of [Number.NaN, -1, 1.5, "7"])
      await assert.rejects(
        backend.upload("b3", "v1/bad.json", { data: Buffer.from("x") }, { ifGenerationMatch: bad }),
        /ifGenerationMatch/
      );
    assert.deepEqual(fake.state.requests.slice(seen), [], "no request left the client");
  });

  test("reads an object at the generation it names, not the live one", async () => {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    const first = await backend.upload(
      "b2",
      "v1/x",
      { data: Buffer.from("old") },
      { ifGenerationMatch: 0 }
    );
    await backend.upload(
      "b2",
      "v1/x",
      { data: Buffer.from("new") },
      { ifGenerationMatch: first.generation }
    );
    const dir = tmpdir();
    await backend.download("b2", "v1/x", first.generation, path.join(dir, "x"));
    assert.equal(fs.readFileSync(path.join(dir, "x"), "utf8"), "old");
    assert.ok(
      fake.state.requests.some(
        (r) => r.includes(`generation=${first.generation}`) && r.includes("alt=media")
      )
    );
  });

  test("refuses an upload whose CRC32C the server reports differently", async () => {
    const lying = http.createServer(async (req, res) => {
      for await (const _ of req);
      res
        .writeHead(200, { "content-type": "application/json" })
        .end(JSON.stringify({ generation: "5", size: "3", crc32c: "AAAAAA==" }));
    });
    await new Promise((resolve) => lying.listen(0, "127.0.0.1", resolve));
    try {
      const backend = createGcsBackend({
        endpoint: `http://127.0.0.1:${lying.address().port}`,
        token: async () => "t",
      });
      await assert.rejects(
        backend.upload("b", "v1/y", { data: Buffer.from("abc") }, { ifGenerationMatch: 0 }),
        /CRC32C/
      );
    } finally {
      await new Promise((resolve) => lying.close(resolve));
    }
  });

  test("refuses a download whose bytes differ from the CRC32C GCS names, or that names none", async () => {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    const put = await backend.upload(
      "b2",
      "v1/z",
      { data: Buffer.from("payload") },
      { ifGenerationMatch: 0 }
    );
    const dir = tmpdir();
    await backend.download("b2", "v1/z", put.generation, path.join(dir, "control"));
    assert.equal(
      fs.readFileSync(path.join(dir, "control"), "utf8"),
      "payload",
      "CONTROL: the same bytes download"
    );
    fake.state.corruptMedia = true;
    try {
      await assert.rejects(
        backend.download("b2", "v1/z", put.generation, path.join(dir, "corrupt")),
        /CRC32C/
      );
    } finally {
      fake.state.corruptMedia = false;
    }
    fake.state.noHash = true;
    try {
      await assert.rejects(
        backend.download("b2", "v1/z", put.generation, path.join(dir, "unhashed")),
        /CRC32C/
      );
    } finally {
      fake.state.noHash = false;
    }
  });

  test("names the object in its request path, encoded", async () => {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    await backend.stat("b2", "v1/github.com/o/n/repositories/1/engines/e/index.json");
    assert.ok(
      fake.state.requests.includes(
        "GET /storage/v1/b/b2/o/v1%2Fgithub.com%2Fo%2Fn%2Frepositories%2F1%2Fengines%2Fe%2Findex.json"
      )
    );
  });
});

describe("metadata server", () => {
  let server;
  let host;
  before(async () => {
    server = http.createServer((req, res) => {
      if (req.headers["metadata-flavor"] !== "Google") {
        res.writeHead(403).end();
        return;
      }
      if (req.url === "/computeMetadata/v1/instance/zone")
        res.end("projects/123/zones/us-central1-b");
      else if (req.url === "/computeMetadata/v1/instance/service-accounts/default/token")
        res.end(
          JSON.stringify({ access_token: "meta-token", expires_in: 3599, token_type: "Bearer" })
        );
      else res.writeHead(404).end();
    });
    await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
    host = `127.0.0.1:${server.address().port}`;
  });
  after(() => new Promise((resolve) => server.close(resolve)));

  test("reads the region from the zone and the token from the default service account", async () => {
    assert.equal(await metadataRegion({ GCE_METADATA_HOST: host }), "us-central1");
    assert.equal(await metadataToken({ GCE_METADATA_HOST: host }), "meta-token");
  });

  test("says null for the region when no metadata server answers", async () => {
    assert.equal(
      await metadataRegion({
        GCE_METADATA_HOST: "127.0.0.1:1",
        CODEGRAPH_BASES_METADATA_HOSTS: "127.0.0.1:1",
      }),
      null
    );
  });
});
