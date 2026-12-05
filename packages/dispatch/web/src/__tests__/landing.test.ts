/**
 * What the landing read does for a page (`api/queries.ts`): one request answers the viewer, the
 * shell and the page the browser is loading, and every part of that answer is put under the key
 * the route it stands in for already uses. A key seeded that way is fresh, so the read a
 * component makes when it mounts is answered out of the cache and sends no request: these rows
 * make each of those reads and prove that no `api` method behind it was called.
 *
 * A read of a key is made here with `fetchQuery`, which decides whether to fetch by the rule a
 * mounting `useQuery` decides by - is this key's data older than `staleTime` - so a key these
 * rows read without a request is a key a component mounts without one.
 *
 * Every read below is made through the factory its page's own reader mounts (`api/queries.ts`),
 * which is the factory the seed takes that key from too. So these rows prove that the landing
 * writes every part it carries under that factory's key, and that the part is fresh: a seed
 * that wrote a part under any other key fails the row that reads it. They cannot find a key
 * that drifted between the seed and a reader, because there is one key and no second copy of
 * it to drift - a key renamed in its factory moves the reader, the seed and the row here
 * together. A reader that stopped taking its key from the factory is outside what these rows
 * read, since they mount no component.
 */

import { expect, spyOn, test } from "bun:test";
import {
  INBOX_THREAD_KINDS,
  NO_ROUTE_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-constants";
import { CancelledError, InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";

import { ApiError, api } from "../api/client";
import { dispatchOrigins } from "../api/origins";
import {
  agentMessagesQuery,
  artifactBlocksQuery,
  artifactQueryOptions,
  askThreadQuery,
  commentQuery,
  dashboardRepliesQuery,
  decisionChangesQuery,
  dismissedThreadsQuery,
  documentReadQuery,
  documentSummaryQuery,
  handoffsQuery,
  inboxQuery,
  inboxThreadsQuery,
  issueAskThreadsQuery,
  issueCoverageQuery,
  issueDecisionsQuery,
  issueMessagesQuery,
  issueQuery,
  issueResultsQuery,
  issueSummaryQuery,
  landingReadOf,
  liveTextQueryOptions,
  messageQuery,
  myRepliesCountQuery,
  openAsksQuery,
  ownerAsksQuery,
  ownerCommentsQuery,
  ownerSubscribersQuery,
  pinnedIssuesQuery,
  prioritySummaryQuery,
  projectArchitectureSourcesQuery,
  projectArtifactQuery,
  projectInboxQuery,
  projectIssuesQuery,
  projectsQuery,
  readLanding,
  referencesQuery,
  referenceTargetsQuery,
  userAgentStateQuery,
  userStateQuery,
  whoAmIQuery,
} from "../api/queries";
import type {
  ArchitectureSource,
  Artifact,
  ArtifactBlock,
  AskRead,
  AuthenticatedUser,
  CommentRead,
  DocumentReferenceSummary,
  GraphReferences,
  HandoffSummary,
  IssueAskRow,
  IssueAskThreadRow,
  IssueCheckResults,
  IssueCoverage,
  IssueDetails,
  IssueReferenceSummary,
  LandingCited,
  LandingInboxOpenedReads,
  LandingIssuePage,
  LandingResponse,
  LandingShell,
  MessageRead,
  MyRepliesResponse,
  Priorities,
} from "../api/types";
import { credentialPendingQuery } from "../features/credentials/pending";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { askRecord } from "../features/issue-page/composer-fixture";
import { comment, issue, specArtifact } from "../features/margin/margin-fixture";
import { agentsQuery } from "../features/refs/agent-registry";
import { referenceRouteFromHref } from "../features/refs/routes";
import { READING_PANE_QUERY } from "../features/shell/useDialog";
import { replyRow } from "../features/threads/replies-fixture";
import { settle } from "./fake-clock";
import { graphNode, graphNodeFields } from "./graph-fixture";
import { messageCorrectionFields } from "./message-fixture";

/** The project document the document landing opens, and the artifact it names. */
const projectDocument: Artifact = {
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
const projectDocumentReferences: GraphReferences = {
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

const threads: MyRepliesResponse = {
  as_of: "2026-09-09T00:00:00Z",
  limit: 0,
  offset: 0,
  rows: [],
  total: 2,
};

/** An ask's thread as `GET /api/v1/asks/{id}` answers it: the ask, and a thread with nothing in it
 *  yet. */
const askThread: AskRead = { ask: issueAsk({ id: "ask-thread" }), ...issueAsk().thread };

/** A message the reader sent session `s1`, with the session's reply under it, as a session's
 *  conversations and an issue's message threads list it: on no issue for an Agent row's thread,
 *  and on `issueKey` for an issue message thread. */
function conversation(issueKey: string | null): MessageRead {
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
const unreadThreads: MyRepliesResponse = {
  as_of: "2026-09-09T00:00:00Z",
  limit: 0,
  offset: 0,
  rows: [replyRow("comment-root")],
  total: 1,
};

/** What the issue's spec lacks, as the Spec tab draws it. */
const coverage: IssueCoverage = {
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
const architectureSources: ArchitectureSource[] = [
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
const openAsks: IssueAskRow[] = [askRecord("ask-open")];

/** The checks of the issue's Verification document with their results, which the new page's
 *  outline and the Verification tab read. */
const results: IssueCheckResults = {
  checks: [],
  issue: "CORE-1",
  verification_artifact_id: "artifact-verification",
};

/** The blocks of the issue's plan, which the new page's outline reads before it asks for the
 *  names its nodes cite (`features/issue-page/useIssueTree.ts`, `treeDocumentIds`). */
const planBlocks: ArtifactBlock[] = [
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
const prioritySummary: Priorities = {
  priorities: [],
  priority_work_parked: { by_priority: {}, count: 1, issues: [] },
  work_under_no_priority: { by_project: {}, count: 2, issues: [] },
};

/** What every page draws, as this deployment answers it: a workspace with one project, nothing
 *  pinned, no ask waiting, two unread threads, a broker with an empty list, three priority
 *  faults and no agent. */
const shell: LandingShell = {
  agent_states: {},
  agents: [],
  credential_requests: { pending: [] },
  inbox: [],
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
function landing(page: Partial<LandingResponse["page"]> = {}): LandingResponse {
  return {
    page: { board: null, document: null, inbox: null, issue: null, ...page },
    shell,
    viewer: { event_head: "41", kind: "user", login: "alice" },
  };
}

/** The issue page of `issue` as a landing carries it: its spec, its comment, and the rest of its
 *  page empty, with no tab named. */
const issuePage: LandingIssuePage = {
  architecture_sources: architectureSources,
  ask_threads: null,
  asks: [],
  comments: [comment],
  coverage,
  decision_changes: { artifact_id: "artifact-decisions", comments: [comment] },
  decisions: { decisions: [], document: null, open_questions: [] },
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
function issueLanding(): LandingResponse {
  return landing({ issue: issuePage });
}

/** The client the dashboard runs with: the 30,000 ms `staleTime` of `main.tsx` is what makes a
 *  seeded key answer a reader out of the cache. */
function dashboardClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
}

/** Every `api` read the landing stands in for, each spied so that a read that still goes out is
 *  named by these rows rather than by a request nothing answered. What a row holds them to is
 *  `whatWentOut()`, the name of each one that was called: a key filled by one of these reads
 *  rather than by the seed fails the row by that name, whatever the spy answered. */
function readsBehindTheLanding() {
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

test("an issue landing seeds every key the issue page reads, so the page reads nothing else", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(issueLanding());
  const whoAmI = spyOn(api, "whoAmI");
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  // The address the browser is loading, which is where the entry reads its page from: the
  // router reads the same one (`BrowserRouter` in `main.tsx`).
  window.history.pushState({}, "", "/issues/CORE-1");
  try {
    const viewer = await client.fetchQuery(whoAmIQuery());

    expect(getLanding).toHaveBeenCalledWith(
      { key: "CORE-1", page: "issue" },
      { signal: expect.any(AbortSignal) }
    );
    expect(viewer).toEqual({ event_head: "41", kind: "user", login: "alice" });
    // The shell, which every page draws.
    expect(await client.fetchQuery(inboxQuery())).toEqual([]);
    // The project list, out of which the header's repository control also takes its project's
    // default repository (`features/issue/RepoControl.tsx`).
    expect(await client.fetchQuery(projectsQuery())).toEqual(shell.projects ?? []);
    expect(await client.fetchQuery(pinnedIssuesQuery())).toEqual([]);
    expect(await client.fetchQuery(userAgentStateQuery())).toEqual({});
    expect(await client.fetchQuery(myRepliesCountQuery())).toBe(2);
    expect(await client.fetchQuery(credentialPendingQuery())).toEqual({ pending: [] });
    expect(await client.fetchQuery(prioritySummaryQuery())).toEqual(prioritySummary);
    expect(await client.fetchQuery(agentsQuery())).toEqual([]);
    // The issue's own page.
    expect(await client.fetchQuery(issueQuery("CORE-1"))).toEqual(issue);
    expect(await client.fetchQuery(userStateQuery())).toEqual({});
    expect(await client.fetchQuery(ownerCommentsQuery({ issue: "CORE-1" }))).toEqual([comment]);
    // The issue's message threads, which the new page's outline waits on before it reads the
    // names its nodes cite (`features/issue-page/useIssueTree.ts`).
    expect(await client.fetchQuery(issueMessagesQuery("CORE-1"))).toEqual([]);
    expect(await client.fetchQuery(ownerAsksQuery({ issue: "CORE-1" }))).toEqual([]);
    // The issue's open asks, which the new page's Dashboard, its header count and its Details
    // read (`features/dashboard/useWaitingItems.ts`).
    expect(await client.fetchQuery(openAsksQuery("CORE-1"))).toEqual(openAsks);
    // The comments of the decisions document the answer names, which hold its Changes: Dashboard
    // draws a decision that waits for review once they have answered.
    expect(await client.fetchQuery(decisionChangesQuery("CORE-1", "artifact-decisions"))).toEqual([
      comment,
    ]);
    // The checks with their results, which the new page's outline names in its first names read.
    expect(await client.fetchQuery(issueResultsQuery("CORE-1"))).toEqual(results);
    // The plan's blocks, which the new page's outline waits on before its names read.
    expect(await client.fetchQuery(artifactBlocksQuery("artifact-plan"))).toEqual(planBlocks);
    expect(await client.fetchQuery(ownerSubscribersQuery({ issue: "CORE-1" }))).toEqual([]);
    // The reader's unread threads of the issue, which the new page's Dashboard reads each thread
    // of by its own route as it mounts (`features/dashboard/DashboardTab.tsx`).
    expect(await client.fetchQuery(dashboardRepliesQuery("CORE-1"))).toEqual(unreadThreads);
    expect(await client.fetchQuery(issueDecisionsQuery("CORE-1"))).toEqual({
      decisions: [],
      document: null,
      open_questions: [],
    });
    // What the Spec tab draws in each requirement's block (`SpecDocument` in
    // `features/issue/IssuePage.tsx`).
    expect(await client.fetchQuery(issueCoverageQuery("CORE-1"))).toEqual(coverage);
    // The sources of the issue's own project, which the components line reads
    // (`features/issue/IssueComponentsLine.tsx`): the issue this landing carries names CORE.
    expect(await client.fetchQuery(projectArchitectureSourcesQuery("CORE"))).toEqual(
      architectureSources
    );
    // The document the page opens on, under the keys its editor, its text and its marks read.
    expect(await client.fetchQuery(artifactQueryOptions(specArtifact.id))).toEqual(specArtifact);
    expect(await client.fetchQuery(liveTextQueryOptions(specArtifact.id))).toEqual({
      markdown: "# Spec\n",
      token: "t-1",
      unsettled: false,
      version: 1,
    });
    expect(await client.fetchQuery(artifactBlocksQuery(specArtifact.id))).toEqual([]);
    expect(await client.fetchQuery(documentReadQuery(specArtifact.id))).toEqual({
      artifact_id: specArtifact.id,
      read_at: "2026-09-09T00:00:00Z",
      version: 1,
    });

    expect(reads.whatWentOut()).toEqual([]);
    expect(whoAmI).not.toHaveBeenCalled();
  } finally {
    window.history.pushState({}, "", "/");
    getLanding.mockRestore();
    whoAmI.mockRestore();
    reads.restore();
    client.clear();
  }
});

/** What the issue's texts cite, as a landing carries it: CORE-2, which a comment cites by its
 *  key, and rollout.md, which the spec cites. */
const citedIssue: IssueReferenceSummary = {
  documents: [],
  key: "CORE-2",
  project: "CORE",
  status: "todo",
  title: "Draw the outline",
};
const citedDocument: DocumentReferenceSummary = {
  id: projectDocument.id,
  kind: "doc",
  latest_version: 1,
  name: "rollout.md",
  project: "CORE",
  slug: "rollout-md",
};
const cited: LandingCited = {
  documents: [{ project: "CORE", slug: "rollout-md", summary: citedDocument }],
  issues: [{ key: "CORE-2", summary: citedIssue }],
};

/** The plan task the new page's outline names, as `GET /api/v1/reference-targets?ref=…&cites=1`
 *  answers it: its words, and the spec they cite. */
const TASK = "dispatch://CORE-1/artifact/plan-md#b-t1";
const taskTargets = [
  { gone: false, kind: "block", name: "Draw it as dispatch://CORE-1/spec asks.", ref: TASK },
  { gone: false, kind: "artifact", name: "spec.md", ref: "dispatch://CORE-1/spec" },
];

/** The unread comment thread `unreadThreads` lists, as `GET /api/v1/comments/{id}` answers it. */
const commentThread: CommentRead = { comment: { ...comment, id: "comment-root" }, replies: [] };

// What the issue page names by reference and the threads its Dashboard reads ride in the landing
// (`page.issue.cited`, `reference_targets`, `thread_reads`, and each of `messages` as its own
// thread's read), each seeded under its own route's key: the page reads none of them, and its
// names read of what the landing carried sends no request (`heldReferenceTargets`).
test("an issue landing seeds what its page names and the threads its Dashboard reads", async () => {
  const message = conversation("CORE-1");
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      issue: {
        ...issuePage,
        cited,
        messages: [message],
        reference_targets: [{ ref: TASK, targets: taskTargets }],
        thread_reads: { asks: [askThread], comments: [commentThread] },
      },
    })
  );
  const reads = [
    spyOn(api, "getAsk"),
    spyOn(api, "getComment"),
    spyOn(api, "getMessage"),
    spyOn(api, "getIssueSummary"),
    spyOn(api, "getProjectDocumentSummary"),
    spyOn(api, "getReferenceTargets"),
  ];
  const client = dashboardClient();
  window.history.pushState({}, "", "/issues/CORE-1");
  try {
    await client.fetchQuery(whoAmIQuery());
    expect(await client.fetchQuery(messageQuery("CORE-1", message.message.id))).toEqual(message);
    expect(await client.fetchQuery(askThreadQuery("ask-thread"))).toEqual(askThread);
    expect(await client.fetchQuery(commentQuery("comment-root"))).toEqual(commentThread);
    expect(await client.fetchQuery(issueSummaryQuery("CORE-2"))).toEqual(citedIssue);
    expect(await client.fetchQuery(documentSummaryQuery("CORE", "rollout-md"))).toEqual(
      citedDocument
    );
    const names = await client.fetchQuery(
      referenceTargetsQuery([TASK, "dispatch://CORE-2", "dispatch://CORE/artifact/rollout-md"], {
        cites: true,
      })
    );
    expect(names.targets.map((target) => target.ref)).toEqual([
      TASK,
      "dispatch://CORE-2",
      "dispatch://CORE/artifact/rollout-md",
      "dispatch://CORE-1/spec",
    ]);
    expect(reads.filter((read) => read.mock.calls.length > 0)).toEqual([]);
  } finally {
    window.history.pushState({}, "", "/");
    getLanding.mockRestore();
    for (const read of reads) read.mockRestore();
    client.clear();
  }
});

// The document page and the Inbox carry the summaries of what their texts cite too
// (`page.document.cited`, `page.inbox.cited`), each under its own route's key, so a reference in
// their texts reads none of them.
test("a document and an inbox landing seed the summaries of what their texts cite", async () => {
  const summaries = [spyOn(api, "getIssueSummary"), spyOn(api, "getProjectDocumentSummary")];
  const pages: [string, Partial<LandingResponse["page"]>][] = [
    [
      "/projects/CORE/documents/rollout-md",
      {
        document: {
          artifact: projectDocument,
          asks: [],
          blocks: [],
          cited,
          comments: [],
          references: projectDocumentReferences,
          subscribers: [],
          text: { markdown: "# Rollout\n", token: "t-3", unsettled: false, version: 1 },
        },
      },
    ],
    ["/", { inbox: { cited, dismissed: null, opened: null, opened_reads: null, threads } }],
  ];
  try {
    for (const [address, page] of pages) {
      const getLanding = spyOn(api, "getLanding").mockResolvedValue(landing(page));
      const client = dashboardClient();
      try {
        await client.fetchQuery({
          ...whoAmIQuery(),
          queryFn: ({ client: on }) => readLanding(on, address),
        });
        expect(await client.fetchQuery(issueSummaryQuery("CORE-2"))).toEqual(citedIssue);
        expect(await client.fetchQuery(documentSummaryQuery("CORE", "rollout-md"))).toEqual(
          citedDocument
        );
        expect(summaries.filter((read) => read.mock.calls.length > 0)).toEqual([]);
      } finally {
        getLanding.mockRestore();
        client.clear();
      }
    }
  } finally {
    for (const read of summaries) read.mockRestore();
  }
});

/** The issue's plan, which a landing at its Plan tab carries as the tab's document. */
const planArtifact: Artifact = {
  ...specArtifact,
  id: "artifact-plan",
  name: "plan.md",
  primary: false,
  slug: "plan-md",
};

/** A thread with nothing in it yet, as an ask read with its thread carries one. */
const emptyThread: IssueAskThreadRow["thread"] = issueAsk().thread;

test("a landing at the Plan tab seeds the plan as the issue landing seeds the spec", async () => {
  const planText = {
    markdown: "- Write the plan.\n",
    token: "t-plan",
    unsettled: false,
    version: 3,
  };
  const planRead = { artifact_id: planArtifact.id, read_at: null, version: null };
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      issue: {
        ...issuePage,
        tab_document: {
          artifact: planArtifact,
          blocks: planBlocks,
          read: planRead,
          text: planText,
        },
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1/plan"),
    });

    expect(getLanding.mock.calls[0]?.[0]).toEqual({ key: "CORE-1", page: "issue", tab: "plan" });
    // The plan under the keys the Plan tab's document, its text, its task list and its marks
    // read, beside the spec the page's Spec tab reads.
    expect(await client.fetchQuery(artifactQueryOptions(planArtifact.id))).toEqual(planArtifact);
    expect(await client.fetchQuery(liveTextQueryOptions(planArtifact.id))).toEqual(planText);
    expect(await client.fetchQuery(artifactBlocksQuery(planArtifact.id))).toEqual(planBlocks);
    expect(await client.fetchQuery(documentReadQuery(planArtifact.id))).toEqual(planRead);
    expect(await client.fetchQuery(artifactQueryOptions(specArtifact.id))).toEqual(specArtifact);
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a landing at the Conversation seeds its asks with their threads and its handoffs", async () => {
  const askThreads: IssueAskThreadRow[] = [{ ...askRecord("ask-open"), thread: emptyThread }];
  const handoffs: HandoffSummary[] = [
    {
      author: { id: "session-1", kind: "session" },
      created_at: "2026-09-09T00:00:00Z",
      id: "handoff-1",
      issue_key: "CORE-1",
      phase: "plan",
      version: 1,
    },
  ];
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({ issue: { ...issuePage, ask_threads: askThreads, handoffs } })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1/conversation"),
    });

    expect(getLanding.mock.calls[0]?.[0]).toEqual({
      key: "CORE-1",
      page: "issue",
      tab: "conversation",
    });
    expect(await client.fetchQuery(issueAskThreadsQuery("CORE-1"))).toEqual(askThreads);
    expect(await client.fetchQuery(handoffsQuery("CORE-1"))).toEqual(handoffs);
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("an asks part holding a row without its thread is read from the asks route", async () => {
  // A row of the asks read with their threads always carries its thread, so a part that holds
  // one without it is not that read's answer, and the Conversation reads its own.
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      issue: {
        ...issuePage,
        ask_threads: [{ ...askRecord("ask-open"), thread: emptyThread }, askRecord("ask-bare")],
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1/conversation"),
    });

    expect(await client.fetchQuery(issueAskThreadsQuery("CORE-1"))).toEqual([]);
    expect(reads.whatWentOut()).toEqual(["listIssueAskThreads"]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a document landing seeds the document its page gates on and everything that names it", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      document: {
        artifact: projectDocument,
        asks: [],
        blocks: [],
        comments: [],
        references: projectDocumentReferences,
        subscribers: [],
        text: { markdown: "# Rollout\n", token: "t-3", unsettled: false, version: 1 },
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/projects/CORE/documents/rollout-md"),
    });

    expect(getLanding).toHaveBeenCalledWith(
      { page: "document", project: "CORE", slug: "rollout-md" },
      { signal: undefined }
    );
    // The read the page holds everything else behind: `project/slug` names the document's id.
    expect(
      await client.fetchQuery(projectArtifactQuery({ project: "CORE", slug: "rollout-md" }))
    ).toEqual(projectDocument);
    expect(await client.fetchQuery(liveTextQueryOptions(projectDocument.id))).toEqual({
      markdown: "# Rollout\n",
      token: "t-3",
      unsettled: false,
      version: 1,
    });
    expect(await client.fetchQuery(artifactBlocksQuery(projectDocument.id))).toEqual([]);
    // The document's own asks, subscribers and comments, each under its owner's key.
    const owner = { artifact: projectDocument.id };
    expect(await client.fetchQuery(ownerAsksQuery(owner))).toEqual([]);
    expect(await client.fetchQuery(ownerSubscribersQuery(owner))).toEqual([]);
    expect(await client.fetchQuery(ownerCommentsQuery(owner))).toEqual([]);
    // The page's Referenced by panel, under the address the page writes for the document
    // (`documentRoute` in `features/refs/routes.ts`).
    expect(await client.fetchQuery(referencesQuery("dispatch://CORE/artifact/rollout-md"))).toEqual(
      projectDocumentReferences
    );
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a board landing seeds the project's open issues, its asks, its sources and the reader's state", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      board: {
        architecture_sources: architectureSources,
        inbox: [],
        issues: [],
        user_state: {},
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/projects/CORE/issues"),
    });

    expect(getLanding).toHaveBeenCalledWith(
      { page: "board", project: "CORE" },
      { signal: undefined }
    );
    expect(await client.fetchQuery(projectIssuesQuery("CORE", [], true))).toEqual([]);
    expect(await client.fetchQuery(projectInboxQuery("CORE"))).toEqual([]);
    expect(await client.fetchQuery(userStateQuery())).toEqual({});
    // The sources the project page reads to decide which tab it opens on
    // (`features/project/ProjectPage.tsx`).
    expect(await client.fetchQuery(projectArchitectureSourcesQuery("CORE"))).toEqual(
      architectureSources
    );
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("an inbox landing seeds the threads the Inbox lists", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({ inbox: { dismissed: null, opened: null, opened_reads: null, threads } })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/"),
    });

    expect(getLanding).toHaveBeenCalledWith({ page: "inbox" }, { signal: undefined });
    expect(await client.fetchQuery(inboxThreadsQuery())).toEqual(threads);
    expect(client.getQueryData(dismissedThreadsQuery().queryKey)).toBeUndefined();
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("an inbox landing under show=dismissed seeds dismissedThreadsQuery as its first page", async () => {
  const nextCursor = "2026-12-03T10:00:00Z,dismissed-1";
  const dismissed: MyRepliesResponse = {
    as_of: "2026-12-03T10:05:00Z",
    limit: 200,
    next_cursor: nextCursor,
    offset: 0,
    rows: [replyRow("dismissed-1")],
    total: 1,
  };
  const secondPage: MyRepliesResponse = {
    as_of: "2026-12-03T10:05:00Z",
    limit: 200,
    offset: 0,
    rows: [replyRow("dismissed-2")],
    total: 1,
  };
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({ inbox: { dismissed, opened: null, opened_reads: null, threads } })
  );
  const reads = readsBehindTheLanding();
  reads.listMyReplies.mockResolvedValue(secondPage);
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/", "?show=dismissed"),
    });

    expect(getLanding).toHaveBeenCalledWith(
      { page: "inbox", show: "dismissed" },
      { signal: undefined }
    );
    const first = await client.fetchInfiniteQuery(dismissedThreadsQuery());
    expect(first).toEqual({ pageParams: [undefined], pages: [dismissed] });
    expect(reads.whatWentOut()).toEqual([]);

    // Requesting the next page ("Show more") reads from the seeded first page's next_cursor.
    const options = dismissedThreadsQuery();
    const observer = new InfiniteQueryObserver(client, options);
    expect(observer.getCurrentResult().hasNextPage).toBe(true);
    const next = await observer.fetchNextPage();
    expect(next.data).toEqual({
      pageParams: [undefined, nextCursor],
      pages: [dismissed, secondPage],
    });
    expect(reads.listMyReplies).toHaveBeenCalledWith({
      cursor: nextCursor,
      kind: INBOX_THREAD_KINDS,
      state: "dismissed",
    });
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

/** The part of an Inbox landing that reads nothing, over which each row below sets its reads. */
function openedReads(reads: Partial<LandingInboxOpenedReads>): LandingInboxOpenedReads {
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

// The landing names the row the Inbox's reading column opens and carries what the column reads
// of it (`page.inbox.opened_reads`), so the column draws the row from the landing and its own
// reads - the live editor's admission read, the names a body cites - go out with the page's
// first. Each kind of row is a landing of its own here, read into a client of its own, and every
// read is made through the factory the column's own reader mounts: none of them goes out.
test("an inbox landing seeds what the reading column reads of the row it opens", async () => {
  const reads = readsBehindTheLanding();
  const clients: QueryClient[] = [];
  const landed = async (opened: string, part: LandingInboxOpenedReads): Promise<QueryClient> => {
    const getLanding = spyOn(api, "getLanding").mockResolvedValue(
      landing({ inbox: { dismissed: null, opened, opened_reads: part, threads } })
    );
    const client = dashboardClient();
    clients.push(client);
    try {
      await client.fetchQuery({
        ...whoAmIQuery(),
        queryFn: ({ client: on }) => readLanding(on, "/"),
      });
    } finally {
      getLanding.mockRestore();
    }
    return client;
  };
  const text = { markdown: "# Spec\n", token: "t-1", unsettled: false, version: 1 };
  try {
    // A question written as a decision block of the issue's spec: the issue, the spec under the
    // keys the column and the live document read it by, and the issue's asks, which the
    // document's decision blocks are drawn from (`features/inbox/PaneDocument.tsx`,
    // `features/doc/ProofDocument.tsx`).
    const decision = await landed(
      "ask-a",
      openedReads({
        artifact: specArtifact,
        artifact_id: specArtifact.id,
        asks: openAsks,
        blocks: planBlocks,
        issue,
        issue_key: "CORE-1",
        text,
      })
    );
    const decidedIssue = await decision.fetchQuery(issueQuery("CORE-1"));
    const decidedArtifact = await decision.fetchQuery(artifactQueryOptions(specArtifact.id));
    const decidedText = await decision.fetchQuery(liveTextQueryOptions(specArtifact.id));
    const decidedBlocks = await decision.fetchQuery(artifactBlocksQuery(specArtifact.id));
    const decidedAsks = await decision.fetchQuery(ownerAsksQuery({ issue: "CORE-1" }));
    // A key of the issue or of its asks that the landing left unseeded is filled by a read: the
    // row fails naming each one sent, by the route the api client sends it to (`api.getIssue`,
    // `api.listIssueAsks`).
    expect([
      ...reads.getIssue.mock.calls.map(([key]) => `GET /api/v1/issues/${key}`),
      ...reads.listIssueAsks.mock.calls.map(
        ([key, state]) => `GET /api/v1/issues/${key}/asks?state=${state ?? "all"}`
      ),
    ]).toEqual([]);
    expect(decidedIssue).toEqual(issue);
    expect(decidedArtifact).toEqual(specArtifact);
    expect(decidedText).toEqual(text);
    expect(decidedBlocks).toEqual(planBlocks);
    expect(decidedAsks).toEqual(openAsks);

    // A comment thread on the issue: the issue and its whole comment list
    // (`features/inbox/ThreadBody.tsx`).
    const commented = await landed(
      "reply:comment-root",
      openedReads({ comments: [comment], issue, issue_key: "CORE-1" })
    );
    expect(await commented.fetchQuery(issueQuery("CORE-1"))).toEqual(issue);
    expect(await commented.fetchQuery(ownerCommentsQuery({ issue: "CORE-1" }))).toEqual([comment]);

    // An issue message thread: the issue and its message threads.
    const messaged = await landed(
      "reply:message-1",
      openedReads({ issue, issue_key: "CORE-1", messages: [conversation("CORE-1")] })
    );
    expect(await messaged.fetchQuery(issueMessagesQuery("CORE-1"))).toEqual([
      conversation("CORE-1"),
    ]);

    // An ask's thread, under the ask's own id (`features/inbox/ThreadPane.tsx`).
    const asked = await landed("reply:ask-thread", openedReads({ ask_thread: askThread }));
    expect(await asked.fetchQuery(askThreadQuery("ask-thread"))).toEqual(askThread);

    // An Agent row: its session's conversations.
    const sent = await landed(
      "agent:message-1",
      openedReads({ agent_messages: [conversation(null)], session_id: "s1" })
    );
    expect(await sent.fetchQuery(agentMessagesQuery("s1"))).toEqual([conversation(null)]);

    // A comment thread in a project document that names no anchor: the document by its address,
    // which the thread finds its id by (`useProjectArtifact`), and the document's own comments.
    const inDocument = await landed(
      "reply:document-root",
      openedReads({ artifact: projectDocument, artifact_id: projectDocument.id, comments: [] })
    );
    expect(
      await inDocument.fetchQuery(projectArtifactQuery({ project: "CORE", slug: "rollout-md" }))
    ).toEqual(projectDocument);
    expect(
      await inDocument.fetchQuery(ownerCommentsQuery({ artifact: projectDocument.id }))
    ).toEqual([]);

    // A comment anchored in a project document the column opens: the document and its own asks.
    const anchored = await landed(
      "reply:anchored-root",
      openedReads({
        artifact: projectDocument,
        artifact_id: projectDocument.id,
        blocks: [],
        comments: [],
        document_asks: [],
        text,
      })
    );
    expect(await anchored.fetchQuery(liveTextQueryOptions(projectDocument.id))).toEqual(text);
    expect(await anchored.fetchQuery(ownerAsksQuery({ artifact: projectDocument.id }))).toEqual([]);

    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    reads.restore();
    for (const client of clients) client.clear();
  }
});

// The Inbox's address narrows what it lists, and the landing names the row its reading column
// opens there: so a landing of the Inbox page carries the address's narrowing, as the page reads
// it, under the landing's own names (`inboxLandingRead`), and another page's search carries none.
test("an inbox landing carries the address's narrowing, and another page's search none", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(landing());
  const client = dashboardClient();
  try {
    await readLanding(client, "/", "?sort=urgency&q=Canary+Rollout&item=ask-1");
    expect(getLanding.mock.calls[0]?.[0]).toEqual({
      column: "1",
      item: "ask-1",
      page: "inbox",
      sort: "urgency",
      word: ["canary", "rollout"],
    });
    getLanding.mockClear();
    await readLanding(client, "/agents", "?sort=urgency");
    expect(getLanding.mock.calls[0]?.[0]).toEqual({ page: "inbox" });
  } finally {
    getLanding.mockRestore();
    client.clear();
  }
});

test("landingReadOf sends column=1 only on the Inbox when the reading column shows or ?item= is named", () => {
  // Inbox at wide width: column=1 with or without ?item=.
  expect(landingReadOf("/", "", { readingColumn: true })).toEqual({ column: "1", page: "inbox" });
  expect(landingReadOf("/", "?item=ask-1", { readingColumn: true })).toEqual({
    column: "1",
    item: "ask-1",
    page: "inbox",
  });
  // Inbox below reading-column width: column=1 only when ?item= opens a reading view.
  expect(landingReadOf("/", "", { readingColumn: false })).toEqual({ page: "inbox" });
  expect(landingReadOf("/", "?show=dismissed", { readingColumn: false })).toEqual({
    page: "inbox",
    show: "dismissed",
  });
  expect(landingReadOf("/", "?item=ask-1", { readingColumn: false })).toEqual({
    column: "1",
    item: "ask-1",
    page: "inbox",
  });
  // Non-Inbox routes that ask for page=inbox never send column=1, even at wide width or with ?item=.
  for (const pathname of [
    "/agents",
    "/settings",
    "/delivery",
    "/machines",
    "/priorities",
    "/people/alice",
  ]) {
    expect(landingReadOf(pathname, "?item=ask-1", { readingColumn: true })).toEqual({
      page: "inbox",
    });
  }
  // Non-Inbox landing arms never carry column=1.
  expect(landingReadOf("/issues/CORE-1", "", { readingColumn: true })).toEqual({
    key: "CORE-1",
    page: "issue",
  });
  expect(landingReadOf("/projects/CORE", "", { readingColumn: true })).toEqual({
    page: "board",
    project: "CORE",
  });
  expect(landingReadOf("/projects/CORE/documents/rollout-md", "", { readingColumn: true })).toEqual(
    {
      page: "document",
      project: "CORE",
      slug: "rollout-md",
    }
  );

  // Default readingColumn reads window.matchMedia(READING_PANE_QUERY).matches and guards an absent matchMedia.
  const originalMatchMedia = Object.getOwnPropertyDescriptor(window, "matchMedia");
  const setMatchMedia = (value: unknown) =>
    Object.defineProperty(window, "matchMedia", { configurable: true, value, writable: true });
  try {
    setMatchMedia((query: string) => ({ matches: query === READING_PANE_QUERY }));
    expect(landingReadOf("/")).toEqual({ column: "1", page: "inbox" });
    expect(landingReadOf("/agents")).toEqual({ page: "inbox" });

    setMatchMedia(() => ({ matches: false }));
    expect(landingReadOf("/")).toEqual({ page: "inbox" });
    expect(landingReadOf("/", "?item=ask-1")).toEqual({
      column: "1",
      item: "ask-1",
      page: "inbox",
    });

    setMatchMedia(undefined);
    expect(landingReadOf("/")).toEqual({ page: "inbox" });
    expect(landingReadOf("/", "?item=ask-1")).toEqual({
      column: "1",
      item: "ask-1",
      page: "inbox",
    });

    // The window is asked only where its answer decides the landing's `column`: the Inbox's own
    // address with no `?item=`.
    let asked = 0;
    setMatchMedia(() => {
      asked += 1;
      return { matches: true };
    });
    landingReadOf("/agents");
    landingReadOf("/issues/CORE-1");
    landingReadOf("/", "?item=ask-1");
    expect(asked).toBe(0);
    landingReadOf("/");
    expect(asked).toBe(1);
  } finally {
    if (originalMatchMedia !== undefined) {
      Object.defineProperty(window, "matchMedia", originalMatchMedia);
    } else {
      Reflect.deleteProperty(window, "matchMedia");
    }
  }
});

// A deployment that serves addresses beside its canonical one names them all in the landing's
// viewer, as `GET /auth/whoami` names them, and a cold page reads no whoami: so the landing's list
// is the one the page reads every dashboard URL against (`api/origins.ts`), and a link at the
// canonical or a former address is a reference on a page served at another. A landing that names
// none leaves the page's own origin alone, as a whoami answer that names none does.
test("the origins the landing's viewer names are the ones the page reads a dashboard link against", async () => {
  const canonical = "https://a.example.test";
  const served = "https://b.example.test";
  const former = "https://old.example.test";
  const named = [canonical, served, former];
  const answer = landing();
  const getLanding = spyOn(api, "getLanding").mockResolvedValue({
    ...answer,
    viewer: { ...answer.viewer, origins: named },
  });
  const whoAmI = spyOn(api, "whoAmI");
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    const viewer = await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/"),
    });

    expect(viewer).toEqual({ event_head: "41", kind: "user", login: "alice", origins: named });
    expect(dispatchOrigins()).toEqual([window.location.origin, ...named]);
    for (const origin of [canonical, former]) {
      expect(referenceRouteFromHref(`${origin}/issues/CORE-1`)).toEqual({
        key: "CORE-1",
        kind: "issue",
      });
    }
    expect(whoAmI).not.toHaveBeenCalled();

    getLanding.mockResolvedValue(answer);
    await readLanding(client, "/");

    expect(dispatchOrigins()).toEqual([window.location.origin]);
    expect(referenceRouteFromHref(`${canonical}/issues/CORE-1`)).toBeUndefined();
  } finally {
    getLanding.mockRestore();
    whoAmI.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a part the landing leaves out is read from its own route", async () => {
  // A Dispatch whose broker did not answer, whose priorities it could not read, whose issue the
  // reader may not read and whose coverage it therefore could not read either: each part is
  // null, and the page reads it where it read it before.
  const answer = issueLanding();
  const getLanding = spyOn(api, "getLanding").mockResolvedValue({
    ...answer,
    page: {
      ...answer.page,
      issue:
        answer.page.issue === null
          ? null
          : { ...answer.page.issue, coverage: null, issue: null, results: null },
    },
    shell: { ...shell, credential_requests: null, priority_summary: null },
  });
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1"),
    });

    expect(await client.fetchQuery(issueQuery("CORE-1"))).toEqual({
      ...issue,
      title: "Read again",
    });
    expect(await client.fetchQuery(credentialPendingQuery())).toBeNull();
    expect(await client.fetchQuery(prioritySummaryQuery())).toEqual({
      ...prioritySummary,
      work_under_no_priority: { by_project: {}, count: 9, issues: [] },
    });
    expect(await client.fetchQuery(issueCoverageQuery("CORE-1"))).toEqual({
      ...coverage,
      gaps: ["read again"],
    });
    // The results, which a landing leaves out where GitHub did not answer within its bound.
    expect(await client.fetchQuery(issueResultsQuery("CORE-1"))).toEqual({
      checks: [],
      issue: "CORE-1",
      verification_artifact_id: "",
    });
    // An answer that carries no issue carries no project to put its sources under, so that key
    // is unseeded however full the answer's own `architecture_sources` was, and the components
    // line reads it for itself.
    expect(await client.fetchQuery(projectArchitectureSourcesQuery("CORE"))).toEqual([]);
    expect(reads.whatWentOut()).toEqual([
      "getCredentialPending",
      "getIssue",
      "getIssueCoverage",
      "getIssueResults",
      "listPriorities",
      "listProjectArchitectureSources",
    ]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a landing a server cannot answer leaves every read where it was", async () => {
  // The 404 of a Dispatch older than the landing route, which a rolling deploy puts in front of a
  // browser - the answer its router gives a path no route serves (`writeNoRoute` in
  // `packages/envoy/internal/dispatch/routes/router.go`) - and a server that failed some other
  // way: both leave the page falling back to its per-resource routes.
  for (const failure of [
    new ApiError(404, {
      code: "NOT_FOUND",
      error: `${NO_ROUTE_MESSAGE_PREFIX}GET /api/v1/landing`,
    }),
    new ApiError(500, { error: "boom" }),
  ]) {
    const getLanding = spyOn(api, "getLanding").mockRejectedValue(failure);
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "41",
      kind: "user",
      login: "alice",
    });
    const reads = readsBehindTheLanding();
    const client = dashboardClient();
    try {
      const viewer: AuthenticatedUser = await client.fetchQuery({
        ...whoAmIQuery(),
        queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1"),
      });

      expect(viewer).toEqual({ event_head: "41", kind: "user", login: "alice" });
      expect(whoAmI).toHaveBeenCalledTimes(1);
      // Nothing is seeded, so each read runs and answers what its own route answers.
      expect(await client.fetchQuery(issueQuery("CORE-1"))).toEqual({
        ...issue,
        title: "Read again",
      });
      expect(await client.fetchQuery(inboxQuery())).toEqual([]);
      expect(await client.fetchQuery(myRepliesCountQuery())).toBe(9);
      expect(reads.whatWentOut()).toEqual(["getInbox", "getIssue", "listMyReplies"]);
    } finally {
      getLanding.mockRestore();
      whoAmI.mockRestore();
      reads.restore();
      client.clear();
    }
  }
});

test("the refusals the page is drawn from reach it rather than a fallback read", async () => {
  // The 401 `AuthGate` draws its sign-in page from, and the two 503s about the event log's head,
  // which the query client asks again - `EVENT_HEAD_UNAVAILABLE` by its code, and
  // `EVENT_HEAD_READ_FAILED` as any 5xx (`queryRetry`, `api/query-client.ts`): each is the answer
  // about this page, so no second read may stand in for it.
  for (const refusal of [
    new ApiError(401, { code: "NO_IDENTITY", error: "no identity" }),
    new ApiError(503, { code: "EVENT_HEAD_UNAVAILABLE", error: "ask again" }),
    new ApiError(503, { code: "EVENT_HEAD_READ_FAILED", error: "unreadable" }),
  ]) {
    const getLanding = spyOn(api, "getLanding").mockRejectedValue(refusal);
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "41",
      kind: "user",
      login: "alice",
    });
    const client = dashboardClient();
    try {
      const refused = await client
        .fetchQuery({
          ...whoAmIQuery(),
          queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1"),
        })
        .catch((error: unknown) => error);

      expect(refused).toBe(refusal);
      expect(whoAmI).not.toHaveBeenCalled();
    } finally {
      getLanding.mockRestore();
      whoAmI.mockRestore();
      client.clear();
    }
  }
});

// A tab asks who is signed in again when another tab signs in or out (`askSignInAgain`,
// `api/query-client.ts`), cancelling the check still out first, which on a cold page is the
// landing. That landing's answer may be the signed-out person's, or older than the head the check
// after it gives the feed, so it seeds nothing however it ends, and no whoami stands in for it.
test("a landing cancelled before it answers seeds nothing and reads no whoami in its place", async () => {
  const former = "https://old.example.test";
  const answer = issueLanding();
  // The two ways the request ends once the cancel aborts its signal: with the abort, as a
  // browser's fetch ends, or with the answer all the same, which the server had already sent.
  for (const ending of ["aborted", "answered"] as const) {
    const landed = Promise.withResolvers<LandingResponse>();
    const getLanding = spyOn(api, "getLanding").mockImplementation((_read, init) => {
      const signal = init?.signal;
      if (ending === "aborted") {
        signal?.addEventListener("abort", () => landed.reject(signal.reason), { once: true });
      }
      return landed.promise;
    });
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "42",
      kind: "user",
      login: "bob",
    });
    const client = dashboardClient();
    window.history.pushState({}, "", "/issues/CORE-1");
    try {
      // The origins the page held before the landing went out, which a late answer must leave
      // as they were.
      const before = [...dispatchOrigins()];
      const cold = client.fetchQuery(whoAmIQuery()).catch((error: unknown) => error);
      expect(getLanding).toHaveBeenCalledTimes(1);
      await client.cancelQueries({ queryKey: whoAmIQuery().queryKey });
      expect(await cold).toBeInstanceOf(CancelledError);

      landed.resolve({ ...answer, viewer: { ...answer.viewer, origins: [former] } });
      await settle();

      // `["whoami"]` is the cache's only key, nothing was written beside it, and the origins are
      // the ones held before.
      const queries = client.getQueryCache().getAll();
      expect(
        {
          keys: queries.map((query) => query.queryKey),
          origins: [...dispatchOrigins()],
          whoAmI: whoAmI.mock.calls.length,
        },
        `the landing ${ending}`
      ).toEqual({ keys: [["whoami"]], origins: before, whoAmI: 0 });
    } finally {
      window.history.pushState({}, "", "/");
      getLanding.mockRestore();
      whoAmI.mockRestore();
      client.clear();
    }
  }
});

test("the landing is read for the page the address is on", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(landing());
  const client = dashboardClient();
  try {
    for (const [pathname, read] of [
      ["/issues/CORE-1", { key: "CORE-1", page: "issue" }],
      // The three tabs whose own reads the landing carries name themselves, an ask's, a
      // comment's, a message's and a handoff's address naming the Conversation, where today's
      // page opens them; every other tab and a document's address name none.
      ["/issues/CORE-1/plan", { key: "CORE-1", page: "issue", tab: "plan" }],
      ["/issues/CORE-1/verification", { key: "CORE-1", page: "issue", tab: "verification" }],
      ["/issues/CORE-1/conversation", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/asks/ask-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/comments/c-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/messages/m-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/handoffs/h-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/spec", { key: "CORE-1", page: "issue" }],
      ["/issues/CORE-1/steps", { key: "CORE-1", page: "issue" }],
      ["/issues/CORE-1/decisions", { key: "CORE-1", page: "issue" }],
      ["/issues/CORE-1/artifacts/plan-md", { key: "CORE-1", page: "issue" }],
      [
        "/projects/CORE/documents/rollout-md",
        { page: "document", project: "CORE", slug: "rollout-md" },
      ],
      ["/projects/CORE", { page: "board", project: "CORE" }],
      ["/projects/CORE/issues", { page: "board", project: "CORE" }],
      ["/projects/CORE/architecture", { page: "board", project: "CORE" }],
      ["/", { page: "inbox" }],
      // An address that names neither issue nor project asks for the one page that needs no name
      // of its own; the shell is what such a page is drawn from.
      ["/agents", { page: "inbox" }],
      ["/settings", { page: "inbox" }],
    ] as const) {
      getLanding.mockClear();
      await readLanding(client, pathname);
      // The address rides in the comparison, so a failure says which one asked wrongly.
      expect([pathname, getLanding.mock.calls[0]?.[0]]).toEqual([pathname, read]);
    }
  } finally {
    getLanding.mockRestore();
    client.clear();
  }
});

// `["whoami"]` is not only the cold read: `AuthGate` and the callers the `whoAmIQuery` doc names
// (`api/queries.ts`) ask it again to learn whether the session still stands, which is one
// `GET /auth/whoami`. So the landing is the read a page with no viewer makes, and nothing else
// makes it.
test("the landing is the cold read alone: a refetch that holds a viewer reads whoami", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(issueLanding());
  // A viewer of its own, so a read answered by this one cannot pass as the landing's.
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "42",
    kind: "user",
    login: "alice",
  });
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  window.history.pushState({}, "", "/issues/CORE-1");
  try {
    // Cold: the client holds no viewer, so this is the one read that draws the page.
    const first = await client.fetchQuery(whoAmIQuery());

    expect(first).toEqual({ event_head: "41", kind: "user", login: "alice" });
    expect(getLanding).toHaveBeenCalledTimes(1);
    expect(whoAmI).not.toHaveBeenCalled();
    expect(client.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey)).toEqual(issue);

    // Warm: the page has moved on from what that landing seeded - a write landed, an event came
    // in - and then something asks whether the session still stands. The invalidation is what
    // each of those callers makes; `AuthGate`'s observer is what refetches on it, and this read
    // stands in for that observer.
    client.setQueryData(issueQuery("CORE-1").queryKey, { ...issue, title: "Moved on" });
    await client.invalidateQueries({ queryKey: whoAmIQuery().queryKey });
    const again = await client.fetchQuery(whoAmIQuery());

    expect(again).toEqual({ event_head: "42", kind: "user", login: "alice" });
    expect(whoAmI).toHaveBeenCalledTimes(1);
    expect(getLanding).toHaveBeenCalledTimes(1);
    // Nothing was seeded: the issue the page holds is the one the page put there, not the one
    // the landing's answer carries, and no other key was written either.
    expect(client.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey)).toEqual({
      ...issue,
      title: "Moved on",
    });
    expect(reads.whatWentOut()).toEqual([]);

    // A sign-out resets this key rather than invalidating it (`app.tsx`), which drops the viewer
    // with it, so the next person to sign in here lands on a cold read and gets their own page
    // seeded.
    await client.resetQueries({ queryKey: whoAmIQuery().queryKey });
    const afterSignOut = await client.fetchQuery(whoAmIQuery());

    expect(afterSignOut).toEqual({ event_head: "41", kind: "user", login: "alice" });
    expect(getLanding).toHaveBeenCalledTimes(2);
    expect(whoAmI).toHaveBeenCalledTimes(1);
    expect(client.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey)).toEqual(issue);
  } finally {
    window.history.pushState({}, "", "/");
    getLanding.mockRestore();
    whoAmI.mockRestore();
    reads.restore();
    client.clear();
  }
});
