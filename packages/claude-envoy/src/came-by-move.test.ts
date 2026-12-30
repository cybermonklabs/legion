import { expect, test } from "bun:test"
import { legacyAgentSubject, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { cameByMove } from "./came-by-move"

const LEFT = "ses_left"
const OWN = "ses_own"

test.each([
  ["the session's own mail", {}, undefined, false],
  ["a role's mail", { topic: `${ROLE_TOPIC_PREFIX}team.keeper` }, undefined, true],
  ["mail to the holder of a role", { role: "team.keeper" }, undefined, true],
  ["mail that was first the left session's", {}, legacyAgentSubject(LEFT), true],
  ["mail that names the left session's project", {}, `notifications.agent.CORE.${LEFT}`, true],
  ["the left session's Dispatch mail", {}, `notifications.dispatch.agent.CORE.${LEFT}`, true],
  ["the session's own Dispatch mail", {}, `notifications.dispatch.agent.CORE.${OWN}`, false],
  ["a post on a topic", { topic: "notifications.dispatch.issue.CORE-1.message" }, undefined, false],
])("%s says whether it came by a move", (_, fields, scopeSubject, expected) => {
  const envelope = {
    event_id: "evt-one",
    source: "agent",
    topic: legacyAgentSubject(OWN),
    payload_summary: "The build is green.",
    ...fields,
  }
  const rendered = renderInbound(JSON.stringify(envelope), OWN, envelope.topic)
  expect(cameByMove(rendered, { scopeSubject }, OWN)).toBe(expected)
})
