import type { Actor } from "@legion/contracts";
import { projectListEndpoints } from "../endpoints/issues";
import { askThread, type Issue } from "../world";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

const TOPICS = [
  "Cache warmup",
  "Login retries",
  "Queue backoff",
  "Search ranking",
  "Mirror health",
  "Release notes",
  "Lease renewal",
  "Audit export",
] as const;

const ISSUES: readonly Issue[] = Array.from({ length: 30 }, (_, index) => ({
  key: `CORE-${101 + index}`,
  project: "CORE",
  title: `${TOPICS[index % TOPICS.length]} ${Math.floor(index / TOPICS.length) + 1}`,
}));

const REVIEWER: Actor = { id: "01a2c0de-0000-7000-8000-000000000002", kind: "session" };

export function longListsScenario(): Scenario {
  const shell = shellScenario();
  const now = Date.parse(shell.world.at);
  const threads = ISSUES.slice(0, 16).map((issue, index) =>
    askThread({
      answer: { by: shell.world.signedInAs.login, selected: ["Go ahead"] },
      at: new Date(now - (200 + index * 15) * 60_000).toISOString(),
      author: REVIEWER,
      id: `019a2c01-0000-7000-8000-0000000002${String(index).padStart(2, "0")}`,
      issue,
      options: ["Go ahead", "Hold"],
      question: `${issue.title}: go ahead with the change?`,
      readThrough: 0,
      replies: [
        {
          body: `${issue.title} is ready for a look.`,
          id: `019a2c01-0000-7000-8000-0000000003${String(index).padStart(2, "0")}`,
        },
      ],
    })
  );
  return {
    ...shell,
    description: "the shell with a long Inbox and a Core project of 32 open issues",
    endpoints: [...shell.endpoints, ...projectListEndpoints],
    start: "/projects/CORE/issues",
    world: {
      ...shell.world,
      issues: [...shell.world.issues, ...ISSUES],
      threads: [...shell.world.threads, ...threads],
    },
  };
}
