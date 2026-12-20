import { createHash } from "node:crypto"
import { type FileHandle, open } from "node:fs/promises"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"

/** A line of a file as it was read: the byte it starts at, and its bytes without its newline. */
export interface LineAt {
  readonly start: number
  readonly body: Uint8Array
}

/** A line of a file: the byte it starts at, its length in bytes without its newline, and the
 *  sha256 of those bytes, by which a later read tells that line from any other bytes there. */
export interface FileLine {
  readonly start: number
  readonly bytes: number
  readonly digest: string
}

/** The digest a `FileLine` keeps of a line's bytes. */
export function lineDigest(body: Uint8Array): string {
  return createHash("sha256").update(body).digest("base64")
}

/** Each line of the file bytes `body`, the last one too where no newline ends it. */
export function* fileLines(body: Uint8Array): Generator<LineAt> {
  for (let start = 0; start < body.length; ) {
    const newline = body.indexOf(0x0a, start)
    const stop = newline === -1 ? body.length : newline
    yield { body: body.subarray(start, stop), start }
    start = stop + 1
  }
}

/** Where the line `body`, at the byte `start` of its file, is. */
export function fileLineAt(body: Uint8Array, start: number): FileLine {
  return { bytes: body.length, digest: lineDigest(body), start }
}

/** The bytes of `line` read from `file`, or undefined where the file ends inside it or no longer
 *  holds those bytes there. */
export async function lineBytes(file: FileHandle, line: FileLine): Promise<Uint8Array | undefined> {
  const body = Buffer.allocUnsafe(line.bytes)
  for (let used = 0; used < line.bytes; ) {
    const { bytesRead } = await file.read(body, used, line.bytes - used, line.start + used)
    if (bytesRead === 0) return undefined
    used += bytesRead
  }
  return lineDigest(body) === line.digest ? body : undefined
}

/** The bytes of `line` read from the file at `path` alone (`lineBytes`), or undefined where that
 *  file no longer holds them there or cannot be read. */
export async function readFileLine(path: string, line: FileLine): Promise<Uint8Array | undefined> {
  let file: FileHandle | undefined
  try {
    file = await open(path, "r")
    return await lineBytes(file, line)
  } catch {
    return undefined
  } finally {
    await file?.close().catch(() => undefined)
  }
}

/** How many rows that hold a picture the session keeps the place of for each child, the newest. */
const PICTURE_ROWS = 512

/**
 * Where each row of a subagent's file that holds a picture is, by the row's key, as a page of the
 * subagent read it: a picture the page lists is read again from that line alone
 * (`readFileLine`). A row kept again counts as the newest, and the newest `PICTURE_ROWS` stay.
 */
export class PictureRows {
  readonly #lines = new Map<string, FileLine>()

  keep(key: string, line: FileLine): void {
    this.#lines.delete(key)
    rememberBoundedEntry(this.#lines, key, line, PICTURE_ROWS)
  }

  line(key: string): FileLine | undefined {
    return this.#lines.get(key)
  }
}
