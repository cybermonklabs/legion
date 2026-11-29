import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { extname, join } from "node:path";
import { brotliCompressSync, constants, gzipSync } from "node:zlib";

/**
 * The files Dispatch sends compressed: JavaScript, CSS and SVG, text a browser reads whole. The
 * server's list is `compressibleAsset` in `packages/envoy/internal/dispatch/routes/router.go`.
 */
const COMPRESSIBLE_EXTENSIONS: Record<string, true> = { ".js": true, ".css": true, ".svg": true };

/** A smaller file already travels in the one segment it would travel in compressed. */
const MIN_COMPRESSED_BYTES = 1024;

/**
 * Writes `<file>.br` (brotli at its best quality, as text) and `<file>.gz` (gzip at level 9)
 * beside each JavaScript, CSS or SVG file under `dir`, at any depth, of at least 1,024 bytes, and
 * returns how many files it compressed. Dispatch's server sends the copy a browser takes in place
 * of the file (`serveAsset` in `packages/envoy/internal/dispatch/routes/router.go`), and every
 * server process publishes the copies with the rest of the build, so a tab of this build served by
 * a process of another build gets them too. The build compresses once at the slowest settings, so
 * no request pays for compressing.
 */
export function precompressAssets(dir: string): number {
  let compressed = 0;
  for (const name of readdirSync(dir, { recursive: true, encoding: "utf8" })) {
    const file = join(dir, name);
    if (!COMPRESSIBLE_EXTENSIONS[extname(file)]) continue;
    const stat = statSync(file);
    if (!stat.isFile() || stat.size < MIN_COMPRESSED_BYTES) continue;
    const bytes = readFileSync(file);
    writeFileSync(
      `${file}.br`,
      brotliCompressSync(bytes, {
        params: {
          [constants.BROTLI_PARAM_QUALITY]: constants.BROTLI_MAX_QUALITY,
          [constants.BROTLI_PARAM_MODE]: constants.BROTLI_MODE_TEXT,
          [constants.BROTLI_PARAM_SIZE_HINT]: bytes.length,
        },
      })
    );
    writeFileSync(`${file}.gz`, gzipSync(bytes, { level: 9 }));
    compressed += 1;
  }
  return compressed;
}
