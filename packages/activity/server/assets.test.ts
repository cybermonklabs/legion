import { expect, test } from "bun:test";
import { join } from "node:path";
import { brotliCompressSync } from "node:zlib";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { serveAssets } from "./assets";

// A busy shared disk must not set the time of a row that creates files.
const directory = temporaryDirectories("activity-assets", {
  root: memoryRoot({ need: 1024 * 1024 }),
});

test("serves the app and built asset but never substitutes HTML for a missing asset", async () => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), "<!doctype html><title>Activity</title>");
  await Bun.write(join(root, "site/assets/entry-1.js"), "void 1;");
  await Bun.write(join(root, "private.txt"), "private data");
  const get = serveAssets(join(root, "site"));
  expect(await (await get("/timeline")).text()).toContain("<title>Activity</title>");
  expect(await (await get("/assets/entry-1.js")).text()).toBe("void 1;");
  expect((await get("/assets/missing.js")).status).toBe(404);
  expect((await get("/assets/%2e%2e%2f%2e%2e%2fprivate.txt")).status).toBe(404);
});

// A phone on the private network spends most of a cold load fetching the 1 MB bundle, so a client
// that accepts Brotli or gzip gets the file the build compressed, and every other client the plain
// file; caches keep the two apart by `Accept-Encoding`.
test.each([
  { accept: "gzip, deflate, br, zstd", encoding: "br" },
  { accept: "gzip;q=1, br;q=0.5", encoding: "br" },
  { accept: "gzip, deflate", encoding: "gzip" },
  { accept: "br;q=0, gzip", encoding: "gzip" },
  { accept: "identity", encoding: null },
  { accept: null, encoding: null },
])(
  "serves the $encoding file of an asset to a client that accepts $accept",
  async ({ accept, encoding }) => {
    const root = await directory();
    const plain = "void 'plain';".repeat(200);
    await Bun.write(join(root, "site/index.html"), "<!doctype html><title>Activity</title>");
    await Bun.write(join(root, "site/assets/entry-1.js"), plain);
    await Bun.write(join(root, "site/assets/entry-1.js.br"), brotliCompressSync(plain));
    await Bun.write(join(root, "site/assets/entry-1.js.gz"), Bun.gzipSync(plain));
    const get = serveAssets(join(root, "site"));
    const response = await get(
      "/assets/entry-1.js",
      new Request("http://activity.test/assets/entry-1.js", {
        headers: accept === null ? {} : { "Accept-Encoding": accept },
      })
    );
    expect(response.status).toBe(200);
    expect(response.headers.get("content-encoding")).toBe(encoding);
    expect(response.headers.get("content-type")).toMatch(/^text\/javascript/);
    expect(response.headers.get("vary")).toBe("Accept-Encoding");
    expect(response.headers.get("cache-control")).toBe("private, max-age=31536000, immutable");
    const body = Buffer.from(await response.arrayBuffer());
    const file =
      encoding === "br" ? "entry-1.js.br" : encoding === "gzip" ? "entry-1.js.gz" : "entry-1.js";
    expect(
      body.equals(Buffer.from(await Bun.file(join(root, "site/assets", file)).arrayBuffer()))
    ).toBe(true);
  }
);

test("serves the plain file of an asset that the build did not compress", async () => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), "<!doctype html><title>Activity</title>");
  await Bun.write(join(root, "site/assets/font-1.woff2"), "wOF2");
  const get = serveAssets(join(root, "site"));
  const response = await get(
    "/assets/font-1.woff2",
    new Request("http://activity.test/assets/font-1.woff2", {
      headers: { "Accept-Encoding": "gzip, br" },
    })
  );
  expect(response.headers.get("content-encoding")).toBeNull();
  expect(await response.text()).toBe("wOF2");
});
