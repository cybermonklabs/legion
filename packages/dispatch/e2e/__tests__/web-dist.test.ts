/** `readDist` of `e2e/web-dist.ts` reads a web dist's entry chunk and its hash, and refuses a
 *  directory that is no web dist, by name. */

import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { readDist } from "../web-dist";

const makeDirectory = temporaryDirectories("web-dist");

/** An `index.html` whose module script names `/assets/index-abc.js`, as a Vite build writes it. */
const pageNamingIndexAbc =
  '<!doctype html><html><head><script type="module" crossorigin src="/assets/index-abc.js"></script></head><body><div id="root"></div></body></html>\n';

test("a dist whose index.html names an entry chunk gives that entry and its sha256", () => {
  const dist = makeDirectory();
  mkdirSync(join(dist, "assets"));
  writeFileSync(join(dist, "assets", "index-abc.js"), "console.log('entry');\n");
  writeFileSync(join(dist, "assets", "other-def.js"), "console.log('other');\n");
  writeFileSync(join(dist, "index.html"), pageNamingIndexAbc);
  const read = readDist(dist);
  expect(read.entry).toBe("/assets/index-abc.js");
  expect(read.entrySha256).toBe(
    createHash("sha256").update("console.log('entry');\n").digest("hex")
  );
});

test("a dist with no index.html, one whose index.html names no entry chunk, or one without that chunk, is refused by name", () => {
  const noPage = makeDirectory();
  mkdirSync(join(noPage, "assets"));
  writeFileSync(join(noPage, "assets", "index-abc.js"), "index");
  expect(() => readDist(noPage)).toThrow(`${noPage} holds no index.html`);

  const noEntry = makeDirectory();
  mkdirSync(join(noEntry, "assets"));
  writeFileSync(join(noEntry, "assets", "index-abc.js"), "index");
  writeFileSync(
    join(noEntry, "index.html"),
    '<!doctype html><html><head><link rel="stylesheet" crossorigin href="/assets/index-abc.css"></head><body><div id="root"></div></body></html>\n'
  );
  expect(() => readDist(noEntry)).toThrow(`${join(noEntry, "index.html")} names no entry chunk`);

  const noChunk = makeDirectory();
  mkdirSync(join(noChunk, "assets"));
  writeFileSync(join(noChunk, "index.html"), pageNamingIndexAbc);
  expect(() => readDist(noChunk)).toThrow(`${noChunk} holds no /assets/index-abc.js`);
});
