import { expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { sessionEnvoySettings } from "@legion/envoy-client/session-settings"
import type { PublishInput } from "@legion/envoy-client/transport"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import type { PhaseStallEntry } from "@legion/pi-shared/phase-stall"
import {
  AUTH_ROW,
  AUTH_VARIANTS,
  authEnvironment,
  awaitDelivered,
  brokerTrades,
  endBrokerTokens,
  expectAuthFirstSend,
  expectBrokerRecovered401,
  expectBrokerWaited429,
  expectOneCopyDelivered,
  expectOneKey,
  expectPlainFinal401,
  holderOf,
  type LogLine,
  runRolePublisherRow,
} from "@legion/test-fixtures/role-publishers-live"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import {
  createChannelEnvoyClient,
  createPhaseHookEndpoint,
  type PhaseHookEndpoint,
} from "../src/legion-phase-hook"

const makeDir = temporaryDirectories("role-publishers-claude-")
const refusedLine = "legion: the listener refused the architect notice; it is not published again"
const pendingLine = "legion: the architect was not told its worker is stalled"
const unclearedLine = "could not clear this session's ready_for_update mark"

test("the real listener decides the Claude channel reminder auth row", () =>
  runRolePublisherRow("claude-reminder", () => {
    const logs: LogLine<"debug" | "warn" | "error">[] = []
    const notices: { atMs: number; input: PublishInput }[] = []
    const attempts: { atMs: number; status: number }[] = []
    const workerReminders: { atMs: number; text: string }[] = []
    let endpoint: PhaseHookEndpoint | undefined
    return {
      evidence: () => ({ logs, notices, attempts, workerReminders }),
      cleanup: async () => {
        endpoint?.stop()
        forgetBrokerClients()
      },
      run: async (live) => {
        expect(live.row).toBe(AUTH_ROW)
        const directory = makeDir()
        const settings = await sessionEnvoySettings(
          { path: join(directory, "envoy.json"), error: null },
          authEnvironment(live, directory),
          { cwd: directory, nats: false, session: () => live.active.sourceSessionId },
        )
        if (!settings.enabled) throw new Error("the channel server's Envoy settings are disabled")
        if (live.scenario.variant === AUTH_VARIANTS.brokerRecovers401) {
          if (settings.credential === undefined)
            throw new Error("the broker case has no credential")
          await settings.credential.headers(
            "POST",
            `${settings.url}/v1/messages/publish`,
            live.active.sourceSessionId,
          )
          expect(await endBrokerTokens(live, live.active.sourceSessionId)).toBe(1)
        }
        // This is the factory runEnvoyChannelServer uses for the client passed into its endpoint.
        const client = createChannelEnvoyClient({
          url: settings.url,
          credential: settings.credential,
          fetch: async (input, init) => {
            const atMs = Date.now()
            const response = await fetch(input, init)
            attempts.push({ atMs, status: response.status })
            return response
          },
        })
        const claim: ClaimCapability = {
          sessionID: live.active.sourceSessionId,
          tree: "LEGION-9001",
          issue: "LEGION-9001",
          role: "implementer",
          claimToken: "legion-legion-legion-9001-implementer",
          generation: 1,
          secret: randomUUID(),
        }
        const stateFile = join(directory, "phase-stall.json")
        writeFileSync(stateFile, JSON.stringify({ state: "active", count: 1, reported: false }))
        const record = () => JSON.parse(readFileSync(stateFile, "utf8")) as PhaseStallEntry
        const boot = Promise.withResolvers<void>()
        endpoint = createPhaseHookEndpoint({
          stateFile,
          claim: () => claim,
          booted: boot.promise,
          firstTurnStarted: () => {},
          // The channel server's callback, for this case's source session, with the Dispatch state
          // in the case's own directory.
          sessionStateDirectory: () =>
            sessionDirectory(
              { DISPATCH_STATE_DIR: join(directory, "dispatch-state") },
              live.active.sourceSessionId,
            ),
          readOwed: async () => ({
            owes: true,
            work: "the live publisher proof",
            architect: live.active.role,
          }),
          reportActivity: async () => {},
          inbox: async (text) => {
            workerReminders.push({ atMs: Date.now(), text })
          },
          publish: (input) => {
            notices.push({ atMs: Date.now(), input })
            return client.publish(input)
          },
          env: {
            LEGION_PROJECT: "legion",
            LEGION_ROLE: "implementer",
            LEGION_STALL_ARCHITECT_AFTER: "2",
            LEGION_STALL_REMINDER_MS: "100",
            LEGION_STALL_RESUME_MS: "100",
          },
          log: {
            debug: (message, context) => logs.push({ level: "debug", message, context }),
            warn: (message, context) => logs.push({ level: "warn", message, context }),
            error: (message, context) => logs.push({ level: "error", message, context }),
          },
        })
        const hook = endpoint
        boot.resolve()
        await until("the first real channel-client refusal settles", () =>
          logs.some((line) => line.message === pendingLine || line.message === refusedLine),
        )
        const initial = await live.observed()
        expect(initial.sends).toHaveLength(1)
        expectAuthFirstSend(live, initial)
        const recovery =
          live.scenario.variant === AUTH_VARIANTS.brokerRecovers401 ||
          live.scenario.variant === AUTH_VARIANTS.brokerRecovers429
        const nextReminder = async () => {
          const before = workerReminders.length
          const prompt = workerReminders.at(-1)?.text
          if (prompt === undefined) throw new Error("the channel wrote no worker reminder")
          await hook.handle({ event: "UserPromptSubmit", prompt })
          const stop = { event: "Stop", lastAssistantMessage: "The proof still owes its work." }
          const answer = await hook.handle(stop)
          if ("decision" in answer) await hook.handle(stop)
          await until(
            "the channel queues the next worker reminder",
            () => workerReminders.length > before,
          )
        }
        if (recovery) {
          expect(record().reported).toBe(false)
          expect(logs.filter((line) => line.level === "error")).toEqual([])
          const key = record().reportKey
          expect(key).toBeDefined()
          await until("a permitted channel reminder stores its notice", async () => {
            await nextReminder()
            const saved = record()
            expect(saved.reportKey).toBe(key)
            if (saved.reportNotBefore !== undefined && Date.now() < saved.reportNotBefore) {
              expect(attempts).toHaveLength(1)
            }
            return saved.reported
          })
          await awaitDelivered(live)
          expectOneCopyDelivered(await live.observed(), holderOf(live))
        } else {
          expect(logs.filter((line) => line.message === refusedLine)).toHaveLength(1)
          expect(record().reported).toBe(true)
        }
        const sent = notices.length
        await nextReminder()
        expect(notices).toHaveLength(sent)
        expect(workerReminders.length).toBeGreaterThan(1)
        // Every variant has handled a `UserPromptSubmit` and its `Stop` by now, and the hook's
        // clear of the session's `ready_for_update` mark at each prompt logged no failure.
        expect(
          logs.filter((line) => line.level === "warn" && line.message.includes(unclearedLine)),
        ).toEqual([])
        const final = await live.observed()
        expectOneKey(live, final, notices, attempts)
        const trades = await brokerTrades(live, live.active.sourceSessionId)
        if (live.scenario.variant === AUTH_VARIANTS.brokerRecovers401)
          expectBrokerRecovered401(final, trades)
        else if (live.scenario.variant === AUTH_VARIANTS.brokerRecovers429)
          expectBrokerWaited429(final, trades)
        else if (live.scenario.variant === AUTH_VARIANTS.brokerFinal403) {
          expect(final.sends.map((send) => send.status)).toEqual([403])
          expect(final.sends[0]?.code).toBe("capability")
          expect(trades.map((trade) => trade.ended)).toEqual([false])
          expect(final.stored).toEqual([])
          expect(final.delivered).toEqual([])
        } else expectPlainFinal401(final, trades)
        return final
      },
    }
  }))
