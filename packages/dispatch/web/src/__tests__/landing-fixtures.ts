/**
 * What the landing read's rows share (`landing.test.ts`, `landing-issue-tabs.test.ts` and
 * `landing-address.test.ts`): the parts a landing answer carries, the client the dashboard runs
 * with, and a spy on every `api` read the landing stands in for.
 */

import { spyOn } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { api } from "../api/client";
import type {
  ArchitectureSource,
  Artifact,
  ArtifactBlock,
  AskRead,
  Comment,
  GraphReferences,
  IssueAskRow,
  IssueCheckResults,
  IssueCoverage,
  LandingInboxOpenedReads,
  LandingIssuePage,
  LandingResponse,
  LandingShell,
  MessageRead,
  MyRepliesResponse,
  Priorities,
} from "../api/types";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { askRecord } from "../features/issue-page/composer-fixture";
import { comment, issue, specArtifact } from "../features/margin/margin-fixture";
import { replyRow } from "../features/threads/replies-fixture";
import { graphNode, graphNodeFields } from "./graph-fixture";
import { messageCorrectionFields } from "./message-fixture";

/** The project document the document landing opens, and the artifact it names. */
export const projectDocument: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-2",
  issue_key: null,
  project: "CORE",
  kind: "doc",
  name: "rollout.md",
  primary: false,
  ref_key: "CORE/rollout-md",
  session_id: null,
  slug: "rollout-md",
  versions: [],
};

/** What the document page's Referenced by panel reads: the document, and the block of another
 *  project document that cites it, with its excerpt. */
export const projectDocumentReferences: GraphReferences = {
  edges: [
    {
      created_at: "2026-09-09T00:00:00Z",
      direction: "in",
      excerpt: {
        block_id: "b1",
        text: "The rollout is written in dispatch://CORE/artifact/rollout-md.",
      },
      kind: "mentions",
      node: {
        ...graphNodeFields(),
        block_id: "b1",
        document: "dispatch://CORE/artifact/notes-md",
        id: "CORE/notes-md#b1",
        kind: "block",
        project: "CORE",
        ref: "dispatch://CORE/artifact/notes-md#b-b1",
      },
      source_seq: 7,
    },
  ],
  node: graphNode({
    id: projectDocument.id,
    kind: "artifact",
    project: "CORE",
    ref: "dispatch://CORE/artifact/rollout-md",
  }),
};

export const threads: MyRepliesResponse = {
  as_of: "2026-09-09T00:00:00Z",
  limit: 0,
  offset: 0,
  rows: [],
  total: 2,
};

/** An ask's thread as `GET /api/v1/asks/{id}` answers it: the ask, and a thread with nothing in it
 *  yet. */
export const askThread: AskRead = { ask: issueAsk({ id: "ask-thread" }), ...issueAsk().thread };

/** A message the reader sent session `s1`, with the session's reply under it, as a session's
 *  conversations and an issue's message threads list it: on no issue for an Agent row's thread,
 *  and on `issueKey` for an issue message thread. */
export function conversation(issueKey: string | null): MessageRead {
  const message: MessageRead["message"] = {
    author: { id: "alice", kind: "user" },
    body: "Where does CORE-2 stand?",
    broadcast_id: null,
    created_at: "2026-09-09T00:00:00Z",
    deliveries: [],
    id: "message-1",
    in_reply_to: null,
    issue_key: issueKey,
    reply_block: null,
    target: "session:s1",
    ...messageCorrectionFields(),
  };
  return {
    message,
    replies: [
      {
        ...message,
        author: { id: "s1", kind: "session" },
        body: "CORE-2 waits on review.",
        id: "message-2",
        in_reply_to: message.id,
        target: null,
      },
    ],
  };
}

/** The reader's unread threads of the issue the issue landing opens: one comment thread
 *  somebody else has written in since the reader read it. */
export const unreadThreads: MyRepliesResponse = {
  as_of: "2026-09-09T00:00:00Z",
  limit: 0,
  offset: 0,
  rows: [replyRow("comment-root")],
  total: 1,
};

/** What the issue's spec lacks, as the Spec tab draws it. */
export const coverage: IssueCoverage = {
  gaps: ["r1 has no check"],
  has_plan: false,
  issue: "CORE-1",
  requirements: [
    {
      block_id: "r1",
      checks: 0,
      gaps: ["has no check"],
      ref: "CORE-1#spec#b-r1",
      plan_tasks: 0,
      text: "The issue page lists every open ask.",
    },
  ],
  spec_artifact_id: specArtifact.id,
};

/** The architecture sources of CORE, which the components line and the project page read. */
export const architectureSources: ArchitectureSource[] = [
  {
    branch: "main",
    components: 2,
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    enabled: true,
    last_commit: null,
    last_error: null,
    last_sync_at: null,
    project: "CORE",
    repo: "legion/arch",
  },
];

/** The issue's one open ask, which Dashboard, the new page's header count and its Details read
 *  (`features/dashboard/useWaitingItems.ts`). */
export const openAsks: IssueAskRow[] = [askRecord("ask-open")];

/** The checks of the issue's Verification document with their results, which the new page's
 *  outline and the Verification tab read. */
export const results: IssueCheckResults = {
  checks: [],
  issue: "CORE-1",
  verification_artifact_id: "artifact-verification",
};

/** The blocks of the issue's plan, which the new page's outline reads before it asks for the
 *  names its nodes cite (`features/issue-page/outline-core.ts`, `treeDocumentIds`). */
export const planBlocks: ArtifactBlock[] = [
  {
    attributes: [],
    from: 0,
    id: "t1",
    references: { asks: 0, comments: 0 },
    to: 1,
    token: "t1",
    type: "plan_task",
  },
];

/** The two fault counts the rail's Priorities entry adds, as the summary call answers them: a
 *  count each and no row of either list. */
export const prioritySummary: Priorities = {
  priorities: [],
  priority_work_parked: { by_priority: {}, count: 1, issues: [] },
  work_under_no_priority: { by_project: {}, count: 2, issues: [] },
};

/** The common stored shell: the caller's state, pinned issues, projects, unread reply total and
 *  priority faults. Conditional count, credential and registry queries are direct reads. */
export const shell: LandingShell = {
  agent_states: {},
  pinned_issues: [],
  priority_summary: prioritySummary,
  projects: [
    {
      created_at: "2026-09-09T00:00:00Z",
      default_repo: "acme/widgets",
      gated_steps: [],
      key: "CORE",
      name: "Core",
      open_asks: 0,
      proven_sessions: false,
    },
  ],
  unread_replies: 2,
};

/** A landing answer: the viewer, the shell, and the one page part `page` names. */
export function landing(page: Partial<LandingResponse["page"]> = {}): LandingResponse {
  return {
    page: {
      board: null,
      credential_requests: null,
      document: null,
      inbox: null,
      issue: null,
      ...page,
    },
    shell,
    viewer: { event_head: "41", kind: "user", login: "alice" },
  };
}

/** The part of an Inbox landing that reads nothing, over which each row sets its reads. */
export function openedReads(reads: Partial<LandingInboxOpenedReads>): LandingInboxOpenedReads {
  return {
    agent_messages: null,
    artifact: null,
    artifact_id: null,
    ask_thread: null,
    asks: null,
    blocks: null,
    comments: null,
    document_asks: null,
    issue: null,
    issue_key: null,
    messages: null,
    session_id: null,
    text: null,
    ...reads,
  };
}

/** The body of an Inbox landing that opens a comment thread on `issue`, as `writeLanding`
 *  (`landing_write.go`) writes it: the rest of the answer, a line break, then the thread's
 *  comment list `comments` and the closing braces, so the page draws before the list arrives and
 *  the list's first read takes it from the body (`readLandingBody`). */
export function laterCommentsBody(comments: readonly Comment[]): string {
  const { page, ...viewerAndShell } = landing();
  const { inbox: _inbox, ...otherPages } = page;
  const { comments: _comments, ...opened_reads } = openedReads({ issue, issue_key: "CORE-1" });
  const written = JSON.stringify({
    ...viewerAndShell,
    page: {
      ...otherPages,
      inbox: {
        answers: null,
        dismissed: null,
        inbox: [],
        opened: "reply:comment-root",
        threads,
        opened_reads,
      },
    },
  });
  return `${written.slice(0, -4)}\n,"comments":${JSON.stringify(comments)}}}}}\n`;
}

/** The issue page of `issue` as a landing carries it: its spec, its comment, and the rest of its
 *  page empty, with no tab named. */
export const issuePage: LandingIssuePage = {
  architecture_sources: architectureSources,
  ask_threads: null,
  asks: [],
  comments: [comment],
  coverage,
  // The comments of the two documents the issue's decisions stand in, the spec and choices.md.
  decision_changes: [
    { artifact_id: specArtifact.id, comments: [comment] },
    { artifact_id: "artifact-choices", comments: [] },
  ],
  decisions: { decisions: [], document: null, entries: [], open_questions: [] },
  document: {
    artifact: specArtifact,
    blocks: [],
    read: { artifact_id: specArtifact.id, read_at: "2026-09-09T00:00:00Z", version: 1 },
    text: { markdown: "# Spec\n", token: "t-1", unsettled: false, version: 1 },
  },
  document_blocks: [{ artifact_id: "artifact-plan", blocks: planBlocks }],
  handoffs: null,
  issue,
  messages: [],
  open_asks: openAsks,
  results,
  subscribers: [],
  tab_document: null,
  threads: unreadThreads,
  user_state: {},
};

/** The issue landing of `issue`, with no tab named. */
export function issueLanding(): LandingResponse {
  return landing({ issue: issuePage });
}

/** The client the dashboard runs with: the 30,000 ms `staleTime` of `main.tsx` is what makes a
 *  seeded key answer a reader out of the cache. */
export function dashboardClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
}

/** Every `api` read the landing stands in for, each spied so that a read that still goes out is
 *  named by these rows rather than by a request nothing answered. What a row holds them to is
 *  `whatWentOut()`, the name of each one that was called: a key filled by one of these reads
 *  rather than by the seed fails the row by that name, whatever the spy answered. */
export function readsBehindTheLanding() {
  const reads = {
    getArtifact: spyOn(api, "getArtifact").mockResolvedValue(projectDocument),
    getArtifactBlocks: spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    getArtifactText: spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Read again\n",
      token: "t-2",
      unsettled: false,
      version: 2,
    }),
    getAsk: spyOn(api, "getAsk").mockResolvedValue(askThread),
    getCredentialPending: spyOn(api, "getCredentialPending").mockResolvedValue(null),
    getDocumentRead: spyOn(api, "getDocumentRead").mockResolvedValue({
      artifact_id: specArtifact.id,
      read_at: null,
      version: null,
    }),
    getInbox: spyOn(api, "getInbox").mockResolvedValue([]),
    getIssue: spyOn(api, "getIssue").mockResolvedValue({ ...issue, title: "Read again" }),
    getIssueDecisions: spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    }),
    getIssueCoverage: spyOn(api, "getIssueCoverage").mockResolvedValue({
      ...coverage,
      gaps: ["read again"],
    }),
    getIssueResults: spyOn(api, "getIssueResults").mockResolvedValue({
      checks: [],
      issue: "CORE-1",
      verification_artifact_id: "",
    }),
    getIssueSubscribers: spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    getMyAgentState: spyOn(api, "getMyAgentState").mockResolvedValue({}),
    getMyState: spyOn(api, "getMyState").mockResolvedValue({}),
    getProjectArtifact: spyOn(api, "getProjectArtifact").mockResolvedValue(projectDocument),
    getReferences: spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "artifact-read-again", kind: "artifact" }),
    }),
    listAgents: spyOn(api, "listAgents").mockResolvedValue([]),
    listAgentMessages: spyOn(api, "listAgentMessages").mockResolvedValue([]),
    listArtifactAsks: spyOn(api, "listArtifactAsks").mockResolvedValue([]),
    listArtifactComments: spyOn(api, "listArtifactComments").mockResolvedValue([]),
    listComments: spyOn(api, "listComments").mockResolvedValue([]),
    listHandoffs: spyOn(api, "listHandoffs").mockResolvedValue([]),
    listIssueAsks: spyOn(api, "listIssueAsks").mockResolvedValue([]),
    listIssueAskThreads: spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    listIssueMessages: spyOn(api, "listIssueMessages").mockResolvedValue([]),
    listIssues: spyOn(api, "listIssues").mockResolvedValue([]),
    listMyAnswers: spyOn(api, "listMyAnswers").mockResolvedValue({
      limit: 50,
      offset: 0,
      rows: [],
      total: 9,
    }),
    listMyReplies: spyOn(api, "listMyReplies").mockResolvedValue({ ...threads, total: 9 }),
    listPriorities: spyOn(api, "listPriorities").mockResolvedValue({
      ...prioritySummary,
      work_under_no_priority: { by_project: {}, count: 9, issues: [] },
    }),
    listProjects: spyOn(api, "listProjects").mockResolvedValue([]),
    listProjectArchitectureSources: spyOn(api, "listProjectArchitectureSources").mockResolvedValue(
      []
    ),
    getArtifactSubscribers: spyOn(api, "getArtifactSubscribers").mockResolvedValue([]),
  };
  return {
    /** The name of every read that went out, in the order these rows name them. */
    whatWentOut: () =>
      Object.entries(reads)
        .filter(([, spy]) => spy.mock.calls.length > 0)
        .map(([name]) => name),
    restore: () => {
      for (const spy of Object.values(reads)) spy.mockRestore();
    },
    ...reads,
  };
}
