import { setTimeout as delay } from "node:timers/promises"
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import { legionRoleStaysText } from "@legion/envoy-client/tool-contract"
import {
  type EnvoyClient,
  listenerRoleKey,
  type RoleClaimRetryState,
  UNNAMED_HOLDER,
} from "@legion/envoy-client/transport"
import type { ChannelSession } from "./envoy-channel-server"
import { logRoleClaimWarnings } from "./role-claim-warnings"

export const ROLE_CLAIM_RETRY_MS = 10_000

export const ROLE_CLAIM_WAIT_MS = SESSION_LIVE_WINDOW_MS + ROLE_CLAIM_RETRY_MS

const legionRoles = new WeakMap<Pick<ChannelSession, "rememberRole">, string>()

export function refuseLegionRoleMove(
  session: Pick<ChannelSession, "rememberRole">,
  role: string,
): void {
  const given = legionRoles.get(session)
  if (given === undefined || listenerRoleKey(given) === listenerRoleKey(role)) return
  throw new Error(legionRoleStaysText(given))
}

export async function claimLegionRole(deps: {
  readonly role: string
  readonly sessionID: string
  readonly replaces: string | undefined
  readonly retryState: RoleClaimRetryState
  readonly client: Pick<EnvoyClient, "setRole">
  readonly clientInstanceID: string
  readonly session: Pick<ChannelSession, "ensureRegistered" | "rememberRole" | "whileClaiming">
  readonly signal: AbortSignal
  readonly log: (line: string) => void
  readonly claiming?: () => boolean
  readonly programRegisters?: boolean
  readonly waitMs: number
  readonly retryMs: number
}): Promise<boolean> {
  const { role, sessionID, replaces, waitMs, retryMs } = deps
  const claiming = deps.claiming ?? (() => true)
  if (!claiming()) return false
  legionRoles.set(deps.session, role)
  if (deps.programRegisters === true) return true
  await deps.session.ensureRegistered()
  const claim = async (): Promise<boolean> => {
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
      if (result.claimed) {
        logRoleClaimWarnings(deps.log, role, sessionID, result.warnings)
        await deps.session.rememberRole(role, claiming, result.holderEpoch)
        return true
      }
      if (!claiming()) return false
      if (result.holder !== sessionID) {
        const { holder } = result
        const named = holder === UNNAMED_HOLDER ? holder : `live session ${holder}`
        throw new Error(`Envoy role ${role} is held by ${named}`)
      }
      const left = deadline - Date.now()
      if (left <= 0) {
        throw new Error(
          `Envoy role ${role} is still claimed under this session by another process after ${waitMs} ms of asking`,
        )
      }
      if (!waited) {
        waited = true
        deps.log(
          `Envoy role ${role} is claimed under this session by the process this pane replaced; asking again every ${retryMs} ms for up to ${waitMs} ms, until nobody has answered for that claim inside the listener's live window`,
        )
      }
      await delay(Math.min(retryMs, left), undefined, { signal: deps.signal })
    }
    return false
  }
  return await deps.session.whileClaiming(role, claim, sessionID)
}
