import { AGENT_TOPIC_PREFIX, perSessionForm, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import type { RenderInboundResult } from "@legion/envoy-client/delivery"
import type { RelayFrame } from "@legion/envoy-client/relay-frame"

const sessionNamedBy = (subject: string): string | undefined =>
  subject.startsWith(AGENT_TOPIC_PREFIX)
    ? subject.slice(subject.lastIndexOf(".") + 1)
    : perSessionForm(subject)?.session

export function cameByMove(
  { envelope }: Pick<RenderInboundResult, "envelope">,
  frame: Pick<RelayFrame, "scopeSubject"> | undefined,
  sessionId: string,
): boolean {
  if (envelope?.topic?.startsWith(ROLE_TOPIC_PREFIX) === true) return true
  const mark = envelope?.["role"]
  if (typeof mark === "string" && mark !== "") return true
  const scope = frame?.scopeSubject
  const first = scope === undefined ? undefined : sessionNamedBy(scope)
  return first !== undefined && first !== sessionId
}
