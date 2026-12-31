import { expect, test } from "bun:test"
import { legacyAgentSubject, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { cameBy, isMovedFrom } from "./came-by-move"

const LEFT = "ses_left"
const OWN = "ses_own"
const ROLE_TOPIC = `${ROLE_TOPIC_PREFIX}team.keeper`
const BY_ROLE = { roleTopic: ROLE_TOPIC }

test.each([
  ["the session's own mail", {}, undefined, undefined],
  ["a role's mail", { topic: ROLE_TOPIC }, undefined, BY_ROLE],
  ["mail to the holder of a role", { role: "team.keeper" }, undefined, BY_ROLE],
  ["mail that was first the left session's", {}, legacyAgentSubject(LEFT), "session"],
  [
    "a role's mail that the left session had",
    { topic: ROLE_TOPIC },
    legacyAgentSubject(LEFT),
    "session",
  ],
  ["mail that names the left session's project", {}, `notifications.agent.CORE.${LEFT}`, "session"],
  ["the left session's Dispatch mail", {}, `notifications.dispatch.agent.CORE.${LEFT}`, "session"],
  ["the session's own Dispatch mail", {}, `notifications.dispatch.agent.CORE.${OWN}`, undefined],
  [
    "a post on a topic",
    { topic: "notifications.dispatch.issue.CORE-1.message" },
    undefined,
    undefined,
  ],
] as const)("%s says by which move it came", (_, fields, scopeSubject, expected) => {
  const envelope = {
    event_id: "evt-one",
    source: "agent",
    topic: legacyAgentSubject(OWN),
    payload_summary: "The build is green.",
    ...fields,
  }
  const rendered = renderInbound(JSON.stringify(envelope), OWN, envelope.topic)
  expect(cameBy(rendered, { scopeSubject }, OWN)).toEqual(expected)
})

test.each([
  ["the left session's own mail, where it held no role", undefined, "session", true],
  ["mail of the role that it held", "team.keeper", BY_ROLE, true],
  ["mail of another role", "team.other", BY_ROLE, false],
  ["a role's mail, where it held none", undefined, BY_ROLE, false],
] as const)("the left session may have had %s", (_, role, by, expected) => {
  expect(isMovedFrom(role, by)).toBe(expected)
})
