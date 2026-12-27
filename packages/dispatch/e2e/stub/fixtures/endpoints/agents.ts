import { answers, type Endpoint } from "../endpoint";
import { openAsks, type World } from "../world";

function bySession(world: World) {
  const sessions = new Map<string, Set<string>>();
  const waiting = new Map<string, number>();
  for (const ask of openAsks(world)) {
    if (ask.author.kind !== "session") continue;
    sessions.set(ask.author.id, (sessions.get(ask.author.id) ?? new Set()).add(ask.issue.key));
    waiting.set(ask.author.id, (waiting.get(ask.author.id) ?? 0) + 1);
  }
  return [...sessions].map(([session_id, keys]) => ({
    issue_keys: [...keys].sort(),
    session_id,
    waiting_on_agent: 0,
    waiting_on_you: waiting.get(session_id) ?? 0,
  }));
}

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
    answer: (world) => answers({ sessions: bySession(world) }),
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
