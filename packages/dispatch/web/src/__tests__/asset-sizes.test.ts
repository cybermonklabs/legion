import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  buildRefusals,
  MAX_ASSET_BYTES,
  oversizedAssets,
  oversizedBuildFiles,
  sourceMapAssets,
} from "../asset-sizes-in-build";

const directory = temporaryDirectories("dispatch-assets-");

/** A directory holding, at each path of `files`, a file of that many bytes. */
function dirWith(files: Record<string, number>): string {
  const dir = directory();
  for (const [name, bytes] of Object.entries(files)) {
    const file = join(dir, name);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, new Uint8Array(bytes));
  }
  return dir;
}

test("a build whose every file fits the server's limit passes", () => {
  const dir = dirWith({
    "index-a.js": MAX_ASSET_BYTES,
    "lib-a.js": 1_747_955,
    "fonts/inter.woff2": 1,
  });
  expect(oversizedAssets(dir)).toEqual([]);
});

test("a file one byte over the limit, at any depth, is named with its size", () => {
  const dir = dirWith({
    "index-a.js": 10,
    "huge-a.js": MAX_ASSET_BYTES + 1,
    "nested/huge-b.wasm": 9 * 1024 * 1024,
  });
  expect(oversizedAssets(dir)).toEqual([
    { path: "huge-a.js", bytes: MAX_ASSET_BYTES + 1 },
    { path: "nested/huge-b.wasm", bytes: 9 * 1024 * 1024 },
  ]);
});

test("a build's source maps are held to the limit beside its assets, each named below the build's directory", () => {
  const dist = dirWith({
    "assets/index-a.js": 10,
    "assets/huge-a.js": 11,
    "source-maps/index-a.js.map": 10,
    "source-maps/huge-a.js.map": 11,
  });
  expect(oversizedBuildFiles(dist, 10)).toEqual([
    { path: "assets/huge-a.js", bytes: 11 },
    { path: "source-maps/huge-a.js.map", bytes: 11 },
  ]);
});

test("a build with no source-maps directory is refused, naming the directory", () => {
  const dist = dirWith({ "assets/index-a.js": 10 });
  expect(() => oversizedBuildFiles(dist)).toThrow(
    `No built files found at ${join(dist, "source-maps")}.`
  );
});

test("a map at the top of assets/ and one nested are both named, in path order", () => {
  const dir = dirWith({
    "index-a.js": 10,
    "index-a.js.map": 10,
    "nested/chunk-b.js.map": 10,
    "styles-a.css": 10,
  });
  expect(sourceMapAssets(dir)).toEqual(["index-a.js.map", "nested/chunk-b.js.map"]);
});

test("an assets directory holding no .map file names none", () => {
  const dir = dirWith({
    "index-a.js": 10,
    "index-a.js.br": 5,
    "styles-a.css": 10,
  });
  expect(sourceMapAssets(dir)).toEqual([]);
});

test("a build with a .map file in assets/ is refused beside any oversized file", () => {
  const dist = dirWith({
    "assets/index-a.js": 10,
    "assets/huge-a.js": 11,
    "assets/leaked-a.js.map": 10,
    "assets/nested/leaked-b.js.map": 10,
    "source-maps/index-a.js.map": 10,
  });
  expect(buildRefusals(dist, 10)).toEqual([
    "web/dist/assets/huge-a.js is 11 bytes, over the 10-byte limit: the server refuses to boot on this build.",
    "web/dist/assets/leaked-a.js.map is a source map; the server publishes every file of dist/assets and serves it publicly, so maps must be in web/dist/source-maps.",
    "web/dist/assets/nested/leaked-b.js.map is a source map; the server publishes every file of dist/assets and serves it publicly, so maps must be in web/dist/source-maps.",
  ]);
});

test("a build whose maps are only in source-maps/ and whose files fit the limit has no refusals", () => {
  const dist = dirWith({
    "assets/index-a.js": 10,
    "assets/index-a.js.br": 5,
    "assets/styles-a.css": 10,
    "source-maps/index-a.js.map": 10,
  });
  expect(buildRefusals(dist, 10)).toEqual([]);
});
