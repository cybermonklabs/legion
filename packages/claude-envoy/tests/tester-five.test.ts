import { describe, expect, test } from "bun:test"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  act,
  type ClaudeProduct,
  choicesOf,
  started,
  stopped,
  useScheduledClaude,
} from "./scheduled-claude"

mockScheduledFileSystem(() => undefined)
mockScheduledFileWatch()
mockScheduledTimers()
const { startChannelSession } = await import("../src/envoy-channel-server")
const { SessionIdentity } = await import("../src/session-identity")
const product: ClaudeProduct = {
  startChannelSession,
  identity: (sessionID) => new SessionIdentity(sessionID, "/tmp"),
}

isolatePaneEnvironment()

const scratchState = useScratchState()
const scheduledClaude = useScheduledClaude()

const UNSUBSCRIBE = "http://listener/v1/interests/unsubscribe"
const givesBack = ({ op, topics }: Arrival): boolean =>
  op === "unsubscribe" && topics.some((topic) => topic.startsWith("notifications.role."))

describe("a role that a Claude session gives up", () => {
  test.each([
    ["a 408", 408],
    ["a 429 after a try without an answer", 429],
    ["a 503", 503],
  ] as const)(
    "is held by the session that took it back, when its old hand-back lands late and the repeat ended with %s",
    async (_, status) => {
      const sessionID = `ses_five_claude_${status}`
      const model = createListenerModel()
      const handBacks: string[] = []
      let instance = ""
      const listener: ListenerModel = {
        ...model,
        fetchFor: (process) => {
          const inner = model.fetchFor(process)
          return Object.assign(
            (...[input, init]: Parameters<typeof fetch>) => {
              const body = typeof init?.body === "string" ? init.body : ""
              instance ||= /"client_instance_id":"([^"]+)"/.exec(body)?.[1] ?? ""
              if (String(input).endsWith("/unsubscribe") && body.includes("notifications.role."))
                handBacks.push(body)
              return inner(input, init)
            },
            { preconnect: fetch.preconnect },
          )
        },
      }
      const { scheduler, start } = scheduledClaude(listener, { seed: 601, product })
      const first = start("p1", { offset: 1_000 })
      const session = await started(scheduler, first, scratchState(), sessionID)
      const onItsClock = <T>(what: string, pending: Promise<T>): Promise<T> =>
        scheduler.drive(
          `p1's ${what}`,
          pending,
          (choice) => choice.kind === "advance" || choicesOf("p1", "write", "timer")(choice),
        )
      let claims = 0
      const claim = async (role: string): Promise<boolean> => {
        claims += 1
        const { pending } = await act(scheduler, first, `claim-${claims}-${role}`, () =>
          session.whileClaiming(role, async () => {
            const answer = await first.client.setRole({
              sessionID,
              role,
              clientInstanceID: instance,
            })
            if (!answer.claimed) throw new Error(`held by ${answer.holder}`)
            await session.rememberRole(role, undefined, answer.holderEpoch)
          }),
        )
        return await onItsClock(
          `claim of ${role}`,
          pending.then(
            () => true,
            () => false,
          ),
        )
      }
      const late = (body: string) =>
        listener.fetchFor("late")(UNSUBSCRIBE, { method: "POST", body })
      let answer: "none" | "status" | "real" = "none"
      let tries = 0
      listener.holdEvery(givesBack, "before-apply", (hold) => {
        if (answer === "real") return hold.release()
        tries += 1
        if (answer === "none" || (status === 429 && tries === 1)) return hold.drop()
        hold.fail(status)
      })
      try {
        expect(await claim("alpha")).toBe(true)
        expect(await claim("writer")).toBe(true)
        for (let each = 0; each < 3 && handBacks.length === 0; each += 1) {
          await onItsClock(
            "wait",
            new Promise((resolve) => first.process.run(() => setTimeout(resolve, 95_000))),
          )
        }
        const old = handBacks.length
        answer = "status"
        tries = 0
        const isClaimedWhileOpen = await claim("alpha")
        const open = handBacks.slice()
        for (const body of open) await late(body)
        answer = "real"
        if (!isClaimedWhileOpen) expect(await claim("alpha")).toBe(true)
        for (const body of open) await late(body)

        expect({
          hadHandBack: old > 0,
          hadRepeat: open.length > old,
          isClaimedWhileOpen,
          holder: listener.roleClaim("alpha")?.holder,
        }).toEqual({
          hadHandBack: true,
          hadRepeat: true,
          isClaimedWhileOpen: false,
          holder: sessionID,
        })
      } finally {
        answer = "real"
        await stopped(scheduler, first, session)
      }
    },
  )
})
