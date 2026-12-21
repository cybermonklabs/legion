// The follower of one transcript file at its path, which a Claude Code session's transcript and
// subagent files and a Codex session's rollouts are read through: whole lines in file order, from
// the first, then each line appended, read on through a file that leaves its path.
import { type FSWatcher, type Stats, watch } from "node:fs"
import { type FileHandle, open } from "node:fs/promises"
import type { LineAt } from "./file-lines"

export interface TranscriptFollower {
  stop(): void
  /** Reads through a size snapshot taken after this call, even when another read is in flight.
   *  A file not yet at its path waits for a later poll; one that left its path after a read is
   *  read on through the handle opened then. Stop releases pending reads without reading more. */
  read(signal?: AbortSignal): Promise<void>
  /** Runs `use` with the file the follower reads now, the one at the path or the one that left
   *  it, and answers what `use` answers, or undefined while the follower holds no file. The file
   *  stays open until `use` settles, whatever the follower does meanwhile. */
  withFile<T>(use: (file: FileHandle) => Promise<T>): Promise<T | undefined>
}

const TRANSCRIPT_POLL_MS = 500

/** Where a completed line of a transcript was read (`followTranscript`). Its bytes belong to the
 *  follower and stay as they are only for the call they are handed to. */
export interface TranscriptLineAt extends LineAt {
  /** The file the line was read from, as its open handle named it. */
  readonly file: { readonly dev: number; readonly ino: number }
}

/** Where a follower stands in a file it read: the file, the byte after the last line it handed
 *  to `onLine`, and that line's bytes (`TranscriptFileFollower.place`). */
export interface TranscriptPlace {
  readonly file: { readonly dev: number; readonly ino: number }
  readonly next: number
  readonly line: Uint8Array
}

/** A follower of one transcript file at its path (`followTranscript`). */
export interface TranscriptFileFollower extends TranscriptFollower {
  /** Where it stands in the file it holds, once it has handed a line on; a follower started
   *  from that place (`from`) reads on after the lines handed on. */
  place(): TranscriptPlace | undefined
}

/**
 * Hands every line of the transcript at `path` to `onLine`, from its first line, then each line
 * Codex appends, whole lines only: a line still being written waits for its newline. A line is cut
 * at the byte of its newline and decoded alone, so `at` gives its place in the file in bytes
 * whatever characters the lines before it hold. A file that does not exist yet is waited for. A
 * file that leaves its path is read on through the handle last opened there: Codex appends to the
 * rollout it opened, which can be moved away while the session runs. When another file takes the
 * path's place, the file held is first read to its end, and the new file is then read on from
 * after its first line that holds exactly the last line handed to `onLine`, or from its first line
 * where none does: Codex's rollout recorder reopens the path to append after a write fails, which
 * makes a file of new lines alone there (rollout/src/recorder.rs:1843-1904, :1740-1760 at
 * rust-v0.171.0), and puts a whole copy back at the path when it appends to a rollout it
 * compressed (rollout/src/compression.rs:115-180). So a copy put back at the path is read on
 * after the lines already handed over only when it holds the last of them; one taken before that
 * line was written is read whole again. Codex numbers each line of a paginated rollout, the
 * default for a new session (`ordinal`), and dates every line to the millisecond in any rollout,
 * so the last line is not expected twice in one file. A file shorter than what was read is read
 * again from its first line. A follower started from where an earlier one stood (`from`) reads
 * that file on from the byte after the last line handed on, and any other file at the path as it
 * would read one that took the path's place. Change notifications wake it early; a poll covers a
 * filesystem that sends none.
 */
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
  /** The bytes read of the line no newline has ended yet, and the byte it starts at. */
  let partial: Uint8Array[] = []
  let lineStart = 0
  let stopped = false
  let reading = false
  let again = false
  /** The file last opened at `path`, held until another is opened there or the follower stops. */
  let opened: HeldFile | undefined
  /** The last line handed to `onLine`, which a file that takes the path's place is searched for. */
  let lastLine: Uint8Array | undefined = options.from?.line
  /** Where an earlier follower stood, until a file at the path is first opened. */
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

  /** Hands `onLine` each whole line of `handle` after `offset`, through the size `file` gives. */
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
    // A view of a read's buffer keeps all of it, up to 1 MiB, for as long as it is the last line.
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
        // A request made after this pass starts needs another pass: this one's size snapshot
        // may already be stale, even while its lines are still being awaited.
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
          } catch {
            // No change notifications here: the poll below reads the file anyway.
          }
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

/** A file a transcript follower opened: one hold while the follower reads it and one for each
 *  `withFile` call that uses it, closed when the last hold is let go. */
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

/** Runs `use` with the file at `path`, opened for it alone, and answers what `use` answers, or
 *  undefined where the file cannot be opened. */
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

/** All of `file` as it is now, read by position, so a follower that reads the same handle
 *  (`TranscriptFollower.withFile`) reads on from where it was. */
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

/** The byte after the newline of the first line in the first `size` bytes of `handle` that holds
 *  exactly `line`, or 0 where none does. */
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
