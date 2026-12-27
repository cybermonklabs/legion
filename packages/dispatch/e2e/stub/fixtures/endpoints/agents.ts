import { answers, type Endpoint } from "../endpoint";

/** What the machine pages read: the registry's sessions, the asks waiting on each, and the pods a
 *  session may run in. The recorded path never answered the pods read, so every row that reached
 *  it listed it as a known miss; here it is answered from the world. */
export const agentEndpoints: readonly Endpoint[] = [
  {
    answer: (world) => answers(world.agentSessions),
    method: "GET",
    path: "/api/v1/agents",
  },
  {
    answer: (world) => answers({ sessions: world.asksBySession }),
    method: "GET",
    path: "/api/v1/me/asks/by-session",
  },
  {
    answer: (world) =>
      answers({ items: world.pods, limit: 100, offset: 0, total: world.pods.length }),
    method: "GET",
    path: "/api/v1/agents/pods",
    queries: ["id"],
  },
];
