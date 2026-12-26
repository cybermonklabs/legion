import { answers, type Endpoint } from "../endpoint";

/** The reads every signed-in page sends before it draws anything of its own. One file answers
 *  them for every row, which is the point: a change here is one file, not one recording a row. */
export const shellEndpoints: readonly Endpoint[] = [
  {
    answer: (world) => answers({ event_head: "0", kind: "user", login: world.signedInAs.login }),
    method: "GET",
    path: "/auth/whoami",
  },
  {
    answer: (world, ask) =>
      answers({
        as_of: world.at,
        limit: Number(ask.query.get("limit") ?? 0),
        offset: 0,
        rows: [],
        total: 0,
      }),
    method: "GET",
    path: "/api/v1/me/replies",
    queries: ["kind", "limit", "state"],
  },
  {
    answer: (world) => answers({ pending: world.credentialRequests }),
    method: "GET",
    path: "/api/v1/credential-requests",
    queries: ["approver"],
  },
  {
    answer: (world) => answers({ count: world.asksWaiting }),
    method: "GET",
    path: "/api/v1/me/asks/waiting-count",
  },
  {
    answer: () => answers({}),
    method: "GET",
    path: "/api/v1/me/agents/state",
  },
  {
    answer: (world) => answers(world.projects.map(({ key, name }) => ({ key, name }))),
    method: "GET",
    path: "/api/v1/projects",
  },
  {
    answer: (world, ask) =>
      answers(
        world.issues
          .filter((held) => ask.query.get("pinned") !== "true" || held.pinned)
          .map(({ key, title }) => ({ key, title }))
      ),
    method: "GET",
    path: "/api/v1/issues",
    queries: ["pinned"],
  },
  {
    answer: () =>
      answers({
        empty:
          "No priority is live now, so the list is empty. Write one, then say which work advances it.",
        priorities: [],
        priority_work_parked: { by_priority: {}, count: 0, issues: [] },
        work_under_no_priority: { by_project: {}, count: 0, issues: [] },
      }),
    method: "GET",
    path: "/api/v1/priorities",
    queries: ["summary"],
  },
  {
    answer: (world) => answers(world.inbox),
    method: "GET",
    path: "/api/v1/inbox",
  },
];
