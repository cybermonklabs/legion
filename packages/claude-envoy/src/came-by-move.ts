import { ROLE_TOPIC_PREFIX, roleTopic, topicForms } from "@legion/contracts"
import type { RenderInboundResult } from "@legion/envoy-client/delivery"

export type CameBy = "session" | { readonly roleTopic: string }

export function cameBy({
  envelope,
}: Pick<RenderInboundResult, "envelope">): { readonly roleTopic: string } | undefined {
  const topic = envelope?.topic
  if (topic?.startsWith(ROLE_TOPIC_PREFIX) === true) return { roleTopic: topic }
  const mark = envelope?.["role"]
  return typeof mark === "string" && mark !== "" ? { roleTopic: roleTopic(mark) } : undefined
}

export function isMovedFrom(role: string | undefined, by: CameBy): boolean {
  if (by === "session") return true
  return role !== undefined && topicForms(by.roleTopic).includes(roleTopic(role))
}
