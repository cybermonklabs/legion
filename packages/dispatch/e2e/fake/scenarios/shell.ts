import type { Actor } from "../../../web/src/api/types";
import { agentEndpoints, agentStates } from "../endpoints/agents";
import { issueEndpoints } from "../endpoints/issues";
import { searchResults } from "../endpoints/search";
import { shellEndpoints } from "../endpoints/shell";
import { threadEndpoints, threadReadMark } from "../endpoints/threads";
import { agentSession, askThread, person, project, world } from "../world";
import type { Scenario } from "./scenario";

const RELEASE = agentSession({
  dir: "/work/src/legion",
  host: "pod-release",
  roles: ["implementer"],
  session_id: "01a2c0de-0000-7000-8000-000000000001",
  title: "Release bot",
});

const REVIEW = agentSession({
  dir: "/work/src/legion",
  host: "pod-review",
  roles: ["reviewer"],
  session_id: "01a2c0de-0000-7000-8000-000000000002",
  state: "unresponsive",
  title: "Review bot",
});

function from(session: typeof RELEASE): Actor {
  return { id: session.session_id, kind: "session" };
}

function minutesAgo(now: number, minutes: number): string {
  return new Date(now - minutes * 60_000).toISOString();
}

export function shellScenario(): Scenario {
  const alice = person("alice");
  const now = Date.now();
  return {
    description: "the shell and the Inbox with three agent questions",
    endpoints: [
      ...shellEndpoints,
      ...threadEndpoints,
      threadReadMark,
      ...issueEndpoints,
      ...agentEndpoints,
      agentStates,
      searchResults,
    ],
    start: "/",
    world: world({
      agentSessions: [RELEASE, REVIEW],
      at: new Date(now).toISOString(),
      issues: [
        {
          key: "CORE-12",
          project: "CORE",
          spec: {
            id: "019a2c01-0000-7000-8000-00000000d012",
            text: "# Lease handover\n\n- [x] Hand the lease over on restart\n- [ ] Ship it\n",
          },
          title: "Lease handover",
        },
        {
          key: "INFRA-7",
          project: "INFRA",
          spec: {
            id: "019a2c01-0000-7000-8000-00000000e007",
            text: "# Mirror restart\n\n- [ ] Restart the mirror after it syncs\n",
          },
          title: "Mirror restart",
        },
        {
          key: "CORE-9",
          project: "CORE",
          spec: {
            id: "019a2c01-0000-7000-8000-00000000d009",
            text: "# Search timeout notice\n\n- [x] Say that the search timed out\n",
          },
          title: "Search timeout notice",
        },
      ],
      projects: [project({ key: "CORE", name: "Core" }), project({ key: "INFRA", name: "Infra" })],
      signedInAs: alice,
      threads: [
        askThread({
          answer: { by: alice.login, selected: ["Ship"] },
          at: minutesAgo(now, 40),
          author: from(RELEASE),
          id: "019a2c01-0000-7000-8000-000000000101",
          issue: { key: "CORE-12", project: "CORE", title: "Lease handover" },
          options: ["Ship", "Hold"],
          question: "The lease handover passed its checks. Ship it to the merge queue now?",
          readThrough: 0,
          replies: [
            { body: "CI is green on the final head.", id: "019a2c01-0000-7000-8000-000000000111" },
          ],
        }),
        askThread({
          answer: { by: alice.login, selected: ["Wait"] },
          at: minutesAgo(now, 90),
          author: from(REVIEW),
          id: "019a2c01-0000-7000-8000-000000000102",
          issue: { key: "INFRA-7", project: "INFRA", title: "Mirror restart" },
          options: ["Wait", "Restart"],
          question: "Wait for the mirror restart, or restart it now?",
          readThrough: 1,
          replies: [
            { body: "The mirror is still syncing.", id: "019a2c01-0000-7000-8000-000000000121" },
            { body: "Synced. Going ahead.", id: "019a2c01-0000-7000-8000-000000000122" },
          ],
        }),
        askThread({
          answer: { by: alice.login, selected: ["Say it timed out"] },
          at: minutesAgo(now, 150),
          author: from(RELEASE),
          id: "019a2c01-0000-7000-8000-000000000103",
          issue: { key: "CORE-9", project: "CORE", title: "Search timeout notice" },
          options: ["Say it timed out", "Say it is still counting"],
          question: "Which wording should the search timeout notice use?",
          readThrough: 0,
          replies: [
            {
              body: "Changed the notice. Screenshots attached.",
              id: "019a2c01-0000-7000-8000-000000000131",
            },
          ],
        }),
      ],
    }),
  };
}
