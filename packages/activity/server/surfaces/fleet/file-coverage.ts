import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { open, readdir, readFile, readlink, realpath, stat } from "node:fs/promises";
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
  // Device and inode of each transcript a process on this host holds open to append.
  writers: ReadonlySet<string>;
  signal: AbortSignal;
}

const fileKey = ({ dev, ino }: { dev: bigint; ino: bigint }) => `${dev}:${ino}`;

// A session on file storage holds its transcript open to append for its whole life. A session on
// another storage writes no local transcript, so its file stops growing while the session works.
// Only processes whose descriptors this user can read are seen; a file no visible writer holds is not evidence.
export async function readTranscriptWriters(signal: AbortSignal, pids?: readonly string[]) {
  const writers = new Set<string>();
  if (process.platform !== "linux") return writers;
  const ids = pids ?? (await readdir("/proc").catch(() => [])).filter((name) => /^\d+$/.test(name));
  for (const pid of ids) {
    signal.throwIfAborted();
    const descriptors = await readdir(`/proc/${pid}/fd`).catch(() => []);
    for (const fd of descriptors) {
      const target = await readlink(`/proc/${pid}/fd/${fd}`).catch(() => "");
      if (extname(target) !== ".jsonl") continue;
      const info = await readFile(`/proc/${pid}/fdinfo/${fd}`, "utf8").catch(() => "");
      const flags = Number.parseInt(/^flags:\s*([0-7]+)$/m.exec(info)?.[1] ?? "0", 8);
      const writable = flags & (constants.O_WRONLY | constants.O_RDWR);
      if (!writable || !(flags & constants.O_APPEND)) continue;
      const file = await stat(`/proc/${pid}/fd/${fd}`, { bigint: true }).catch(() => null);
      if (file?.isFile()) writers.add(fileKey(file));
    }
  }
  return writers;
}

// An append-only transcript that its writer still holds, and that still ends with the imported last
// line, has no lines the store lacks. Returns when the file was found in that state, or null.
export async function verifyLocalFile(
  { path, offset, length, sha256 }: FileTail,
  { roots, host, writers, signal }: LocalCheck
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
    if (!before.isFile() || before.size !== BigInt(end) || !writers.has(fileKey(before)))
      return null;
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
