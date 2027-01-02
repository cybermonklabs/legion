import { beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Ask,
  AskRead,
  DispatchEvent,
  EventType,
  InboxRow,
  IssueSummary,
} from "@legion/contracts";
import {
  CancelledError,
  QueryClient,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
} from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { hasPendingAskThreadInvalidation } from "../api/ask-thread-freshness";
import { checkInThreadsKey, issueCheckInQuery, threadRemindersQuery } from "../api/check-ins";
import { api } from "../api/client";
import { doneIssuesKey, issueCountQuery } from "../api/done-issues";
import { subscribeReload } from "../api/event-compatibility";
import {
  markAskThreadsSeededByAnInFlightInbox,
  mergeEventPages,
  prependEventToLog,
  useEventFeed,
} from "../api/event-feed";
import { askThreadsIssue, eventRefreshTargets } from "../api/event-refresh";
import { issueMapQuery } from "../api/issue-map";
import { type EventsHandlers, liveSocketFor } from "../api/live-socket";
import {
  advancesIssuesQuery,
  agentCommentsQuery,
  askThreadQuery,
  inboxQuery,
  inboxThreadsQuery,
  issueMilestonesQuery,
  issueQuery,
  issueResultsQuery,
  issueStepsQuery,
  listingFirstPageQuery,
  myInboxCountQuery,
  myRepliesOwnerQuery,
  prioritiesQuery,
  priorityHistoryQuery,
  prioritySummaryQuery,
  projectArchitectureSourcesQuery,
  projectDefaultAssigneesQuery,
  projectIssuesQuery,
  projectsQuery,
  userStateQuery,
} from "../api/queries";
import { ownQuery, refreshQueries } from "../api/query-refresh";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { useAskAnswerForm } from "../features/inbox/useAskAnswerForm";
import { knownSessionQuery } from "../features/refs/known-sessions";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import {
  blockQuery,
  documentSummaryQuery,
  issueSummaryQuery,
} from "../features/refs/reference-queries";
import { askQuery, commentQuery } from "../features/refs/reference-target";
import { replyRow } from "../features/threads/replies-fixture";
import { asInboxAnswers } from "./network";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const READS = {
  advancesWork: { key: advancesIssuesQuery({ advances: "linkage-closure" }, true).queryKey },
  parkedWork: {
    key: advancesIssuesQuery(
      { advances: "any", statuses: ["backlog", "icebox"], moved: true },
      true
    ).queryKey,
  },
  noPriorityWork: {
    key: advancesIssuesQuery(
      { advances: "none", statuses: ["in_progress", "testing", "needs_review", "retro"] },
      true
    ).queryKey,
  },
  otherAdvancesWork: { key: advancesIssuesQuery({ advances: "oss-verify" }, true).queryKey },
  agentsPicker: { key: ["agents", "issue-picker"] },
  agentConversation: { key: agentCommentsQuery("planner").queryKey },
  otherAgentConversation: { key: agentCommentsQuery("reviewer").queryKey },
  answers: { key: ["me", "answers"] },
  architecture: { key: ["architecture", "CORE"] },
  ask: { key: askQuery("ask-1").queryKey },
  askPanel: {
    data: { edges: [], node: { id: "ask-9", kind: "ask" } },
    key: ["references", "to", "dispatch://CORE-9/ask/ask-9"],
  },
  asks: { key: ["asks", "CORE-1"] },
  askThreads: { key: ["asks", "CORE-1", "thread"] },
  collaborators: { key: ["issue", "CORE-1", "collaborators"] },
  comment: { key: commentQuery("comment-1").queryKey },
  commentBlock: {
    data: { edges: [], node: { id: "comment/comment-1#b2", kind: "block" } },
    key: blockQuery("dispatch://CORE-1/comment/comment-1#b-b2").queryKey,
  },
  commentBlockPinned: {
    data: { edges: [], node: { id: "comment/comment-1#b2", kind: "block" } },
    key: blockQuery("dispatch://CORE-1/comment/comment-1#b-b2@v1").queryKey,
  },
  comments: { key: ["comments", "CORE-1"] },
  components: { key: ["components", "CORE"] },
  conversationTree: { key: ["conversation-tree", "CORE-1"] },
  decisions: { key: ["decisions", "CORE-1"] },
  detail: { key: issueQuery("CORE-1").queryKey },
  docAskPanel: {
    data: { edges: [], node: { id: "ask-7", kind: "ask" } },
    key: ["references", "to", "dispatch://CORE/artifact/plan-md/ask/ask-7"],
  },
  docAsks: {
    data: [{ id: "ask-7", question: "Ship it?" }],
    key: ["artifact", "artifact-1", "asks"],
  },
  docBlocks: {
    data: [{ from: 0, id: "intro", to: 4, type: "paragraph" }],
    key: ["artifact", "artifact-1", "blocks"],
  },
  docSummary: { data: { id: "artifact-1" }, key: documentSummaryQuery("CORE", "plan-md").queryKey },
  documentPage: { data: { id: "artifact-1" }, key: ["artifact-ref", "CORE/plan-md"] },
  documentPanel: {
    data: { edges: [], node: { id: "artifact-1", kind: "artifact" } },
    key: ["references", "to", "dispatch://CORE/artifact/plan-md"],
  },
  grandparent: { key: issueQuery("CORE-00").queryKey },
  grandparentMap: { key: issueMapQuery("CORE-00").queryKey },
  handoffs: { key: ["handoffs", "CORE-1"] },
  inbox: { key: inboxQuery().queryKey },
  inboxThreads: { key: inboxThreadsQuery().queryKey },
  issuePanel: {
    data: { edges: [], node: { id: "CORE-1", kind: "issue" } },
    key: ["references", "to", "dispatch://CORE-1"],
  },
  labelledProjectList: { key: projectIssuesQuery("CORE", ["ui"]).queryKey },
  log: { key: ["events", "CORE-1"] },
  map: { key: issueMapQuery("CORE-1").queryKey },
  movedComment: { key: commentQuery("message-2").queryKey },
  messageBlock: {
    data: { edges: [], node: { id: "message/message-0#b1", kind: "block" } },
    key: blockQuery("dispatch://CORE-1/message/message-0#b-b1").queryKey,
  },
  newParentPanel: {
    data: { edges: [], node: { id: "CORE-8", kind: "issue" } },
    key: ["references", "to", "dispatch://CORE-8"],
  },
  otherAsk: { key: askQuery("ask-9").queryKey },
  otherCommentBlock: {
    data: { edges: [], node: { id: "comment/comment-9#b2", kind: "block" } },
    key: blockQuery("dispatch://CORE-1/comment/comment-9#b-b2").queryKey,
  },
  otherDocSummary: {
    data: { id: "artifact-2" },
    key: documentSummaryQuery("CORE", "notes-md").queryKey,
  },
  otherDocumentPage: { data: { id: "artifact-2" }, key: ["artifact-ref", "CORE/notes-md"] },
  otherHandoffs: { key: ["handoffs", "CORE-9"] },
  otherMovedComment: { key: commentQuery("message-9").queryKey },
  otherProjectAsks: { key: ["asks", "OTHER-1"] },
  otherProjectList: { key: projectIssuesQuery("OTHER", []).queryKey },
  otherResults: { key: issueResultsQuery("CORE-9").queryKey },
  otherSpecBlock: {
    data: {
      edges: [],
      node: {
        id: "CORE-1/spec#outro",
        kind: "block",
        parent: { id: "artifact-3", kind: "artifact" },
      },
    },
    key: blockQuery("dispatch://CORE-1/spec#b-outro").queryKey,
  },
  otherSteps: { key: issueStepsQuery("CORE-9").queryKey },
  parent: { key: issueQuery("CORE-0").queryKey },
  parentMap: { key: issueMapQuery("CORE-0").queryKey },
  parentPanel: {
    data: {
      edges: [{ direction: "in", kind: "child_of", node: { id: "CORE-1", kind: "issue" } }],
      node: { id: "CORE-0", kind: "issue" },
    },
    key: ["references", "to", "dispatch://CORE-0"],
  },
  parentSummary: { key: issueSummaryQuery("CORE-0").queryKey },
  pinned: { key: ["issues", "pinned"] },
  priorities: { key: prioritiesQuery().queryKey },
  priorityHistory: { key: priorityHistoryQuery("linkage-closure").queryKey },
  prioritySummary: { key: prioritySummaryQuery().queryKey },
  projectDefaultAssignees: { key: projectDefaultAssigneesQuery().queryKey },
  projectList: { key: projectIssuesQuery("CORE", []).queryKey },
  projects: { key: projectsQuery().queryKey },
  referenceTargets: {
    key: ["reference-targets", ["dispatch://CORE-1/comment/comment-1", "dispatch://CORE-1/spec"]],
  },
  referencesTab: { key: ["issue", "CORE-1", "references"] },
  inboxCount: { key: myInboxCountQuery().queryKey },
  replies: { key: myRepliesOwnerQuery({ artifact: "artifact-replies" }).queryKey },
  results: { key: issueResultsQuery("CORE-1").queryKey },
  rootComment: { key: commentQuery("root-1").queryKey },
  movedRoot: { key: commentQuery("message-0").queryKey },
  searchAnswer: { key: ["search", "zarquon", { keywords_only: true }] },
  specBlock: {
    data: {
      edges: [],
      node: {
        id: "CORE-1/spec#intro",
        kind: "block",
        parent: { id: "artifact-3", kind: "artifact" },
      },
    },
    key: blockQuery("dispatch://CORE-1/spec#b-intro").queryKey,
  },
  specBlockPinned: {
    data: {
      edges: [],
      node: {
        id: "CORE-1/spec#intro",
        kind: "block",
        parent: { id: "artifact-3", kind: "artifact" },
      },
    },
    key: blockQuery("dispatch://CORE-1/spec#b-intro@v2").queryKey,
  },
  specDocument: { key: ["artifact", "artifact-3"] },
  specPanel: {
    data: { edges: [], node: { id: "artifact-3", kind: "artifact" } },
    key: ["references", "to", "dispatch://CORE-1/spec"],
  },
  specPanelBySlug: {
    data: { edges: [], node: { id: "artifact-3", kind: "artifact" } },
    key: ["references", "to", "dispatch://CORE-1/artifact/spec"],
  },
  steps: { key: issueStepsQuery("CORE-1").queryKey },
  summary: { key: issueSummaryQuery("CORE-1").queryKey },
  thread: {
    data: { ask: { asked_of: null, id: "ask-1", issue_key: "CORE-1", state: "open" } },
    key: askThreadQuery("ask-1").queryKey,
  },
  threadAnswered: {
    data: { ask: { asked_of: null, id: "ask-3", issue_key: "CORE-1", state: "answered" } },
    key: askThreadQuery("ask-3").queryKey,
  },
  threadHandedOn: {
    data: {
      ask: { asked_of: "dave@example.com", id: "ask-2", issue_key: "CORE-1", state: "open" },
    },
    key: askThreadQuery("ask-2").queryKey,
  },
  threadOnDocument: {
    data: {
      ask: {
        anchor_artifact: { name: "plan.md", primary: false, project: "CORE", slug: "plan-md" },
        asked_of: null,
        id: "ask-7",
        issue_key: null,
        state: "open",
      },
    },
    key: askThreadQuery("ask-7").queryKey,
  },
  threadOnOtherDocument: {
    data: {
      ask: {
        anchor_artifact: { name: "notes.md", primary: false, project: "OTHER", slug: "notes-md" },
        asked_of: null,
        id: "ask-8",
        issue_key: null,
        state: "open",
      },
    },
    key: askThreadQuery("ask-8").queryKey,
  },
  threadOnOtherIssue: {
    data: { ask: { asked_of: null, id: "ask-9", issue_key: "CORE-9", state: "open" } },
    key: askThreadQuery("ask-9").queryKey,
  },
  threadOnOtherProject: {
    data: { ask: { asked_of: null, id: "ask-6", issue_key: "OTHER-1", state: "open" } },
    key: askThreadQuery("ask-6").queryKey,
  },
  unrelatedDetail: { key: issueQuery("CORE-9").queryKey },
  unrelatedFullDetail: { key: issueQuery("CORE-9", true).queryKey },
  unrelatedMap: { key: issueMapQuery("CORE-9").queryKey },
  unrelatedPanel: {
    data: { edges: [], node: { id: "CORE-9", kind: "issue" } },
    key: ["references", "to", "dispatch://CORE-9"],
  },
  unrelatedReferencesTab: { key: ["issue", "CORE-9", "references"] },
  userState: { key: userStateQuery().queryKey },
} satisfies Record<string, { data?: unknown; key: QueryKey }>;

type ReadName = keyof typeof READS;

interface PageOptions {
  readonly pinned: boolean;
  readonly inboxHolds: boolean;
  readonly treeLists: "component" | "unassigned" | "nowhere";
  readonly threadsHold: boolean;
  readonly inboxRows?: readonly Partial<InboxRow>[];
  readonly askRows?: readonly Partial<Ask>[];
  readonly advances?: Readonly<Partial<Record<ReadName, readonly string[]>>>;
}

const ISSUE_READS: readonly ReadName[] = ["detail", "parent", "grandparent", "unrelatedDetail"];

function dataFor(name: ReadName, page: PageOptions): unknown {
  const advanced = page.advances?.[name];
  if (advanced !== undefined) {
    const row = { advances: advanced.map((id) => ({ id, inherited: false })), key: "CORE-1" };
    return ISSUE_READS.includes(name) ? row : [row];
  }
  if (name === "pinned") {
    return page.pinned ? [{ key: "CORE-1" }] : [{ key: "CORE-5" }];
  }
  if (name === "inbox") {
    if (page.inboxRows !== undefined) return page.inboxRows;
    return page.inboxHolds
      ? [
          { id: "ask-1", issue_key: "CORE-1" },
          { id: "ask-9", issue_key: "CORE-9" },
        ]
      : [{ id: "ask-5", issue_key: "CORE-5" }];
  }
  if (
    page.askRows !== undefined &&
    (name === "asks" || name === "askThreads" || name === "otherProjectAsks" || name === "docAsks")
  ) {
    return page.askRows;
  }
  if (name === "architecture") {
    const listed = [{ key: page.treeLists === "nowhere" ? "CORE-5" : "CORE-1" }];
    return {
      components: [{ id: "web", issues: page.treeLists === "unassigned" ? [] : listed }],
      not_architectural: [],
      retired_links: [],
      unassigned: page.treeLists === "unassigned" ? listed : [],
    };
  }
  if (name === "inboxThreads") {
    const key = page.threadsHold ? "CORE-1" : "CORE-5";
    return {
      as_of: "2026-10-26T00:00:00Z",
      limit: 0,
      offset: 0,
      rows: [{ issue: { key, title: "Ship the release" }, kind: "comment", thread_id: "root-1" }],
      total: 1,
    };
  }
  const read: { data?: unknown; key: QueryKey } = READS[name];
  return read.data ?? { loaded: name };
}

function refreshedReads(event: DispatchEvent, page: Partial<PageOptions> = {}): ReadName[] {
  const options: PageOptions = {
    inboxHolds: true,
    pinned: true,
    threadsHold: true,
    treeLists: "component",
    ...page,
  };
  const queryClient = new QueryClient();
  const names = Object.keys(READS) as ReadName[];
  for (const name of names) {
    queryClient.setQueryData(READS[name].key, dataFor(name, options));
  }
  refreshQueries(queryClient, eventRefreshTargets(event, "alice"));
  return names.filter((name) => queryClient.getQueryState(READS[name].key)?.isInvalidated);
}

test("only an ask reply that changes a listed question refreshes the full Inbox", () => {
  const reply = event("comment.created", { anchor: null, ask_id: "ask-1", id: "comment-2" });
  expect(refreshedReads(reply)).toContain("inbox");
  const closedReply = refreshedReads(reply, { inboxHolds: false });
  expect(closedReply).toContain("asks");
  expect(closedReply).not.toContain("inbox");
});

test("a new question can enter the Inbox, but an edit to an unlisted question cannot", () => {
  const payload = { anchor: null, id: "ask-1", kind: "question" };
  const page = { inboxHolds: false };
  expect(refreshedReads(event("ask.opened", payload), page)).toContain("inbox");
  const edit = refreshedReads(event("ask.edited", payload), page);
  expect(edit).toContain("ask");
  expect(edit).not.toContain("inbox");
});

function event(
  type: DispatchEvent["type"],
  payload: Record<string, unknown> = {},
  overrides: Partial<DispatchEvent> = {}
): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-10-26T00:00:00Z",
    id: 12,
    issue_key: "CORE-1",
    notify: true,
    payload,
    project: "CORE",
    seq: 4,
    type,
    ...overrides,
  } as DispatchEvent;
}

test("an ask handed to the viewer can enter an Inbox that did not list it", async () => {
  const viewer = "alice@example.com";
  const entered = issueAsk({ asked_of: viewer, id: "handed-on", waiting_on_person: viewer });
  const client = new QueryClient();
  const options = inboxQuery();
  client.setQueryData(options.queryKey, []);
  const read = spyOn(api, "getInbox").mockResolvedValue([entered]);
  const observer = new QueryObserver(client, { ...options, staleTime: Infinity });
  const stop = observer.subscribe(() => {});
  try {
    expect(read).not.toHaveBeenCalled();
    refreshQueries(
      client,
      eventRefreshTargets(
        event("ask.asked_of", {
          asked_of: viewer,
          id: entered.id,
          thread_logins: ["bob@example.com", viewer],
        }),
        viewer
      )
    );
    await waitFor(() =>
      expect(observer.getCurrentResult().data).toEqual(asInboxAnswers([entered]))
    );
    expect(read).toHaveBeenCalledTimes(1);
  } finally {
    stop();
    client.clear();
    read.mockRestore();
  }
});

function issue(fields: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    assignee: "alice@example.com",
    blocked_by: [],
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    key: "CORE-1",
    parent: "CORE-0",
    priority: 1,
    resolved_priority: 1,
    priority_from: null,
    project: "CORE",
    status: "in_progress",
    title: "Ship the release",
    ...fields,
  };
}

const documentOwner = { artifact_id: "artifact-1", issue_key: null, project: "CORE" } as const;

function roleUndelivered(owner: Partial<DispatchEvent> = {}): DispatchEvent {
  return event(
    "role.undelivered",
    {
      dropped_at: "2026-10-26T03:00:00Z",
      event_id: 11,
      event_type: "comment.created",
      keeps: 3,
      kept_at: "2026-10-26T02:00:00Z",
      reason: "expired",
      role: "reviewer",
    },
    { actor: { id: "dispatch-outbox", kind: "system" }, notify: false, ...owner }
  );
}

interface Rule {
  readonly event: DispatchEvent;
  readonly page?: Partial<PageOptions>;
  readonly refreshes: readonly ReadName[];
  readonly spares: readonly ReadName[];
}

const claimStepChanged = event(
  "issue.claim_step_changed",
  {
    task: "prepare",
    step: {
      step: 1,
      name: "prepare",
      state: "done",
      started_at: null,
      ended_at: "2027-01-02T04:58:45Z",
    },
    unfinished_needs: [],
  },
  { notify: false }
);

const rules: Record<string, Rule> = {
  "a retitle refreshes the issue, its summary, the lists and pages showing its title, and every ancestor's children":
    {
      event: event(
        "issue.updated",
        issue({ ancestors: ["CORE-0", "CORE-00"], changed: ["title"] })
      ),
      refreshes: [
        "detail",
        "log",
        "projectList",
        "labelledProjectList",
        "summary",
        "agentsPicker",
        "pinned",
        "inbox",
        "parent",
        "grandparent",
        "referencesTab",
        "architecture",
        "inboxThreads",
      ],
      spares: [
        "unrelatedDetail",
        "parentSummary",
        "otherProjectList",
        "projects",
        "replies",
        "inboxCount",
        "userState",
        "components",
        "movedComment",
        "ask",
        "comment",
        "issuePanel",
        "parentPanel",
        "docSummary",
      ],
    },
  "a retitle leaves the pinned list, the Inbox, its thread rows and the Architecture page alone when none lists the issue":
    {
      event: event("issue.updated", issue({ ancestors: ["CORE-0"], changed: ["title"] })),
      page: { inboxHolds: false, pinned: false, threadsHold: false, treeLists: "nowhere" },
      refreshes: ["summary"],
      spares: ["pinned", "inbox", "inboxThreads", "architecture", "components"],
    },
  "a retitle refreshes the Architecture page that lists the issue as unassigned": {
    event: event("issue.updated", issue({ ancestors: [], changed: ["title"] })),
    page: { treeLists: "unassigned" },
    refreshes: ["architecture"],
    spares: ["components"],
  },
  "a status move that leaves the issue open refreshes every ancestor's rollup, and neither the project counts nor an Inbox that does not list it":
    {
      event: event(
        "issue.updated",
        issue({ ancestors: ["CORE-0", "CORE-00"], changed: ["status"], thread_logins: [] })
      ),
      page: { inboxHolds: false },
      refreshes: [
        "detail",
        "parent",
        "grandparent",
        "summary",
        "pinned",
        "components",
        "architecture",
        "agentsPicker",
        "priorities",
        "prioritySummary",
        "advancesWork",
        "steps",
      ],
      spares: [
        "inbox",
        "projects",
        "unrelatedDetail",
        "replies",
        "inboxCount",
        "parentPanel",
        "referencesTab",
        "parentSummary",
        "otherSteps",
      ],
    },
  "a reopen refreshes the whole Inbox and the project counts, since its open asks come back": {
    event: event(
      "issue.updated",
      issue({
        ancestors: ["CORE-0", "CORE-00"],
        changed: ["status", "closed_at"],
        closed_at: null,
        status: "backlog",
        thread_logins: [],
      })
    ),
    page: { inboxHolds: false },
    refreshes: [
      "detail",
      "parent",
      "grandparent",
      "summary",
      "pinned",
      "inbox",
      "projects",
      "components",
      "architecture",
      "agentsPicker",
      "inboxCount",
    ],
    spares: ["unrelatedDetail", "replies", "parentPanel", "referencesTab", "parentSummary"],
  },
  "a close refreshes the Inbox only where it lists the issue, and the Replies of those it moves": {
    event: event(
      "issue.closed",
      issue({
        ancestors: ["CORE-0"],
        changed: ["status", "closed_at"],
        closed_at: "2026-10-26T00:00:00Z",
        status: "done",
        thread_logins: ["alice"],
      })
    ),
    page: { inboxHolds: false },
    refreshes: [
      "detail",
      "parent",
      "summary",
      "projects",
      "replies",
      "inboxCount",
      "agentsPicker",
      "steps",
    ],
    spares: ["inbox", "unrelatedDetail", "otherSteps"],
  },
  "a close that moves someone else's Replies leaves the viewer's alone": {
    event: event(
      "issue.closed",
      issue({
        ancestors: [],
        changed: ["status", "closed_at"],
        closed_at: "2026-10-26T00:00:00Z",
        status: "done",
        thread_logins: ["bob"],
      })
    ),
    refreshes: ["inbox", "projects", "inboxCount"],
    spares: ["replies"],
  },
  "a reparent refreshes every issue detail and the panels of the old parent and the new": {
    event: event(
      "issue.updated",
      issue({ ancestors: ["CORE-8"], changed: ["parent"], parent: "CORE-8" })
    ),
    refreshes: [
      "detail",
      "parent",
      "grandparent",
      "unrelatedDetail",
      "parentPanel",
      "newParentPanel",
      "components",
      "architecture",
      "referencesTab",
      "priorities",
      "prioritySummary",
      "advancesWork",
      "parkedWork",
      "inbox",
    ],
    spares: ["unrelatedPanel", "issuePanel", "summary", "projects", "pinned"],
  },
  "a component change refreshes every issue detail and the component tree": {
    event: event("issue.updated", issue({ ancestors: ["CORE-0"], changed: ["components"] })),
    refreshes: ["unrelatedDetail", "components", "architecture"],
    spares: ["projects", "summary", "inbox", "pinned"],
  },
  "an issue write that does not say what it changed refreshes as broadly as before": {
    event: event("issue.updated", issue()),
    refreshes: [
      "detail",
      "unrelatedDetail",
      "summary",
      "agentsPicker",
      "pinned",
      "inbox",
      "projects",
      "replies",
      "inboxCount",
      "inboxThreads",
      "components",
      "architecture",
      "referencesTab",
      "parentPanel",
    ],
    spares: ["otherProjectList", "userState"],
  },
  "a priority change refreshes the Inbox row, the Inbox's thread rows, the work list showing it, every ancestor's children, and nothing that shows no priority":
    {
      event: event("issue.updated", issue({ ancestors: ["CORE-0"], changed: ["priority"] })),
      refreshes: ["detail", "projectList", "inbox", "inboxThreads", "parent", "architecture"],
      spares: [
        "summary",
        "pinned",
        "projects",
        "grandparent",
        "unrelatedDetail",
        "agentsPicker",
        "components",
        "steps",
      ],
    },
  "a resolved_priority-only issue event refreshes its detail, Inbox ask rows and Inbox thread rows":
    {
      event: event(
        "issue.updated",
        issue({
          ancestors: ["CORE-0", "CORE-00"],
          changed: ["resolved_priority"],
          priority: null,
          resolved_priority: 0,
          priority_from: "CORE-0",
        }),
        { notify: false }
      ),
      refreshes: ["detail", "inbox", "inboxThreads"],
      spares: ["unrelatedDetail", "otherProjectList"],
    },
  "a priority_from-only issue event refreshes the Inbox rows that name the new source": {
    event: event(
      "issue.updated",
      issue({
        ancestors: ["CORE-0", "CORE-00"],
        changed: ["priority_from"],
        priority: null,
        resolved_priority: 0,
        priority_from: "CORE-00",
      }),
      { notify: false }
    ),
    refreshes: ["detail", "inbox", "inboxThreads"],
    spares: ["unrelatedDetail", "otherProjectList"],
  },
  "a write of any field refreshes every ancestor's children, which show the subtree's newest activity":
    {
      event: event(
        "issue.updated",
        issue({ ancestors: ["CORE-0", "CORE-00"], changed: ["labels"] })
      ),
      page: { treeLists: "nowhere" },
      refreshes: ["detail", "parent", "grandparent"],
      spares: ["unrelatedDetail", "parentSummary", "summary", "architecture", "components"],
    },
  "an issue write that does not name its ancestors refreshes every issue detail": {
    event: event("issue.updated", issue({ changed: ["priority"] })),
    refreshes: ["detail", "parent", "grandparent", "unrelatedDetail"],
    spares: ["summary", "pinned"],
  },
  "a route move refreshes the issue's steps, since the role that holds it changed": {
    event: event("issue.updated", issue({ ancestors: ["CORE-0"], changed: ["route"] })),
    refreshes: ["detail", "steps"],
    spares: ["otherSteps", "summary"],
  },
  "an assignee change naming nobody refreshes the reader's asks though they list no row of the issue":
    {
      event: event("issue.updated", issue({ ancestors: [], changed: ["assignee"] })),
      page: { inboxHolds: false },
      refreshes: ["detail", "replies", "inboxCount", "inbox"],
      spares: ["summary", "pinned"],
    },
  "an assignee move naming the viewer refreshes the reader's asks though they list no row of the issue":
    {
      event: event(
        "issue.updated",
        issue({ ancestors: [], changed: ["assignee"], thread_logins: ["alice"] })
      ),
      page: { inboxHolds: false },
      refreshes: ["detail", "replies", "inboxCount", "inbox"],
      spares: ["summary", "pinned"],
    },
  "a board drag refreshes the work lists ordered by rank that hold the issue, and no priority read":
    {
      event: event("issue.updated", issue({ ancestors: ["CORE-0"], changed: ["rank"] })),
      refreshes: [
        "detail",
        "pinned",
        "advancesWork",
        "parkedWork",
        "noPriorityWork",
        "agentsPicker",
      ],
      spares: ["priorities", "prioritySummary", "summary", "steps"],
    },
  "a board drag leaves a Pinned list without the issue alone": {
    event: event("issue.updated", issue({ ancestors: ["CORE-0"], changed: ["rank"] })),
    page: { pinned: false },
    refreshes: ["detail"],
    spares: ["pinned"],
  },
  "an assignee move between two other people leaves an Inbox that lists no row of the issue alone":
    {
      event: event(
        "issue.updated",
        issue({ ancestors: [], changed: ["assignee"], thread_logins: ["bob", "carol"] })
      ),
      page: { inboxHolds: false, threadsHold: false },
      refreshes: ["detail"],
      spares: ["inbox", "replies", "inboxCount", "inboxThreads"],
    },
  "a blocker change refreshes the references of each blocker it names, and not its detail": {
    event: event(
      "issue.updated",
      issue({
        ancestors: [],
        changed: ["blocked_by"],
        references_changed: [{ id: "CORE-9", kind: "issue" }],
      })
    ),
    refreshes: ["detail", "unrelatedReferencesTab", "unrelatedPanel"],
    spares: ["parent", "grandparent", "summary", "unrelatedDetail", "unrelatedFullDetail"],
  },
  "an advances change refreshes the priorities body, the summary and the work under a priority, and no backlink panel":
    {
      event: event("issue.updated", issue({ ancestors: [], changed: ["advances"] })),
      refreshes: ["detail", "priorities", "prioritySummary", "advancesWork", "parkedWork"],
      spares: ["issuePanel", "parentPanel", "referencesTab", "summary", "components"],
    },
  "an assignee move leaves the work under a priority where it is": {
    event: event("issue.updated", issue({ ancestors: [], changed: ["assignee"] })),
    refreshes: ["detail"],
    spares: ["advancesWork", "parkedWork", "priorities", "prioritySummary"],
  },
  "an issue.updated whose changed names only due_date refreshes the issue and its project's lists and no Inbox row":
    {
      event: event(
        "issue.updated",
        issue({ ancestors: ["CORE-0"], changed: ["due_date"], due_date: "2026-12-03" })
      ),
      refreshes: ["detail", "parent", "projectList", "labelledProjectList"],
      spares: [
        "inbox",
        "inboxThreads",
        "replies",
        "inboxCount",
        "unrelatedDetail",
        "otherProjectList",
        "summary",
        "pinned",
        "projects",
        "agentsPicker",
        "priorities",
        "advancesWork",
        "components",
      ],
    },
  "a new issue refreshes its ancestors' rollups and the Agents page's issue picker, not every detail or the project counts":
    {
      event: event(
        "issue.created",
        issue({
          ancestors: ["CORE-0"],
          changed: ["title", "status", "parent", "components", "repo"],
        })
      ),
      refreshes: [
        "detail",
        "parent",
        "summary",
        "agentsPicker",
        "components",
        "architecture",
        "referencesTab",
        "projectList",
        "parentPanel",
      ],
      spares: [
        "unrelatedDetail",
        "grandparent",
        "projects",
        "pinned",
        "inbox",
        "replies",
        "inboxCount",
      ],
    },
  "a child's status move refreshes its parent's detail alone": {
    event: event(
      "child.status",
      { child_key: "CORE-1", from: "todo", to: "in_progress" },
      { issue_key: "CORE-0" }
    ),
    refreshes: ["parent", "projectList"],
    spares: [
      "detail",
      "grandparent",
      "unrelatedDetail",
      "parentSummary",
      "projects",
      "inbox",
      "pinned",
      "parentPanel",
    ],
  },
  "a child added refreshes its parent's backlink panel": {
    event: event("child.added", { child_key: "CORE-1" }, { issue_key: "CORE-0" }),
    refreshes: ["parent", "parentPanel"],
    spares: ["issuePanel", "detail"],
  },
  "a claim plan write refreshes the issue and its steps without moving the inbox": {
    event: event("issue.claim_plan_changed", {}, { notify: false }),
    refreshes: ["detail", "log", "projectList", "steps"],
    spares: ["otherSteps", "inbox"],
  },
  "a claim step change refreshes its issue and steps without moving the inbox": {
    event: claimStepChanged,
    refreshes: ["detail", "log", "projectList", "steps"],
    spares: ["otherSteps", "inbox"],
  },
  "a claim refreshes the issue, its collaborators, its steps, its project list and the maps drawing it":
    {
      event: event("issue.claimed", {
        ancestors: ["CORE-0", "CORE-00"],
        claim: { actor: { id: "planner", kind: "session" }, at: "2026-10-26T00:00:00Z" },
        key: "CORE-1",
        reason: "claimed",
        status: "in_progress",
      }),
      refreshes: [
        "collaborators",
        "detail",
        "grandparentMap",
        "log",
        "map",
        "parentMap",
        "projectList",
        "steps",
      ],
      spares: [
        "summary",
        "pinned",
        "inbox",
        "projects",
        "replies",
        "inboxCount",
        "userState",
        "unrelatedMap",
      ],
    },
  "a release refreshes the issue's steps, since a role's run ended": {
    event: event("issue.released", { claim: null, key: "CORE-1" }),
    refreshes: ["detail", "steps"],
    spares: ["otherSteps", "summary", "pinned"],
  },
  "a deploy leaves the issue's steps alone": {
    event: event("issue.deployed", { number: 1, repo: "acme/widgets" }),
    refreshes: ["detail", "log"],
    spares: ["steps", "collaborators"],
  },
  "a change of the role holders refreshes the issue's log and its collaborators, and no step": {
    event: event("issue.role_holders_changed", {
      holders: [{ recorded_at: "2026-11-25T18:06:17Z", role: "architect", session: "session-b" }],
      key: "CORE-1",
      previous_holders: [
        { recorded_at: "2026-11-25T00:34:14Z", role: "architect", session: "session-a" },
      ],
    }),
    refreshes: ["collaborators", "detail", "log", "projectList"],
    spares: ["steps", "summary", "pinned", "inbox", "projects"],
  },
  "a person's edit notice refreshes the issue's log only, since each edit's version refreshed the rest":
    {
      event: event("artifact.human_edited", {
        artifact_id: "artifact-1",
        from_version: 4,
        to_version: 7,
      }),
      refreshes: ["detail", "log", "projectList"],
      spares: ["summary", "pinned", "inbox", "projects", "replies", "inboxCount", "userState"],
    },
  "a recorded handoff refreshes the issue's handoff list, its steps and its log, and no rollup": {
    event: event("handoff.recorded", { handoff_id: "handoff-1", phase: "implement", version: 2 }),
    refreshes: ["handoffs", "detail", "log", "projectList", "steps"],
    spares: [
      "otherHandoffs",
      "otherSteps",
      "parent",
      "grandparent",
      "unrelatedDetail",
      "referencesTab",
      "summary",
      "pinned",
      "inbox",
      "projects",
      "replies",
      "inboxCount",
    ],
  },
  "a message a base process appends refreshes the comment reads of the same id, and the Replies of those in its thread":
    {
      event: event("message.created", {
        id: "message-2",
        in_reply_to: "message-0",
        target: "session:planner",
        thread_logins: ["alice"],
      }),
      refreshes: [
        "detail",
        "log",
        "movedComment",
        "movedRoot",
        "comments",
        "agentConversation",
        "replies",
        "inboxCount",
      ],
      spares: [
        "otherMovedComment",
        "otherAgentConversation",
        "inbox",
        "pinned",
        "projects",
        "ask",
        "summary",
        "userState",
      ],
    },
  "a withdrawal refreshes the stopped session's conversation even for a role-targeted message": {
    event: event("message.withdrawn", {
      message_id: "message-2",
      session_id: "planner",
      target: "role:planner",
      attempt: 2,
      turn_id: "turn-1",
    }),
    refreshes: ["agentConversation", "comments", "movedComment"],
    spares: [
      "otherMovedComment",
      "otherAgentConversation",
      "inbox",
      "pinned",
      "replies",
      "inboxCount",
    ],
  },
  "a message in a thread the viewer has no row in leaves the viewer's Replies alone": {
    event: event("message.created", { id: "message-2", thread_logins: ["bob"] }),
    refreshes: ["movedComment"],
    spares: ["replies", "inboxCount"],
  },
  "the viewer's own message refreshes the viewer's Replies": {
    event: event(
      "message.created",
      { id: "message-2", thread_logins: [] },
      { actor: { id: "alice", kind: "user" } }
    ),
    refreshes: ["replies", "inboxCount"],
    spares: [],
  },
  "a message that does not say whose Replies it moves refreshes the viewer's": {
    event: event("message.answered", { id: "message-2", in_reply_to: "message-0" }),
    refreshes: ["replies", "inboxCount", "movedRoot"],
    spares: ["inbox"],
  },
  "a reply refreshes the comment it replies to, and no Inbox row": {
    event: event("comment.created", {
      anchor: null,
      ask_id: null,
      id: "comment-1",
      reply_to: "root-1",
      thread_logins: [],
    }),
    refreshes: ["comment", "rootComment", "comments"],
    spares: [
      "inbox",
      "ask",
      "asks",
      "answers",
      "replies",
      "inboxCount",
      "steps",
      "agentConversation",
    ],
  },
  "an issue comment that mentions a session refreshes that session's conversation": {
    event: event("comment.created", {
      anchor: null,
      ask_id: null,
      id: "comment-1",
      mentions: [{ delivery: "btw", session_id: "planner", target: "session:planner" }],
      thread_logins: [],
    }),
    refreshes: ["agentConversation", "comment", "comments"],
    spares: ["otherAgentConversation", "inbox"],
  },
  "a direct post's comment refreshes its session's conversation, and no issue's or document's read":
    {
      event: event(
        "comment.created",
        {
          anchor: null,
          artifact_id: null,
          artifact_name: "",
          direct_session_id: "planner",
          id: "comment-1",
          mentions: [{ delivery: "steer", session_id: "planner", target: "session:planner" }],
          thread_logins: ["alice"],
        },
        { artifact_id: null, issue_key: null, project: undefined }
      ),
      refreshes: ["agentConversation", "comment", "inboxThreads", "replies", "inboxCount"],
      spares: ["otherAgentConversation", "comments", "detail", "docAsks", "inbox"],
    },
  "a withdrawal of a direct post refreshes the stopped session's conversation": {
    event: event(
      "comment.withdrawn",
      {
        attempt: 1,
        comment_id: "comment-1",
        direct_session_id: "planner",
        session_id: "planner",
        target: "session:planner",
        turn_id: "turn-1",
      },
      { artifact_id: null, issue_key: null, project: undefined }
    ),
    refreshes: ["agentConversation", "comment"],
    spares: ["otherAgentConversation", "comments", "detail"],
  },
  "a withdrawal of an issue comment refreshes the stopped session's conversation even for a role mention":
    {
      event: event("comment.withdrawn", {
        attempt: 2,
        comment_id: "comment-1",
        session_id: "planner",
        target: "role:planner",
        turn_id: "turn-1",
      }),
      refreshes: ["agentConversation", "comment", "comments", "log"],
      spares: ["otherAgentConversation", "inbox"],
    },
  "a direct post taken as the session's turn refreshes its conversation": {
    event: event(
      "comment.accepted",
      {
        accepted_as: "user_turn",
        attempt: 1,
        comment_id: "comment-1",
        direct_session_id: "planner",
        session_id: "planner",
        target: "session:planner",
      },
      { artifact_id: null, issue_key: null, project: undefined }
    ),
    refreshes: ["agentConversation", "comment"],
    spares: ["otherAgentConversation", "comments"],
  },
  "a reply on an ask refreshes the ask, its Inbox row and Done's answers read": {
    event: event("comment.created", { anchor: null, ask_id: "ask-1", id: "comment-2" }),
    refreshes: ["ask", "inbox", "asks", "answers"],
    spares: ["projects", "pinned"],
  },
  "an ask opening refreshes the Inbox, the project counts and the pinned row": {
    event: event("ask.opened", { anchor: null, id: "ask-1", thread_logins: [] }),
    refreshes: ["ask", "inbox", "projects", "pinned", "asks", "referencesTab", "inboxCount"],
    spares: ["summary", "unrelatedDetail", "replies"],
  },
  "an ask edit moves its Inbox row and no count": {
    event: event("ask.edited", { anchor: null, id: "ask-1" }),
    refreshes: ["ask", "inbox"],
    spares: ["projects", "pinned"],
  },
  "a citation refreshes the cited issue's references and its panel, and not its detail": {
    event: event("message.created", {
      id: "message-2",
      references_changed: [{ id: "CORE-9", kind: "issue" }],
    }),
    refreshes: ["unrelatedReferencesTab", "unrelatedPanel"],
    spares: ["unrelatedDetail", "unrelatedFullDetail", "issuePanel", "parentPanel", "inbox"],
  },
  "a citation of an ask refreshes its reads, its Inbox row and its panel": {
    event: event("message.created", {
      id: "message-2",
      references_changed: [{ id: "ask-9", issue_key: "CORE-9", kind: "ask" }],
    }),
    refreshes: ["otherAsk", "askPanel", "inbox"],
    spares: ["ask", "unrelatedPanel"],
  },
  "a citation of an ask the Inbox does not list leaves the Inbox alone": {
    event: event("message.created", {
      id: "message-2",
      references_changed: [{ id: "ask-9", issue_key: "CORE-9", kind: "ask" }],
    }),
    page: { inboxHolds: false },
    refreshes: ["otherAsk"],
    spares: ["inbox"],
  },
  "a citation of a project document's ask refreshes that ask's panel": {
    event: event("comment.edited", {
      anchor: null,
      id: "comment-1",
      references_changed: [{ artifact_id: "artifact-1", id: "ask-7", kind: "ask" }],
    }),
    refreshes: ["docAskPanel"],
    spares: ["askPanel", "documentPanel"],
  },
  "a citation of a project document refreshes the panel opened on its address": {
    event: event("comment.created", {
      anchor: null,
      id: "comment-2",
      references_changed: [
        { id: "artifact-1", kind: "artifact", ref: "dispatch://CORE/artifact/plan-md" },
      ],
    }),
    refreshes: ["documentPanel"],
    spares: ["specPanel", "specPanelBySlug", "docAskPanel", "issuePanel", "unrelatedPanel"],
  },
  "a citation of an issue's spec refreshes its panel under every spelling of the document": {
    event: event("message.created", {
      id: "message-2",
      references_changed: [{ id: "artifact-3", kind: "artifact", ref: "dispatch://CORE-1/spec" }],
    }),
    refreshes: ["specPanel", "specPanelBySlug"],
    spares: ["documentPanel", "issuePanel"],
  },
  "a citation of a document that names no address refreshes the panel whose read is that document":
    {
      event: event("comment.edited", {
        anchor: null,
        id: "comment-1",
        references_changed: [{ id: "artifact-1", kind: "artifact" }],
      }),
      refreshes: ["documentPanel"],
      spares: ["specPanel", "docAskPanel"],
    },
  "a citation of a block refreshes every read of that block and its document's panel": {
    event: event("message.created", {
      id: "message-2",
      references_changed: [
        {
          artifact_id: "artifact-3",
          id: "CORE-1/spec#intro",
          kind: "block",
          ref: "dispatch://CORE-1/spec#b-intro",
        },
      ],
    }),
    refreshes: ["specBlock", "specBlockPinned", "specPanel", "specPanelBySlug"],
    spares: ["otherSpecBlock", "documentPanel", "issuePanel", "summary", "unrelatedDetail"],
  },
  "a version of a document that changes a cited block refreshes the reads of that block": {
    event: event("artifact.version", {
      artifact_id: "artifact-3",
      name: "Plan",
      references_changed: [
        {
          artifact_id: "artifact-3",
          id: "CORE-1/spec#intro",
          kind: "block",
          ref: "dispatch://CORE-1/spec#b-intro",
        },
      ],
    }),
    refreshes: ["specBlock", "specBlockPinned", "specPanel", "summary"],
    spares: ["otherSpecBlock", "documentPanel"],
  },
  "a version of a document that names none of its blocks leaves every block read alone": {
    event: event("artifact.version", { artifact_id: "artifact-3", name: "Plan" }),
    refreshes: ["summary"],
    spares: ["specBlock", "specBlockPinned", "otherSpecBlock"],
  },
  "an event cut past the server's cap that names no kinds (an older server) refreshes every issue's references, every ask count and every panel of both, and no document's":
    {
      event: event("message.created", { id: "message-2", references_changed_truncated: true }),
      refreshes: [
        "referencesTab",
        "unrelatedReferencesTab",
        "issuePanel",
        "unrelatedPanel",
        "ask",
        "otherAsk",
        "askPanel",
        "inbox",
      ],
      spares: [
        "unrelatedDetail",
        "unrelatedFullDetail",
        "parent",
        "projects",
        "documentPanel",
        "specBlock",
        "commentBlock",
      ],
    },
  "an event that cut only documents refreshes every document panel and still the issue it names": {
    event: event("message.created", {
      id: "message-2",
      references_changed: [{ id: "CORE-9", kind: "issue" }],
      references_changed_truncated: true,
      references_changed_truncated_kinds: ["artifact"],
    }),
    refreshes: [
      "documentPanel",
      "specPanel",
      "specPanelBySlug",
      "unrelatedReferencesTab",
      "unrelatedPanel",
    ],
    spares: [
      "unrelatedDetail",
      "unrelatedFullDetail",
      "parent",
      "issuePanel",
      "inbox",
      "asks",
      "askPanel",
      "docAsks",
      "specBlock",
    ],
  },
  "an event that cut only issues refreshes every issue's references and panel, and no detail": {
    event: event("message.created", {
      id: "message-2",
      references_changed_truncated: true,
      references_changed_truncated_kinds: ["issue"],
    }),
    refreshes: [
      "referencesTab",
      "unrelatedReferencesTab",
      "issuePanel",
      "unrelatedPanel",
      "parentPanel",
    ],
    spares: [
      "unrelatedDetail",
      "unrelatedFullDetail",
      "parent",
      "grandparent",
      "inbox",
      "asks",
      "askPanel",
      "documentPanel",
      "specBlock",
      "docAsks",
    ],
  },
  "an event that cut only asks refreshes every ask read, ask list and panel, and the Inbox": {
    event: event("message.created", {
      id: "message-2",
      references_changed_truncated: true,
      references_changed_truncated_kinds: ["ask"],
    }),
    refreshes: ["ask", "otherAsk", "asks", "docAsks", "inbox", "askPanel", "docAskPanel"],
    spares: ["unrelatedDetail", "parent", "issuePanel", "documentPanel", "docBlocks", "specBlock"],
  },
  "an event that cut only blocks refreshes every block read of a document and every document panel, and no block of a comment or message":
    {
      event: event("message.created", {
        id: "message-2",
        references_changed_truncated: true,
        references_changed_truncated_kinds: ["block"],
      }),
      refreshes: ["specBlock", "specBlockPinned", "otherSpecBlock", "specPanel", "documentPanel"],
      spares: [
        "unrelatedDetail",
        "issuePanel",
        "inbox",
        "askPanel",
        "docAsks",
        "docBlocks",
        "commentBlock",
        "otherCommentBlock",
        "messageBlock",
      ],
    },
  "an event that cut a kind this build does not know refreshes every count and every panel": {
    event: event("message.created", {
      id: "message-2",
      references_changed_truncated: true,
      references_changed_truncated_kinds: ["component"],
    }),
    refreshes: ["unrelatedDetail", "ask", "issuePanel", "documentPanel", "specBlock", "inbox"],
    spares: ["projects"],
  },
  "the viewer's pin in another tab refreshes the pinned list": {
    event: event(
      "user_state.updated",
      { changed: ["pinned"], login: "alice", state: {} },
      { issue_key: null }
    ),
    refreshes: ["userState", "pinned"],
    spares: ["inbox", "detail"],
  },
  "the viewer's read mark in another tab leaves the pinned list alone": {
    event: event(
      "user_state.updated",
      { changed: ["last_read_seq"], login: "alice", state: {} },
      { issue_key: null }
    ),
    refreshes: ["userState"],
    spares: ["pinned", "inbox"],
  },
  "the viewer's state write that does not say what it changed refreshes the pinned list": {
    event: event("user_state.updated", { login: "alice", state: {} }, { issue_key: null }),
    refreshes: ["userState", "pinned"],
    spares: ["inbox"],
  },
  "the viewer's snooze in another tab refreshes every Inbox read": {
    event: event(
      "user_state.updated",
      { changed: ["snoozed"], login: "alice" },
      { issue_key: null }
    ),
    refreshes: ["userState", "inbox", "inboxCount"],
    spares: ["pinned", "detail", "replies"],
  },
  "the viewer's snooze refreshes the Inbox reads whatever rows they hold": {
    event: event(
      "user_state.updated",
      { changed: ["snoozed"], login: "alice" },
      { issue_key: null }
    ),
    page: { inboxHolds: false },
    refreshes: ["userState", "inbox"],
    spares: ["pinned"],
  },
  "another person's snooze refreshes nothing": {
    event: event("user_state.updated", { changed: ["snoozed"], login: "bob" }, { issue_key: null }),
    refreshes: [],
    spares: ["userState", "inbox"],
  },
  "another person's state write refreshes nothing": {
    event: event(
      "user_state.updated",
      { changed: ["pinned"], login: "bob", state: {} },
      { issue_key: null }
    ),
    refreshes: [],
    spares: ["userState", "pinned", "inbox"],
  },
  "a version of an issue's document refreshes the issue's reference summary": {
    event: event("artifact.version", { artifact_id: "artifact-3", name: "Plan" }),
    refreshes: ["summary", "detail"],
    spares: ["projects", "inbox", "docSummary", "parentSummary"],
  },
  "the upload of a document of the issue leaves the issue's decisions alone": {
    event: event("artifact.created", {
      artifact: { id: "artifact-4", name: "notes.md", slug: "notes-md" },
    }),
    refreshes: ["summary", "detail"],
    spares: ["decisions"],
  },
  "a version of a project document refreshes that document's summary and page alone": {
    event: event("artifact.version", { artifact_id: "artifact-1", name: "Plan" }, documentOwner),
    refreshes: ["docSummary", "documentPage"],
    spares: ["otherDocSummary", "otherDocumentPage", "projects", "inbox", "detail", "summary"],
  },
  "a comment anchored in a project document refreshes that document's panel": {
    event: event(
      "comment.created",
      { anchor: { artifact_id: "artifact-1" }, ask_id: null, id: "comment-1" },
      documentOwner
    ),
    refreshes: ["documentPanel", "comment"],
    spares: ["inbox", "projects", "issuePanel"],
  },
  "an edit of a comment a project document owns refreshes that document's panel": {
    event: event("comment.edited", { anchor: null, ask_id: null, id: "comment-1" }, documentOwner),
    refreshes: ["documentPanel", "comment"],
    spares: ["specPanel", "issuePanel", "inbox"],
  },
  "a delete of a comment a project document owns refreshes that document's panel": {
    event: event("comment.deleted", { anchor: null, ask_id: null, id: "comment-1" }, documentOwner),
    refreshes: ["documentPanel", "comment"],
    spares: ["specPanel", "issuePanel", "inbox"],
  },
  "an edit of a comment refreshes every read of its blocks, pinned or not, and no other block": {
    event: event("comment.edited", { anchor: null, ask_id: null, id: "comment-1" }),
    refreshes: ["commentBlock", "commentBlockPinned", "comment"],
    spares: ["otherCommentBlock", "messageBlock", "specBlock", "otherSpecBlock"],
  },
  "an edit of a comment a project document owns refreshes the reads of its blocks": {
    event: event("comment.edited", { anchor: null, ask_id: null, id: "comment-1" }, documentOwner),
    refreshes: ["commentBlock", "commentBlockPinned"],
    spares: ["otherCommentBlock", "messageBlock"],
  },
  "a resolution of a comment leaves the reads of its blocks alone": {
    event: event("comment.resolved", { anchor: null, ask_id: null, id: "comment-1" }),
    refreshes: ["comment"],
    spares: ["commentBlock", "commentBlockPinned"],
  },
  "a reply that names a block of a comment refreshes that block's reads, which list it": {
    event: event("comment.created", {
      anchor: null,
      ask_id: null,
      id: "comment-2",
      reply_block: { block_id: "b2", node: "comment/comment-1#b2" },
      reply_to: "comment-1",
    }),
    refreshes: ["commentBlock", "commentBlockPinned", "comment"],
    spares: ["otherCommentBlock", "messageBlock"],
  },
  "a reply that names a block of a message refreshes that block's read": {
    event: event("message.answered", {
      id: "message-2",
      in_reply_to: "message-0",
      reply_block: { block_id: "b1", node: "message/message-0#b1" },
    }),
    refreshes: ["messageBlock", "movedRoot"],
    spares: ["commentBlock", "otherCommentBlock"],
  },
  "an edit of an ask anchored in an issue's spec refreshes the spec's panel": {
    event: event("ask.edited", { anchor: { artifact_id: "artifact-3" }, id: "ask-1" }),
    refreshes: ["specPanel", "specPanelBySlug", "ask", "inbox"],
    spares: ["documentPanel", "issuePanel"],
  },
  "a resolution of a comment on a project document leaves that document's panel alone": {
    event: event(
      "comment.resolved",
      { anchor: { artifact_id: "artifact-1" }, ask_id: null, id: "comment-1" },
      documentOwner
    ),
    refreshes: ["comment"],
    spares: ["documentPanel"],
  },
  "a suggestion's verdict leaves the document's panel alone": {
    event: event(
      "suggestion.rejected",
      { anchor: { artifact_id: "artifact-1" }, ask_id: null, id: "comment-1" },
      documentOwner
    ),
    refreshes: ["comment"],
    spares: ["documentPanel"],
  },
  "a retained settings.repo_project.updated refreshes nothing": {
    event: event(
      "settings.repo_project.updated",
      { deleted: false, mapping: { default: true, project: "CORE", repo: "acme/widgets" } },
      { issue_key: null }
    ),
    refreshes: [],
    spares: ["detail", "unrelatedDetail", "projects", "projectList", "inbox", "pinned"],
  },
  "a role.undelivered on an issue refreshes its detail, its log and its project list alone": {
    event: roleUndelivered(),
    refreshes: ["detail", "log", "projectList"],
    spares: [
      "unrelatedDetail",
      "parent",
      "summary",
      "projects",
      "inbox",
      "pinned",
      "otherProjectList",
      "steps",
      "collaborators",
      "referencesTab",
    ],
  },
  "a role.undelivered on a project document refreshes that document's page and no issue read": {
    event: roleUndelivered(documentOwner),
    refreshes: ["documentPage"],
    spares: [
      "otherDocumentPage",
      "docSummary",
      "detail",
      "log",
      "projectList",
      "inbox",
      "projects",
    ],
  },
  "a role.undelivered on a project refreshes nothing": {
    event: roleUndelivered({ artifact_id: null, issue_key: null }),
    refreshes: [],
    spares: [
      "detail",
      "unrelatedDetail",
      "log",
      "projectList",
      "projects",
      "inbox",
      "documentPage",
    ],
  },
  "a thread follower change on an issue refreshes its detail, its log and its project list alone": {
    event: event("thread.follower_removed", {
      by: { id: "planner", kind: "session" },
      comment_id: "comment-1",
      session_id: "planner",
    }),
    refreshes: ["detail", "log", "projectList"],
    spares: [
      "comment",
      "unrelatedDetail",
      "projects",
      "inbox",
      "pinned",
      "otherProjectList",
      "steps",
      "collaborators",
      "referencesTab",
    ],
  },
  "an issue-less message.created naming the viewer refreshes the Inbox's Agent rows": {
    event: event(
      "message.created",
      { id: "message-2", target: "session:planner", thread_logins: ["alice"] },
      { issue_key: null, project: undefined }
    ),
    refreshes: ["inboxThreads", "replies", "inboxCount"],
    spares: ["inbox"],
  },
  "an issue-less message.answered naming the viewer refreshes the Inbox's Agent rows": {
    event: event(
      "message.answered",
      { id: "message-2", target: "session:planner", thread_logins: ["alice"] },
      { issue_key: null, project: undefined }
    ),
    refreshes: ["inboxThreads", "replies", "inboxCount"],
    spares: ["inbox"],
  },
  "an issue-less message naming somebody else leaves the Inbox's thread rows alone": {
    event: event(
      "message.answered",
      { id: "message-2", target: "session:planner", thread_logins: ["bob"] },
      { actor: { id: "bob", kind: "user" }, issue_key: null, project: undefined }
    ),
    refreshes: [],
    spares: ["inboxThreads", "replies", "inboxCount"],
  },
  "a user_agent_state.updated naming the viewer refreshes the Inbox's thread rows": {
    event: event("user_agent_state.updated", { login: "alice" }, { issue_key: null }),
    refreshes: ["inboxThreads", "replies", "inboxCount"],
    spares: ["inbox"],
  },
  "a user_agent_state.updated naming somebody else refreshes nothing of the viewer's": {
    event: event("user_agent_state.updated", { login: "bob" }, { issue_key: null }),
    refreshes: [],
    spares: ["inboxThreads", "replies", "inboxCount"],
  },
  "a user_thread_state.updated naming no thread - a Mark all read - refreshes the Inbox's thread rows":
    {
      event: event(
        "user_thread_state.updated",
        { login: "alice", project: "CORE" },
        { issue_key: null }
      ),
      refreshes: ["inboxThreads", "replies", "inboxCount"],
      spares: ["inbox"],
    },
  "an assignee move naming the viewer refreshes the Inbox's thread rows": {
    event: event(
      "issue.updated",
      issue({ ancestors: ["CORE-0"], changed: ["assignee"], thread_logins: ["alice"] })
    ),
    refreshes: ["inboxThreads", "replies", "inboxCount"],
    spares: ["summary"],
  },
  "an assignee move naming somebody else still refreshes a listed Reply row's issue": {
    event: event(
      "issue.updated",
      issue({ ancestors: ["CORE-0"], changed: ["assignee"], thread_logins: ["bob"] })
    ),
    refreshes: ["inboxThreads", "inbox"],
    spares: ["replies", "inboxCount", "summary"],
  },
  "an assignee move naming somebody else leaves a thread read holding no row of that issue alone": {
    event: event(
      "issue.updated",
      issue({ ancestors: ["CORE-0"], changed: ["assignee"], thread_logins: ["bob"] })
    ),
    page: { threadsHold: false },
    refreshes: ["inbox"],
    spares: ["inboxThreads", "replies", "inboxCount"],
  },
  "an assignee move refreshes the Reply-thread reads of the issue's open questions without explicit recipients":
    {
      event: event(
        "issue.updated",
        issue({ ancestors: ["CORE-0"], changed: ["assignee"], thread_logins: ["bob"] })
      ),
      refreshes: ["thread"],
      spares: [
        "threadOnOtherIssue",
        "threadHandedOn",
        "threadAnswered",
        "threadOnDocument",
        "threadOnOtherProject",
      ],
    },
  "a project's default assignee moving to the viewer refreshes their Inbox and thread rows with the Settings table":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "alice", project: "CORE", thread_logins: ["alice", "bob"] },
        { issue_key: null }
      ),
      refreshes: ["projectDefaultAssignees", "inbox", "inboxThreads", "replies", "inboxCount"],
      spares: ["detail", "projects", "projectList", "summary"],
    },
  "a project's default assignee moving refreshes Done's answers read": {
    event: event(
      "settings.project_default_assignee.updated",
      { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
      { issue_key: null }
    ),
    refreshes: ["answers"],
    spares: ["detail"],
  },
  "an issue's assignee moving refreshes Done's answers read": {
    event: event(
      "issue.updated",
      issue({ ancestors: ["CORE-0"], changed: ["assignee"], thread_logins: ["bob"] })
    ),
    refreshes: ["answers"],
    spares: ["summary"],
  },
  "an issue write that moves no assignee leaves Done's answers read alone": {
    event: event("issue.updated", issue({ ancestors: ["CORE-0"], changed: ["title"] })),
    refreshes: ["detail"],
    spares: ["answers"],
  },
  "a project's default assignee moving between two other people refreshes a reader's Inbox holding a question without an explicit recipient on an unassigned issue":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
        { issue_key: null }
      ),
      page: {
        inboxRows: [
          {
            asked_of: null,
            id: "ask-1",
            issue: { assignee: null, key: "CORE-1", title: "Ship the release" },
            issue_key: "CORE-1",
            state: "open",
          },
        ],
      },
      refreshes: ["projectDefaultAssignees", "inbox"],
      spares: ["inboxThreads", "replies", "inboxCount", "detail"],
    },
  "a project's default assignee moving between two other people refreshes a reader's Inbox holding a question on one of its documents":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
        { issue_key: null }
      ),
      page: {
        inboxRows: [
          {
            asked_of: null,
            document: { name: "plan.md", project: "CORE", slug: "plan-md" },
            id: "ask-7",
            issue_key: null,
            state: "open",
          },
        ],
      },
      refreshes: ["projectDefaultAssignees", "inbox"],
      spares: ["inboxThreads", "replies", "inboxCount", "detail"],
    },
  "a project's default assignee moving between two other people leaves alone a reader whose lists hold no question it decides":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
        { issue_key: null }
      ),
      page: {
        inboxRows: [
          {
            asked_of: null,
            id: "ask-1",
            issue: { assignee: "alice@example.com", key: "CORE-1", title: "Ship the release" },
            issue_key: "CORE-1",
            state: "open",
          },
          {
            asked_of: "dave@example.com",
            id: "ask-2",
            issue: { assignee: null, key: "CORE-2", title: "Handed on" },
            issue_key: "CORE-2",
            state: "open",
          },
          {
            asked_of: "dave@example.com",
            document: { name: "plan.md", project: "CORE", slug: "plan-md" },
            id: "ask-7",
            issue_key: null,
            state: "open",
          },
          {
            asked_of: null,
            id: "ask-8",
            issue: { assignee: null, key: "OTHER-1", title: "Another project's" },
            issue_key: "OTHER-1",
            state: "open",
          },
          {
            asked_of: null,
            document: { name: "notes.md", project: "OTHER", slug: "notes-md" },
            id: "ask-9",
            issue_key: null,
            state: "open",
          },
        ],
      },
      refreshes: ["projectDefaultAssignees"],
      spares: ["inbox", "inboxThreads", "replies", "inboxCount", "detail"],
    },
  "a project's default assignee moving refreshes the issue and document ask lists holding a question without an explicit recipient":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
        { issue_key: null }
      ),
      page: { askRows: [{ asked_of: null, id: "ask-1", question: "Ship it?", state: "open" }] },
      refreshes: ["projectDefaultAssignees", "asks", "askThreads", "docAsks"],
      spares: ["otherProjectAsks", "docBlocks", "ask", "detail", "inboxThreads"],
    },
  "a project's default assignee moving leaves alone the ask lists whose questions all have explicit recipients":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
        { issue_key: null }
      ),
      page: {
        askRows: [
          { asked_of: "dave@example.com", id: "ask-1", question: "Ship it?", state: "open" },
        ],
      },
      refreshes: ["projectDefaultAssignees"],
      spares: ["asks", "askThreads", "docAsks", "otherProjectAsks"],
    },
  "a project's default assignee moving leaves alone the ask lists whose every question without an explicit recipient is answered":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
        { issue_key: null }
      ),
      page: {
        askRows: [{ asked_of: null, id: "ask-1", question: "Ship it?", state: "answered" }],
      },
      refreshes: ["projectDefaultAssignees"],
      spares: ["asks", "askThreads", "docAsks", "otherProjectAsks"],
    },
  "a project's default assignee moving refreshes the Reply-thread reads of the questions it carries and no other":
    {
      event: event(
        "settings.project_default_assignee.updated",
        { assignee: "carol", project: "CORE", thread_logins: ["bob", "carol"] },
        { issue_key: null }
      ),
      refreshes: ["projectDefaultAssignees", "thread", "threadOnOtherIssue", "threadOnDocument"],
      spares: ["threadHandedOn", "threadAnswered", "threadOnOtherProject", "threadOnOtherDocument"],
    },
  "a new project refreshes the defaults read the Settings table reads its default from": {
    event: event(
      "project.created",
      { created_at: "2026-10-26T00:00:00Z", key: "CORE", name: "Core" },
      { issue_key: null }
    ),
    refreshes: ["projects", "projectDefaultAssignees"],
    spares: ["inbox", "detail"],
  },
  "a project's update refreshes the project list and every issue list and detail, and leaves the defaults read alone":
    {
      event: event(
        "project.updated",
        {
          created_at: "2026-10-26T00:00:00Z",
          default_repo: "acme/widgets",
          key: "CORE",
          name: "Core",
        },
        { issue_key: null }
      ),
      refreshes: [
        "projects",
        "projectList",
        "otherProjectList",
        "labelledProjectList",
        "pinned",
        "detail",
        "unrelatedDetail",
        "inbox",
      ],
      spares: ["projectDefaultAssignees"],
    },
  "a correction of a message in a thread the viewer has no row in leaves the viewer's Inbox thread rows alone":
    {
      event: event("message.edited", { id: "message-0", target: null, thread_logins: ["bob"] }),
      refreshes: ["comments", "movedRoot", "messageBlock"],
      spares: ["inboxThreads", "replies", "inboxCount"],
    },
  "a correction of a comment in a thread the viewer has no row in leaves the viewer's Inbox thread rows alone":
    {
      event: event("comment.edited", {
        anchor: null,
        ask_id: null,
        id: "comment-1",
        reply_to: "root-1",
        thread_logins: ["bob"],
      }),
      refreshes: ["comment", "rootComment", "comments"],
      spares: ["inboxThreads", "replies", "inboxCount"],
    },
  "a delete of a comment on no ask leaves Done's answers read and every ask read alone": {
    event: event("comment.deleted", { anchor: null, ask_id: null, id: "comment-1" }),
    refreshes: ["comment", "comments"],
    spares: ["answers", "asks", "inbox"],
  },
};

test.each(Object.entries(rules))("%s", (_name, rule) => {
  const refreshed = refreshedReads(rule.event, rule.page);
  for (const name of rule.refreshes) {
    expect({ read: name, refreshed: refreshed.includes(name) }).toEqual({
      read: name,
      refreshed: true,
    });
  }
  for (const name of rule.spares) {
    expect({ read: name, refreshed: refreshed.includes(name) }).toEqual({
      read: name,
      refreshed: false,
    });
  }
});

test.each([
  ["an issue root", "message.withdrawn", "CORE-1", "role:planner", ["comments", "CORE-1"], false],
  ["an issue reply", "message.withdrawn", "CORE-1", "role:planner", ["comments", "CORE-1"], true],
  [
    "a direct reply",
    "message.withdrawn",
    null,
    "session:other",
    ["broadcast", "broadcast-1"],
    true,
  ],
  [
    "an issue comment",
    "comment.withdrawn",
    "CORE-1",
    "role:planner",
    ["comments", "CORE-1"],
    false,
  ],
  ["a comment reply", "comment.withdrawn", "CORE-1", "role:planner", ["comments", "CORE-1"], true],
  [
    "a direct post's reply",
    "comment.withdrawn",
    null,
    "session:other",
    ["broadcast", "broadcast-1"],
    true,
  ],
] as const)(
  "a withdrawal of %s (%s) refreshes the stopped session and each conversation holding the post",
  (_name, type, issueKey, target, ownerRead, isReply) => {
    const queryClient = new QueryClient();
    const stopped = agentCommentsQuery("planner").queryKey;
    const reviewer = agentCommentsQuery("reviewer").queryKey;
    const root = { id: "message-1", replies: [] };
    const withdrawn = { id: "message-2", replies: [] };
    const matching = isReply ? [{ ...root, replies: [{ id: withdrawn.id }] }] : [withdrawn];
    const reads = [
      { data: [], key: stopped, stale: true },
      { data: matching, key: reviewer, stale: true },
      {
        data: [{ id: "unrelated", replies: [] }],
        key: agentCommentsQuery("other").queryKey,
        stale: false,
      },
      { data: matching, key: [...stopped, "page"], stale: false },
      { data: matching, key: ["agents", "reviewer", "settings"], stale: false },
      { data: [], key: ownerRead, stale: true },
    ];
    for (const { data, key } of reads) queryClient.setQueryData(key, data);

    const post =
      type === "message.withdrawn" ? { message_id: withdrawn.id } : { comment_id: withdrawn.id };
    const incoming = event(
      type,
      { attempt: 1, ...post, session_id: "planner", target, turn_id: "turn-1" },
      { artifact_id: null, issue_key: issueKey }
    );
    refreshQueries(queryClient, eventRefreshTargets(incoming, "alice"));

    for (const { key, stale } of reads) {
      expect(queryClient.getQueryState(key)?.isInvalidated, JSON.stringify(key)).toBe(stale);
    }
  }
);

type Correction = "comment.edited" | "comment.deleted" | "message.edited" | "message.deleted";

const corrections: Record<Correction, DispatchEvent> = {
  "comment.edited": event("comment.edited", {
    anchor: { artifact_id: "artifact-3" },
    ask_id: "ask-1",
    id: "comment-1",
    reply_to: "root-1",
    thread_logins: ["alice"],
  }),
  "comment.deleted": event("comment.deleted", {
    anchor: { artifact_id: "artifact-3" },
    ask_id: "ask-1",
    id: "comment-1",
    reply_to: "root-1",
    thread_logins: ["alice"],
  }),
  "message.edited": event("message.edited", {
    id: "message-0",
    target: "session:planner",
    thread_logins: ["alice"],
  }),
  "message.deleted": event("message.deleted", {
    id: "message-0",
    target: "session:planner",
    thread_logins: ["alice"],
  }),
};

const commentCorrections: readonly Correction[] = ["comment.edited", "comment.deleted"];
const messageCorrections: readonly Correction[] = ["message.edited", "message.deleted"];

const correctedReads: readonly (readonly [string, readonly Correction[], readonly ReadName[]])[] = [
  [
    "the Inbox's thread rows and their count",
    [...commentCorrections, ...messageCorrections],
    ["inboxThreads", "replies", "inboxCount"],
  ],
  ["the issue's References tab", [...commentCorrections, ...messageCorrections], ["referencesTab"]],
  [
    "the issue's comments, which the margin and the Conversation draw",
    commentCorrections,
    ["comments"],
  ],
  [
    "the issue's ask lists and the Inbox rows of the ask the comment replies on",
    commentCorrections,
    ["asks", "askThreads", "inbox"],
  ],
  ["the document the comment is anchored in", commentCorrections, ["specDocument"]],
  [
    "the comment's read, its root's, and its ask's read and thread",
    commentCorrections,
    ["comment", "rootComment", "ask", "thread"],
  ],
  [
    "every read of the comment's blocks",
    commentCorrections,
    ["commentBlock", "commentBlockPinned"],
  ],
  ["Done's answers read", commentCorrections, ["answers"]],
  ["every read of the message's blocks", messageCorrections, ["messageBlock"]],
  [
    "the Agents page's conversation the message is aimed at",
    messageCorrections,
    ["agentConversation"],
  ],
  [
    "the issue's message reads, which the Conversation and every reference to a message draw",
    messageCorrections,
    ["comments", "movedRoot"],
  ],
  [
    "every answer the search palette keeps, and every set of reference-target names naming an address of the post's issue",
    [...commentCorrections, ...messageCorrections],
    ["searchAnswer", "referenceTargets"],
  ],
];

test.each(
  correctedReads.flatMap(([page, types, names]) =>
    types.map((type) => [type, page, names] as const)
  )
)("%s refreshes %s", (type, _page, names) => {
  const refreshed = refreshedReads(corrections[type]);
  for (const name of names) {
    expect({ read: name, refreshed: refreshed.includes(name) }).toEqual({
      read: name,
      refreshed: true,
    });
  }
});

test("an architecture event refreshes the source lists and the project's model", () => {
  for (const incoming of [
    event(
      "settings.architecture_source.updated",
      { deleted: true, source: { project: "CORE", repo: "acme/infra" } },
      { issue_key: null }
    ),
    event(
      "architecture.synced",
      { branch: "main", commit: "c0ffee", components: 2, repo: "acme/infra" },
      { issue_key: null }
    ),
    event(
      "architecture.sync_failed",
      { branch: "main", error: "broken", repo: "acme/infra" },
      { issue_key: null }
    ),
  ]) {
    expect(eventRefreshTargets(incoming, "alice").map((target) => target.queryKey)).toEqual([
      projectArchitectureSourcesQuery("CORE").queryKey,
      ["components", "CORE"],
      ["architecture", "CORE"],
    ]);
  }
});

test("a spec-source event refreshes nothing", () => {
  expect(
    eventRefreshTargets(
      event(
        "settings.spec_source.updated",
        { deleted: false, source: { project: "CORE", repo: "acme/app" } },
        { issue_key: null }
      ),
      "alice"
    )
  ).toEqual([]);
});

// Legion's daemon writes these; a session outside Legion would also read the timelines again.
const BY_DAEMON = {
  actor: { id: "legion-daemon:CORE", kind: "session" },
} as Partial<DispatchEvent>;

test("a recorded result refreshes the results of the check's issue and of the recording issue", () => {
  const own = event(
    "result.recorded",
    {
      check_block_id: "k1",
      check_issue: "CORE-1",
      commit_sha: "1111111111111111111111111111111111111111",
      issue: "CORE-1",
      role: "implementer",
      verdict: "pass",
    },
    BY_DAEMON
  );
  expect(eventRefreshTargets(own, "alice").map((target) => target.queryKey)).toEqual([
    ["issue", "CORE-1"],
    ["issue", "CORE-1", "full"],
    ["events", "CORE-1"],
    ["issues", "project", "CORE"],
    ["issues", "query"],
    ["issues", "advances"],
    ["issue", "CORE-1", "results"],
    ["issues", "board", "CORE"],
  ]);
  const child = event(
    "result.recorded",
    {
      check_block_id: "k1",
      check_issue: "CORE-1",
      commit_sha: "1111111111111111111111111111111111111111",
      issue: "CORE-9",
      role: "tester",
      verdict: "pass",
    },
    BY_DAEMON
  );
  expect(eventRefreshTargets(child, "alice").map((target) => target.queryKey)).toEqual([
    ["issue", "CORE-1"],
    ["issue", "CORE-1", "full"],
    ["events", "CORE-1"],
    ["issues", "project", "CORE"],
    ["issues", "query"],
    ["issues", "advances"],
    ["issue", "CORE-1", "results"],
    ["issue", "CORE-9", "results"],
    ["issues", "board", "CORE"],
  ]);
});

test("a recorded deploy refreshes the receiving issue's verification results", () => {
  const incoming = event(
    "deploy.recorded",
    {
      repo: "acme/widgets",
      program: "worker",
      commit: "c".repeat(40),
      deployed_at: "2026-10-25T00:00:00Z",
      source: "route",
    },
    BY_DAEMON
  );
  expect(eventRefreshTargets(incoming, "alice").map((target) => target.queryKey)).toEqual([
    ["issue", "CORE-1"],
    ["issue", "CORE-1", "full"],
    ["events", "CORE-1"],
    ["issues", "project", "CORE"],
    ["issues", "query"],
    ["issues", "advances"],
    ["issue", "CORE-1", "results"],
    ["issues", "board", "CORE"],
  ]);
});

test("closing a pull request does not refresh verification results", () => {
  const rows = { keys: ["CORE-1"], roots: [] };
  const targets = eventRefreshTargets(
    { ...eventsByType["issue.pull_request_closed"], ...BY_DAEMON } as DispatchEvent,
    "alice"
  );
  expect(targets).toEqual([
    { exact: true, queryKey: ["issue", "CORE-1"] },
    { exact: true, queryKey: ["issue", "CORE-1", "full"] },
    { queryKey: ["events", "CORE-1"] },
    { matchesKey: expect.any(Function), queryKey: ["issues", "project", "CORE"], rows },
    { queryKey: ["issues", "query"], rows, when: expect.any(Function) },
    { queryKey: ["issues", "advances"], rows, when: expect.any(Function) },
    { exact: true, queryKey: ["issue", "CORE-1", "timeline"] },
    { queryKey: ["issues", "board", "CORE"], when: expect.any(Function) },
  ]);
});

test("a retracted result refreshes the results of the check's issue and of the recording issue", () => {
  const retracted = event(
    "result.retracted",
    {
      check_block_id: "k1",
      check_issue: "CORE-1",
      commit_sha: "1111111111111111111111111111111111111111",
      issue: "CORE-9",
      reason: "The run was against the wrong commit.",
    },
    BY_DAEMON
  );
  expect(eventRefreshTargets(retracted, "alice").map((target) => target.queryKey)).toEqual([
    ["issue", "CORE-1"],
    ["issue", "CORE-1", "full"],
    ["events", "CORE-1"],
    ["issues", "project", "CORE"],
    ["issues", "query"],
    ["issues", "advances"],
    ["issue", "CORE-1", "results"],
    ["issue", "CORE-9", "results"],
    ["issues", "board", "CORE"],
  ]);
});

test("a result without a visible recording issue refreshes only the check's results", () => {
  for (const kind of ["result.recorded", "result.retracted"] as const) {
    const incoming = event(kind, { check_block_id: "k1", check_issue: "CORE-1" }, BY_DAEMON);
    expect(eventRefreshTargets(incoming, "alice").map((target) => target.queryKey)).toEqual([
      ["issue", "CORE-1"],
      ["issue", "CORE-1", "full"],
      ["events", "CORE-1"],
      ["issues", "project", "CORE"],
      ["issues", "query"],
      ["issues", "advances"],
      ["issue", "CORE-1", "results"],
      ["issues", "board", "CORE"],
    ]);
  }
});

test("a document version refreshes the issue's coverage and its recorded results", () => {
  const version = event("artifact.version", { artifact_id: "artifact-3", name: "Verification" });
  const keys = eventRefreshTargets(version, "alice").map((target) =>
    JSON.stringify(target.queryKey)
  );
  expect(keys).toContain(JSON.stringify(["issue", "CORE-1", "coverage"]));
  expect(keys).toContain(JSON.stringify(["issue", "CORE-1", "results"]));
});

test("a mention's receipt or answer asks again about its session only while the page holds it as unknown", () => {
  const { queryKey } = knownSessionQuery("s-stopped");
  const asksAgain = (known: boolean, incoming: DispatchEvent): boolean | undefined => {
    const queryClient = new QueryClient();
    queryClient.setQueryData(queryKey, { known, title: undefined });
    refreshQueries(queryClient, eventRefreshTargets(incoming, "alice"));
    return queryClient.getQueryState(queryKey)?.isInvalidated;
  };
  const receipt = (named: string | null) =>
    event("comment.delivery", { comment_id: "comment-1", session_id: named });
  const answer = (actor: DispatchEvent["actor"]) =>
    event("comment.answered", { anchor: null, id: "comment-2" }, { actor });
  const stopped = { id: "s-stopped", kind: "session" } as const;

  expect(asksAgain(false, receipt("s-stopped"))).toBe(true);
  expect(asksAgain(true, receipt("s-stopped"))).toBe(false);
  expect(asksAgain(false, receipt("s-other"))).toBe(false);
  expect(asksAgain(false, receipt(null))).toBe(false);
  expect(asksAgain(false, answer(stopped))).toBe(true);
  expect(asksAgain(true, answer(stopped))).toBe(false);
  expect(asksAgain(false, answer({ id: "s-stopped", kind: "user" }))).toBe(false);
});

test("an event that makes a collaborator refreshes the issue's collaborators", () => {
  const refreshesCollaborators = (incoming: DispatchEvent): boolean =>
    eventRefreshTargets(incoming, "alice").some(
      (target) =>
        target.exact === true &&
        JSON.stringify(target.queryKey) === JSON.stringify(["issue", "CORE-1", "collaborators"])
    );

  const posted = event("comment.created", { anchor: null, id: "comment-1" });
  expect(refreshesCollaborators(posted)).toBe(true);
  const reassigned = event("issue.updated", issue({ changed: ["assignee"] }));
  expect(refreshesCollaborators(reassigned)).toBe(true);
  expect(refreshesCollaborators(event("issue.claimed", { key: "CORE-1" }))).toBe(true);
  expect(refreshesCollaborators(eventsByType["issue.role_holders_changed"])).toBe(true);
  const reprioritised = event("issue.updated", issue({ changed: ["priority"] }));
  expect(refreshesCollaborators(reprioritised)).toBe(false);
});

function priorityWrite(change: "created" | "updated" | "deleted"): DispatchEvent {
  return event(
    "priority.updated",
    { change, id: "linkage-closure" },
    { actor: { id: "bob", kind: "user" }, issue_key: null, notify: false, project: undefined }
  );
}

const HOLDS_LINKAGE: NonNullable<PageOptions["advances"]> = {
  advancesWork: ["linkage-closure"],
  agentsPicker: ["linkage-closure"],
  detail: ["linkage-closure", "oss-verify"],
  otherAdvancesWork: ["oss-verify"],
  otherProjectList: ["oss-verify"],
  parkedWork: ["linkage-closure"],
  pinned: ["linkage-closure"],
  projectList: ["linkage-closure"],
  unrelatedDetail: ["oss-verify"],
};

test.each(["created", "updated"] as const)(
  "a priority.updated of a %s priority refreshes ['priorities'] and no issue read",
  (change) => {
    const incoming = priorityWrite(change);
    expect(eventRefreshTargets(incoming, "alice")).toEqual([{ queryKey: ["priorities"] }]);
    expect(refreshedReads(incoming, { advances: HOLDS_LINKAGE }).sort()).toEqual([
      "priorities",
      "priorityHistory",
      "prioritySummary",
    ]);
  }
);

test("a priority.updated of a deleted priority refreshes its work, the work under none, and every read of an issue advancing it", () => {
  const incoming = priorityWrite("deleted");
  const holds = expect.any(Function);
  expect(eventRefreshTargets(incoming, "alice")).toEqual([
    { queryKey: ["priorities"] },
    { queryKey: ["issues", "advances", "linkage-closure"] },
    { queryKey: ["issues", "advances", "none"] },
    { queryKey: ["issue"], when: holds },
    { queryKey: ["issues"], when: holds },
    { queryKey: ["agents", "issue-picker"], when: holds },
  ]);
  expect(refreshedReads(incoming, { advances: HOLDS_LINKAGE }).sort()).toEqual([
    "advancesWork",
    "agentsPicker",
    "detail",
    "noPriorityWork",
    "parkedWork",
    "pinned",
    "priorities",
    "priorityHistory",
    "prioritySummary",
    "projectList",
  ]);
});

test("a priority.updated of a deleted priority refetches no issue read that does not advance it", () => {
  const otherOnly: NonNullable<PageOptions["advances"]> = {
    agentsPicker: ["oss-verify"],
    detail: ["oss-verify"],
    parkedWork: ["oss-verify"],
    pinned: ["oss-verify"],
    projectList: ["oss-verify"],
  };
  expect(refreshedReads(priorityWrite("deleted"), { advances: otherOnly }).sort()).toEqual([
    "advancesWork",
    "noPriorityWork",
    "priorities",
    "priorityHistory",
    "prioritySummary",
  ]);
});

test("a priority.updated of a deleted priority refreshes a listing's first page that holds an issue advancing it", () => {
  const queryClient = new QueryClient();
  const row = (key: string, ...advances: string[]) => ({
    advances: advances.map((id) => ({ id, inherited: false })),
    key,
  });
  const pageOf = (...issues: ReturnType<typeof row>[]) => ({
    issues,
    limit: 200,
    offset: 0,
    total: issues.length,
  });
  const holds: QueryKey = listingFirstPageQuery({ advances: "oss-verify" }, true).queryKey;
  const spares: QueryKey = listingFirstPageQuery({ advances: "rocq-lean" }, true).queryKey;
  queryClient.setQueryData(holds, {
    pageParams: [0],
    pages: [pageOf(row("CORE-1", "oss-verify"), row("CORE-2", "oss-verify", "linkage-closure"))],
  });
  queryClient.setQueryData(spares, {
    pageParams: [0],
    pages: [pageOf(row("CORE-3", "rocq-lean"), row("CORE-4", "rocq-lean", "oss-verify"))],
  });
  refreshQueries(queryClient, eventRefreshTargets(priorityWrite("deleted"), "alice"));
  expect({
    holds: queryClient.getQueryState(holds)?.isInvalidated,
    spares: queryClient.getQueryState(spares)?.isInvalidated,
  }).toEqual({ holds: true, spares: false });
});

test("a direct access change refreshes that project's access panel and clears open Done and Steps reads", () => {
  const queryClient = new QueryClient();
  const changed = ["project-access", "PROJ"];
  const unchanged = ["project-access", "OTHER"];
  queryClient.setQueryData(changed, { owner: "previous@example.com" });
  queryClient.setQueryData(unchanged, { owner: "other@example.com" });
  const done = [...doneIssuesKey("PROJ"), "page", {}, 50, 0];
  const otherDone = issueCountQuery("OTHER", ["done"]).queryKey;
  queryClient.setQueryData(done, { items: [] });
  queryClient.setQueryData(otherDone, { total: 4 });
  const otherSteps = ["issue", "OTHER-1", "steps"];
  queryClient.setQueryData(otherSteps, { issue: "OTHER-1", tasks: [] });
  refreshQueries(queryClient, eventRefreshTargets(eventsByType["project.access_changed"], "alice"));
  expect(queryClient.getQueryState(changed)?.isInvalidated).toBe(true);
  expect(queryClient.getQueryState(unchanged)?.isInvalidated).toBe(false);
  expect(queryClient.getQueryState(done)?.isInvalidated).toBe(true);
  expect(queryClient.getQueryState(otherDone)?.isInvalidated).toBe(true);
  expect(queryClient.getQueryState(otherSteps)?.isInvalidated).toBe(true);
  for (const key of [done, otherDone, otherSteps]) {
    expect(queryClient.getQueryData(key), JSON.stringify(key)).toBeUndefined();
  }
  expect(queryClient.getQueryData<{ owner: string }>(changed)).toEqual({
    owner: "previous@example.com",
  });
});

test("a project.controller_changed refreshes no reads and needs no artifact", () => {
  expect(eventRefreshTargets(eventsByType["project.controller_changed"], "alice")).toEqual([]);
});

test("a deploy.written refreshes no reads and needs no artifact", () => {
  expect(eventRefreshTargets(eventsByType["deploy.written"], "alice")).toEqual([]);
});

test.each(["merge_bot.group_recorded", "merge_window.stack_lending_changed"] as const)(
  "a %s refreshes no reads and needs no artifact",
  (type) => {
    expect(eventRefreshTargets(eventsByType[type], "alice")).toEqual([]);
  }
);

test("an access group change clears the reads of Done across projects", () => {
  const queryClient = new QueryClient();
  const done = [...doneIssuesKey("PROJ"), "page", {}, 50, 0];
  const otherDone = issueCountQuery("OTHER", ["done"]).queryKey;
  const access = ["project-access", "PROJ"];
  queryClient.setQueryData(done, { items: [] });
  queryClient.setQueryData(otherDone, { total: 4 });
  queryClient.setQueryData(access, { owner: "alice" });
  const issue = ["issue", "OTHER-1"];
  const steps = [...issue, "steps"];
  queryClient.setQueryData(issue, { key: "OTHER-1" });
  queryClient.setQueryData(steps, { issue: "OTHER-1", tasks: [] });
  refreshQueries(queryClient, eventRefreshTargets(eventsByType["access_group.changed"], "alice"));
  expect(queryClient.getQueryState(done)?.isInvalidated).toBe(true);
  expect(queryClient.getQueryState(otherDone)?.isInvalidated).toBe(true);
  expect(queryClient.getQueryState(access)?.isInvalidated).toBe(false);
  expect(queryClient.getQueryState(issue)?.isInvalidated).toBe(false);
  expect(queryClient.getQueryState(steps)?.isInvalidated).toBe(true);
  for (const key of [done, otherDone, steps]) {
    expect(queryClient.getQueryData(key), JSON.stringify(key)).toBeUndefined();
  }
  expect(queryClient.getQueryData<{ key: string }>(issue)).toEqual({ key: "OTHER-1" });
});

test.each(["access_group.changed", "project.access_changed"] as const)(
  "%s cancels an in-flight Steps answer, keeps it off the cache and notifies its owner",
  async (type) => {
    const queryClient = new QueryClient();
    const queryKey = issueStepsQuery("OTHER-1").queryKey;
    const answer = Promise.withResolvers<{ tasks: [] }>();
    let notifications = 0;
    const owner = ownQuery(queryClient, queryKey, () => {
      notifications += 1;
    });
    const pending = queryClient.fetchQuery({ queryKey, queryFn: () => answer.promise });

    try {
      expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("fetching");
      refreshQueries(queryClient, eventRefreshTargets(eventsByType[type], "alice"));
      expect(notifications).toBe(1);
      answer.resolve({ tasks: [] });
      const outcome = await pending.then(
        () => "the answer landed",
        (error: unknown) => error
      );
      expect(outcome).toBeInstanceOf(CancelledError);
      expect(queryClient.getQueryData(queryKey)).toBeUndefined();
    } finally {
      owner.stop();
      answer.resolve({ tasks: [] });
      await pending.catch(() => undefined);
      queryClient.clear();
    }
  }
);

test("a github_repository.invalidated refreshes no reads and needs no artifact", () => {
  expect(eventRefreshTargets(eventsByType["github_repository.invalidated"], "alice")).toEqual([]);
});

function reloadsOnLive(incoming: DispatchEvent): string[] {
  const client = new QueryClient();
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  const reloads: string[] = [];
  const unsubscribe = subscribeReload((reason) => reloads.push(reason));
  const hook = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    const onEvent = receive;
    if (onEvent === undefined) throw new Error("the feed did not subscribe");
    act(() => onEvent(String(incoming.id), incoming));
    return reloads;
  } finally {
    hook.unmount();
    unsubscribe();
    subscription.mockRestore();
    client.clear();
  }
}

test("references.published refreshes each read that its document's index can change, and requests no reload", () => {
  const incoming = eventsByType["references.published"];
  expect(reloadsOnLive(incoming)).toEqual([]);

  const behindOn = (id: string) => ({
    index_owed: { documents: [{ artifact_id: id, issue: "CORE-9", slug: "plan-md" }] },
  });
  const queryClient = new QueryClient();
  queryClient.setQueryData(["artifacts", "HOLDS-1"], [{ id: "artifact-3" }]);
  queryClient.setQueryData(["artifacts", "OTHER-1"], [{ id: "artifact-4" }]);
  const reads: [QueryKey, unknown][] = [
    [["issue", "HOLDS-1", "coverage"], {}],
    [["issue", "HOLDS-1", "references", "out"], {}],
    [["issue", "HOLDS-1", "results", "standing", true], {}],
    [["decisions", "HOLDS-1"], {}],
    [["issue", "BEHIND-1", "coverage"], behindOn("artifact-3")],
    [["issue", "BEHIND-2", "coverage"], { index_owed: { documents: [], more: 2 } }],
    [["reference-targets", ["owed"]], { targets: [{ index_owed: true, ref: "owed" }] }],
    [
      ["priorities", "owed"],
      { items: [{ description_references: [{ index_owed: true, ref: "owed" }] }] },
    ],
    [["reference-targets", ["whole"]], { targets: [{ ref: "whole" }] }],
    [["priorities", "whole"], { items: [{ description_references: [{ ref: "whole" }] }] }],
    [["issue", "HOLDS-1", "steps"], {}],
    [["issue", "OTHER-1", "coverage"], behindOn("artifact-4")],
    [["decisions", "OTHER-1"], {}],
  ];
  for (const [queryKey, answer] of reads) queryClient.setQueryData(queryKey, answer);
  refreshQueries(queryClient, eventRefreshTargets(incoming, "alice"));
  const refreshed = reads.filter(([key]) => queryClient.getQueryState(key)?.isInvalidated === true);
  expect(refreshed.map(([key]) => key)).toEqual(reads.slice(0, 8).map(([key]) => key));
});

test.each([
  "comment.created",
  "comment.delivery",
  "comment.accepted",
  "comment.withdrawn",
] as const)("a live %s of a direct post requests no reload", (type) => {
  const direct = { artifact_id: null, issue_key: null, project: undefined };
  const payload =
    type === "comment.created"
      ? { anchor: null, direct_session_id: "planner", id: "comment-1", thread_logins: [] }
      : {
          attempt: 1,
          comment_id: "comment-1",
          direct_session_id: "planner",
          session_id: "planner",
          target: "session:planner",
        };
  expect(reloadsOnLive(event(type, payload, direct))).toEqual([]);
});

test("a controller feed copy refreshes no reads and requests no reload", () => {
  const incoming = eventsByType["controller.feed"];
  expect(eventRefreshTargets(incoming, "alice")).toEqual([]);
  expect(reloadsOnLive(incoming)).toEqual([]);
});

test("a live accepted run report refreshes its issue without a reload", () => {
  const incoming = eventsByType["workflow.report.accepted"];
  expect(reloadsOnLive(incoming)).toEqual([]);
  expect(refreshedReads(incoming)).not.toContain("unrelatedDetail");
});

test("an event reads the count of a tab again only when it can move an issue between the tabs", () => {
  const readsAgain = (incoming: DispatchEvent) => {
    const client = new QueryClient();
    const keys = [
      issueCountQuery("CORE", ["done"]).queryKey,
      projectIssuesQuery("CORE", []).queryKey,
      [...doneIssuesKey("CORE"), "page", {}, 50, 0],
    ];
    for (const key of keys) client.setQueryData(key, {});
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    return keys.map((key) => client.getQueryState(key)?.isInvalidated);
  };
  const updated = (changed?: string[]) => event("issue.updated", issue({ ancestors: [], changed }));
  for (const moving of [
    event("issue.created", issue({ ancestors: [] })),
    event("issue.closed", issue({ ancestors: [] })),
    updated(["status"]),
    updated(),
  ]) {
    expect(readsAgain(moving), moving.type).toEqual([true, true, true]);
  }
  for (const staying of [updated(["title"]), eventsByType["comment.created"]]) {
    expect(readsAgain(staying), staying.type).toEqual([false, true, true]);
  }
});

test.each(["step.recorded", "plan.recorded"] as const)(
  "a %s refreshes its issue's timeline and Done for the issue's project without a reload",
  (type) => {
    const incoming = eventsByType[type];
    expect(reloadsOnLive(incoming)).toEqual([]);
    const client = new QueryClient();
    const read = (...rest: unknown[]) => [...doneIssuesKey("CORE"), ...rest];
    const withFacts = [read("page", {}, 50, 0), read("facts", "CORE-1")];
    const withoutFacts = [read("every", {}), [...doneIssuesKey("OTHER"), "page", {}, 50, 0]];
    const timelines = [
      ["issue", "CORE-1", "timeline"],
      ["issue", "CORE-1", "timeline", "more"],
    ];
    for (const key of [...withFacts, ...withoutFacts, ...timelines]) client.setQueryData(key, {});
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    const again = (key: readonly unknown[]) => client.getQueryState(key)?.isInvalidated;
    expect(withFacts.map(again)).toEqual([true, true]);
    expect(withoutFacts.map(again)).toEqual([false, false]);
    expect(timelines.map(again), "the issue's timeline alone reads again").toEqual([true, false]);
  }
);

const TIMELINE_KEY = { exact: true, queryKey: ["issue", "CORE-1", "timeline"] };

test.each([
  ["a pull request that opens", () => eventsByType["issue.pull_request_attribution_changed"]],
  ["a pull request that merges or closes", () => eventsByType["pull_request.finalized"]],
  ["a pull request Dispatch closes", () => eventsByType["issue.pull_request_closed"]],
  ["a new document", () => eventsByType["artifact.created"]],
  ["a document version", () => eventsByType["artifact.version"]],
  ["a renamed document", () => eventsByType["artifact.renamed"]],
  ["a removed document", () => eventsByType["artifact.removed"]],
  ["a restored document", () => eventsByType["artifact.restored"]],
  ["a retired document", () => eventsByType["document.retired"]],
  ["a task that moves", () => eventsByType["workflow.task.changed"]],
  ["the issue closing", () => eventsByType["issue.closed"]],
  ["the issue opening again", () => event("issue.updated", { changed: ["status"], key: "CORE-1" })],
  ["a new due date", () => event("issue.updated", { changed: ["due_date"], key: "CORE-1" })],
  ["a new title", () => event("issue.updated", { changed: ["title"], key: "CORE-1" })],
] as const)("%s refreshes the issue's timeline", (_fact, incoming) => {
  expect(eventRefreshTargets(incoming(), "alice")).toContainEqual(TIMELINE_KEY);
});

test.each([
  ["a change of labels", () => event("issue.updated", { changed: ["labels"], key: "CORE-1" })],
  ["a comment", () => eventsByType["comment.created"]],
] as const)(
  "%s by a person or by Legion's daemon does not refresh the issue's timeline",
  (_fact, incoming) => {
    for (const actor of [
      { id: "bob", kind: "user" },
      { id: "legion-daemon:CORE", kind: "session" },
    ]) {
      expect(
        eventRefreshTargets({ ...incoming(), actor } as DispatchEvent, "alice")
      ).not.toContainEqual(TIMELINE_KEY);
    }
  }
);

test.each(["comment.created", "comment.edited", "decision.kept", "issue.updated"] as const)(
  "a %s by a session outside Legion refreshes the issue's timeline and each timeline that lists the issue",
  (type) => {
    const targets = eventRefreshTargets(
      event(
        type,
        { changed: ["labels"], key: "CORE-1" },
        {
          actor: { id: "outside-agent", kind: "session" },
        }
      ),
      "alice"
    );
    expect(targets).toContainEqual(TIMELINE_KEY);
    const listing = targets.find(
      (target) =>
        target.when !== undefined && target.matchesKey?.(["issue", "ROOT-1", "timeline"]) === true
    );
    expect(
      listing?.when?.({ child_issues: [{ key: "CORE-1" }] }, undefined as never),
      "the timeline of the issue's parent reads again"
    ).toBe(true);
  }
);

test.each([
  ["issue.updated", "added"],
  ["issue.updated", "removed"],
  ["issue.closed", "removed"],
] as const)(
  "a %s with the Legion label %s refreshes the claim views of the issue and its descendants",
  (type, change) => {
    const client = new QueryClient();
    const own = ["steps", "timeline", "milestones"].map((member) => ["issue", "CORE-1", member]);
    const child = ["full", "steps", "timeline", "milestones"].map((member) => [
      "issue",
      "CORE-2",
      member,
    ]);
    const parent = ["issue", "ROOT-1", "timeline"];
    const other = ["issue", "OTHER-1", "timeline"];
    for (const key of [...own, ...child]) {
      client.setQueryData(key, key[2] === "timeline" ? { child_issues: [] } : {});
    }
    client.setQueryData(["issue", "CORE-2", "full"], { parent: "CORE-3", project: "CORE" });
    client.setQueryData(["issue", "CORE-3"], { parent: "CORE-1", project: "CORE" });
    client.setQueryData(["issue", "ROOT-1"], { parent: null, project: "CORE" });
    client.setQueryData(["issue", "OTHER-1"], { parent: null, project: "OTHER" });
    client.setQueryData(parent, {
      child_issues: [],
      tasks: [{ key: "CORE-1/claim/alpha" }],
    });
    client.setQueryData(other, { child_issues: [] });
    const incoming = event(type, {
      ancestors: ["ROOT-1"],
      changed: ["labels"],
      key: "CORE-1",
      legion_label_change: change,
    });
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    const again = (key: readonly unknown[]) => client.getQueryState(key)?.isInvalidated;
    expect([...own, ...child, parent].map(again)).toEqual(Array(8).fill(true));
    expect(again(other)).toBe(false);
    client.clear();
  }
);

test("a Legion label refreshes a moved child's timeline while its ancestry is reloading", async () => {
  const client = new QueryClient();
  const detailKey = ["issue", "CORE-2"];
  const timelineKey = ["issue", "CORE-2", "timeline"];
  const heldDetail = Promise.withResolvers<{ parent: string; project: string }>();
  const heldTimeline = Promise.withResolvers<{ child_issues: []; tasks: unknown[] }>();
  client.setQueryData(detailKey, { parent: null, project: "CORE" });
  client.setQueryData(timelineKey, { child_issues: [], tasks: [] });
  refreshQueries(
    client,
    eventRefreshTargets(
      event(
        "issue.updated",
        { ancestors: ["CORE-1"], changed: ["parent"], key: "CORE-2", parent: "CORE-1" },
        {
          issue_key: "CORE-2",
        }
      ),
      "alice"
    )
  );
  const detail = client.fetchQuery({ queryKey: detailKey, queryFn: () => heldDetail.promise });
  const timeline = client.fetchQuery({
    queryKey: timelineKey,
    queryFn: () => heldTimeline.promise,
  });
  try {
    refreshQueries(
      client,
      eventRefreshTargets(
        event("issue.updated", {
          ancestors: [],
          changed: ["labels"],
          key: "CORE-1",
          legion_label_change: "added",
        }),
        "alice"
      )
    );
    heldTimeline.resolve({ child_issues: [], tasks: [{ key: "claim/alpha" }] });
    await timeline;
    expect(client.getQueryData<{ parent: string | null }>(detailKey)?.parent).toBeNull();
    expect(client.getQueryState(timelineKey)?.isInvalidated).toBe(true);
  } finally {
    heldDetail.resolve({ parent: "CORE-1", project: "CORE" });
    await detail;
    client.clear();
  }
});

test.each([
  "child.added",
  "child.removed",
  "child.status",
  "issue.claim_plan_changed",
  "issue.claim_step_changed",
] as const)(
  "a %s refreshes its issue's timeline and each timeline that lists its issue as a child",
  (type) => {
    const targets = eventRefreshTargets(eventsByType[type], "alice");
    expect(targets).toContainEqual(TIMELINE_KEY);
    const listing = targets.filter(
      (target) =>
        target.when !== undefined && target.matchesKey?.(["issue", "ROOT-1", "timeline"]) === true
    );
    expect(listing).toHaveLength(1);
    const lists = (keys: readonly string[] | undefined) =>
      listing[0]?.when?.(
        keys === undefined ? undefined : { child_issues: keys.map((key) => ({ key })) },
        undefined as never
      );
    expect([
      listing[0]?.matchesKey?.(["issue", "ROOT-1", "steps"]),
      lists(["CORE-2", "CORE-1"]),
      lists(["CORE-9"]),
      lists(undefined),
    ]).toEqual([false, true, false, false]);
  }
);

test("a claim plan change refreshes a capped ancestor without refreshing an unrelated capped timeline", () => {
  const client = new QueryClient();
  const parent = ["issue", "ROOT-1", "timeline"];
  const unrelated = ["issue", "ROOT-2", "timeline"];
  const complete = ["issue", "ROOT-3", "timeline"];
  client.setQueryData(["issue", "CORE-1"], { parent: "MID-1" });
  client.setQueryData(["issue", "MID-1"], { parent: "ROOT-1" });
  client.setQueryData(["issue", "ROOT-1"], { parent: null });
  client.setQueryData(parent, { child_issues: [], omitted_child_issues: 1, tasks: [] });
  client.setQueryData(unrelated, { child_issues: [], omitted_child_issues: 1, tasks: [] });
  client.setQueryData(complete, { child_issues: [], omitted_child_issues: 0, tasks: [] });

  refreshQueries(client, eventRefreshTargets(eventsByType["issue.claim_plan_changed"], "alice"));

  expect(client.getQueryState(parent)?.isInvalidated).toBe(true);
  expect(client.getQueryState(unrelated)?.isInvalidated).toBe(false);
  expect(client.getQueryState(complete)?.isInvalidated).toBe(false);
  client.clear();
});

test.each(["child.added", "child.removed", "child.status"] as const)(
  "a %s reads again a timeline that lists the child it names but not the child's parent, as past the cap on listed descendants",
  (type) => {
    const listing = eventRefreshTargets(eventsByType[type], "alice").find(
      (target) =>
        target.when !== undefined && target.matchesKey?.(["issue", "ROOT-1", "timeline"]) === true
    );
    expect(listing?.when?.({ child_issues: [{ key: "CORE-2" }] }, undefined as never)).toBe(true);
  }
);

test("an issue status event refreshes its schedule and leaves reminder history alone", () => {
  const client = new QueryClient();
  const schedule = issueCheckInQuery("CORE-1").queryKey;
  const reminders = threadRemindersQuery("CORE-1", "comment-1").queryKey;
  const otherSchedule = issueCheckInQuery("CORE-2").queryKey;
  client.setQueryData(schedule, { check_in: null });
  client.setQueryData(reminders, { reminders: [] });
  client.setQueryData(otherSchedule, { check_in: null });

  const changed = event(
    "issue.updated",
    issue({ ancestors: [], changed: ["status"], status: "in_progress" })
  );
  refreshQueries(client, eventRefreshTargets(changed, "alice"));

  expect(client.getQueryState(schedule)?.isInvalidated).toBe(true);
  expect(client.getQueryState(reminders)?.isInvalidated).toBe(false);
  expect(client.getQueryState(otherSchedule)?.isInvalidated).toBe(false);
  client.clear();
});

test("a milestone record refreshes its issue reads and requests no reload", () => {
  const incoming = eventsByType["milestone.recorded"];
  const client = new QueryClient();
  const keys = [
    ["issue", "CORE-1"],
    ["issue", "CORE-1", "full"],
    ["issue", "CORE-1", "milestones"],
  ];
  for (const key of keys) client.setQueryData(key, []);
  refreshQueries(client, eventRefreshTargets(incoming, "alice"));
  expect(keys.map((key) => client.getQueryState(key)?.isInvalidated)).toEqual([true, true, true]);
  expect(reloadsOnLive(incoming)).toEqual([]);
  expect(eventRefreshTargets(incoming, "alice")).toEqual([
    { exact: true, queryKey: ["issue", "CORE-1"] },
    { exact: true, queryKey: ["issue", "CORE-1", "full"] },
    { exact: true, queryKey: ["issue", "CORE-1", "milestones"] },
    { matchesKey: expect.any(Function), queryKey: ["issue"], when: expect.any(Function) },
  ]);
});

test.each([
  ["issue.updated", ["title"]],
  ["issue.closed", ["status", "closed_at"]],
  ["issue.updated", ["status", "closed_at"]],
] as const)(
  "a milestone wait rereads on %s of its target with changed fields %j",
  (type, changed) => {
    const client = new QueryClient();
    const waiting = ["issue", "CORE-1", "milestones"];
    const unrelated = ["issue", "CORE-2", "milestones"];
    client.setQueryData(waiting, [{ waits_for: { milestones: ["OTHER-4/review"] } }]);
    client.setQueryData(unrelated, [{ waits_for: { milestones: ["OTHER-40/review"] } }]);
    const incoming = event(type, issue({ ancestors: [], changed, key: "OTHER-4" }), {
      issue_key: "OTHER-4",
      project: "OTHER",
    });
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    expect(client.getQueryState(waiting)?.isInvalidated).toBe(true);
    expect(client.getQueryState(unrelated)?.isInvalidated).toBe(false);
  }
);

test("a milestone rereads when its member first goes in progress", () => {
  const client = new QueryClient();
  const withMember = ["issue", "CORE-1", "milestones"];
  const unrelated = ["issue", "CORE-2", "milestones"];
  client.setQueryData(withMember, [{ issue_details: [{ key: "OTHER-4", started_at: null }] }]);
  client.setQueryData(unrelated, [{ issue_details: [{ key: "OTHER-40", started_at: null }] }]);
  const incoming = event(
    "issue.updated",
    issue({ ancestors: [], changed: ["status"], key: "OTHER-4", status: "in_progress" }),
    { issue_key: "OTHER-4", project: "OTHER" }
  );
  refreshQueries(client, eventRefreshTargets(incoming, "alice"));
  expect(client.getQueryState(withMember)?.isInvalidated).toBe(true);
  expect(client.getQueryState(unrelated)?.isInvalidated).toBe(false);
});

test.each(["issue.updated", "issue.closed"] as const)(
  "%s of an issue in a milestone, or one a milestone waits for, reads that milestone list again and leaves other lists alone",
  (type) => {
    const client = new QueryClient();
    const holds = issueMilestonesQuery("ROOT-1").queryKey;
    const waits = issueMilestonesQuery("ROOT-2").queryKey;
    const other = issueMilestonesQuery("ROOT-3").queryKey;
    const none = { issues: [], milestones: [], omitted_issues: 0 };
    client.setQueryData(holds, [{ id: "m1", issues: ["CORE-1"], waits_for: none }] as never);
    client.setQueryData(waits, [
      { id: "m2", issues: [], waits_for: { ...none, issues: ["CORE-1"] } },
    ] as never);
    client.setQueryData(other, [{ id: "m3", issues: ["CORE-9"], waits_for: none }] as never);
    const changed = event(type, issue({ ancestors: [], changed: ["status"], status: "done" }));
    expect(changed.issue_key).toBe("CORE-1");
    refreshQueries(client, eventRefreshTargets(changed, "alice"));
    expect([holds, waits, other].map((key) => client.getQueryState(key)?.isInvalidated)).toEqual([
      true,
      true,
      false,
    ]);
    client.clear();
  }
);

test.each(["ask.answered", "ask.resolved", "ask.opened", "ask.edited", "ask.asked_of"] as const)(
  "%s of a question a milestone waits for reads that milestone list again, on another issue too, and leaves other lists alone",
  (type) => {
    const client = new QueryClient();
    const waits = issueMilestonesQuery("ROOT-2").queryKey;
    const other = issueMilestonesQuery("ROOT-3").queryKey;
    const none = { asks: [], issues: [], milestones: [], omitted_asks: 0, omitted_issues: 0 };
    client.setQueryData(waits, [
      { id: "m2", issues: [], waits_for: { ...none, asks: ["ask-1"] } },
    ] as never);
    client.setQueryData(other, [
      { id: "m3", issues: [], waits_for: { ...none, asks: ["ask-9"] } },
    ] as never);
    const incoming = eventsByType[type];
    expect(incoming.payload).toMatchObject({ id: "ask-1" });
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    expect([waits, other].map((key) => client.getQueryState(key)?.isInvalidated)).toEqual([
      true,
      false,
    ]);
    client.clear();
  }
);

test("a plan record reads the issue's milestones again, and a run record does not", () => {
  const plan = eventRefreshTargets(
    {
      ...eventsByType["milestone.recorded"],
      payload: { issue: "CORE-1" },
      type: "plan.recorded",
    } as never,
    "alice"
  );
  const run = eventRefreshTargets(
    {
      ...eventsByType["milestone.recorded"],
      payload: { changed: ["ended_at"], id: "run-1", issue: "CORE-1" },
      type: "step.recorded",
    } as never,
    "alice"
  );
  const milestones = { exact: true, queryKey: ["issue", "CORE-1", "milestones"] };
  expect(plan).toContainEqual(milestones);
  expect(run).not.toContainEqual(milestones);
});

test.each(["check_in.changed", "check_in.reminded"] as const)(
  "%s refreshes the check-in while the thread is open",
  (type) => {
    const incoming = eventsByType[type];
    const client = new QueryClient();
    const checkIn = ["check-ins", "issue", "CORE-1"];
    const reminders = [...checkIn, "reminders"];
    const otherCheckIn = ["check-ins", "issue", "OTHER-2"];
    const rows = inboxThreadsQuery().queryKey;
    client.setQueryData(checkIn, { check_in: null, reminders: [] });
    client.setQueryData(reminders, { reminders: [] });
    client.setQueryData(otherCheckIn, { check_in: null, reminders: [] });
    client.setQueryData(rows, {
      as_of: new Date().toISOString(),
      limit: 200,
      offset: 0,
      total: 1,
      rows: [replyRow("comment-1")],
    });

    expect(reloadsOnLive(incoming)).toEqual([]);
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    expect(client.getQueryState(checkIn)?.isInvalidated).toBe(true);
    expect(client.getQueryState(rows)?.isInvalidated).toBe(true);
    expect(client.getQueryState(reminders)?.isInvalidated).toBe(true);
    expect(client.getQueryState(otherCheckIn)?.isInvalidated).toBe(false);
    client.clear();
  }
);

test.each(["comment.created", "comment.deleted"] as const)(
  "a %s in the thread of the issue's check-in refreshes the check-in alone, and one in another thread leaves it",
  (type) => {
    const client = new QueryClient();
    const checkIn: readonly unknown[] = issueCheckInQuery("CORE-1").queryKey;
    const reminders = threadRemindersQuery("CORE-1", "comment-1").queryKey;
    client.setQueryData(checkIn, { check_in: { thread_id: "comment-1" } });
    client.setQueryData(reminders, { reminders: [] });
    const inThread = (thread: string) =>
      eventRefreshTargets(
        event(type, { anchor: null, id: "comment-9", reply_to: thread }),
        "alice"
      );

    refreshQueries(client, inThread("comment-2"));
    expect(client.getQueryState(checkIn)?.isInvalidated).toBe(false);
    refreshQueries(client, inThread("comment-1"));
    expect(client.getQueryState(checkIn)?.isInvalidated).toBe(true);
    expect(client.getQueryState(reminders)?.isInvalidated).toBe(false);
    client.clear();
  }
);

test.each(["access_group.changed", "project.access_changed"] as const)(
  "%s discards the cached check-in, its reminders and the Check-ins list",
  (type) => {
    const client = new QueryClient();
    const reads = [
      issueCheckInQuery("OTHER-1").queryKey,
      threadRemindersQuery("OTHER-1", "comment-1").queryKey,
      checkInThreadsKey,
    ];
    for (const key of reads) client.setQueryData(key, { cached: true });

    refreshQueries(client, eventRefreshTargets(eventsByType[type], "alice"));

    expect(reads.map((key) => client.getQueryData(key))).toEqual([undefined, undefined, undefined]);
    client.clear();
  }
);

test.each(["access_group.changed", "github_repository.invalidated"] as const)(
  "a live %s requests no reload",
  (type) => {
    expect(reloadsOnLive(eventsByType[type])).toEqual([]);
  }
);

const eventsByType: Record<EventType, DispatchEvent> = {
  "access_group.changed": event(
    "access_group.changed",
    { change: "updated", name: "crew" },
    { issue_key: null, notify: false, project: "", seq: 0 }
  ),
  "architecture.sync_failed": event("architecture.sync_failed", {}, { issue_key: null }),
  "architecture.synced": event("architecture.synced", {}, { issue_key: null }),
  "artifact.approved": event("artifact.approved", { artifact_id: "artifact-3", ask_id: null }),
  "artifact.changes_requested": event("artifact.changes_requested", {
    artifact_id: "artifact-3",
    ask_id: "ask-1",
  }),
  "artifact.created": event("artifact.created", { artifact: { id: "artifact-3" } }),
  "artifact.renamed": event("artifact.renamed", {
    artifact: { id: "artifact-3", name: "Launch notes" },
    previous_name: "Lanuch notes",
  }),
  "artifact.removed": event("artifact.removed", {
    artifact: { id: "artifact-3", name: "Launch notes" },
  }),
  "artifact.restored": event("artifact.restored", {
    artifact: { id: "artifact-3", name: "Launch notes" },
  }),
  "artifact.version": event("artifact.version", { artifact_id: "artifact-3" }),
  "artifact.human_edited": event("artifact.human_edited", {
    artifact_id: "artifact-3",
    from_version: 4,
    to_version: 7,
  }),
  "ask.anchor_refreshed": event("ask.anchor_refreshed", { anchor: null, id: "ask-1" }),
  "ask.answered": event("ask.answered", { anchor: null, id: "ask-1" }),
  "ask.asked_of": event("ask.asked_of", { anchor: null, id: "ask-1", asked_of: "bob" }),
  "ask.edited": event("ask.edited", { anchor: null, id: "ask-1" }),
  "ask.follower_added": event("ask.follower_added", { ask_id: "ask-1", session_id: "s1" }),
  "ask.follower_removed": event("ask.follower_removed", { ask_id: "ask-1", session_id: "s1" }),
  "ask.rewriting": event("ask.rewriting", { id: "ask-1" }),
  "ask.rewrite_failed": event("ask.rewrite_failed", { id: "ask-1" }),
  "ask.handed_back": event("ask.handed_back", { anchor: null, id: "ask-1" }),
  "ask.opened": event("ask.opened", { anchor: null, id: "ask-1" }),
  "ask.resolved": event("ask.resolved", { anchor: null, id: "ask-1" }),
  "block.invalid": event("block.invalid", { block_id: "b-1" }),
  "block.repaired": event("block.repaired", { block_id: "b-1" }),
  "check.state_changed": event(
    "check.state_changed",
    { check: "k1", checks: ["k1", "k2"], issue: "CORE-1", state: "no" },
    { actor: { id: "dispatch-check-states", kind: "system" }, notify: false }
  ),
  "check_in.changed": event(
    "check_in.changed",
    {
      change: "created",
      check_in_id: "check-in-1",
      session_id: "s1",
      state: "active",
      thread_id: "comment-1",
    },
    { notify: false }
  ),
  "check_in.reminded": event(
    "check_in.reminded",
    {
      check_in_id: "check-in-1",
      due_at: "2026-12-30T12:00:00Z",
      inserted_at: "2026-12-30T12:00:00.000000Z",
      issue: "CORE-1",
      recorded_at: "2026-12-30T12:00:01Z",
      session_id: "s1",
      text: "What merged since the last check-in?",
      thread_id: "comment-1",
    },
    { actor: { id: "s1", kind: "session" }, issue_key: null, notify: false, project: "", seq: 0 }
  ),
  "node.changed": event(
    "node.changed",
    {
      nodes: [
        {
          act: "accepted",
          address: "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10",
          author: { id: "s1", kind: "session" },
          kind: "requirement",
          state_after: "settled",
          state_before: "proposed",
          text: "Writes keep their order.",
          text_cut: false,
          under: "dispatch://CORE-1/message/m-1",
        },
      ],
    },
    { actor: { id: "alice", kind: "user" } }
  ),
  "child.added": event("child.added", { child_key: "CORE-2" }),
  "child.removed": event("child.removed", { child_key: "CORE-2" }),
  "child.status": event("child.status", { child_key: "CORE-2", from: "todo", to: "done" }),
  "comment.accepted": event("comment.accepted", {
    comment_id: "comment-1",
    target: "session:planner",
  }),
  "comment.anchor_refreshed": event("comment.anchor_refreshed", { anchor: null, id: "comment-1" }),
  "comment.answered": event("comment.answered", { anchor: null, id: "comment-1" }),
  "comment.created": event("comment.created", { anchor: null, id: "comment-1" }),
  "comment.delivery": event("comment.delivery", { comment_id: "comment-1" }),
  "comment.deleted": event("comment.deleted", { anchor: null, id: "comment-1" }),
  "comment.edited": event("comment.edited", { anchor: null, id: "comment-1" }),
  "comment.reopened": event("comment.reopened", { anchor: null, id: "comment-1" }),
  "comment.resolved": event("comment.resolved", { anchor: null, id: "comment-1" }),
  "comment.withdrawn": event("comment.withdrawn", {
    comment_id: "comment-1",
    target: "session:planner",
    session_id: "planner",
  }),
  "decision.kept": event("decision.kept", {
    artifact_id: "artifact-3",
    block_id: "b-1",
    changed_version: 2,
  }),
  "document.retired": event("document.retired", {
    artifact_id: "artifact-3",
    name: "decisions.md",
    reason: "Converted to decision blocks.",
    ref_key: "CORE-1/decisions-md",
    role: "decisions",
    superseded_approval: null,
    versions_through: 2,
  }),
  "github_repository.invalidated": event(
    "github_repository.invalidated",
    { every_repository: false, repository_ids: ["3130"] },
    { issue_key: null, project: "", seq: 0 }
  ),
  "handoff.recorded": event("handoff.recorded", {
    handoff_id: "handoff-1",
    phase: "implement",
    version: 2,
  }),
  "issue.claim_plan_changed": event("issue.claim_plan_changed", {}, { notify: false }),
  "issue.claim_step_changed": claimStepChanged,
  "issue.claimed": event("issue.claimed", { key: "CORE-1" }),
  "issue.closed": event("issue.closed", issue({ status: "done" })),
  "issue.created": event("issue.created", issue()),
  "issue.deployed": event("issue.deployed", { number: 1, repo: "acme/widgets" }),
  "deploy.recorded": event("deploy.recorded", {
    repo: "acme/widgets",
    program: "worker",
    commit: "c".repeat(40),
    deployed_at: "2026-10-25T00:00:00Z",
    source: "route",
  }),
  "deploy.written": event(
    "deploy.written",
    {
      commit: "c".repeat(40),
      deployed_at: "2026-10-25T00:00:00Z",
      id: 7,
      program: "worker",
      recorded_at: "2026-10-25T00:00:01Z",
      recorded_by: { id: "alice", kind: "user" },
      repo: "acme/widgets",
      run_attempt: null,
      source: "route",
      url: "",
    },
    { issue_key: null, notify: false, project: "CORE", seq: 0 }
  ),
  "merge_bot.group_recorded": event(
    "merge_bot.group_recorded",
    {
      group: "0193d6a0-0000-7000-8000-000000000001",
      judgement: 12,
      members: [{ lower: 0, number: 30 }],
      mode: "print",
      pass_at: "2026-10-25T00:00:00Z",
      repo: "acme/widgets",
      waits: [{ behind: 30, number: 31 }],
    },
    { issue_key: null, notify: false, project: "CORE", seq: 0 }
  ),
  "merge_window.stack_lending_changed": event(
    "merge_window.stack_lending_changed",
    {
      lending: [{ lender: 31, lower: 30, stack: 4, trunk: "main" }],
      pass: 13,
      pass_at: "2026-10-25T00:00:00Z",
      repo: "acme/widgets",
    },
    { issue_key: null, notify: false, project: "CORE", seq: 0 }
  ),
  "issue.eligibility_changed": event("issue.eligibility_changed", {
    eligible: false,
    key: "CORE-1",
    unmet_blockers: ["CORE-2"],
  }),
  "issue.released": event("issue.released", { key: "CORE-1" }),
  "issue.role_failed": event("issue.role_failed", {
    at: "2026-12-01T10:00:00Z",
    cause: "died",
    key: "CORE-1",
    kind: "process_lost",
    launch: 3,
    role: "implementer",
  }),
  "issue.role_holders_changed": event("issue.role_holders_changed", {
    holders: [],
    key: "CORE-1",
    previous_holders: [],
  }),
  "issue.stopped": event("issue.stopped", { by: "CORE-0", by_seq: 14, cause: "backlog" }),
  "issue.updated": event("issue.updated", issue()),
  "message.accepted": event("message.accepted", { target: "session:planner" }),
  "message.answered": event("message.answered", { id: "message-2" }),
  "message.created": event("message.created", { id: "message-2" }),
  "message.deleted": event("message.deleted", { id: "message-2" }),
  "message.edited": event("message.edited", { id: "message-2" }),
  "message.delivery": event("message.delivery", { target: "session:planner" }),
  "message.withdrawn": event("message.withdrawn", {
    target: "session:planner",
    session_id: "planner",
  }),
  "milestone.recorded": event(
    "milestone.recorded",
    { issue: "CORE-1", id: "first-eval", removed: false },
    { issue_key: null, notify: false, project: "", seq: 0 }
  ),
  "controller.feed": event(
    "controller.feed",
    {
      project: "PROJ",
      write: { event_type: "issue.created", event_id: 41, actor: { kind: "user", id: "alice" } },
      changes: [{ kind: "created", issue: "PROJ-2", title: "First issue" }],
      text: "Created PROJ-2: First issue",
    },
    { issue_key: null, project: "PROJ" }
  ),
  "plan.recorded": event(
    "plan.recorded",
    { id: "plan-1", issue: "CORE-1", changed: ["issue"] },
    { issue_key: null, notify: false, project: "", seq: 0 }
  ),
  "priority.updated": event(
    "priority.updated",
    { change: "updated", id: "linkage-closure" },
    { issue_key: null, project: undefined }
  ),
  "project.access_changed": event(
    "project.access_changed",
    { change: "owner", project: "PROJ" },
    { issue_key: null, project: "PROJ" }
  ),
  "project.controller_changed": event(
    "project.controller_changed",
    { previous_session: null, session: "controller-session", written_at: "2026-01-01T00:00:00Z" },
    { issue_key: null, project: "PROJ" }
  ),
  "project.created": event("project.created", {}, { issue_key: null }),
  "project.updated": event("project.updated", {}, { issue_key: null }),
  "references.published": event(
    "references.published",
    { artifact_id: "artifact-3", version: 1, version_event_id: 7 },
    { issue_key: null, project: undefined }
  ),
  "result.recorded": event("result.recorded", {
    check_block_id: "k1",
    check_issue: "CORE-1",
    commit_sha: "1111111111111111111111111111111111111111",
    issue: "CORE-1",
    role: "implementer",
    verdict: "pass",
  }),
  "result.retracted": event("result.retracted", {
    check_block_id: "k1",
    check_issue: "CORE-1",
    commit_sha: "1111111111111111111111111111111111111111",
    issue: "CORE-1",
    reason: "The run was against the wrong commit.",
  }),
  "result.superseded": event("result.superseded", {
    result_id: "result-2",
    supersedes: "result-1",
    check_block_id: "k1",
    commit_sha: "1111111111111111111111111111111111111111",
  }),
  "issue.pull_request_attribution_changed": event("issue.pull_request_attribution_changed", {
    repo: "acme/widgets",
    number: 42,
    url: "https://github.com/acme/widgets/pull/42",
    from: "CORE-1",
    to: "CORE-2",
    source: "branch",
  }),
  "issue.pull_request_closed": event("issue.pull_request_closed", {
    repo: "acme/widgets",
    number: 42,
    url: "https://github.com/acme/widgets/pull/42",
    rule: "done",
    status: "done",
    since: "2026-10-25T00:00:00Z",
    comment_id: 123,
    comment_url: "https://github.com/acme/widgets/pull/42#issuecomment-123",
  }),
  "pull_request.finalized": event("pull_request.finalized", {
    repository: "acme/widgets",
    number: 42,
    head: "1111111111111111111111111111111111111111",
    merge: "2222222222222222222222222222222222222222",
    state: "merged",
    base: "main",
    protected: true,
  }),
  "role.undelivered": roleUndelivered(),
  "settings.architecture_source.updated": event(
    "settings.architecture_source.updated",
    {},
    { issue_key: null }
  ),
  "settings.project_default_assignee.updated": event(
    "settings.project_default_assignee.updated",
    {},
    { issue_key: null }
  ),
  "settings.repo_project.updated": event("settings.repo_project.updated", {}, { issue_key: null }),
  "settings.spec_source.updated": event("settings.spec_source.updated", {}, { issue_key: null }),
  "step.recorded": event(
    "step.recorded",
    { id: "run-1", issue: "CORE-1", changed: ["started_at"] },
    { issue_key: null, notify: false, project: "", seq: 0 }
  ),
  "subscription.remove_requested": event("subscription.remove_requested", { session_id: "s1" }),
  "subscription.removed": event("subscription.removed", { session_id: "s1" }),
  "suggestion.accepted": event("suggestion.accepted", { anchor: null, id: "comment-1" }),
  "suggestion.rejected": event("suggestion.rejected", { anchor: null, id: "comment-1" }),
  "thread.follower_added": event("thread.follower_added", {
    comment_id: "comment-1",
    session_id: "s1",
  }),
  "thread.follower_removed": event("thread.follower_removed", {
    comment_id: "comment-1",
    session_id: "s1",
  }),
  "user_agent_state.updated": event(
    "user_agent_state.updated",
    { login: "alice" },
    { issue_key: null }
  ),
  "user_state.updated": event("user_state.updated", { login: "alice" }, { issue_key: null }),
  "user_thread_state.updated": event(
    "user_thread_state.updated",
    { login: "alice", thread_id: "c1" },
    { issue_key: null }
  ),
  "workflow.report.accepted": event("workflow.report.accepted", {
    run: "run-1",
    receipt: "receipt-1",
  }),
  "workflow.task.changed": event("workflow.task.changed", { task: "review" }),
  "workflow.task.github_readiness.changed": event("workflow.task.github_readiness.changed", {
    repository: "example/widgets",
    number: 7,
    head: "2222222222222222222222222222222222222222",
  }),
  "workflow.wait.acknowledged": event("workflow.wait.acknowledged", {
    wait_id: "first-wait",
    answer_event_id: 24,
    disposition: "received",
  }),
  "workflow.wait.declared": event("workflow.wait.declared", {
    wait_id: "first-wait",
    ask_id: "ask-1",
    ask_revision: 7,
  }),
};

test.each([
  ["a closed issue", eventsByType["issue.closed"]],
  ["an accepted report", eventsByType["workflow.report.accepted"]],
  ["a changed status", event("issue.updated", issue({ changed: ["status"] }))],
  ["a changed title", event("issue.updated", issue({ changed: ["title"] }))],
  ["a changed priority", event("issue.updated", issue({ changed: ["priority"] }))],
] as const)("%s refreshes the Done list of its own project alone", (_name, incoming) => {
  const client = new QueryClient();
  const done = [...doneIssuesKey("CORE"), "page", {}, 50, 0];
  const unrelated = [...doneIssuesKey("OTHER"), "page", {}, 50, 0];
  client.setQueryData(done, { items: [], total: 0 });
  client.setQueryData(unrelated, { items: [], total: 0 });
  refreshQueries(client, eventRefreshTargets(incoming, "alice"));
  expect(client.getQueryState(done)?.isInvalidated).toBe(true);
  expect(client.getQueryState(unrelated)?.isInvalidated).toBe(false);
});

const WHOLE_REFRESH: Partial<Record<EventType, readonly ReadName[]>> = {
  "check.state_changed": ["detail", "labelledProjectList", "log", "projectList", "results"],
  "issue.claim_plan_changed": ["detail", "labelledProjectList", "log", "projectList", "steps"],
  "issue.claim_step_changed": ["detail", "labelledProjectList", "log", "projectList", "steps"],
  "issue.eligibility_changed": ["detail", "labelledProjectList", "log", "projectList"],
  "issue.stopped": ["detail", "labelledProjectList", "log", "projectList"],
  "node.changed": ["conversationTree", "detail", "labelledProjectList", "log", "projectList"],
  "result.superseded": ["detail", "labelledProjectList", "log", "projectList", "results"],
  "workflow.report.accepted": ["detail", "labelledProjectList", "log", "projectList", "steps"],
  "workflow.task.changed": ["detail", "labelledProjectList", "log", "projectList", "steps"],
  "workflow.task.github_readiness.changed": ["detail", "labelledProjectList", "log", "projectList"],
  "workflow.wait.acknowledged": ["detail", "labelledProjectList", "log", "projectList"],
  "workflow.wait.declared": ["detail", "labelledProjectList", "log", "projectList"],
};

test("node.changed refreshes the issue's conversation tree and the issue read that says whether the tree holds a node", () => {
  const refreshed = refreshedReads(eventsByType["node.changed"]);
  expect(refreshed).toContain("conversationTree");
  expect(refreshed).toContain("detail");
});

test.each([
  "node.changed",
  "ask.opened",
  "ask.answered",
  "ask.resolved",
  "comment.created",
  "comment.edited",
  "comment.deleted",
  "message.created",
  "message.edited",
] as const)("%s refreshes the issue's conversation tree", (type) => {
  expect(refreshedReads(eventsByType[type])).toContain("conversationTree");
});

test.each([
  "issue.updated",
  "check.state_changed",
  "ask.follower_added",
  "artifact.version",
] as const)("%s leaves the issue's conversation tree alone", (type) => {
  expect(refreshedReads(eventsByType[type])).not.toContain("conversationTree");
});

test.each(Object.entries(eventsByType).filter(([, incoming]) => incoming.issue_key !== null))(
  "%s refreshes its issue's detail, its log and its project list, no other issue's detail, and no read its whole refresh leaves out",
  (type, incoming) => {
    const refreshed = refreshedReads(incoming);
    expect(refreshed).toContain("detail");
    expect(refreshed).toContain("log");
    expect(refreshed).toContain("projectList");
    expect(refreshed).not.toContain("otherProjectList");
    const whole = WHOLE_REFRESH[type as EventType];
    if (whole !== undefined) {
      expect([...refreshed].sort()).toEqual([...whole].sort());
    }
  }
);

test("a project update that moves only its rank order refreshes the projects read and no issue read", () => {
  const rankOrder = event(
    "project.updated",
    {
      changed: ["rank_order"],
      created_at: "2026-10-26T00:00:00Z",
      key: "CORE",
      name: "Core",
      proven_sessions: false,
      rank_order: { keys: ["CORE-1"], revision: 2 },
      rank_revision: 2,
    },
    { issue_key: null }
  );
  expect(refreshedReads(rankOrder)).toEqual(["projects"]);
});

test.each(["subscription.remove_requested", "subscription.removed"] as const)(
  "%s reads the subscribers of its own issue or document again, which a question's card reads too",
  (type) => {
    const refreshed = (owner: Partial<DispatchEvent>) => {
      const client = new QueryClient();
      const lists = ["CORE-1", "CORE-2", "artifact-1", "artifact-2"];
      for (const list of lists) client.setQueryData(["subscribers", list], { rows: [] });
      refreshQueries(
        client,
        eventRefreshTargets(event(type, { session_id: "s1" }, owner), "alice")
      );
      return lists.filter((list) => client.getQueryState(["subscribers", list])?.isInvalidated);
    };
    expect(refreshed({})).toEqual(["CORE-1"]);
    expect(refreshed(documentOwner)).toEqual(["artifact-1"]);
  }
);

test("a feed event prepends a newer event to the loaded log page", () => {
  const client = new QueryClient();
  client.setQueryData(["events", "CORE-1"], {
    pageParams: [null],
    pages: [[event("message.created", {}, { id: 7, seq: 7 })]],
  });
  prependEventToLog(client, event("message.created", {}, { id: 8, seq: 8 }));
  expect(client.getQueryData<{ pages: DispatchEvent[][] }>(["events", "CORE-1"])?.pages[0]).toEqual(
    [
      event("message.created", {}, { id: 8, seq: 8 }),
      event("message.created", {}, { id: 7, seq: 7 }),
    ]
  );
});

test("a log page that predates streamed events keeps them in front of it", () => {
  const seq = (n: number) => event("message.created", { body: `m${n}` }, { id: n, seq: n });
  expect(
    mergeEventPages(
      { pageParams: [null], pages: [[seq(9), seq(8), seq(7)]] },
      { pageParams: [null], pages: [[seq(7), seq(6)]] }
    )
  ).toEqual({ pageParams: [null], pages: [[seq(9), seq(8), seq(7), seq(6)]] });
  const edited = event("message.created", { body: "m9 edited" }, { id: 9, seq: 9 });
  expect(
    mergeEventPages(
      { pageParams: [null], pages: [[seq(9), seq(8)]] },
      { pageParams: [null], pages: [[edited, seq(8), seq(7)]] }
    )
  ).toEqual({ pageParams: [null], pages: [[edited, seq(8), seq(7)]] });
  expect(mergeEventPages(undefined, { pageParams: [null], pages: [[seq(7)]] })).toEqual({
    pageParams: [null],
    pages: [[seq(7)]],
  });
});

function cacheThread(client: QueryClient, id: string, issueKey: string | null): void {
  client.setQueryData(["ask-thread", id], { ask: { id, issue_key: issueKey } });
}

function refreshedThreads(incoming: DispatchEvent): string[] {
  const client = new QueryClient();
  cacheThread(client, "ask-1", "CORE-1");
  cacheThread(client, "ask-2", "CORE-2");
  cacheThread(client, "ask-doc", null);
  refreshQueries(client, eventRefreshTargets(incoming, "alice"));
  return ["ask-1", "ask-2", "ask-doc"].filter(
    (id) => client.getQueryState(["ask-thread", id])?.isInvalidated
  );
}

test("a claim, a release or a write that moves the route refreshes the ask threads on its issue and no other", () => {
  const onIssue = [
    event("issue.claimed", { key: "CORE-1", claim: null }),
    event("issue.released", { key: "CORE-1", claim: null }),
    event("issue.updated", issue({ changed: ["route"], route: "role:reviewer" })),
    event(
      "issue.closed",
      issue({
        changed: ["status", "closed_at", "route"],
        closed_at: "2026-10-26T00:00:00Z",
        route: "role:reviewer",
        status: "done",
      })
    ),
    event("issue.updated", issue()),
  ];
  for (const incoming of onIssue) {
    expect(askThreadsIssue(incoming)).toBe("CORE-1");
    expect(refreshedThreads(incoming)).toEqual(["ask-1"]);
  }
});

test("a write that moves neither the claimant nor the route refreshes no ask thread", () => {
  const elsewhere = [
    event("issue.updated", issue({ changed: ["title"], title: "Renamed" })),
    event(
      "issue.closed",
      issue({ changed: ["status", "closed_at"], closed_at: "2026-10-26T00:00:00Z", status: "done" })
    ),
    event("issue.deployed", { number: 501, repo: "acme/widgets" }),
  ];
  for (const incoming of elsewhere) {
    expect(askThreadsIssue(incoming)).toBeNull();
    expect(refreshedThreads(incoming)).toEqual([]);
  }
});

test("a thread on its first load is judged on the response that lands: refreshed on the claimed issue, left alone elsewhere", async () => {
  const client = new QueryClient();
  const onIssue = Promise.withResolvers<AskRead>();
  const elsewhere = Promise.withResolvers<AskRead>();
  const loads = [
    client.prefetchQuery({ queryFn: () => onIssue.promise, queryKey: ["ask-thread", "ask-3"] }),
    client.prefetchQuery({ queryFn: () => elsewhere.promise, queryKey: ["ask-thread", "ask-4"] }),
  ];
  refreshQueries(client, eventRefreshTargets(event("issue.claimed", { key: "CORE-1" }), "alice"));
  onIssue.resolve({ ask: { id: "ask-3", issue_key: "CORE-1" } } as unknown as AskRead);
  elsewhere.resolve({ ask: { id: "ask-4", issue_key: "CORE-2" } } as unknown as AskRead);
  await Promise.all(loads);
  expect(client.getQueryState(["ask-thread", "ask-3"])?.isInvalidated).toBe(true);
  expect(client.getQueryState(["ask-thread", "ask-4"])?.isInvalidated).toBe(false);
});

function threadOf(row: InboxRow, claimant: string | null = row.thread.claimant): AskRead {
  return { ask: row, ...row.thread, claimant };
}

test("a claim that moves while the Inbox is in flight sends that issue's later cards to the ask endpoint, until a newer Inbox lands", async () => {
  const onIssue = issueAsk({ id: "ask-1" });
  const sibling = issueAsk({ id: "ask-3" });
  const elsewhere = issueAsk({
    id: "ask-2",
    issue: { assignee: "alice", key: "CORE-2", title: "Other" },
    issue_key: "CORE-2",
  });
  const rows = [onIssue, sibling, elsewhere];
  const inFlight = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockImplementationOnce(() => inFlight.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const inboxKey = inboxQuery().queryKey;
  const reads: string[] = [];
  const getAskThread = async (id: string): Promise<AskRead> => {
    reads.push(id);
    const row = rows.find((candidate) => candidate.id === id) as InboxRow;
    return threadOf(row, row.issue_key === "CORE-1" ? "session-now" : null);
  };
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const mountCard = (row: InboxRow) =>
    renderHook(
      () =>
        useAskAnswerForm({
          ask: row,
          getAskThread,
          initialThread: threadOf(row),
          initialThreadUpdatedAt: Date.now(),
        }),
      { wrapper }
    );
  const cards: { unmount: () => void }[] = [];
  try {
    void client.prefetchQuery(inboxQuery());
    await waitFor(() => expect(client.getQueryState(inboxKey)?.fetchStatus).toBe("fetching"));
    const claimed = event("issue.claimed", {
      claim: { actor: { id: "session-now", kind: "session" }, at: "2026-09-24T06:00:00Z" },
      reason: "claimed",
    });
    markAskThreadsSeededByAnInFlightInbox(
      client,
      eventRefreshTargets(claimed, "alice"),
      askThreadsIssue(claimed)
    );
    inFlight.resolve(rows);
    await waitFor(() => expect(client.getQueryState(inboxKey)?.fetchStatus).toBe("idle"));
    expect(hasPendingAskThreadInvalidation(client, onIssue)).toBe(true);
    expect(hasPendingAskThreadInvalidation(client, elsewhere)).toBe(false);

    const first = mountCard(onIssue);
    cards.push(first);
    await waitFor(() =>
      expect(first.result.current.threadQuery.data?.claimant).toBe("session-now")
    );
    const other = mountCard(elsewhere);
    cards.push(other);
    expect(other.result.current.threadQuery.data?.claimant).toBeNull();
    const second = mountCard(sibling);
    cards.push(second);
    await waitFor(() =>
      expect(second.result.current.threadQuery.data?.claimant).toBe("session-now")
    );
    expect([...reads].sort()).toEqual(["ask-1", "ask-3"]);

    getInbox.mockResolvedValueOnce(rows);
    await client.refetchQueries({ queryKey: inboxKey });
    expect(hasPendingAskThreadInvalidation(client, onIssue)).toBe(false);
    expect(hasPendingAskThreadInvalidation(client, sibling)).toBe(false);
  } finally {
    for (const card of cards) card.unmount();
    getInbox.mockRestore();
  }
});

test("a batch of events keeps every issue that they name for one list", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const asked: (readonly string[] | undefined)[] = [];
  const listIssuePage = spyOn(api, "listIssuePage").mockImplementation(async ({ key }) => {
    asked.push(key);
    return { items: [], next: null, total: 0 };
  });
  const hook = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  const list = advancesIssuesQuery({ advances: "linkage-closure" });
  const stop = new QueryObserver(client, list).subscribe(() => undefined);
  try {
    await waitFor(() => expect(client.getQueryData<IssueSummary[]>(list.queryKey)).toEqual([]));
    for (const key of ["CORE-1", "CORE-2"]) {
      const moved = event("issue.updated", issue({ ancestors: [], changed: ["rank"] }), {
        issue_key: key,
      });
      receive?.(String(moved.id), moved);
    }
    await waitFor(() => expect(asked).toEqual([["CORE-1", "CORE-2"]]), { timeout: 5_000 });
    expect(listIssues).toHaveBeenCalledTimes(1);
  } finally {
    stop();
    hook.unmount();
    listIssuePage.mockRestore();
    listIssues.mockRestore();
    subscription.mockRestore();
    client.clear();
  }
});
