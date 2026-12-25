import { open } from "node:fs/promises";

export type Warmth = { state: "warming"; progress: number } | { state: "ready" };

const chunkBytes = 8 * 1024 * 1024;

/** Reads the file once, in order, so the random reads that follow hit the page cache. A read
 * model on a network disk serves random 4 KiB reads too slowly for any request deadline. An abort
 * of `signal` ends the read before its next chunk, with the abort reason. */
export async function warmFile(
  path: string,
  onProgress: (progress: number) => void,
  signal: AbortSignal
): Promise<void> {
  const file = await open(path, "r");
  try {
    const { size } = await file.stat();
    const buffer = Buffer.allocUnsafe(chunkBytes);
    let position = 0;
    onProgress(size === 0 ? 1 : 0);
    while (position < size) {
      signal.throwIfAborted();
      const { bytesRead } = await file.read(buffer, 0, chunkBytes, position);
      if (bytesRead === 0) break;
      position += bytesRead;
      onProgress(position / size);
    }
  } finally {
    await file.close();
  }
}
