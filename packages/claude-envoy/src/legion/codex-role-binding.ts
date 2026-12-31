import { constants } from "node:fs"
import { open } from "node:fs/promises"
import { isAbsolute } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import { claimRoleAgainOnBusy, roleClaimWords } from "@legion/pi-shared/legion-claim-core"
import { z } from "zod"
import { threadIdShape } from "../codex/codex-thread-id"
import type { ChannelSession } from "../envoy-channel-server"
import { claimLegionRole, ROLE_CLAIM_RETRY_MS, ROLE_CLAIM_WAIT_MS } from "../legion-role-claim"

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

const RECEIPT_RETRY_MS = 100

async function waitForRoleFile(
  path: string,
  what: string,
  signal: AbortSignal,
  active: () => boolean,
  log: (line: string) => void,
): Promise<unknown> {
  let announced = false
  while (active()) {
    try {
      return await readPrivateRoleState(path, what)
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error
      if (!announced) {
        log(`legion: waiting for the ${what} at ${path}`)
        announced = true
      }
      await delay(RECEIPT_RETRY_MS, undefined, { signal })
    }
  }
  signal.throwIfAborted()
  return undefined
}

export interface CodexRoleAttachmentDeps {
  readonly marker: string | undefined
  readonly sessionID: () => string
  readonly ended: () => boolean
  readonly client: Pick<EnvoyClient, "setRole">
  readonly clientInstanceID: string
  readonly session: Pick<
    ChannelSession,
    "ensureRegistered" | "rememberRole" | "whileClaiming" | "stopping"
  >
  readonly signal: AbortSignal
  readonly timeoutMs?: number
  readonly log: (line: string) => void
}

export function codexRoleAttachment(deps: CodexRoleAttachmentDeps): () => Promise<void> {
  let isAttached = false
  let running: Promise<void> | undefined
  let next: Promise<void> | undefined
  const attempt = async (): Promise<void> => {
    try {
      isAttached = await attachCodexEnvoyRole(deps)
    } catch (error) {
      if (process.env["LEGION_CONTROL"] === "resumed-unclaimed") isAttached = true
      if (!deps.signal.aborted)
        deps.log(`could not attach the Codex Legion role: ${messageFor(error)}`)
    } finally {
      running = undefined
    }
  }
  const attach = async (): Promise<void> => {
    if (isAttached) return
    running ??= attempt()
    await running
  }
  return () => {
    if (running === undefined) return attach()
    next ??= running.then(async () => {
      next = undefined
      await attach()
    })
    return next
  }
}

/** Attach the daemon's role to the existing Envoy registration of the native parent thread. */
export async function attachCodexEnvoyRole(deps: CodexRoleAttachmentDeps): Promise<boolean> {
  if (deps.marker === undefined || deps.signal.aborted || deps.session.stopping()) return false
  const sessionID = deps.sessionID()
  const markerFile = deps.marker
  const bindingFile = codexRoleBindingPath(markerFile)
  const waitMs = deps.timeoutMs ?? ROLE_CLAIM_WAIT_MS
  const timedOut = `Timed out attaching the Codex Envoy role for thread ${sessionID}`
  const timeout = AbortSignal.timeout(waitMs)
  const signal = AbortSignal.any([deps.signal, timeout])
  const watchingThread = (): boolean =>
    !deps.signal.aborted &&
    !deps.session.stopping() &&
    !deps.ended() &&
    deps.sessionID() === sessionID
  const active = (): boolean => !signal.aborted && watchingThread()
  let binding: z.output<typeof CodexRoleBinding>
  try {
    const markerData = await waitForRoleFile(
      markerFile,
      "Codex thread marker",
      signal,
      active,
      deps.log,
    )
    signal.throwIfAborted()
    if (!active() || CodexThreadMarker.parse(markerData).threadId !== sessionID) return false
    const receipt = await waitForRoleFile(
      bindingFile,
      "Codex role receipt",
      signal,
      active,
      deps.log,
    )
    signal.throwIfAborted()
    if (!active()) return false
    binding = CodexRoleBinding.parse(receipt)
    if (binding.threadId !== sessionID) {
      throw new Error("The Codex role receipt names a different thread than the bridge marker")
    }
  } catch (error) {
    if (!watchingThread()) return false
    throw timeout.aborted ? new Error(timedOut, { cause: error }) : error
  }
  const { claimToken: role, replaces } = binding
  let attached = false
  try {
    await claimRoleAgainOnBusy(
      async (retryState) => {
        attached = await claimLegionRole({
          ...deps,
          sessionID,
          role,
          replaces,
          retryState,
          claiming: watchingThread,
          waitMs,
          retryMs: ROLE_CLAIM_RETRY_MS,
        })
      },
      roleClaimWords(role),
      { signal: deps.signal, log: deps.log },
    )
  } catch (error) {
    if (watchingThread()) throw error
  }
  return attached
}
