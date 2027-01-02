import { expect } from "bun:test"
import { appendFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import type { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { until } from "@legion/test-fixtures/wait"
import type { recordingClient } from "./channel-session-harness"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"
import { agentMail, type NativeRun, startNative, startSession } from "./native-session"
import { StandInEnvoy } from "./stand-in-envoy"
import { Machine, MESSAGE, personMail, SESSION } from "./stopped-session"

export const TEAM_TOPIC = "notifications.team.platform.all"
export const OTHER_TEAM_TOPIC = "notifications.team.release"
export const ISSUE_TOPIC = "notifications.dispatch.issue.CORE-1.>"
export const QUESTION = "99999999-9999-4999-8999-999999999999"
export const REMOVAL = "66666666-6666-4666-8666-666666666666"
const LATER_QUESTIONS = 10

export type Replies = RecordedDispatch["replies"]

export async function relayOpens({ relays }: StandInEnvoy): Promise<void> {
  await until("the relay to open", () =>
    relays.some(({ subscriptions }) => subscriptions.has(deliverSubject(SESSION))),
  )
}

export async function ended(machine: Machine, message: string): Promise<void> {
  await until("the records to have the message's end", async () =>
    (await machine.completions()).some(({ identity }) => identity.person?.id === message),
  )
}

interface CardPath {
  readonly path: string
  readonly start: (
    machine: Machine,
    options?: Pick<
      NonNullable<Parameters<typeof startNative>[0]>,
      "claudeVersion" | "command" | "lateRowMs"
    >,
  ) => Promise<NativeRun>
  readonly give: (
    run: NativeRun,
    raw: string,
    time?: number,
    seq?: number,
  ) => () => Promise<unknown>
  readonly shown: string
  readonly givenBack: string
}

export const CARD_PATHS: readonly CardPath[] = [
  {
    path: "the relay",
    async start(machine, options = {}) {
      const run = await startSession({ ...options, envoy: new StandInEnvoy("legacy"), machine })
      await relayOpens(run.envoy)
      return run
    },
    give({ envoy }, raw, time = 1, seq = 1) {
      const reply = `_INBOX.time-${time}`
      const subject = legacyAgentSubject(SESSION)
      envoy.relay.emitRelay(SESSION, { subject, seq, raw, reply, delivered: time })
      return () => envoy.relay.settled(reply)
    },
    shown: "done",
    givenBack: "nak",
  },
  {
    path: "the native path",
    start: (machine, options = {}) => startNative({ ...options, machine }),
    give({ envoy }, raw, _time = 1, seq = 1) {
      const word = envoy.library.give(`m-${seq}`, raw)
      return () => word
    },
    shown: "handled",
    givenBack: "not-now",
  },
]

export const answersOf = ({ dispatch }: Machine): readonly unknown[] =>
  dispatch.replies.map(({ body }) => body["body"])

export const asksOf = ({ envoy }: NativeRun): readonly string[] =>
  envoy.library.changes.map(({ kind, topic }) => `${kind} ${topic}`)

export async function toldBy({ envoy, machine, process }: NativeRun): Promise<Replies> {
  const { dispatch } = process
  const told = (): Replies => dispatch.replies.filter(({ path }) => path.includes(MESSAGE))
  for (let later = 0; later < LATER_QUESTIONS && told().length === 0; later += 1) {
    const id = crypto.randomUUID()
    const question = personMail({ id, mode: "btw" })
    dispatch.stores(question)
    expect(await envoy.library.give(id, question)).toBe("handled")
    await ended(machine, id)
  }
  return told()
}

export async function appendRow(
  machine: Machine,
  row: Readonly<Record<string, unknown>> & { readonly type: string },
): Promise<void> {
  const message = { role: row.type, content: "a row of the conversation" }
  const line = JSON.stringify({ ...row, sessionId: SESSION, message })
  await appendFile(machine.transcript(SESSION), `${line}\n`)
}

export async function unlistedMachine(): Promise<Machine> {
  const machine = await new Machine().create()
  await appendRow(machine, { type: "user", uuid: "earlier", parentUuid: null })
  return machine
}

export async function startUnlisted(
  options: { readonly client?: ReturnType<typeof recordingClient> } = {},
): Promise<NativeRun> {
  const native = await startNative({ ...options, machine: await unlistedMachine() })
  expect(await native.envoy.library.options.host.wholeList()).toBe("not-known")
  return native
}

export function removalNotice(topics = [ISSUE_MESSAGE_TOPIC], askedAt = Date.now()): string {
  const by = { kind: "user", id: "alice" }
  return agentMail("card-removal", {
    event_id: REMOVAL,
    source: "dispatch",
    payload: JSON.stringify({
      issue_key: "CORE-1",
      type: "subscription.removed",
      created_at: new Date(askedAt).toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: SESSION, by, topics },
    }),
  })
}
