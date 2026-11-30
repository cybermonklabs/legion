import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  brotliCompressSync,
  brotliDecompressSync,
  constants,
  gunzipSync,
  gzipSync,
} from "node:zlib";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { precompressAssets } from "./precompressed-assets";

const assetsDirectory = temporaryDirectories("dispatch-precompressed-");

/** `bytes` bytes of `line` repeated, as a build's text is. */
function text(line: string, bytes: number): Buffer {
  return Buffer.from(line.repeat(Math.ceil(bytes / line.length)).slice(0, bytes));
}

/** `bytes` bytes of words in a fixed pseudo-random order, as varied as a build's code, so that
 *  brotli at quality 10 and at 11, or gzip at level 8 and at 9, write different bytes for it. */
function varied(bytes: number, seed: number): Buffer {
  const words = ["const", "let", "return", "function", "export", "import", "await", "=>", "{", "}"];
  let state = seed;
  let out = "";
  while (out.length < bytes) {
    state = (state * 1103515245 + 12345) % 2147483648;
    out += `${words[state % words.length]}${state % 7 === 0 ? String(state % 1000) : ""} `;
  }
  return Buffer.from(out.slice(0, bytes));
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

test("a JavaScript, CSS or SVG file of 1 KiB or more, at any depth, gets a brotli and a gzip copy of its bytes beside it, and no other file does", async () => {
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

  expect(await precompressAssets(dir)).toBe(3);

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

test("a file of exactly 1,024 bytes is compressed and one of 1,023 is not", async () => {
  const dir = assetsWith({
    "edge-a.js": text("console.log(3);\n", 1024),
    "under-a.js": text("console.log(4);\n", 1023),
  });

  expect(await precompressAssets(dir)).toBe(1);

  expect(existsSync(join(dir, "edge-a.js.br"))).toBe(true);
  expect(existsSync(join(dir, "edge-a.js.gz"))).toBe(true);
  expect(existsSync(join(dir, "under-a.js.br"))).toBe(false);
  expect(existsSync(join(dir, "under-a.js.gz"))).toBe(false);
});

// Each copy's bytes are what brotli at its best quality in text mode and gzip at level 9 write for
// the file, so a server serves the same bytes however the build reaches them.
test("each copy holds the bytes brotli at quality 11 and gzip at level 9 write for its file", async () => {
  const files = {
    "index-b.js": varied(64 * 1024, 1),
    "nested/style-b.css": varied(8 * 1024, 2),
    "icon-b.svg": varied(4 * 1024, 3),
  };
  const dir = assetsWith(files);

  expect(await precompressAssets(dir)).toBe(3);

  for (const [name, bytes] of Object.entries(files)) {
    const file = join(dir, name);
    const brotli = brotliCompressSync(bytes, {
      params: {
        [constants.BROTLI_PARAM_QUALITY]: constants.BROTLI_MAX_QUALITY,
        [constants.BROTLI_PARAM_MODE]: constants.BROTLI_MODE_TEXT,
        [constants.BROTLI_PARAM_SIZE_HINT]: bytes.length,
      },
    });
    expect(readFileSync(`${file}.br`).equals(brotli), `${name}.br`).toBe(true);
    expect(readFileSync(`${file}.gz`).equals(gzipSync(bytes, { level: 9 })), `${name}.gz`).toBe(
      true
    );
  }
});
