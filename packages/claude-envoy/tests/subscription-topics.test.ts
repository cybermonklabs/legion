import { expect, test } from "bun:test"

test("includes the session route and configured topic patterns", async () => {
  const module = await import("../src/subscription-topics")
  const candidate = Reflect.get(module, "subscriptionTopics")

  const output =
    typeof candidate === "function"
      ? candidate({
          sessionId: "claude-qa",
          additionalTopics: "notifications.role.qa, team.bridge.>",
        })
      : undefined

  expect(output).toEqual([
    "notifications.agent.claude-qa",
    "notifications.role.qa",
    "team.bridge",
    "team.bridge.>",
  ])
})
