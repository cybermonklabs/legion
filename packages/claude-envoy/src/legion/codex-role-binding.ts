import { createHash } from "node:crypto"
import { constants } from "node:fs"
import { open, realpath, stat } from "node:fs/promises"
import { dirname, isAbsolute } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import { holdSecret } from "@legion/contracts/held-secrets"
import { LegionRegisterResponse } from "@legion/contracts/legion-api"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { readSecretFile } from "@legion/envoy-client/secret-file"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { claimRoleAgainOnBusy, roleClaimWords } from "@legion/pi-shared/legion-claim-core"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import type { TurnAskGate } from "@legion/pi-shared/turn-ask"
import { daemonTurnAsk } from "@legion/pi-shared/turn-ask-daemon"
import { z } from "zod"
import { threadIdShape } from "../codex/codex-thread-id"
import type { ChannelSession } from "../envoy-channel-server"
import { logRoleClaimWarnings } from "../role-claim-warnings"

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

export const CODEX_ROLE = "implementer"

const BoundClaim = z.strictObject({
  marker: CodexThreadMarker,
  bootTokenHash: z.string(),
  registration: LegionRegisterResponse,
})

export interface CodexClaimFiles {
  readonly generation: number
  readonly markerFile: string
  readonly bootTokenFile: string
  readonly claimFile: string
  readonly issue: string
}

export async function privateRoleDirectory(path: string, name: string): Promise<string> {
  const actual = await realpath(path)
  const info = await stat(actual)
  if (!info.isDirectory() || (info.mode & 0o777) !== 0o700 || info.uid !== process.getuid?.()) {
    throw new Error(`${name} must be a private directory owned by the worker`)
  }
  return actual
}

export async function authorizedCodexClaim(
  config: CodexClaimFiles,
  requestedThread: unknown,
): Promise<ClaimCapability> {
  const marker = await readCodexThreadMarker(config.markerFile)
  if (typeof requestedThread !== "string" || requestedThread !== marker.threadId) {
    throw new Error("The Legion tool is available only to the native parent thread")
  }
  let bound: z.output<typeof BoundClaim>
  let binding: z.output<typeof CodexRoleBinding>
  try {
    binding = CodexRoleBinding.parse(
      await readPrivateRoleState(codexRoleBindingPath(config.markerFile), "Codex role receipt"),
    )
    await privateRoleDirectory(dirname(config.claimFile), "The Codex claim directory")
    bound = BoundClaim.parse(await readPrivateRoleState(config.claimFile, "Codex claim"))
  } catch {
    throw new Error("The native Codex thread has no ready Legion claim")
  }
  const token = await readSecretFile("LEGION_BOOT_TOKEN_FILE", config.bootTokenFile)
  const bootTokenHash = createHash("sha256").update(token).digest("hex")
  const { registration } = bound
  if (
    binding.threadId !== marker.threadId ||
    binding.claimToken !== registration.claimToken ||
    bound.marker.threadId !== marker.threadId ||
    bound.marker.transcriptPath !== marker.transcriptPath ||
    bound.bootTokenHash !== bootTokenHash ||
    registration.generation !== config.generation ||
    registration.issue !== config.issue ||
    registration.role !== CODEX_ROLE
  ) {
    throw new Error("The ready Codex claim belongs to a different thread or launch")
  }
  return { ...registration, secret: holdSecret(registration.secret), sessionID: marker.threadId }
}

export function codexTurnAsk(deps: {
  readonly env: Readonly<Record<string, string | undefined>>
  readonly session: string
  readonly thread: string
  readonly daemon: (url: string) => LegionDaemonClient
}): TurnAskGate | undefined {
  const { env } = deps
  const daemonUrl = env["LEGION_DAEMON_URL"]
  const markerFile = env["LEGION_CODEX_THREAD_FILE"]
  const bootTokenFile = env["LEGION_BOOT_TOKEN_FILE"]
  const claimFile = env["LEGION_CODEX_CLAIM_FILE"]
  const issue = env["LEGION_ISSUE"]
  const generation = Number(env["LEGION_GENERATION"])
  if (
    !daemonUrl ||
    !markerFile ||
    !bootTokenFile ||
    !claimFile ||
    !issue ||
    !Number.isSafeInteger(generation) ||
    generation < 1 ||
    ![markerFile, bootTokenFile, claimFile].every(isAbsolute)
  ) {
    return undefined
  }
  const files: CodexClaimFiles = { generation, markerFile, bootTokenFile, claimFile, issue }
  const daemon = deps.daemon(daemonUrl)
  return daemonTurnAsk({
    session: deps.session,
    daemon: () => daemon,
    claim: async () => {
      try {
        await stat(claimFile)
      } catch (error) {
        if (hasErrnoCode(error, "ENOENT")) return undefined
        throw error
      }
      return await authorizedCodexClaim(files, deps.thread)
    },
  })
}

const ROLE_RETRY_MS = 10_000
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

/** Attach the daemon's role to the existing Envoy registration of the native parent thread. */
export async function attachCodexEnvoyRole(deps: {
  readonly marker: string | undefined
  readonly sessionID: () => string
  readonly client: Pick<EnvoyClient, "setRole">
  readonly clientInstanceID: string
  readonly session: Pick<ChannelSession, "rememberRole" | "stopping">
  readonly signal: AbortSignal
  readonly timeoutMs?: number
  readonly log: (line: string) => void
}): Promise<void> {
  if (deps.marker === undefined || deps.signal.aborted || deps.session.stopping()) return
  const sessionID = deps.sessionID()
  const markerFile = deps.marker
  const bindingFile = codexRoleBindingPath(markerFile)
  const timeout = AbortSignal.timeout(deps.timeoutMs ?? SESSION_LIVE_WINDOW_MS + ROLE_RETRY_MS)
  const signal = AbortSignal.any([deps.signal, timeout])
  const watchingThread = (): boolean =>
    !deps.signal.aborted && !deps.session.stopping() && deps.sessionID() === sessionID
  const active = (): boolean => !signal.aborted && watchingThread()
  try {
    const markerData = await waitForRoleFile(
      markerFile,
      "Codex thread marker",
      signal,
      active,
      deps.log,
    )
    signal.throwIfAborted()
    if (!active() || CodexThreadMarker.parse(markerData).threadId !== sessionID) return
    const receipt = await waitForRoleFile(
      bindingFile,
      "Codex role receipt",
      signal,
      active,
      deps.log,
    )
    signal.throwIfAborted()
    if (!active()) return
    const binding = CodexRoleBinding.parse(receipt)
    if (binding.threadId !== sessionID) {
      throw new Error("The Codex role receipt names a different thread than the bridge marker")
    }
    const { claimToken: role, replaces } = binding
    const retryState = { conditioned: false, legacy: false }
    await claimRoleAgainOnBusy(
      async () => {
        while (active()) {
          const result = await deps.client.setRole({
            sessionID,
            role,
            soft: true,
            clientInstanceID: deps.clientInstanceID,
            retryUnansweredConditionally: true,
            retryState,
            signal,
            ...(replaces === undefined ? {} : { previousSessionID: replaces }),
          })
          if (!active()) return
          if (result.claimed) {
            logRoleClaimWarnings(deps.log, role, sessionID, result.warnings)
            await deps.session.rememberRole(role)
            return
          }
          if (result.holder !== sessionID) {
            throw new Error(`Envoy role ${role} is held by live session ${result.holder}`)
          }
          await delay(ROLE_RETRY_MS, undefined, { signal })
        }
      },
      roleClaimWords(role),
      { signal, log: deps.log },
    )
    signal.throwIfAborted()
  } catch (error) {
    if (!watchingThread()) return
    if (timeout.aborted) {
      throw new Error(`Timed out attaching the Codex Envoy role for thread ${sessionID}`, {
        cause: error,
      })
    }
    throw error
  }
}
