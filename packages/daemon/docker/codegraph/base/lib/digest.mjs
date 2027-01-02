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
