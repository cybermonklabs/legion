import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { open, realpath, stat } from "node:fs/promises";
import { hostname } from "node:os";
import { extname, isAbsolute, relative, sep } from "node:path";

// The import receipt of a file's last line. The length excludes the line's newline.
export interface FileTail {
  path: string;
  offset: number;
  length: number;
  sha256: string;
}

interface LocalCheck {
  roots: readonly string[];
  host: string;
  signal: AbortSignal;
}

// An append-only transcript that still ends with the imported last line has no lines the store lacks.
// Returns when the file was found in that state, or null.
export async function verifyLocalFile(
  { path, offset, length, sha256 }: FileTail,
  { roots, host, signal }: LocalCheck
): Promise<number | null> {
  const end = offset + length + 1;
  if (
    host !== hostname() ||
    !isAbsolute(path) ||
    extname(path) !== ".jsonl" ||
    !Number.isSafeInteger(end) ||
    offset < 0 ||
    length <= 0 ||
    !/^[a-f0-9]{64}$/.test(sha256)
  )
    return null;
  try {
    signal.throwIfAborted();
    const canonical = await realpath(path);
    if (
      canonical !== path ||
      !roots.some((root) => {
        const name = relative(root, canonical);
        return name !== "" && name !== ".." && !name.startsWith(`..${sep}`) && !isAbsolute(name);
      })
    )
      return null;
    await using file = await open(
      canonical,
      constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK
    );
    if (process.platform === "linux" && (await realpath(`/proc/self/fd/${file.fd}`)) !== canonical)
      return null;
    const before = await file.stat({ bigint: true });
    if (!before.isFile() || before.size !== BigInt(end)) return null;
    const sampleAt = Date.now();
    const line = Buffer.alloc(length + 1);
    const { bytesRead } = await file.read(line, 0, line.length, offset);
    signal.throwIfAborted();
    if (
      bytesRead !== line.length ||
      line[length] !== 0x0a ||
      createHash("sha256").update(line.subarray(0, length)).digest("hex") !== sha256
    )
      return null;
    const after = await stat(canonical, { bigint: true });
    return after.dev === before.dev &&
      after.ino === before.ino &&
      after.size === before.size &&
      after.mtimeNs === before.mtimeNs &&
      after.ctimeNs === before.ctimeNs
      ? sampleAt
      : null;
  } catch {
    signal.throwIfAborted();
    return null;
  }
}
