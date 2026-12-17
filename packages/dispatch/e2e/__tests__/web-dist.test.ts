/** `readDist` of `e2e/web-dist.ts` refuses a directory that is no web dist, by name. */

import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { readDist } from "../web-dist";

const makeDirectory = temporaryDirectories("web-dist");

test("a dist with no index.html, or one whose index.html names no entry chunk, is refused by name", () => {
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
});
