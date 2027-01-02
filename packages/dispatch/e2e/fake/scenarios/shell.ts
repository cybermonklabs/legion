import type { Actor } from "@legion/contracts";
import { directPost, worldConversations } from "../endpoints/agent-messages";
import { agentEndpoints, agentStates } from "../endpoints/agents";
import { conversationMarkEndpoints } from "../endpoints/conversation-marks";
import { issueEndpoints } from "../endpoints/issues";
import { searchResults } from "../endpoints/search";
import { shellEndpoints } from "../endpoints/shell";
import { askReply, threadEndpoints, threadReadMark } from "../endpoints/threads";
import { agentSession, askThread, type Issue, person, project, world } from "../world";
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

const LEASE_HANDOVER: Issue = {
  key: "CORE-12",
  labels: ["release"],
  project: "CORE",
  spec: {
    id: "019a2c01-0000-7000-8000-00000000d012",
    text: "# Lease handover\n\n- [x] Hand the lease over on restart\n- [ ] Ship it\n",
  },
  title: "Lease handover",
};

const MIRROR_RESTART: Issue = {
  key: "INFRA-7",
  labels: ["ops"],
  project: "INFRA",
  spec: {
    id: "019a2c01-0000-7000-8000-00000000e007",
    text: "# Mirror restart\n\n- [ ] Restart the mirror after it syncs\n",
  },
  title: "Mirror restart",
};

const SEARCH_TIMEOUT: Issue = {
  key: "CORE-9",
  labels: ["Frontend"],
  project: "CORE",
  spec: {
    id: "019a2c01-0000-7000-8000-00000000d009",
    text: "# Search timeout notice\n\n- [x] Say that the search timed out\n",
  },
  title: "Search timeout notice",
};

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
    description:
      "the shell and the Inbox with three agent questions on labelled issues and a conversation with an agent",
    endpoints: [
      ...shellEndpoints,
      ...threadEndpoints,
      threadReadMark,
      askReply,
      ...issueEndpoints,
      ...agentEndpoints,
      agentStates,
      worldConversations,
      ...conversationMarkEndpoints,
      searchResults,
    ],
    start: "/",
    world: world({
      agentSessions: [RELEASE, REVIEW],
      at: new Date(now).toISOString(),
      conversations: [
        {
          message: directPost({
            at: minutesAgo(now, 61),
            attempts: [{}],
            author: { id: alice.login, kind: "user", proven: true },
            body: "Post the release notes draft here when it is ready.",
            id: "019a2c01-0000-7000-8000-000000000141",
            session: RELEASE.session_id,
          }),
          replies: [
            directPost({
              at: minutesAgo(now, 60),
              attempts: [],
              author: from(RELEASE),
              body: "The draft is ready in the release notes document.",
              id: "019a2c01-0000-7000-8000-000000000142",
              replyTo: "019a2c01-0000-7000-8000-000000000141",
              session: RELEASE.session_id,
            }),
          ],
          readThrough: minutesAgo(now, 60),
        },
      ],
      issues: [LEASE_HANDOVER, MIRROR_RESTART, SEARCH_TIMEOUT],
      projects: [project({ key: "CORE", name: "Core" }), project({ key: "INFRA", name: "Infra" })],
      signedInAs: alice,
      threads: [
        askThread({
          answer: { by: alice.login, selected: ["Ship"] },
          at: minutesAgo(now, 40),
          author: from(RELEASE),
          id: "019a2c01-0000-7000-8000-000000000101",
          issue: LEASE_HANDOVER,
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
          issue: MIRROR_RESTART,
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
          issue: SEARCH_TIMEOUT,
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
