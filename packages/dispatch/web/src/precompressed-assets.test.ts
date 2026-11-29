import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { brotliDecompressSync, gunzipSync } from "node:zlib";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { precompressAssets } from "./precompressed-assets";

const assetsDirectory = temporaryDirectories("dispatch-precompressed-");

/** `bytes` bytes of `line` repeated, as a build's text is. */
function text(line: string, bytes: number): Buffer {
  return Buffer.from(line.repeat(Math.ceil(bytes / line.length)).slice(0, bytes));
}

/** A new assets directory holding `files`, by slash-separated path below it. */
function assetsWith(files: Record<string, Buffer>): string {
  const dir = assetsDirectory();
  for (const [name, bytes] of Object.entries(files)) {
    const file = join(dir, name);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, bytes);
  }
  return dir;
}

test("a JavaScript, CSS or SVG file of 1 KiB or more, at any depth, gets a brotli and a gzip copy of its bytes beside it, and no other file does", () => {
  const compressed = {
    "index-a.js": text("console.log(1);\n", 2048),
    "nested/index-a.css": text("body{margin:0}\n", 2048),
    "logo-a.svg": text('<path d="M0 0h1v1z"/>\n', 2048),
  };
  const left = {
    "agent-a.png": text("png ", 2048),
    "small-a.js": text("console.log(2);\n", 500),
  };
  const dir = assetsWith({ ...compressed, ...left });

  expect(precompressAssets(dir)).toBe(3);

  for (const [name, bytes] of Object.entries(compressed)) {
    const file = join(dir, name);
    expect(brotliDecompressSync(readFileSync(`${file}.br`)).equals(bytes)).toBe(true);
    expect(gunzipSync(readFileSync(`${file}.gz`)).equals(bytes)).toBe(true);
    expect(readFileSync(file).equals(bytes)).toBe(true);
  }
  for (const name of Object.keys(left)) {
    const file = join(dir, name);
    expect([existsSync(`${file}.br`), existsSync(`${file}.gz`)]).toEqual([false, false]);
  }
});

test("a file of exactly 1,024 bytes is compressed and one of 1,023 is not", () => {
  const dir = assetsWith({
    "edge-a.js": text("console.log(3);\n", 1024),
    "under-a.js": text("console.log(4);\n", 1023),
  });

  expect(precompressAssets(dir)).toBe(1);

  expect(existsSync(join(dir, "edge-a.js.br"))).toBe(true);
  expect(existsSync(join(dir, "edge-a.js.gz"))).toBe(true);
  expect(existsSync(join(dir, "under-a.js.br"))).toBe(false);
  expect(existsSync(join(dir, "under-a.js.gz"))).toBe(false);
});
