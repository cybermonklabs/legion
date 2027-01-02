import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export function absenceUnknownScenario(): Scenario {
  const shell = shellScenario();
  const lastSeen = Date.now() - 24 * 60_000;
  return {
    ...shell,
    description: "the Agents page while Dispatch cannot tell that an agent stopped",
    start: "/agents",
    world: {
      ...shell.world,
      absenceUnknown: true,
      agentSessions: shell.world.agentSessions.map((session) =>
        session.state === "live" ? session : { ...session, last_seen: lastSeen }
      ),
    },
  };
}
