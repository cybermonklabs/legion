import { expect, test } from "bun:test"
import { ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { isMovedFrom } from "./came-by-move"

const ROLE_TOPIC = `${ROLE_TOPIC_PREFIX}team.keeper`
const BY_ROLE = { roleTopic: ROLE_TOPIC }

test.each([
  ["the left session's own mail, where it held no role", undefined, "session", true],
  ["mail of the role that it held", "team.keeper", BY_ROLE, true],
  ["mail of another role", "team.other", BY_ROLE, false],
  ["a role's mail, where it held none", undefined, BY_ROLE, false],
] as const)("the left session may have had %s", (_, role, by, expected) => {
  expect(isMovedFrom(role, by)).toBe(expected)
})
