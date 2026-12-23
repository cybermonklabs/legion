import { mkdtemp } from "node:fs/promises"
import { join } from "node:path"
import { socketRoot } from "@legion/test-fixtures/socket-root"
import { resolveModSocketPath } from "../hooks/mod-protocol"

export async function modSocketScratch(
  prefix: string,
  base: "XDG_RUNTIME_DIR" | "HOME" = "XDG_RUNTIME_DIR",
): Promise<string> {
  const root = socketRoot(
    "modSocketScratch",
    (root) => resolveModSocketPath("scratch", { [base]: join(root, `${prefix}XXXXXX`) }).refusal,
  )
  return mkdtemp(join(root, prefix))
}

export function sessionModSocket(
  sessionId: string,
  env: Readonly<Record<string, string | undefined>>,
): string {
  const resolution = resolveModSocketPath(sessionId, env)
  if (resolution.path === undefined) {
    throw new Error(`the session names no mod socket: ${resolution.refusal}`)
  }
  return resolution.path
}
