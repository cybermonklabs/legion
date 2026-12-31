import { setTimeout as delay } from "node:timers/promises"
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import type { EnvoyClient, RoleClaimRetryState } from "@legion/envoy-client/transport"
import type { ChannelSession } from "./envoy-channel-server"
import { logRoleClaimWarnings } from "./role-claim-warnings"

export const ROLE_CLAIM_RETRY_MS = 10_000

export const ROLE_CLAIM_WAIT_MS = SESSION_LIVE_WINDOW_MS + ROLE_CLAIM_RETRY_MS

export async function claimLegionRole(deps: {
  readonly role: string
  readonly sessionID: string
  readonly replaces: string | undefined
  readonly retryState: RoleClaimRetryState
  readonly client: Pick<EnvoyClient, "setRole">
  readonly clientInstanceID: string
  readonly session: Pick<ChannelSession, "ensureRegistered" | "rememberRole">
  readonly signal: AbortSignal
  readonly log: (line: string) => void
  readonly claiming?: () => boolean
  readonly waitMs: number
  readonly retryMs: number
}): Promise<boolean> {
  const { role, sessionID, replaces, waitMs, retryMs } = deps
  const claiming = deps.claiming ?? (() => true)
  if (!claiming()) return false
  await deps.session.ensureRegistered()
  const deadline = Date.now() + waitMs
  let waited = false
  while (claiming()) {
    const result = await deps.client.setRole({
      sessionID,
      role,
      soft: true,
      retryUnansweredConditionally: true,
      retryState: deps.retryState,
      clientInstanceID: deps.clientInstanceID,
      signal: deps.signal,
      ...(replaces ? { previousSessionID: replaces } : {}),
    })
    if (!claiming()) return false
    if (result.claimed) {
      logRoleClaimWarnings(deps.log, role, sessionID, result.warnings)
      await deps.session.rememberRole(role)
      return true
    }
    if (result.holder !== sessionID) {
      throw new Error(`Envoy role ${role} is held by live session ${result.holder}`)
    }
    const left = deadline - Date.now()
    if (left <= 0) {
      throw new Error(
        `Envoy role ${role} is still claimed under this session by another process after ${waitMs} ms of asking`,
      )
    }
    if (waited || !waited) {
      waited = true
      deps.log(
        `Envoy role ${role} is claimed under this session by the process this pane replaced; asking again every ${retryMs} ms for up to ${waitMs} ms, until nobody has answered for that claim inside the listener's live window`,
      )
    }
    await delay(Math.min(retryMs, left), undefined, { signal: deps.signal })
  }
  return false
}
