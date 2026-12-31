import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { ConfirmedOutcome } from "@legion/envoy-client/host/records"
import type { ClaudeRecordRuntime } from "../claude-record-delivery"
import type { CodexInboxItem } from "./codex-inbox"

async function itemOf(
  runtime: ClaudeRecordRuntime,
  item: CodexInboxItem,
  identity: HandledIdentity,
): Promise<CodexInboxItem> {
  if (item.identity === undefined) {
    const content = await runtime.card(identity, item.content)
    return { ...item, content, cardIdentity: identity, cameBy: "session" }
  }
  const { take } = item
  return {
    ...item,
    identity,
    cameBy: "session",
    ...(take === undefined ? {} : { take: { ...take, sessionId: identity.sessionId } }),
  }
}

export function giveMovedMessage(
  runtime: ClaudeRecordRuntime,
  item: CodexInboxItem,
  identity: HandledIdentity,
  deliver: (item: CodexInboxItem) => Promise<void>,
): Promise<void> {
  const given = Promise.withResolvers<void>()
  const { effect } = runtime.deliver({
    identity,
    effect: () => {
      const admitted = Promise.withResolvers<void>()
      const shown = (async (): Promise<ConfirmedOutcome> => {
        const handed = deliver(await itemOf(runtime, item, identity))
        admitted.resolve()
        await handed
        given.resolve()
        runtime.rowsChanged()
        return {
          kind: "conversation",
          shown: true,
          effect: await runtime.row(identity, () => undefined),
        }
      })()
      shown.catch(admitted.reject)
      return { admitted: admitted.promise, effect: shown }
    },
  })
  effect.then(() => given.resolve(), given.reject)
  return given.promise
}
