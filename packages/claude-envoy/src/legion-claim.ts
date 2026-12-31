import { stat } from "node:fs/promises"
import { setTimeout as delay } from "node:timers/promises"
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher"
import { messageFor } from "@legion/envoy-client/errors"
import { readSecretFile } from "@legion/envoy-client/secret-file"
import { EnvoyApiError, type EnvoyClient, type SetRoleResult } from "@legion/envoy-client/transport"
import { claimFirstTurnBoundMs } from "@legion/pi-shared/claim-first-turn-bound"
import { createLegionDaemonClient, type LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { bootLegionClaim, type LegionClaimBoot } from "@legion/pi-shared/legion-claim-core"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import pkg from "../package.json" with { type: "json" }
import { configuredValue, findClaudeTranscript } from "./claude-session"
import type { ChannelSession } from "./envoy-channel-server"
import { paneReminderLog } from "./legion-phase-hook"
import { logRoleClaimWarnings } from "./role-claim-warnings"

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

export interface LegionPane {
  readonly daemonUrl: string
  readonly bootToken: string
  readonly configDir: string
  readonly launcherSaves: boolean
}

export async function legionPane(env: NodeJS.ProcessEnv): Promise<LegionPane | undefined> {
  const pointer = env["LEGION_BOOT_TOKEN_FILE"]
  if (pointer === undefined && configuredValue(env["LEGION_BOOT_TOKEN"]) === undefined) {
    return undefined
  }
  const required = (key: string): string => {
    const value = configuredValue(env[key])
    if (value === undefined) {
      throw new Error(`${key} is required for Legion: the pane carries a boot token`)
    }
    return value
  }
  return {
    daemonUrl: required("LEGION_DAEMON_URL"),
    configDir: required("CLAUDE_CONFIG_DIR"),
    bootToken:
      pointer === undefined
        ? required("LEGION_BOOT_TOKEN")
        : await readSecretFile("LEGION_BOOT_TOKEN_FILE", pointer),
    launcherSaves: configuredValue(env["LEGION_CLAUDE_SESSION_ID"]) !== undefined,
  }
}

export function paneDaemonClient(daemonUrl: string): LegionDaemonClient {
  return createLegionDaemonClient(daemonUrl, { pluginContract: PLUGIN_CONTRACT })
}

export function logLegion(line: string): void {
  process.stderr.write(`[legion] ${line}\n`)
}

export function endPane(): void {
  process.kill(process.ppid, "SIGTERM")
}

export function stopPane(
  why: string,
  server: { readonly stopping: () => boolean; readonly log: (line: string) => void },
): void {
  if (server.stopping()) return
  server.log(`${why}; stopping the pane so the daemon launches it again`)
  endPane()
}

export type Delay = (ms: number, signal: AbortSignal) => Promise<void>

const defaultDelay: Delay = (ms, signal) => delay(ms, undefined, { signal })

export async function waitForTranscript(
  configDir: string,
  sessionID: string,
  signal: AbortSignal,
  pollMs = 100,
  pause: Delay = defaultDelay,
): Promise<string> {
  for (;;) {
    signal.throwIfAborted()
    const file = await findClaudeTranscript(configDir, sessionID)
    if (file !== undefined) return file
    await pause(pollMs, signal)
  }
}

export const SAVED_MARKER_SUFFIX = ".legion-saved"

async function waitForSavedTranscript(
  transcript: string,
  signal: AbortSignal,
  pollMs = 100,
  pause: Delay = defaultDelay,
): Promise<void> {
  const marker = `${transcript}${SAVED_MARKER_SUFFIX}`
  for (;;) {
    signal.throwIfAborted()
    if (await isFile(marker)) return
    await pause(pollMs, signal)
  }
}

function isFile(file: string): Promise<boolean> {
  return stat(file).then(
    (info) => info.isFile(),
    () => false,
  )
}

export const ROLE_CLAIM_RETRY_MS = 10_000

const REGISTRATION_RETRY_MS = 1_000

export const ROLE_CLAIM_WAIT_MS = SESSION_LIVE_WINDOW_MS + ROLE_CLAIM_RETRY_MS

export interface LegionClaim {
  readonly capability: () => ClaimCapability | undefined
  readonly booted: Promise<void>
  readonly claimed: Promise<void>
}

export function startLegionClaim(deps: {
  readonly pane: LegionPane
  readonly sessionID: string
  readonly daemon: LegionDaemonClient
  readonly client: Pick<EnvoyClient, "setRole">
  readonly clientInstanceID: string
  readonly session: Pick<ChannelSession, "rememberRole" | "onRoleRegained">
  readonly signal: AbortSignal
  readonly log: (line: string) => void
  readonly stop: () => void
  readonly onFirstTurn: (claim: () => void) => void
  readonly replayTaskReports?: (sessionID: string, signal: AbortSignal) => void
  /** Envoy's program beside the agent registers the session, so a claim can come before that. */
  readonly programRegisters?: boolean
  readonly roleWaitMs?: number
  readonly roleRetryMs?: number
  readonly env?: NodeJS.ProcessEnv
  readonly pollMs?: number
  readonly delay?: Delay
}): LegionClaim {
  let capability: ClaimCapability | undefined
  const { sessionID } = deps
  const roleWaitMs = deps.roleWaitMs ?? ROLE_CLAIM_WAIT_MS
  const env = deps.env ?? process.env
  const launcherRuns = configuredValue(env[LAUNCHER_SOCKET_VARIABLE]) !== undefined
  const roleRetryMs = deps.roleRetryMs ?? ROLE_CLAIM_RETRY_MS
  const retryState = { conditioned: false, legacy: false }

  const boot = async (): Promise<LegionClaimBoot> => {
    let transcript: string | undefined
    if (!launcherRuns) {
      transcript = await waitForTranscript(
        deps.pane.configDir,
        sessionID,
        deps.signal,
        deps.pollMs,
        deps.delay,
      )
      if (deps.pane.launcherSaves) {
        await waitForSavedTranscript(transcript, deps.signal, deps.pollMs, deps.delay)
      }
    }
    return await bootLegionClaim({
      daemon: deps.daemon,
      registration: {
        bootToken: deps.pane.bootToken,
        sessionId: sessionID,
        ...(transcript === undefined ? {} : { ompSessionFile: transcript }),
        agentId: sessionID,
        pluginContract: PLUGIN_CONTRACT,
      },
      setCapability: (registered) => {
        capability = registered
      },
      claimRole: async (role, replaces) => {
        const deadline = Date.now() + roleWaitMs
        let waited = false
        let unregistered = false
        for (;;) {
          let claimed: SetRoleResult
          try {
            claimed = await deps.client.setRole({
              sessionID,
              role,
              soft: true,
              retryUnansweredConditionally: true,
              retryState,
              clientInstanceID: deps.clientInstanceID,
              ...(replaces ? { previousSessionID: replaces } : {}),
            })
          } catch (error) {
            const early =
              deps.programRegisters === true &&
              error instanceof EnvoyApiError &&
              error.details.status === 404 &&
              Date.now() < deadline
            if (!early) throw error
            if (!unregistered) {
              unregistered = true
              deps.log(
                `Envoy's program has not registered this session yet; asking for role ${role} again until it has, for up to ${roleWaitMs} ms`,
              )
            }
            await delay(Math.min(REGISTRATION_RETRY_MS, roleRetryMs), undefined, {
              signal: deps.signal,
            })
            continue
          }
          if (claimed.claimed) {
            logRoleClaimWarnings(deps.log, role, sessionID, claimed.warnings)
            break
          }
          if (claimed.holder !== sessionID) {
            throw new Error(`Envoy role ${role} is held by live session ${claimed.holder}`)
          }
          const left = deadline - Date.now()
          if (left <= 0) {
            throw new Error(
              `Envoy role ${role} is still claimed under this session by another process after ${roleWaitMs} ms of asking`,
            )
          }
          if (!waited) {
            waited = true
            deps.log(
              `Envoy role ${role} is claimed under this session by the process this pane replaced; asking again every ${roleRetryMs} ms for up to ${roleWaitMs} ms, until nobody has answered for that claim inside the listener's live window`,
            )
          }
          await delay(Math.min(roleRetryMs, left), undefined, { signal: deps.signal })
        }
        await deps.session.rememberRole(role)
      },
      onFirstTurn: deps.onFirstTurn,
      firstTurnBoundMs: claimFirstTurnBoundMs(env, paneReminderLog(deps.log)),
      onRoleRegained: (listener) => {
        deps.session.onRoleRegained(async (role, reason) => {
          await listener(role, reason)
          if (!deps.signal.aborted && role === capability?.claimToken) {
            deps.replayTaskReports?.(sessionID, deps.signal)
          }
        })
        if (!deps.signal.aborted) deps.replayTaskReports?.(sessionID, deps.signal)
      },
      log: deps.log,
      signal: deps.signal,
      stopping: "stopping the pane so the daemon launches it again",
      stop: () => {
        if (!deps.signal.aborted) deps.stop()
      },
    })
  }

  const started = boot().catch((error: unknown): LegionClaimBoot => {
    if (!deps.signal.aborted) {
      deps.log(
        `claim boot failed before a registration; the daemon's registration deadline relaunches the pane: ${messageFor(error)}`,
      )
    }
    return { claimed: Promise.resolve() }
  })
  return {
    capability: () => capability,
    booted: started.then(() => undefined),
    claimed: started.then((claimBoot) => claimBoot.claimed),
  }
}
