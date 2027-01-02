// Size, SHA-256 and CRC32C of a file or buffer, read in chunks so a base of tens of GiB never sits in memory.
import crypto from "node:crypto";
import fs from "node:fs";
import { crc32c, crc32cBase64 } from "./crc32c.mjs";

const CHUNK = 8 * 1024 * 1024;

export function digestBytes(data) {
  return {
    size: data.length,
    sha256: crypto.createHash("sha256").update(data).digest("hex"),
    crc32c: crc32cBase64(crc32c(data)),
  };
}

export function digestFile(file) {
  const fd = fs.openSync(file, "r");
  const hash = crypto.createHash("sha256");
  const buffer = Buffer.allocUnsafe(CHUNK);
  let crc = 0;
  let size = 0;
  try {
    for (;;) {
      const n = fs.readSync(fd, buffer, 0, CHUNK, null);
      if (n === 0) break;
      const chunk = buffer.subarray(0, n);
      hash.update(chunk);
      crc = crc32c(chunk, crc);
      size += n;
    }
  } finally {
    fs.closeSync(fd);
  }
  return { size, sha256: hash.digest("hex"), crc32c: crc32cBase64(crc) };
}

// The size and SHA-256 of the file at file, read once in chunks; with copy, each chunk also goes to the new file at
// copy.
function readDigest(file, copy = null) {
  const fd = fs.openSync(file, "r");
  let out = null;
  const hash = crypto.createHash("sha256");
  const buffer = Buffer.allocUnsafe(CHUNK);
  let size = 0;
  try {
    if (copy !== null) out = fs.openSync(copy, "w", 0o600);
    for (;;) {
      const n = fs.readSync(fd, buffer, 0, CHUNK, null);
      if (n === 0) break;
      hash.update(buffer.subarray(0, n));
      let at = 0;
      while (out !== null && at < n) at += fs.writeSync(out, buffer, at, n - at);
      size += n;
    }
  } finally {
    fs.closeSync(fd);
    if (out !== null) fs.closeSync(out);
  }
  return { size, sha256: hash.digest("hex") };
}

// Copies source to dest and returns the size and SHA-256 of the bytes that dest holds, reading them once: a reflink
// where the file system makes one (the copy shares source's blocks, and the digest reads them), else a copy that hashes
// each chunk as it writes it.
export function copyDigest(source, dest) {
  let cloned = true;
  try {
    fs.copyFileSync(source, dest, fs.constants.COPYFILE_FICLONE_FORCE);
  } catch {
    cloned = false;
  }
  return cloned ? readDigest(dest) : readDigest(source, dest);
}
