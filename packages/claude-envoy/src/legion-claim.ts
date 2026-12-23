import { stat } from "node:fs/promises"
import { setTimeout as delay } from "node:timers/promises"
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { messageFor } from "@legion/envoy-client/errors"
import { readSecretFile } from "@legion/envoy-client/secret-file"
import type { EnvoyClient } from "@legion/envoy-client/transport"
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

export const ROLE_CLAIM_WAIT_MS = SESSION_LIVE_WINDOW_MS + ROLE_CLAIM_RETRY_MS

export interface LegionClaim {
  readonly capability: () => ClaimCapability | undefined
  readonly booted: Promise<void>
  readonly claimed: Promise<void>
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
/**
 * Boots the pane's claim in the background of the server (`bootLegionClaim`): waits for the
 * transcript, and in a pod whose launcher keeps it (`launcherSaves`) for the launcher's first save
 * of it too, registers with it as the session file (`agentId` is the session id,
 * `pluginContract` this build's own contract), sends `claims/ready` with no
 * capability report, again each time the heartbeat regains the role, and claims the claim
 * token's Envoy role soft last of all — at this session's first turn (`onFirstTurn`) or at the
 * bound this pane's environment names, whichever comes first — recording it with the channel
 * session, whose heartbeat re-asserts it. A failure the core stops on ends the pane through
 * `stop`; a failure before a registration is logged and leaves the pane to the daemon's
 * registration deadline.
 *
 * A claim the listener refuses naming this very session is waited out rather than stopped on:
 * the pane the daemon relaunched with `--resume` meets the standing claim of the process it
 * replaced, and that claim is granted the moment nobody has answered for it inside the
 * listener's live window (`roleWaitMs`). Stopping instead would hand the daemon a relaunch that
 * meets the same claim, for a whole window of relaunches.
 *
 * The claim is asked again every {@link ROLE_CLAIM_RETRY_MS} for up to
 * {@link ROLE_CLAIM_WAIT_MS}, the listener's live window and one attempt more, which is the
 * whole of what can explain such a refusal.
 */
=======
/**
 * Boots the pane's claim in the background of the server (`bootLegionClaim`): waits for the
 * transcript, and in a pod whose launcher keeps it (`launcherSaves`) for the launcher's first save
 * of it too, registers with it as the session file (`agentId` is the session id,
 * `pluginContract` this build's own contract), sends `claims/ready` with no
 * capability report, again each time the heartbeat regains the role, and claims the claim
 * token's Envoy role soft last of all — at this session's first turn (`onFirstTurn`) or at the
 * bound this pane's environment names, whichever comes first — recording it with the channel
 * session, whose heartbeat re-asserts it. A failure while waiting for the transcript leaves
 * the pane to the daemon's registration deadline.
 *
 * A claim the listener refuses naming this very session is waited out rather than stopped on:
 * the pane the daemon relaunched with `--resume` meets the standing claim of the process it
 * replaced, and that claim is granted the moment nobody has answered for it inside the
 * listener's live window (`roleWaitMs`). Stopping instead would hand the daemon a relaunch that
 * meets the same claim, for a whole window of relaunches.
 *
 * The claim is asked again every {@link ROLE_CLAIM_RETRY_MS} for up to
 * {@link ROLE_CLAIM_WAIT_MS}, the listener's live window and one attempt more, which is the
 * whole of what can explain such a refusal.
 */
>>>>>>> f18118e6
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
  readonly roleWaitMs?: number
  readonly roleRetryMs?: number
  readonly env?: NodeJS.ProcessEnv
  readonly pollMs?: number
  readonly delay?: Delay
}): LegionClaim {
  let capability: ClaimCapability | undefined
  const { sessionID } = deps
  const roleWaitMs = deps.roleWaitMs ?? ROLE_CLAIM_WAIT_MS
  const roleRetryMs = deps.roleRetryMs ?? ROLE_CLAIM_RETRY_MS
  const retryState = { conditioned: false, legacy: false }

  const boot = async (): Promise<LegionClaimBoot> => {
    const transcript = await waitForTranscript(
      deps.pane.configDir,
      sessionID,
      deps.signal,
      deps.pollMs,
      deps.delay,
    )
    if (deps.pane.launcherSaves) {
      await waitForSavedTranscript(transcript, deps.signal, deps.pollMs, deps.delay)
    }
    return await bootLegionClaim({
      daemon: deps.daemon,
      registration: {
        bootToken: deps.pane.bootToken,
        sessionId: sessionID,
        ompSessionFile: transcript,
        agentId: sessionID,
        pluginContract: PLUGIN_CONTRACT,
      },
      setCapability: (registered) => {
        capability = registered
      },
      claimRole: async (role, replaces) => {
        const deadline = Date.now() + roleWaitMs
        let waited = false
        for (;;) {
          const claimed = await deps.client.setRole({
            sessionID,
            role,
            soft: true,
            retryUnansweredConditionally: true,
            retryState,
            clientInstanceID: deps.clientInstanceID,
            ...(replaces ? { previousSessionID: replaces } : {}),
          })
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
      firstTurnBoundMs: claimFirstTurnBoundMs(deps.env ?? process.env, paneReminderLog(deps.log)),
      onRoleRegained: (listener) => deps.session.onRoleRegained(listener),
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
