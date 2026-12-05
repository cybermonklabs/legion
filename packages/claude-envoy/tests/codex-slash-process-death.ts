// Driven by TestCodexSlashProcessDeathExpiresAndRecoversItsRefusal in Dispatch's API tests.
// This is the real Codex router, persistent state, accept client and refusal client in a child.
import { bearerCredential } from "@legion/envoy-client/bearer"
import { renderInbound } from "@legion/envoy-client/delivery"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { readUserTurnState, userTurnState } from "../src/user-turn-state"

const [url, messageId, file, mode] = process.argv.slice(2)
if (!url || !messageId || !file || !mode)
  throw new Error("URL, message id, state file and mode are required")
const token = process.env["TEST_DISPATCH_TOKEN"]
if (!token) throw new Error("TEST_DISPATCH_TOKEN is required")
const client = new DispatchClient(url, bearerCredential(token), fetch)
const state = userTurnState(file, await readUserTurnState(file))
const router = createCodexUserTurnRouter({
  sessionId: () => "s1",
  state,
  dispatch: async () => client,
  nativeAdmission: { ready: () => true, held: () => false },
  reply: async (delivery, result) => {
    await client.messageReply(delivery.id, {
      actor: { kind: "session", id: "s1" },
      attempt: delivery.attempt,
      ...result,
    })
  },
  deliver: async () => {
    throw new Error("a slash refusal must not enter Codex's queue")
  },
  ask: async () => {
    throw new Error("a slash refusal must not ask a model")
  },
  expect: () => {
    throw new Error("a slash refusal must not expect a native user turn")
  },
  warn: (text) => process.stderr.write(`${text}\n`),
})
if (mode === "recover") {
  await router.recover?.()
  if (state.unansweredCommands().length !== 0) throw new Error("the resumed refusal did not commit")
} else {
  const subject = "notifications.agent.s1"
  const rendered = renderInbound(
    JSON.stringify({
      event_id: "codex-slash-process-death",
      source: "dispatch",
      source_event_id: messageId,
      topic: subject,
      issued_at: Date.now(),
      payload_summary: "/unknown-command",
      payload: JSON.stringify({
        delivery: { attempt: 1, mode: "steer" },
        event: {
          type: "message.created",
          actor: { kind: "user", id: "alice" },
          issue_key: null,
          payload: {
            id: messageId,
            issue_key: null,
            author: { kind: "user", id: "alice" },
            body: "/unknown-command",
            target: "session:s1",
            in_reply_to: null,
            deliveries: [],
            created_at: new Date().toISOString(),
          },
        },
      }),
    }),
    "s1",
    subject,
  )
  const prepared = await router.prepare(
    rendered,
    () => undefined,
    () => undefined,
  )
  if (prepared?.acceptedKind !== "command")
    throw new Error("Codex prepare did not take its real slash branch")
  const key = `${messageId}#1`
  await state.queueCommand(key)
  await state.startCommand(
    key,
    () => undefined,
    () => {
      prepared.handoff()
    },
  )
  // Dispatch's HTTP hold keeps the refusal in flight. The parent kills this process there.
  await new Promise<void>(() => undefined)
}
