import { mkdtemp, readFile, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { writeAtomicStateFile } from "../session-state"
import { type CodexServerEntry, currentOwner } from "./codex-owner"
import { threadIdShape } from "./codex-thread-id"

const ToolCall = z.object({
  thread: z.string().refine(threadIdShape),
  session: z.string().refine(threadIdShape).optional(),
  name: z.string(),
  args: z.unknown(),
})

type ToolCall = z.infer<typeof ToolCall>
type ToolAnswer = { result: unknown } | { error: string }

function endpoint(directory: string, owner: CodexServerEntry): string {
  return join(directory, `${owner.seq}.${owner.pid}.socket`)
}

export async function serveSharedCodexTools(
  directory: string,
  owner: CodexServerEntry,
  call: (request: ToolCall) => Promise<unknown>,
): Promise<() => Promise<void>> {
  const socketDirectory = await mkdtemp(join(tmpdir(), "codex-envoy-"))
  const unix = join(socketDirectory, "tools.sock")
  const pointer = endpoint(directory, owner)
  let server: ReturnType<typeof Bun.serve> | undefined
  const close = async (): Promise<void> => {
    await server?.stop(true)
    await rm(pointer, { force: true })
    await rm(socketDirectory, { recursive: true, force: true })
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
