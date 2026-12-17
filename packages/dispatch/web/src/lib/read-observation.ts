/** What the page's transports received: each answer's decoded body and each live-socket frame,
 *  with when it ended (`performance.now()`). It imports nothing, so the transports that write
 *  it and the first-load record that reads it (`lib/first-load.ts`) meet only here. */

export interface ObservedRead {
  readonly path: string;
  readonly bytes: number;
  readonly at: number;
}

interface LiveFrame {
  readonly bytes: number;
  readonly at: number;
}

/** A first load ends at 15 s; what ended earlier than this before the newest entry is read by
 *  no record still open. */
const KEPT_MS = 60_000;

let nextRead = 0;
const inFlight = new Map<number, string>();
const reads: ObservedRead[] = [];
const frames: LiveFrame[] = [];

function forgetOld<T extends { readonly at: number }>(entries: T[], now: number): void {
  let old = 0;
  while (old < entries.length && (entries[old] as T).at < now - KEPT_MS) old += 1;
  if (old > 0) entries.splice(0, old);
}

/** A read of `path` has gone out; `endRead` takes the id this answers. */
export function beginRead(path: string): number {
  nextRead += 1;
  inFlight.set(nextRead, path);
  return nextRead;
}

/** The read `id` has ended with `decodedBytes` of body received: a failed read ends too, with
 *  what arrived of its body. A read ends once. */
export function endRead(id: number, decodedBytes: number): void {
  const path = inFlight.get(id);
  if (path === undefined) return;
  inFlight.delete(id);
  const at = performance.now();
  forgetOld(reads, at);
  reads.push({ at, bytes: decodedBytes, path });
}

/** One frame of the live socket arrived, `bytes` long. */
export function noteLiveFrame(bytes: number): void {
  const at = performance.now();
  forgetOld(frames, at);
  frames.push({ at, bytes });
}

export function readsInFlight(): number {
  return inFlight.size;
}

/** Every read that ended at or after `mark`, in the order they ended, and the bytes of the live
 *  frames that arrived then. */
export function observedSince(mark: number): {
  reads: readonly ObservedRead[];
  liveBytes: number;
} {
  let liveBytes = 0;
  for (const frame of frames) if (frame.at >= mark) liveBytes += frame.bytes;
  return { liveBytes, reads: reads.filter((read) => read.at >= mark) };
}

/** The UTF-8 length of a text frame, counted without encoding it. */
export function utf8Length(text: string): number {
  let bytes = 0;
  for (let index = 0; index < text.length; index += 1) {
    const code = text.charCodeAt(index);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && index + 1 < text.length) {
      const next = text.charCodeAt(index + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4;
        index += 1;
      } else bytes += 3;
    } else bytes += 3;
  }
  return bytes;
}
