import { isUtf8 } from "node:buffer";
import { closeSync, openSync, readSync } from "node:fs";
import {
  JSON_REQUEST_MAX_BYTES,
  UPLOAD_MAX_BYTES,
  UPLOAD_REQUEST_MAX_BYTES,
} from "@legion/contracts";

const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
const encoder = new TextEncoder();

function byteText(byte: number): string {
  return `0x${byte.toString(16).toUpperCase().padStart(2, "0")}`;
}

export class NotUtf8Error extends Error {
  override readonly name = "NotUtf8Error";

  constructor(readonly bytes: Uint8Array) {
    super("the bytes are not UTF-8");
  }
}

function firstNotUtf8(bytes: Uint8Array): number {
  for (let at = 0; at < bytes.length; ) {
    const lead = bytes[at] as number;
    if (lead < 0x80) {
      at += 1;
      continue;
    }
    let width: number;
    let low = 0x80;
    let high = 0xbf;
    if (lead >= 0xc2 && lead <= 0xdf) {
      width = 2;
    } else if (lead >= 0xe0 && lead <= 0xef) {
      width = 3;
      if (lead === 0xe0) low = 0xa0;
      if (lead === 0xed) high = 0x9f;
    } else if (lead >= 0xf0 && lead <= 0xf4) {
      width = 4;
      if (lead === 0xf0) low = 0x90;
      if (lead === 0xf4) high = 0x8f;
    } else {
      return at;
    }
    if (at + width > bytes.length) return at;
    const second = bytes[at + 1] as number;
    if (second < low || second > high) return at;
    for (let next = at + 2; next < at + width; next += 1) {
      if (((bytes[next] as number) & 0xc0) !== 0x80) return at;
    }
    at += width;
  }
  return -1;
}

function firstUnstorable(
  bytes: Uint8Array
): { readonly byte: number; readonly character: number } | undefined {
  const notUtf8 = isUtf8(bytes) ? -1 : firstNotUtf8(bytes);
  const nul = bytes.indexOf(0);
  const at = nul !== -1 && (notUtf8 === -1 || nul < notUtf8) ? nul : notUtf8;
  if (at === -1) return undefined;
  return { byte: bytes[at] as number, character: decoder.decode(bytes.subarray(0, at)).length + 1 };
}

export function unstorableBytes(field: string, bytes: Uint8Array): Error | undefined {
  const first = firstUnstorable(bytes);
  if (first === undefined) return undefined;
  const { byte, character } = first;
  return new Error(
    byte === 0
      ? `NUL_CHARACTER: ${field} holds a NUL character (U+0000) at character ${character}, which Dispatch cannot store`
      : `INVALID_UTF8: ${field} holds a byte that is not UTF-8 (${byteText(byte)}) at character ${character}, which Dispatch cannot store`
  );
}

function utf8Text(bytes: Uint8Array): string {
  try {
    return decoder.decode(bytes);
  } catch (error) {
    if (isUtf8(bytes)) throw error;
    throw new NotUtf8Error(bytes);
  }
}

export interface ReadBound {
  readonly bytes: number;
}

// The bound of a -file flag is the most bytes of the one request that carries its bytes unchanged.
export const REQUEST_BOUND: ReadBound = { bytes: JSON_REQUEST_MAX_BYTES };

// artifact --content-file carries one stored object.
export const UPLOAD_BOUND: ReadBound = { bytes: UPLOAD_MAX_BYTES };

// api --body-file can reach the upload routes, which take one object and 1 MiB more.
export const UPLOAD_REQUEST_BOUND: ReadBound = { bytes: UPLOAD_REQUEST_MAX_BYTES };

export class FileTooLongError extends Error {
  override readonly name = "FileTooLongError";

  constructor(bound: ReadBound) {
    super(
      `it holds more than ${bound.bytes.toLocaleString("en-US")} bytes, the most this flag reads`
    );
  }
}

function readAtMost(fd: number, limit: number): Uint8Array {
  const buffer = Buffer.alloc(limit);
  let length = 0;
  while (length < limit) {
    const read = readSync(fd, buffer, length, limit - length, null);
    if (read === 0) break;
    length += read;
  }
  return buffer.subarray(0, length);
}

function readPathAtMost(path: string, limit: number): Uint8Array {
  const fd = openSync(path, "r");
  try {
    return readAtMost(fd, limit);
  } finally {
    closeSync(fd);
  }
}

export function readFileText(
  path: string,
  bound: ReadBound = REQUEST_BOUND,
  readStdin: (limit: number) => Uint8Array = (limit) => readAtMost(0, limit)
): string {
  const limit = bound.bytes + 1;
  const bytes = path === "-" ? readStdin(limit) : readPathAtMost(path, limit);
  if (bytes.length > bound.bytes) throw new FileTooLongError(bound);
  return utf8Text(bytes);
}

export function fileTextBytes(text: string): Uint8Array {
  return encoder.encode(text);
}
