// A hook's trade of this machine's device login, as the hook rows meet it: how long the login's
// lock can hold a hook past its own work, and a login whose first refresh is never answered in
// time, so that only a process still running when the refresh is sent again keeps the login.

import { existsSync } from "node:fs"
import { readFile } from "node:fs/promises"
import {
  type DeviceLoginBroker,
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins"
import {
  DEFAULT_TRADE_ATTEMPT_MS,
  TRADE_ATTEMPT_VARIABLE,
} from "@legion/cipher-client/token-client"

/**
 * The longest a trade holds the device-login lock once it took it (cipher-client's
 * device-login.ts, `DeviceLoginIdentity.spend`): the trade's attempt (`DEFAULT_TRADE_ATTEMPT_MS`),
 * at whose end the broker may still refuse the exchange of the login's token, then the refresh that
 * refusal starts, which waits on deadlines of its own rather than the attempt's: two sends of
 * `BROKER_REQUEST_MS`, half the attempt each. A hook that still holds the lock once its output is
 * out waits for it to be let go (`endOnceWritten`), so hooks.json gives each hook whose own process
 * can trade this much on top of its own work's bound.
 */
export const LONGEST_DEVICE_LOGIN_HOLD_MS =
  DEFAULT_TRADE_ATTEMPT_MS + 2 * (DEFAULT_TRADE_ATTEMPT_MS / 2)

/**
 * A device login at `login`, with no access token kept, so its first trade refreshes it, made at a
 * stand-in broker that holds each refresh's answer until it has been sent two
 * (`refreshesBeforeAnswer`): the first answer stands for one that never reached its client. The
 * refresh's own bound (`BROKER_REQUEST_MS`, half the trade attempt, which `env` names as
 * `attemptMs`) then sends it again with the same refresh token, and that answer is kept. A process
 * that exits before that bound has spent the refresh token and kept nothing, and its lock stays.
 */
export async function loginRefreshedOnSecondSend(
  login: string,
  attemptMs: number,
): Promise<{
  readonly broker: DeviceLoginBroker
  readonly refreshToken: string
  readonly env: Readonly<Record<string, string>>
}> {
  const broker = stubDeviceLoginBroker({ refreshesBeforeAnswer: 2 })
  const { refreshToken } = await writeDeviceLoginFile(login, broker.url)
  return {
    broker,
    refreshToken,
    env: {
      AGENT_SECRETS_URL: broker.url,
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      AGENT_SECRETS_DEVICE_LOGIN_FILE: login,
      [TRADE_ATTEMPT_VARIABLE]: String(attemptMs),
    },
  }
}

/** What became of the login at `login` that `loginRefreshedOnSecondSend` made: how many refreshes
 *  `broker` was sent and minted, whether the file now holds the second's answer in place of the
 *  refresh token it was made with, and whether a lock is left beside it. */
export async function keptLogin(
  login: string,
  broker: DeviceLoginBroker,
  refreshToken: string,
): Promise<{
  readonly refreshesSent: number
  readonly minted: number
  readonly secondAnswerKept: boolean
  readonly lockLeft: boolean
}> {
  const kept = JSON.parse(await readFile(login, "utf8")) as Record<string, unknown>
  return {
    refreshesSent: broker.refreshes.length,
    minted: broker.loginTokens.length,
    secondAnswerKept:
      kept["refresh_token"] !== refreshToken &&
      broker.loginTokens[1] !== undefined &&
      kept["access_token"] === broker.loginTokens[1],
    lockLeft: existsSync(`${login}.lock`),
  }
}

/** What `keptLogin` reads of a process that kept the refreshed login and let go of its lock. */
export const KEPT_ON_SECOND_SEND = {
  refreshesSent: 2,
  minted: 2,
  secondAnswerKept: true,
  lockLeft: false,
} as const
