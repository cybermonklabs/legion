import { stat } from "node:fs/promises"
import { setTimeout as delay } from "node:timers/promises"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher"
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
import { claimLegionRole, ROLE_CLAIM_RETRY_MS, ROLE_CLAIM_WAIT_MS } from "./legion-role-claim"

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

function controllerDaemon(daemon: LegionDaemonClient): LegionDaemonClient {
  return {
    ...daemon,
    register: async (input, signal) => ({
      ...(await daemon.registerController(input, signal)),
      role: "controller",
      tree: "",
      issue: "",
      promptAgents: [],
    }),
  }
}

export function logLegion(line: string): void {
  process.stderr.write(`[legion] ${line}\n`)
}

const PANE_PARENT = process.ppid

export function endPane(
  log: (line: string) => void = logLegion,
  { recorded, current }: { readonly recorded: number; readonly current: number } = {
    recorded: PANE_PARENT,
    current: process.ppid,
  },
): void {
  if (current === recorded && recorded > 1) {
    process.kill(recorded, "SIGTERM")
    return
  }
  log(
    `not sending SIGTERM: the pane's parent was process ${recorded} at this server's start and is process ${current} now, and only an unchanged parent above process 1 is the pane; this server stops when its input closes`,
  )
}

function launcherRuns(env: NodeJS.ProcessEnv): boolean {
  return configuredValue(env[LAUNCHER_SOCKET_VARIABLE]) !== undefined
}

function whatStops(env: NodeJS.ProcessEnv): string {
  return launcherRuns(env)
    ? "the agent goes on, because its launcher decides when it ends"
    : "stopping the pane so the daemon launches it again"
}

export function stopPane(
  why: string,
  server: { readonly stopping: () => boolean; readonly log: (line: string) => void },
  env: NodeJS.ProcessEnv = process.env,
): void {
  if (server.stopping()) return
  server.log(`${why}; ${whatStops(env)}`)
  if (!launcherRuns(env)) endPane(server.log)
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
  readonly session: Pick<
    ChannelSession,
    "ensureRegistered" | "rememberRole" | "whileClaiming" | "onRoleRegained"
  >
  readonly signal: AbortSignal
  readonly log: (line: string) => void
  readonly stop: () => void
  readonly onFirstTurn: (claim: () => void) => void
  readonly replayTaskReports?: (sessionID: string, signal: AbortSignal) => void
  readonly roleWaitMs?: number
  readonly roleRetryMs?: number
  readonly env?: NodeJS.ProcessEnv
  readonly pollMs?: number
  readonly delay?: Delay
}): LegionClaim {
  let capability: ClaimCapability | undefined
  const { sessionID } = deps
  const env = deps.env ?? process.env

  const boot = async (): Promise<LegionClaimBoot> => {
    let transcript: string | undefined
    if (!launcherRuns(env)) {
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
      daemon: env["LEGION_CONTROLLER"] === "1" ? controllerDaemon(deps.daemon) : deps.daemon,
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
      claimRole: async (role, replaces, retryState) => {
        await claimLegionRole({
          ...deps,
          role,
          replaces,
          retryState,
          waitMs: deps.roleWaitMs ?? ROLE_CLAIM_WAIT_MS,
          retryMs: deps.roleRetryMs ?? ROLE_CLAIM_RETRY_MS,
        })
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
      stopping: whatStops(env),
      stop: () => {
        if (!launcherRuns(env) && !deps.signal.aborted) deps.stop()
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
