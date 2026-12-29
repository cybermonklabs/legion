import { expect } from "bun:test"
import { readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { loginLockHeldBy } from "@legion/cipher-client/device-login-file"
import { sessionAnswersFailureLine } from "@legion/envoy-client/session-answers"
import { until } from "@legion/test-fixtures/wait"
import {
  answer,
  answersHookFixture,
  cleanup,
  contextOf,
  expectWithinDeadline,
  type HookRun,
  printDeadline,
  processEnded,
  readerHoldingLock,
  refresherFinished,
  rowGoesOn,
  runHook,
  SESSION,
  scratch,
  sessionStart,
  standinDispatch,
  test,
} from "./answers-hook-fixture"
import { KEPT_ON_SECOND_SEND, keptLogin, loginRefreshedOnSecondSend } from "./device-login-hooks"

answersHookFixture()

function deviceLoginNotFinished(run: HookRun): string {
  return `the read with this machine's device login, which a process of its own makes, had not finished ${Math.round(printDeadline(run))} ms after the hook started`
}

test("a read with the device login is left to the refresher: the hook exits by its deadline while the refresher's trade holds the login's lock, and the refresher exits only after it kept the refreshed login", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "list", items: [answer("ask-d", "Never read: the trade is held.", 1)] }
  const { home, state, config, tmp } = await scratch()
  const login = join(home, "legion", "device-login.json")
  const { broker, refreshToken, env } = await loginRefreshedOnSecondSend(login, 24_000)
  cleanup.push(async () => broker.stop())
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({ dispatch: { serverUrl: dispatch.base } }),
  )

  const since = Date.now()
  const run = await runHook(
    { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp, ...env },
    sessionStart("startup", home),
  )
  expect(contextOf(run, "SessionStart")).toBe(
    sessionAnswersFailureLine(deviceLoginNotFinished(run)),
  )
  expectWithinDeadline(run)
  const refresher = await readerHoldingLock(state)
  cleanup.push(() => processEnded(refresher))

  await until("the refresher's refresh of the login", () => {
    rowGoesOn()
    return broker.refreshes.length > 0
  })
  expect(loginLockHeldBy(login, refresher.pid)).toBe(true)
  await refresherFinished(state, since)
  const outcome = JSON.parse(
    await readFile(join(state, "sessions", SESSION, "answers-refresh.json"), "utf8"),
  ) as { readonly text: string }
  expect(outcome.text).toStartWith(sessionAnswersFailureLine("\u0000").split("\u0000")[0] as string)
  await processEnded(refresher)
  expect(await keptLogin(login, broker, refreshToken)).toEqual(KEPT_ON_SECOND_SEND)
  expect(dispatch.requests).toEqual([])
})
