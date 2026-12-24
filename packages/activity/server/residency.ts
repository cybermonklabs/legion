import { dlopen, FFIType, ptr } from "bun:ffi";
import { closeSync, fstatSync, openSync } from "node:fs";

// mincore(2) reports which pages of a mapping are in the page cache. The mapping reads nothing.
const symbols = {
  mmap: {
    args: [FFIType.ptr, FFIType.u64, FFIType.i32, FFIType.i32, FFIType.i32, FFIType.i64],
    returns: FFIType.ptr,
  },
  munmap: { args: [FFIType.ptr, FFIType.u64], returns: FFIType.i32 },
  mincore: { args: [FFIType.ptr, FFIType.u64, FFIType.ptr], returns: FFIType.i32 },
  posix_fadvise: {
    args: [FFIType.i32, FFIType.i64, FFIType.i64, FFIType.i32],
    returns: FFIType.i32,
  },
} as const;
const PROT_READ = 1;
const MAP_SHARED = 1;
const POSIX_FADV_DONTNEED = 4;
const pageBytes = 4096;

let libc: ReturnType<typeof dlopen<typeof symbols>> | null | undefined;
function load() {
  if (libc === undefined) {
    try {
      libc = process.platform === "linux" ? dlopen("libc.so.6", symbols) : null;
    } catch {
      libc = null;
    }
  }
  return libc;
}

/**
 * The share of `path`'s pages that are in the page cache, from 0 to 1, or null where the system
 * cannot say (not Linux, or no libc).
 */
export function fileResidency(path: string): number | null {
  const c = load();
  if (!c) return null;
  const fd = openSync(path, "r");
  try {
    const size = fstatSync(fd).size;
    if (size === 0) return 1;
    const address = c.symbols.mmap(null, size, PROT_READ, MAP_SHARED, fd, 0);
    if (address === null || Number(address) === -1) return null;
    try {
      const pages = Math.ceil(size / pageBytes);
      const vector = new Uint8Array(pages);
      if (c.symbols.mincore(address, size, ptr(vector)) !== 0) return null;
      let resident = 0;
      // An indexed loop: about 3 ms for the 610,000 pages of a 2.5 GB file.
      for (let i = 0; i < vector.length; i++) resident += (vector[i] as number) & 1;
      return resident / pages;
    } finally {
      c.symbols.munmap(address, size);
    }
  } finally {
    closeSync(fd);
  }
}

/** Drops `path`'s clean pages from the page cache, as memory pressure does. For tests and probes. */
export function evictFile(path: string): void {
  const c = load();
  if (!c) throw new Error("This system cannot evict a file from the page cache.");
  const fd = openSync(path, "r");
  try {
    if (c.symbols.posix_fadvise(fd, 0, 0, POSIX_FADV_DONTNEED) !== 0)
      throw new Error("posix_fadvise failed.");
  } finally {
    closeSync(fd);
  }
}
