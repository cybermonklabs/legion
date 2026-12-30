import {
  AGENT_TOPIC_PREFIX,
  perSessionForm,
  ROLE_TOPIC_PREFIX,
  roleTopic,
  topicForms,
} from "@legion/contracts"
import type { RenderInboundResult } from "@legion/envoy-client/delivery"
import { isOwnSubject } from "@legion/envoy-client/host/follows"
import type { RelayFrame } from "@legion/envoy-client/relay-frame"

export type CameBy = "session" | { readonly roleTopic: string }

const namesSession = (subject: string): boolean =>
  subject.startsWith(AGENT_TOPIC_PREFIX) || perSessionForm(subject) !== undefined

export function cameBy(
  { envelope }: Pick<RenderInboundResult, "envelope">,
  frame: Pick<RelayFrame, "scopeSubject"> | undefined,
  sessionId: string,
): CameBy | undefined {
  const scope = frame?.scopeSubject
  if (scope !== undefined && namesSession(scope) && !isOwnSubject(sessionId, scope)) {
    return "session"
  }
  const topic = envelope?.topic
  if (topic?.startsWith(ROLE_TOPIC_PREFIX) === true) return { roleTopic: topic }
  const mark = envelope?.["role"]
  return typeof mark === "string" && mark !== "" ? { roleTopic: roleTopic(mark) } : undefined
}

export function isMovedFrom(role: string | undefined, by: CameBy): boolean {
  if (by === "session" || process.env["LEGION_CONTROL"] === "a2") return true
  return role !== undefined && topicForms(by.roleTopic).includes(roleTopic(role))
}
