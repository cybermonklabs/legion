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

// A page's first read waits until the bundle has loaded and run, which on a phone takes more than a
// second. The page's HTML answer names that read in a preload header, so the browser sends it at
// once. An address the server cannot read as the page will reads it gets no header, as a preload
// the page does not use costs the server a second read.
test.each([
  {
    address: "/experiment?experiment=linux-exp-vlx-x86-02&hours=168",
    link: "</api/experiment?hours=168&experiment=linux-exp-vlx-x86-02>; rel=preload; as=fetch; crossorigin",
  },
  {
    address: "/experiment?hours=24",
    link: "</api/experiment/list?hours=24&scope=all>; rel=preload; as=fetch; crossorigin",
  },
  {
    address: "/timeline?experiment=linux-exp-vlx-x86-02&hours=24",
    link: "</api/timeline?hours=24&experiment=linux-exp-vlx-x86-02>; rel=preload; as=fetch; crossorigin",
  },
  {
    address: "/timeline?root=DEMO-3&from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z",
    link: "</api/timeline?from=2025-01-01T00%3A00%3A00.000Z&to=2025-01-02T00%3A00%3A00.000Z&root=DEMO-3>; rel=preload; as=fetch; crossorigin",
  },
  { address: "/", link: "</api/overview?hours=24&scope=all>; rel=preload; as=fetch; crossorigin" },
  // The Experiment page rounds a window of UTC bounds to whole hours before it reads.
  {
    address: "/experiment?experiment=a&from=2025-01-01T00:30:00Z&to=2025-01-02T00:00:00Z",
    link: null,
  },
  // A page parameter changes the read; only the page knows how.
  { address: "/?scope=all&since=2026-12-23T09:00:00.000Z", link: null },
  { address: "/pulls?scope=all", link: null },
  { address: "/timeline?hours=12", link: null },
  { address: "/timeline?hours=24&hours=168", link: null },
])("the page at $address preloads $link", async ({ address, link }) => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), "<!doctype html><title>Activity</title>");
  const get = serveAssets(join(root, "site"));
  const url = new URL(address, "http://activity.test");
  const response = await get(url.pathname, new Request(url));
  expect(response.status).toBe(200);
  expect(response.headers.get("link")).toBe(link);
});

test("an asset answer names no preload", async () => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), "<!doctype html><title>Activity</title>");
  await Bun.write(join(root, "site/assets/entry-1.js"), "void 1;");
  const get = serveAssets(join(root, "site"));
  const response = await get(
    "/assets/entry-1.js",
    new Request("http://activity.test/assets/entry-1.js?experiment=a&hours=24")
  );
  expect(response.headers.get("link")).toBeNull();
});
