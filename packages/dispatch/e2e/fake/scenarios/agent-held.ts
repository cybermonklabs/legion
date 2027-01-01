import type { MessageWithTrees } from "../../../web/src/api/types";
import { answers, type Endpoint } from "../endpoint";
import { agentConversation, sessionMessage } from "../endpoints/agent-messages";
import { agentEndpoints, agentStates } from "../endpoints/agents";
import { shellEndpoints } from "../endpoints/shell";
import { myInbox } from "../endpoints/threads";
import { agentSession, person, world } from "../world";
import type { Scenario } from "./scenario";

const PLANNER = agentSession({
  capabilities: ["steer"],
  dir: "/work/src/app",
  held_messages: { count: 3, reason: "turn_running" },
  host: "pod-planner",
  session_id: "01a2c0de-0000-7000-8000-000000000011",
  title: "Planner",
});

export function agentHeldScenario(): Scenario {
  const sent: MessageWithTrees[] = [];
  const send: Endpoint = {
    answer: (_world, ask) => {
      const { body = "" } = JSON.parse(String(ask.body ?? "{}")) as { body?: string };
      const id = `019a2c01-0000-7000-8000-${String(sent.length + 1).padStart(12, "0")}`;
      const message = sessionMessage({
        at: new Date().toISOString(),
        attempts: [{ envelope_id: `envelope-${id}` }],
        author: { id: "alice", kind: "user", proven: true },
        body,
        id,
        session: PLANNER.session_id,
      });
      sent.push(message);
      return answers(message, 201);
    },
    method: "POST",
    path: "/api/v1/agents/{session_id}/messages",
  };
  return {
    description:
      "a live agent busy in a turn that holds three messages; a Send here says why it waits",
    endpoints: [
      send,
      agentConversation(() => sent.map((message) => ({ message, replies: [] }))),
      myInbox,
      ...shellEndpoints,
      ...agentEndpoints,
      agentStates,
    ],
    start: `/agents/${PLANNER.session_id}/live`,
    world: world({
      agentSessions: [PLANNER],
      at: new Date().toISOString(),
      signedInAs: person("alice"),
    }),
  };
}
