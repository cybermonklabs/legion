import { type FSWatcher, type Stats, watch } from "node:fs"
import { type FileHandle, open } from "node:fs/promises"
import type { LineAt } from "./file-lines"

export interface TranscriptFollower {
  stop(): void
  read(signal?: AbortSignal): Promise<void>
  withFile<T>(use: (file: FileHandle) => Promise<T>): Promise<T | undefined>
}

const TRANSCRIPT_POLL_MS = 500

export interface TranscriptLineAt extends LineAt {
  readonly file: { readonly dev: number; readonly ino: number }
}

export interface TranscriptPlace {
  readonly file: { readonly dev: number; readonly ino: number }
  readonly next: number
  readonly line: Uint8Array
}

export interface TranscriptFileFollower extends TranscriptFollower {
  place(): TranscriptPlace | undefined
}

export function followTranscript(
  path: string,
  onLine: (line: string, at: TranscriptLineAt) => void,
  options: {
    readonly pollMs?: number
    readonly warn?: (text: string) => void
    readonly name?: string
    readonly from?: TranscriptPlace
  } = {},
): TranscriptFileFollower {
  const pollMs = options.pollMs ?? TRANSCRIPT_POLL_MS
  let offset = 0
  let partial: Uint8Array[] = []
  let lineStart = 0
  let stopped = false
  let reading = false
  let again = false
  let opened: HeldFile | undefined
  let lastLine: Uint8Array | undefined = options.from?.line
  let resumed = options.from
  const release = (): void => {
    letGo(opened)
    opened = undefined
  }
  const restart = (at: number): void => {
    offset = at
    lineStart = at
    partial = []
  }
  let watcher: FSWatcher | undefined
  let requested = 0
  const readers = new Map<number, () => void>()
  const finishRead = (through: number): void => {
    for (const [request, resolve] of readers) {
      if (request > through) break
      readers.delete(request)
      resolve()
    }
  }
  const decoder = new TextDecoder()

  const handOver = async (handle: FileHandle, file: Stats): Promise<void> => {
    const { size } = file
    if (size < offset) restart(0)
    while (offset < size && !stopped) {
      const buffer = new Uint8Array(Math.min(size - offset, 1 << 20))
      const { bytesRead } = await handle.read(buffer, 0, buffer.length, offset)
      if (bytesRead === 0) break
      const chunk = buffer.subarray(0, bytesRead)
      const chunkStart = offset
      offset += bytesRead
      let from = 0
      for (let end = chunk.indexOf(10); end !== -1; end = chunk.indexOf(10, from)) {
        const piece = chunk.subarray(from, end)
        const body = partial.length === 0 ? piece : Buffer.concat([...partial, piece])
        const start = lineStart
        partial = []
        lineStart = chunkStart + end + 1
        from = end + 1
        const line = decoder.decode(body)
        if (line.trim() !== "" && !stopped) {
          lastLine = body
          onLine(line, { body, file, start })
        }
      }
      if (from < chunk.length) partial.push(chunk.subarray(from))
    }
    if (lastLine !== undefined && lastLine.byteLength * 2 < lastLine.buffer.byteLength) {
      lastLine = lastLine.slice()
    }
  }

  const read = async (): Promise<void> => {
    if (stopped) return
    if (reading) {
      again = true
      return
    }
    reading = true
    try {
      do {
        again = false
        const through = requested
        const fresh = await open(path, "r").catch(() => undefined)
        let file: Stats | undefined
        if (fresh !== undefined) {
          let moved: { readonly at: number; readonly file: Stats } | undefined
          try {
            const found = await fresh.stat()
            if (opened !== undefined && opened.dev === found.dev && opened.ino === found.ino) {
              file = found
            } else {
              if (opened !== undefined) await handOver(opened.handle, await opened.handle.stat())
              const at =
                resumed !== undefined &&
                resumed.file.dev === found.dev &&
                resumed.file.ino === found.ino
                  ? resumed.next
                  : lastLine === undefined
                    ? 0
                    : await afterLine(fresh, found.size, lastLine)
              resumed = undefined
              moved = { at, file: found }
            }
          } finally {
            if (moved === undefined) await fresh.close().catch(() => undefined)
          }
          if (moved !== undefined) {
            letGo(opened)
            opened = { handle: fresh, dev: moved.file.dev, ino: moved.file.ino, holds: 1 }
            restart(moved.at)
            file = moved.file
          }
        }
        if (opened === undefined) return
        const { handle } = opened
        await handOver(handle, file ?? (await handle.stat()))
        finishRead(through)
        if (watcher === undefined && !stopped) {
          try {
            watcher = watch(path, () => void read())
            watcher.on("error", () => undefined)
          } catch {}
        }
      } while (again && !stopped)
    } catch (error) {
      options.warn?.(
        `could not read the ${options.name ?? "Codex"} transcript ${path}: ${String(error)}`,
      )
    } finally {
      reading = false
      if (stopped) release()
    }
  }

  const timer = setInterval(() => void read(), pollMs)
  timer.unref?.()
  void read()
  return {
    read: (signal) => {
      if (signal?.aborted) return Promise.reject(signal.reason)
      if (stopped) return Promise.resolve()
      const request = ++requested
      const result = Promise.withResolvers<void>()
      const abort = (): void => {
        readers.delete(request)
        result.reject(signal?.reason)
      }
      readers.set(request, result.resolve)
      signal?.addEventListener("abort", abort, { once: true })
      void read()
      return result.promise.finally(() => signal?.removeEventListener("abort", abort))
    },
    withFile: async (use) => {
      const held = opened
      if (held === undefined) return undefined
      held.holds += 1
      try {
        return await use(held.handle)
      } finally {
        letGo(held)
      }
    },
    place: () =>
      opened === undefined || lastLine === undefined
        ? undefined
        : { file: { dev: opened.dev, ino: opened.ino }, line: lastLine, next: lineStart },
    stop: () => {
      stopped = true
      clearInterval(timer)
      watcher?.close()
      if (!reading) release()
      finishRead(requested)
    },
  }
}

interface HeldFile {
  readonly handle: FileHandle
  readonly dev: number
  readonly ino: number
  holds: number
}

function letGo(held: HeldFile | undefined): void {
  if (held === undefined) return
  held.holds -= 1
  if (held.holds === 0) void held.handle.close().catch(() => undefined)
}

export async function withOpenedFile<T>(
  path: string,
  use: (file: FileHandle) => Promise<T>,
): Promise<T | undefined> {
  let file: FileHandle
  try {
    file = await open(path, "r")
  } catch {
    return undefined
  }
  try {
    return await use(file)
  } finally {
    await file.close().catch(() => undefined)
  }
}

export async function fileBody(file: FileHandle): Promise<Uint8Array> {
  const { size } = await file.stat()
  const body = Buffer.allocUnsafe(size)
  let used = 0
  while (used < size) {
    const { bytesRead } = await file.read(body, used, size - used, used)
    if (bytesRead === 0) break
    used += bytesRead
  }
  return body.subarray(0, used)
}

async function afterLine(handle: FileHandle, size: number, line: Uint8Array): Promise<number> {
  const chunk = new Uint8Array(Math.min(size, 1 << 20))
  const candidate = new Uint8Array(line.length)
  let lineFrom = 0
  for (let at = 0; at < size; ) {
    const { bytesRead } = await handle.read(chunk, 0, Math.min(chunk.length, size - at), at)
    if (bytesRead === 0) break
    const read = chunk.subarray(0, bytesRead)
    for (let end = read.indexOf(10); end !== -1; end = read.indexOf(10, end + 1)) {
      const newline = at + end
      if (newline - lineFrom === line.length) {
        const { bytesRead: got } = await handle.read(candidate, 0, line.length, lineFrom)
        if (got === line.length && Buffer.compare(candidate, line) === 0) return newline + 1
      }
      lineFrom = newline + 1
    }
    at += bytesRead
  }
  return 0
}
