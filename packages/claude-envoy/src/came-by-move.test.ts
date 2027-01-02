import { expect, test } from "bun:test"
import { legacyAgentSubject, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { cameBy, isMovedFrom } from "./came-by-move"

const OWN = "ses_own"
const ROLE_TOPIC = `${ROLE_TOPIC_PREFIX}team.keeper`
const BY_ROLE = { roleTopic: ROLE_TOPIC }

test.each([
  ["the session's own mail", {}, undefined],
  ["a role's mail", { topic: ROLE_TOPIC }, BY_ROLE],
  ["mail to the holder of a role", { role: "team.keeper" }, BY_ROLE],
  ["a post on a topic", { topic: "notifications.dispatch.issue.CORE-1.message" }, undefined],
] as const)("%s says by which role it came", (_, fields, expected) => {
  const envelope = {
    event_id: "evt-one",
    source: "agent",
    topic: legacyAgentSubject(OWN),
    payload_summary: "The build is green.",
    ...fields,
  }
  expect(cameBy(renderInbound(JSON.stringify(envelope), OWN, envelope.topic))).toEqual(expected)
})

test.each([
  ["the left session's own mail, where it held no role", undefined, "session", true],
  ["mail of the role that it held", "team.keeper", BY_ROLE, true],
  ["mail of another role", "team.other", BY_ROLE, false],
  ["a role's mail, where it held none", undefined, BY_ROLE, false],
] as const)("the left session may have had %s", (_, role, by, expected) => {
  expect(isMovedFrom(role, by)).toBe(expected)
})
