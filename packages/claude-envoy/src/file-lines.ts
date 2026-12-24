import { createHash } from "node:crypto"
import { type FileHandle, open } from "node:fs/promises"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"

export interface LineAt {
  readonly start: number
  readonly body: Uint8Array
}

export interface FileLine {
  readonly start: number
  readonly bytes: number
  readonly digest: string
}

export function lineDigest(body: Uint8Array): string {
  return createHash("sha256").update(body).digest("base64")
}

export function* fileLines(body: Uint8Array): Generator<LineAt> {
  for (let start = 0; start < body.length; ) {
    const newline = body.indexOf(0x0a, start)
    const stop = newline === -1 ? body.length : newline
    yield { body: body.subarray(start, stop), start }
    start = stop + 1
  }
}

export function fileLineAt(body: Uint8Array, start: number): FileLine {
  return { bytes: body.length, digest: lineDigest(body), start }
}

export async function lineBytes(file: FileHandle, line: FileLine): Promise<Uint8Array | undefined> {
  const body = Buffer.allocUnsafe(line.bytes)
  for (let used = 0; used < line.bytes; ) {
    const { bytesRead } = await file.read(body, used, line.bytes - used, line.start + used)
    if (bytesRead === 0) return undefined
    used += bytesRead
  }
  return lineDigest(body) === line.digest ? body : undefined
}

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

const PICTURE_ROWS = 512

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
