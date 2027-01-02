import { closeSync, constants, fstatSync, lstatSync, openSync } from "node:fs"
import { mkdtemp, readdir, readFile, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { LOCK_EX, LOCK_NB, lockCalls, locksRefused, wouldBlock } from "../advisory-lock"
import { writeAtomicStateFile } from "../session-state"
import { type CodexServerEntry, currentOwner } from "./codex-owner"
import { threadIdShape } from "./codex-thread-id"

const ToolCall = z.object({
  thread: z.string().refine(threadIdShape),
  name: z.string(),
  args: z.unknown(),
})

type ToolCall = z.infer<typeof ToolCall>
type ToolAnswer = { result: unknown } | { error: string }

const SOCKET_DIRECTORY_PREFIX = "codex-envoy-tools-"
const UNSWEPT_DIRECTORY_PREFIX = "codex-envoy-"
const SOCKET_DIRECTORY = /^codex-envoy-tools-[A-Za-z0-9]{6}$/
const SOCKET = "sock"
const SOCKET_DIRECTORY_ATTEMPTS = 8
const DIRECTORY =
  constants.O_RDONLY | constants.O_DIRECTORY | constants.O_NOFOLLOW | constants.O_NONBLOCK
const PARENT = constants.O_RDONLY | constants.O_DIRECTORY | constants.O_NONBLOCK

function endpoint(directory: string, owner: CodexServerEntry): string {
  return join(directory, `${owner.seq}.${owner.pid}.socket`)
}

function lockedDirectory(directory: string): number | "refused" | undefined {
  const fd = openSync(directory, DIRECTORY)
  let locked = false
  try {
    const system = lockCalls()
    if (system.flock(fd, LOCK_EX | LOCK_NB) !== 0) {
      const errno = system.errno()
      if (wouldBlock(errno)) return undefined
      if (locksRefused(errno)) return "refused"
      throw new Error(`Cannot lock the socket directory ${directory}: errno ${errno}`)
    }
    const named = lstatSync(directory, { throwIfNoEntry: false })
    const opened = fstatSync(fd)
    locked = named?.dev === opened.dev && named.ino === opened.ino
    return locked ? fd : undefined
  } finally {
    if (!locked) closeSync(fd)
  }
}

function locksHold(parent: string): boolean {
  let fd: number
  try {
    fd = openSync(parent, PARENT)
  } catch (error) {
    if (hasErrnoCode(error, "EACCES")) return true
    throw error
  }
  try {
    const system = lockCalls()
    return system.flock(fd, LOCK_EX | LOCK_NB) === 0 || !locksRefused(system.errno())
  } finally {
    closeSync(fd)
  }
}

async function heldSocketDirectory(
  parent: string,
): Promise<{ path: string; lock: number | undefined }> {
  if (locksHold(parent)) {
    for (let attempt = 0; attempt < SOCKET_DIRECTORY_ATTEMPTS; attempt++) {
      const path = await mkdtemp(join(parent, SOCKET_DIRECTORY_PREFIX))
      let lock: number | "refused" | undefined
      try {
        lock = lockedDirectory(path)
      } catch (error) {
        if (hasErrnoCode(error, "ENOENT")) continue
        throw error
      }
      if (typeof lock === "number") return { path, lock }
      if (lock === "refused") break
    }
  }
  return { path: await mkdtemp(join(parent, UNSWEPT_DIRECTORY_PREFIX)), lock: undefined }
}

async function removeUnheldSocketDirectories(parent: string): Promise<void> {
  const names = await readdir(parent).catch(() => [])
  for (const name of names.filter((each) => SOCKET_DIRECTORY.test(each))) {
    const directory = join(parent, name)
    let lock: number | "refused" | undefined
    try {
      lock = lockedDirectory(directory)
    } catch {
      continue
    }
    if (typeof lock !== "number") continue
    await rm(directory, { recursive: true, force: true }).catch(() => undefined)
    closeSync(lock)
  }
}

export async function serveSharedCodexTools(
  directory: string,
  owner: CodexServerEntry,
  call: (request: ToolCall) => Promise<unknown>,
): Promise<() => Promise<void>> {
  const parent = tmpdir()
  const pointer = endpoint(directory, owner)
  const socketDirectory = await heldSocketDirectory(parent)
  const unix = join(socketDirectory.path, SOCKET)
  let server: ReturnType<typeof Bun.serve> | undefined
  let swept: Promise<void> | undefined
  let closing: Promise<void> | undefined
  const close = (): Promise<void> => {
    closing ??= (async () => {
      try {
        await server?.stop(true)
        await rm(pointer, { force: true })
      } finally {
        await rm(socketDirectory.path, { recursive: true, force: true }).finally(() => {
          if (socketDirectory.lock !== undefined) closeSync(socketDirectory.lock)
        })
      }
    })().finally(() => swept)
    return closing
  }
  try {
    server = Bun.serve({
      unix,
      async fetch(request, peer) {
        peer.timeout(request, 0)
        if (request.method !== "POST") return new Response(null, { status: 405 })
        try {
          const tool = ToolCall.parse(await request.json())
          return Response.json({ result: await call(tool) } satisfies ToolAnswer)
        } catch (error) {
          return Response.json({ error: messageFor(error) } satisfies ToolAnswer)
        }
      },
    })
    await writeAtomicStateFile(pointer, unix)
    swept = removeUnheldSocketDirectories(parent).catch(() => undefined)
    return close
  } catch (error) {
    await close().catch(() => undefined)
    throw error
  }
}

export async function callSharedCodexTool(
  directory: string,
  request: ToolCall,
  signal: AbortSignal,
): Promise<unknown> {
  const owner = await currentOwner(directory)
  const unix =
    owner === undefined
      ? undefined
      : await readFile(endpoint(directory, owner), "utf8").catch(() => undefined)
  if (unix === undefined) throw new Error("Envoy is not ready: the Codex plugin owner is starting")
  const response = await fetch("http://localhost/", {
    unix,
    method: "POST",
    body: JSON.stringify(request),
    signal,
  })
  const answer = (await response.json()) as ToolAnswer
  if ("error" in answer) throw new Error(answer.error)
  return answer.result
}
