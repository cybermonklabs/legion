import { readdir, readFile, stat, writeFile } from "node:fs/promises";
import { extname, join } from "node:path";
import { promisify } from "node:util";
import { brotliCompress, constants, gzip } from "node:zlib";

const brotliCompressAsync = promisify(brotliCompress);
const gzipAsync = promisify(gzip);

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
 * resolves to how many files it compressed. Dispatch's server sends the copy a browser takes in
 * place of the file (`serveAsset` in `packages/envoy/internal/dispatch/routes/router.go`), and
 * every server process publishes the copies with the rest of the build, so a tab of this build
 * served by a process of another build gets them too. The build compresses once at the slowest
 * settings, so no request pays for compressing; the files are compressed at once, on zlib's worker
 * threads, which write the same bytes the synchronous calls write.
 */
export async function precompressAssets(dir: string): Promise<number> {
  const names = await readdir(dir, { recursive: true, encoding: "utf8" });
  const compressed = await Promise.all(
    names.map(async (name) => {
      const file = join(dir, name);
      if (!COMPRESSIBLE_EXTENSIONS[extname(file)]) return false;
      const info = await stat(file);
      if (!info.isFile() || info.size < MIN_COMPRESSED_BYTES) return false;
      const bytes = await readFile(file);
      const [brotli, gzipped] = await Promise.all([
        brotliCompressAsync(bytes, {
          params: {
            [constants.BROTLI_PARAM_QUALITY]: constants.BROTLI_MAX_QUALITY,
            [constants.BROTLI_PARAM_MODE]: constants.BROTLI_MODE_TEXT,
            [constants.BROTLI_PARAM_SIZE_HINT]: bytes.length,
          },
        }),
        gzipAsync(bytes, { level: 9 }),
      ]);
      await Promise.all([writeFile(`${file}.br`, brotli), writeFile(`${file}.gz`, gzipped)]);
      return true;
    })
  );
  return compressed.filter(Boolean).length;
}
