import { roleTopic, topicForms } from "@legion/contracts"

export type CameBy = "session" | { readonly roleTopic: string }

export function isMovedFrom(role: string | undefined, by: CameBy): boolean {
  if (by === "session") return true
  return role !== undefined && topicForms(by.roleTopic).includes(roleTopic(role))
}
