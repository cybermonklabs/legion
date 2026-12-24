import { readdir, readFile, stat, writeFile } from "node:fs/promises";
import { extname, join } from "node:path";
import { promisify } from "node:util";
import { brotliCompress, constants, gzip } from "node:zlib";

const brotliCompressAsync = promisify(brotliCompress);
const gzipAsync = promisify(gzip);

const COMPRESSIBLE_EXTENSIONS: Record<string, true> = { ".js": true, ".css": true, ".svg": true };

const MIN_COMPRESSED_BYTES = 1024;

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
