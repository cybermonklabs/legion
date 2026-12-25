import { writeSync } from "node:fs"
import { DELIVERY_CAPABILITIES, legacyAgentSubject } from "@legion/contracts"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import {
  sessionConfigFile,
  sessionDispatchSettings,
  sessionEnvoySettings,
} from "@legion/envoy-client/session-settings"
import { createEnvoyClient, newClientInstanceID } from "@legion/envoy-client/transport"
import { z } from "zod"
import {
  name as CODEX_PACKAGE_NAME,
  version as CODEX_PACKAGE_VERSION,
} from "../codex/package.json" with { type: "json" }
import { CODEX_ENVOY_USER_AGENT, codexDispatchClient } from "../src/codex/codex-server"
import {
  CODEX_ADMISSION_REFUSAL,
  codexCommandRefusal,
  createCodexUserTurnRouter,
} from "../src/codex/codex-user-turns"
import { createChannelDelivery, postDispatchReply } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"

const Arguments = z.union([
  z.tuple([
    z.literal("take"),
    z.string().min(1),
    z.string().min(1),
    z.coerce.number().int().positive(),
  ]),
  z.tuple([
    z.literal("resume"),
    z.string().min(1),
    z.string().min(1),
    z.enum(["ready", "untrusted"]),
    z.coerce.number().int().positive(),
  ]),
])
const parsed = Arguments.safeParse(process.argv.slice(2))
if (!parsed.success)
  throw new Error(
    "usage: codex-served-recovery.ts take <session> <state directory> <heartbeat ms> | resume <session> <state directory> <ready|untrusted> <heartbeat ms>",
  )
const args = parsed.data
const [, session, stateDirectory] = args
const ready = args[0] === "take" || args[3] === "ready"

const emit = (record: object): void => {
  writeSync(1, `${JSON.stringify(record)}\n`)
}
const warn = (text: string): void => emit({ kind: "warning", text })

const cwd = process.cwd()
const configFile = sessionConfigFile("codex", process.env)
const envoy = await sessionEnvoySettings(configFile, process.env, { cwd, nats: false })
if (!envoy.enabled) throw new Error(`Envoy is off: ${envoy.error ?? envoy.notice}`)
const listener = createEnvoyClient({
  baseUrl: envoy.url,
  credential: envoy.credential,
  fetch: globalThis.fetch,
})
const clientInstanceID = newClientInstanceID()
const register = () =>
  listener.subscribe({
    sessionID: session,
    directory: cwd,
    topics: [legacyAgentSubject(session)],
    port: 0,
    title: "",
    capabilities: DELIVERY_CAPABILITIES,
    driving: false,
    selfSubscribed: true,
    clientInstanceID,
    plugin: { name: CODEX_PACKAGE_NAME, version: CODEX_PACKAGE_VERSION },
    delivery: { consumer: true, epoch: clientInstanceID },
  })

const file = userTurnStateFile(stateDirectory, session)
const state = userTurnState(file, await readUserTurnState(file))
const router = createCodexUserTurnRouter({
  taken: async () => undefined,
  sessionId: () => session,
  state,
  dispatch: async (ms) => {
    const active = activeDispatchSettings(
      (await sessionDispatchSettings(configFile, process.env, { cwd })).dispatch,
    )
    return active === null ? undefined : codexDispatchClient(active, ms)
  },
  reply: (delivery, result, acceptingSessionId) =>
    postDispatchReply(
      { id: session, directory: cwd },
      configFile,
      delivery,
      result,
      CODEX_ENVOY_USER_AGENT,
      acceptingSessionId,
    ),
  deliver: (item) => {
    emit({ kind: "queue-called", messageId: item.dispatchMessageId })
    return args[0] === "take" ? new Promise<void>(() => undefined) : Promise.resolve()
  },
  ask: async () => {
    throw new Error("this proof sends no BTW")
  },
  expect: () => undefined,
  nativeAdmission: { ready: () => ready, held: () => false },
  warn,
  log: (text) => emit({ kind: "log", text }),
})

await register()
emit({
  kind: "registered",
  session,
  pid: process.pid,
  subject: legacyAgentSubject(session),
  commandRefusal: codexCommandRefusal().body,
  admissionRefusal: CODEX_ADMISSION_REFUSAL,
})

const heartbeats = async (heartbeatMs: number): Promise<never> => {
  for (let pass = 1; ; pass++) {
    await router.recover()
    emit({
      kind: "recovered",
      pass,
      reservations: state.receiptAttempts().length,
      unansweredCommands: state.unansweredCommands().length,
    })
    await Bun.sleep(heartbeatMs)
    await register()
  }
}

if (args[0] === "take") {
  const beating = heartbeats(args[3])
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(session, cwd),
    notifier: {
      notification: async () => emit({ kind: "card" }),
    },
    reply: (target, result, recipient) =>
      postDispatchReply(
        { id: recipient, directory: cwd },
        configFile,
        target,
        result,
        CODEX_ENVOY_USER_AGENT,
      ),
    routing: () => ({ router, state }),
    stderr: (line) => warn(line.trimEnd()),
  })
  const Frame = z.object({ subject: z.string().min(1), raw: z.string().min(1) })
  for await (const line of console) {
    const result = await delivery.enqueue(Frame.parse(JSON.parse(line)), {
      isOpen: () => true,
      started: () => undefined,
      replyOnClose: () => undefined,
    })
    emit({ kind: "handed-off", result: typeof result === "boolean" ? result : "settlement" })
    break
  }
  await beating
} else await heartbeats(args[4])
