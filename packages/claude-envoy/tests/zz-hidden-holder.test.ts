import { expect, test } from "bun:test"
import { lostRoleText } from "@legion/envoy-client/tool-contract"
import { createEnvoyClient, EnvoyApiError, UNNAMED_HOLDER } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { roleListener } from "./role-listener"

isolatePaneEnvironment()

const scratchState = useScratchState()

test.each([
  ["names", false],
  ["hides", true],
] as const)(
  "zz the agent is told once of a role that another session took, where the listener %s its holder",
  async (_, isHidden) => {
    useRowGuard(30_000)
    const listener = roleListener("ses_current")
    let isTaken = false
    const refusing = createEnvoyClient({
      baseUrl: "http://envoy.test",
      fetch: async () =>
        Response.json(
          { error: "role architect is held by another session", role: "architect" },
          { status: 409 },
        ),
    })
    const { session, notices, take } = await listener.start(scratchState(), "instance-one", {
      heartbeatMs: 25,
      client: {
        ...listener.client,
        setRole: (input) => (isTaken && isHidden ? refusing : listener.client).setRole(input),
        getRole: async (role) => {
          if (!isTaken || !isHidden) return await listener.client.getRole(role)
          throw new EnvoyApiError({
            method: "GET",
            url: `http://envoy.test/v1/roles/${role}`,
            status: 404,
            responseBody: JSON.stringify({ error: "no session holds role architect" }),
          })
        },
      },
    })
    try {
      await take("architect")
      isTaken = true
      listener.give("architect", { session: "ses_other", instance: "other-process" })
      await listener.heartbeats()
      await listener.heartbeats()
      const told = notices.filter((notice) => notice.includes("architect"))
      console.log(`zz hidden=${isHidden} role=${session.role()} told=${JSON.stringify(told)}`)
      expect(told).toEqual([
        expect.stringContaining(
          lostRoleText("architect", isHidden ? UNNAMED_HOLDER : "ses_other"),
        ),
      ])
      expect(session.role()).toBe("none")
    } finally {
      await session.shutdown()
    }
  },
)
