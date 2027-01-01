import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { brotliCompressSync } from "node:zlib";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { serveAssets } from "./assets";
import { preloadScript } from "./preload";

// A busy shared disk must not set the time of a row that creates files. Each row gets its own
// folder in one folder of the file, which is removed once after the last row: a removal starts a
// process, and one for each row took most of this file's time on a loaded machine.
const rows = temporaryDirectory("activity-assets", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const directory = () => mkdtempSync(join(rows, "row-"));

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
    const directives =
      response.headers
        .get("cache-control")
        ?.split(",")
        .map((value) => value.trim()) ?? [];
    expect(directives).toContain("immutable");
    const maxAge = directives.find((value) => /^max-age=\d+$/.test(value));
    expect(Number(maxAge?.slice("max-age=".length))).toBeGreaterThanOrEqual(31_536_000);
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

// Which read each address starts, and that the page takes it, is web/src/preload.test.tsx's part.
// Here: where the script goes, and that an address with no read gets the file as built.
const page = `<!doctype html><html lang="en"><head><meta charset="UTF-8" /><link rel="stylesheet" href="/assets/index-1.css"></head><body><div id="root"></div></body></html>`;

// Fails if the script lands after the stylesheet (it would wait for it), twice, or with a type
// other than HTML.
test("an address with a first read gets one script first in the head, before the stylesheet", async () => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), page);
  const get = serveAssets(join(root, "site"));
  const url = new URL("/timeline?experiment=demo-experiment&hours=24", "http://activity.test");
  const response = await get(url.pathname, new Request(url));
  expect(response.status).toBe(200);
  expect(response.headers.get("content-type")).toMatch(/^text\/html/);
  expect(
    response.headers
      .get("cache-control")
      ?.split(",")
      .map((value) => value.trim())
  ).toContain("no-cache");
  const html = await response.text();
  expect(html.split("<script>").length - 1).toBe(1);
  expect(html.indexOf("<head>")).toBeLessThan(html.indexOf("<script>"));
  expect(html.indexOf("</script>")).toBeLessThan(html.indexOf("<meta"));
  expect(html.replace(/<script>.*?<\/script>/, "")).toBe(page);
});

// Fails if a page with no first read, an address the selection rules refuse, or a request with no
// URL gets a script.
test.each([
  "/pulls?scope=all",
  "/timeline?since=2026-12-23T09:00:00.000Z",
  "/timeline?hours=12",
  "/timeline?hours=24&hours=168",
])("the page at %s gets the file as built", async (address) => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), page);
  const get = serveAssets(join(root, "site"));
  const url = new URL(address, "http://activity.test");
  expect(await (await get(url.pathname, new Request(url))).text()).toBe(page);
});

test("the Timeline path without a request gets the file as built", async () => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), page);
  const get = serveAssets(join(root, "site"));
  expect(await (await get("/timeline")).text()).toBe(page);
});

test.each([
  ["entry-a1.js", "export const text = 'π';\n"],
  ["entry-b2.css", "main { color: rebeccapurple; }\n"],
])("serves the built bytes of %s", async (file, content) => {
  const root = await directory();
  const site = join(root, "site");
  await Bun.write(join(site, "index.html"), page);
  const path = `/assets/${file}`;
  const built = Bun.file(join(site, path));
  await Bun.write(built, content);
  const url = new URL(path, "http://activity.test");
  const response = await serveAssets(site)(url.pathname, new Request(url));
  expect(response.status).toBe(200);
  expect(await response.bytes()).toEqual(await built.bytes());
});

// Fails if an address could end the script element and inject markup.
test("the script writes every '<' of an address as \\u003c", () => {
  const script = preloadScript(["/api/x?a=</script><b>"]);
  expect(script.slice("<script>".length, -"</script>".length)).not.toContain("<");
  expect(script).toContain("\\u003c/script>");
});
