import { mkdtemp, readdir, readFile, rm } from "node:fs/promises"
import { createConnection } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { writeAtomicStateFile } from "../session-state"
import { type CodexServerEntry, currentOwner, serverAlive } from "./codex-owner"
import { threadIdShape } from "./codex-thread-id"

const ToolCall = z.object({
  thread: z.string().refine(threadIdShape),
  name: z.string(),
  args: z.unknown(),
})

type ToolCall = z.infer<typeof ToolCall>
type ToolAnswer = { result: unknown } | { error: string }

const SOCKET_DIRECTORY = /^codex-envoy-[A-Za-z0-9]{6}$/
const SOCKET = "tools.sock"
const OWNER = "owner.json"

const SocketOwner = z.object({ pid: z.number(), started: z.string().nullable() })

function endpoint(directory: string, owner: CodexServerEntry): string {
  return join(directory, `${owner.seq}.${owner.pid}.socket`)
}

function served(socket: string): Promise<boolean> {
  return new Promise((done) => {
    const connection = createConnection(socket)
    connection.once("connect", () => {
      connection.destroy()
      done(true)
    })
    connection.once("error", (error) => done(!hasErrnoCode(error, "ECONNREFUSED")))
  })
}

async function ownerGone(directory: string): Promise<boolean> {
  const text = await readFile(join(directory, OWNER), "utf8").catch(() => undefined)
  if (text === undefined) return !(await served(join(directory, SOCKET)))
  let owner: z.infer<typeof SocketOwner>
  try {
    owner = SocketOwner.parse(JSON.parse(text))
  } catch {
    return false
  }
  return !serverAlive(owner)
}

async function removeGoneSocketDirectories(parent: string): Promise<void> {
  const names = await readdir(parent).catch(() => [])
  for (const name of names.filter((each) => SOCKET_DIRECTORY.test(each))) {
    const directory = join(parent, name)
    if (await ownerGone(directory)) await rm(directory, { recursive: true, force: true })
  }
}

export async function serveSharedCodexTools(
  directory: string,
  owner: CodexServerEntry,
  call: (request: ToolCall) => Promise<unknown>,
): Promise<() => Promise<void>> {
  const parent = tmpdir()
  const socketDirectory = await mkdtemp(join(parent, "codex-envoy-"))
  const unix = join(socketDirectory, SOCKET)
  const pointer = endpoint(directory, owner)
  let server: ReturnType<typeof Bun.serve> | undefined
  let swept: Promise<void> | undefined
  const close = async (): Promise<void> => {
    await swept
    await server?.stop(true)
    await rm(pointer, { force: true })
    await rm(socketDirectory, { recursive: true, force: true })
  }
  try {
    await writeAtomicStateFile(
      join(socketDirectory, OWNER),
      JSON.stringify({ pid: owner.pid, started: owner.started }),
    )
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
    swept = removeGoneSocketDirectories(parent).catch(() => undefined)
    return close
  } catch (error) {
    await close()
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
