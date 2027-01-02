import { constants } from "node:fs"
import { open } from "node:fs/promises"
import { isAbsolute } from "node:path"
import { z } from "zod"
import { threadIdShape } from "../codex/codex-thread-id"

const threadId = z.string().refine(threadIdShape)
export const CodexThreadMarker = z.strictObject({ threadId, transcriptPath: z.string().min(1) })
export const CodexRoleBinding = z.strictObject({
  threadId,
  claimToken: z.string().min(1),
  replaces: threadId.optional(),
})

/** The generation-scoped receipt beside the bridge's thread marker. */
export function codexRoleBindingPath(marker: string): string {
  return `${marker}.role`
}

export async function readPrivateRoleState(path: string, what: string): Promise<unknown> {
  if (!isAbsolute(path)) throw new Error(`${what} must have an absolute path`)
  const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK)
  try {
    const info = await file.stat()
    if (!info.isFile() || (info.mode & 0o777) !== 0o600 || info.uid !== process.getuid?.()) {
      throw new Error(`${what} must be a private mode-0600 file owned by the worker`)
    }
    const text = await file.readFile("utf8")
    try {
      return JSON.parse(text)
    } catch {
      throw new Error(`${what} is not JSON`)
    }
  } finally {
    await file.close()
  }
}

export async function readCodexThreadMarker(
  path: string,
): Promise<z.output<typeof CodexThreadMarker>> {
  try {
    return CodexThreadMarker.parse(await readPrivateRoleState(path, "Codex thread marker"))
  } catch {
    throw new Error("The bridge has not written a valid private Codex thread marker")
  }
}
