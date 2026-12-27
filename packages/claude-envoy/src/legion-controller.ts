import {
  controllerToken,
  legionControllerNoticeSubject,
  legionProjectToken,
} from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { messageFor } from "@legion/envoy-client/errors"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import { callReadyWithRetry, type LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { claimRoleAgainOnBusy, roleClaimWords } from "@legion/pi-shared/legion-claim-core"
import type { ControllerClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { type StallLimitsLog, stallLimits } from "@legion/pi-shared/stall-limits"
import pkg from "../package.json" with { type: "json" }
import { configuredValue } from "./claude-session"
import type { ChannelSession } from "./envoy-channel-server"
import { claimPaneRole, type Delay, type LegionPane, paneTranscript } from "./legion-claim"

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

/** Whether `role`, which a pane's launch names in `LEGION_ROLE`, is the project's controller. */
export function isControllerRole(role: string | undefined): boolean {
  return role === "controller"
}

/**
 * The bound on one tool call that this server answers for a session whose launch names `role`,
 * and 0 where it bounds none: only a controller's calls are bounded here.
 */
export function controllerCallBoundMs(
  env: Readonly<Record<string, string | undefined>>,
  log: StallLimitsLog,
  role: string | undefined,
): number {
  return isControllerRole(role) ? stallLimits(env, log, role).callBoundMs : 0
}

/** A controller's claim on its project, which `sessionChanged` moves to the session's new id. */
export interface ControllerClaim {
  readonly capability: () => ControllerClaimCapability | undefined
  readonly claimed: Promise<void>
  readonly sessionChanged: () => Promise<void>
}

export interface ControllerClaimDeps {
  readonly pane: Omit<LegionPane, "role">
  readonly env: NodeJS.ProcessEnv
  readonly sessionID: () => string
  readonly daemon: LegionDaemonClient
  readonly client: Pick<EnvoyClient, "setRole">
  readonly clientInstanceID: string
  readonly session: Pick<ChannelSession, "rememberRole" | "follow">
  readonly signal: AbortSignal
  readonly log: (line: string) => void
  readonly stop: () => void
  readonly roleWaitMs?: number
  readonly roleRetryMs?: number
  readonly roleRetryFirstDelayMs?: number
  readonly pollMs?: number
  readonly delay?: Delay
}

/**
 * Registers this session as its project's controller, claims the controller's role on Envoy,
 * follows the project's notices and says ready. A claim that fails stops the pane, so the daemon
 * launches the controller again.
 */
export function startControllerClaim(deps: ControllerClaimDeps): ControllerClaim {
  let capability: ControllerClaimCapability | undefined
  const launchedSession = deps.sessionID()

  const register = async (project: string, sessionID: string) => {
    const role = controllerToken(project)
    const launcherSaves = deps.pane.launcherSaves && sessionID === launchedSession
    const transcript = await paneTranscript(
      { configDir: deps.pane.configDir, launcherSaves },
      sessionID,
      deps.signal,
      deps.pollMs,
      deps.delay,
    )
    const served = await deps.daemon.health({ signal: deps.signal })
    const servedRole = controllerToken(legionProjectToken(served.project, "the daemon's project"))
    if (role !== servedRole) {
      throw new Error(
        `LEGION_PROJECT ${project} names controller role ${role}, but the daemon at ${deps.pane.daemonUrl} serves project ${served.project}, whose controller role is ${servedRole}`,
      )
    }
    const registration = await deps.daemon.registerController({
      bootToken: deps.pane.bootToken,
      sessionId: sessionID,
      ompSessionFile: transcript,
      agentId: sessionID,
      pluginContract: PLUGIN_CONTRACT,
    })
    if (role !== registration.claimToken) {
      throw new Error(
        `LEGION_PROJECT ${project} names controller role ${role}, but the daemon registered this controller as ${registration.claimToken}`,
      )
    }
    return registration
  }

  const claimOnce = async (): Promise<void> => {
    const project = configuredValue(deps.env["LEGION_PROJECT"])
    if (project === undefined) throw new Error("LEGION_PROJECT is required for Legion")
    const sessionID = deps.sessionID()
    const { claimToken, generation, replaces, repositorySkills, secret } = await register(
      project,
      sessionID,
    )
    capability = { sessionID, role: "controller", claimToken, generation, secret }
    if (repositorySkills !== undefined && repositorySkills.length > 0) {
      deps.log(
        `the daemon sent ${repositorySkills.length} files of its default repository's skills, which this Claude Code controller does not load`,
      )
    }
    const retryState = { conditioned: false, legacy: false }
    await claimRoleAgainOnBusy(
      () =>
        claimPaneRole({
          sessionID,
          role: claimToken,
          replaces,
          client: deps.client,
          clientInstanceID: deps.clientInstanceID,
          retryState,
          signal: deps.signal,
          log: deps.log,
          ...(deps.roleWaitMs === undefined ? {} : { roleWaitMs: deps.roleWaitMs }),
          ...(deps.roleRetryMs === undefined ? {} : { roleRetryMs: deps.roleRetryMs }),
        }),
      roleClaimWords(claimToken),
      { log: deps.log, firstDelayMs: deps.roleRetryFirstDelayMs, signal: deps.signal },
    )
    await deps.session.rememberRole(claimToken)
    const { registrationError } = await deps.session.follow([
      legionControllerNoticeSubject(project),
    ])
    if (registrationError !== undefined) {
      throw new Error(`the controller's notices are not registered: ${registrationError}`)
    }
    await callReadyWithRetry(
      "claims/ready",
      () => deps.daemon.ready({ claimToken, sessionId: sessionID, secret, generation }),
      { log: deps.log, signal: deps.signal },
    )
  }

  const claim = (): Promise<void> =>
    claimOnce().catch((error: unknown) => {
      if (deps.signal.aborted) return
      deps.log(
        `the controller's claim failed; stopping the pane so the daemon launches it again: ${messageFor(error)}`,
      )
      deps.stop()
    })

  const claimed = claim()
  let latest = claimed
  return {
    capability: () => capability,
    claimed,
    sessionChanged: () => {
      latest = latest.then(() => (capability?.sessionID === deps.sessionID() ? undefined : claim()))
      return latest
    },
  }
}
