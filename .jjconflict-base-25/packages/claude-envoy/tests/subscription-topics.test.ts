import { expect, test } from "bun:test"
import { subscriptionTopics } from "../src/subscription-topics"

test("subscribes to the session route without additional topics", () => {
  expect(subscriptionTopics({ sessionId: "claude-qa", additionalTopics: undefined })).toEqual([
    "notifications.agent.claude-qa",
  ])
})

test("adds configured topics and wildcard bases without duplicates", () => {
  const topics = subscriptionTopics({
    sessionId: "claude-qa",
    additionalTopics: " notifications.role.qa, team.Bridge.>, , team.Bridge ",
  })
  expect([...topics].sort()).toEqual([
    "notifications.agent.claude-qa",
    "notifications.role.qa",
    "team.Bridge",
    "team.Bridge.>",
  ])
})
