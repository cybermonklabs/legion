import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { open, realpath, stat } from "node:fs/promises";
import { hostname } from "node:os";
import { extname, isAbsolute, relative, sep } from "node:path";

export interface FileReceipt {
  path: string;
  bytes: number;
  digest: string;
}

interface LocalCheck {
  roots: readonly string[];
  host: string;
  signal: AbortSignal;
}

export async function verifyLocalFile(
  { path, bytes, digest }: FileReceipt,
  { roots, host, signal }: LocalCheck
): Promise<number | null> {
  if (host !== hostname() || !isAbsolute(path) || extname(path) !== ".jsonl" ||
      !Number.isSafeInteger(bytes) || bytes <= 0 || !/^[a-f0-9]{64}$/.test(digest)) return null;
  try {
    signal.throwIfAborted();
    const canonical = await realpath(path);
    if (canonical !== path || !roots.some((root) => {
      const name = relative(root, canonical);
      return name !== "" && name !== ".." && !name.startsWith(`..${sep}`) && !isAbsolute(name);
    })) return null;
    await using file = await open(canonical, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    if (process.platform === "linux" && (await realpath(`/proc/self/fd/${file.fd}`)) !== canonical)
      return null;
    const before = await file.stat({ bigint: true });
    if (!before.isFile() || before.size !== BigInt(bytes)) return null;
    const hasher = createHash("sha256");
    let read = 0;
    const sampleAt = Date.now();
    // A growing file must not turn a bounded check into a read of a moving tail.
    for await (const chunk of file.createReadStream({ end: bytes - 1, autoClose: false, signal })) {
      read += chunk.byteLength;
      hasher.update(chunk);
    }
    if (read !== bytes || hasher.digest("hex") !== digest) return null;
    const after = await stat(canonical, { bigint: true });
    return after.dev === before.dev && after.ino === before.ino && after.size === before.size &&
      after.mtimeNs === before.mtimeNs && after.ctimeNs === before.ctimeNs ? sampleAt : null;
  } catch {
    signal.throwIfAborted();
    return null;
  }
}
