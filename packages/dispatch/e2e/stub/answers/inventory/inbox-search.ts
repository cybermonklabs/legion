/** Inventory entries for `e2e/inbox-search.stub.e2e.ts`: the Inbox the search box narrows
 *  (`states/inbox-search.ts`), the credential request above it, the projects and people its
 *  filters offer, the subscribers each question's card reads as the column opens it, the asks part
 *  of the Inbox number, the states of the agents a page names and each author's counts of its
 *  questions; and the three questions and the Inbox number of the stepped row's own state.
 *
 *  The shell's reads that name no id and answer as these states leave them (whoami, the pinned
 *  issues, the priorities, the agents and their state, the reply counts, and for the stepped
 *  state the credential requests) are the smoke family's, and the credential section's
 *  capabilities inbox-threads' (`rows/inbox-search.ts`). */
import { SILENT_SESSION } from "../../../inbox-search-texts";
import { agentStates } from "../builders/agents";
import { asksWaitingCount, sessionAskCounts } from "../builders/asks";
import { credentialRequests } from "../builders/credentials";
import { artifactSubscribers } from "../builders/documents";
import { inbox } from "../builders/inbox";
import { issueSubscribers } from "../builders/issues";
import { projects } from "../builders/projects";
import { users } from "../builders/users";
import { defineGetEntry } from "../get-entry";
import { inboxSearchState, inboxSearchSteppedState } from "../states/inbox-search";
import { type StubTreeName, textWithTree } from "../trees";
import type { AnswerComparison, IdMap, InventoryEntry } from "../types";
import {
  alice,
  askRowCompare,
  askRowMinted,
  openQuestion,
  type SessionAuthor,
  sessionAuthor,
} from "./inbox-shapes";

const PLANNER = sessionAuthor("e2e-nightly-planner", "Nightly planner");
const AUDITOR = sessionAuthor("e2e-morning-auditor", "Morning auditor");
const RUNNER: SessionAuthor = {
  kind: "session",
  id: "e2e-sweep-runner",
  origin: { session_title: "Sweep runner" },
  owner: "bob",
};

/** A question on an issue of `LEDGER` or `MIRROR`. */
function searchQuestion(
  ids: IdMap,
  o: {
    readonly ask: string;
    readonly issue: string;
    readonly title: string;
    readonly question: StubTreeName;
    readonly author: SessionAuthor;
    readonly created: string;
    readonly openedEvent: number;
    readonly priority: number;
    readonly assignee?: string;
  }
) {
  return openQuestion({
    id: ids[o.ask] ?? "",
    issueKey: ids[o.issue] ?? "",
    title: o.title,
    question: o.question,
    author: o.author,
    created: o.created,
    openedEvent: o.openedEvent,
    priority: o.priority,
    assignee: o.assignee ?? "alice",
    person: o.assignee ?? "alice",
  });
}

/** What the search reads of row `at`: which ask it is, its question, its author's title, id and
 *  owner, its priority, and its issue's title and holder. */
function searchRowCompare(at: number, onIssue = true): AnswerComparison[] {
  return [
    ...askRowCompare(at),
    { kind: "value", pointer: `/${at}/author` },
    { kind: "value", pointer: `/${at}/priority` },
    ...(onIssue
      ? ([
          { kind: "value", pointer: `/${at}/issue/title` },
          { kind: "value", pointer: `/${at}/issue/assignee` },
        ] as const)
      : []),
  ];
}

/** The eight questions as the server orders them: by priority, the person's turn before the
 *  session's, then the newest first; the document's question, which no priority reaches, last. */
export const inboxSearchInbox = defineGetEntry(inboxSearchState, {
  id: "inbox-search-inbox",
  answer: (ids) => {
    const replay = searchQuestion(ids, {
      ask: "replayAsk",
      issue: "replayIssue",
      title: "Replay window",
      question: "inbox-search-replay-question",
      author: PLANNER,
      created: "2026-12-04T17:56:49.601159Z",
      openedEvent: 13,
      priority: 2,
      assignee: "bob",
    });
    const { issue: _issue, ...runbook } = openQuestion({
      id: ids.runbookAsk,
      issueKey: "",
      title: "",
      question: "inbox-search-runbook-question",
      author: PLANNER,
      created: "2026-12-04T17:56:49.662132Z",
      openedEvent: 20,
      person: "dave",
    });
    return inbox([
      searchQuestion(ids, {
        ask: "clockAsk",
        issue: "clockIssue",
        title: "Clock drift",
        question: "inbox-search-clock-question",
        author: PLANNER,
        created: "2026-12-04T17:56:49.539168Z",
        openedEvent: 5,
        priority: 0,
      }),
      searchQuestion(ids, {
        ask: "budgetAsk",
        issue: "retryIssue",
        title: "Retry budget",
        question: "inbox-search-budget-question",
        author: PLANNER,
        created: "2026-12-04T17:56:49.579032Z",
        openedEvent: 10,
        priority: 1,
      }),
      searchQuestion(ids, {
        ask: "wakeAsk",
        issue: "retryIssue",
        title: "Retry budget",
        question: "inbox-search-wake-question",
        author: AUDITOR,
        created: "2026-12-04T17:56:49.569538Z",
        openedEvent: 9,
        priority: 1,
      }),
      searchQuestion(ids, {
        ask: "retryAsk",
        issue: "retryIssue",
        title: "Retry budget",
        question: "inbox-search-retry-question",
        author: AUDITOR,
        created: "2026-12-04T17:56:49.560827Z",
        openedEvent: 8,
        priority: 1,
      }),
      searchQuestion(ids, {
        ask: "windowAsk",
        issue: "replayIssue",
        title: "Replay window",
        question: "inbox-search-window-question",
        author: PLANNER,
        created: "2026-12-04T17:56:49.60918Z",
        openedEvent: 14,
        priority: 2,
        assignee: "bob",
      }),
      {
        ...replay,
        waiting_on: "agent" as const,
        last_reply: { author: alice, created_at: "2026-12-04T17:56:49.617051Z" },
        thread: {
          ...replay.thread,
          replies: [
            {
              id: ids.replayReply,
              issue_key: ids.replayIssue,
              artifact_id: null,
              author: alice,
              ...textWithTree("body", "inbox-search-replay-reply"),
              anchor: null,
              reply_to: null,
              answers: null,
              ask_id: ids.replayAsk,
              turn: "agent" as const,
              resolved: false,
              resolved_by: null,
              resolved_at: null,
              edited_at: null,
              deleted_at: null,
              deleted_by: null,
              suggestion: null,
              created_at: "2026-12-04T17:56:49.617051Z",
              mentions: [],
              deliveries: [],
              reply_block: null,
            },
          ],
        },
      },
      searchQuestion(ids, {
        ask: "leaseAsk",
        issue: "leaseIssue",
        title: "Lease handover",
        question: "inbox-search-lease-question",
        author: RUNNER,
        created: "2026-12-04T17:56:49.645457Z",
        openedEvent: 18,
        priority: 3,
        assignee: "dave",
      }),
      {
        ...runbook,
        issue_key: null,
        artifact_id: ids.documentId,
        document: { project: "MIRROR", slug: "mirror-runbook", name: "Mirror runbook" },
      },
    ]);
  },
  compare: [
    { kind: "length", pointer: "" },
    ...[0, 1, 2, 3, 4, 5, 6].flatMap((at) => searchRowCompare(at)),
    ...searchRowCompare(7, false),
    { kind: "value", pointer: "/7/artifact_id" },
    { kind: "value", pointer: "/7/document" },
    { kind: "value", pointer: "/7/waiting_on_person" },
    { kind: "value", pointer: "/5/thread/replies/0/body_tree" },
  ],
  minted: [
    ...[0, 1, 2, 3, 4, 5, 6, 7].flatMap((at) => askRowMinted(at)),
    "/5/last_reply/created_at",
    "/5/thread/replies/0/created_at",
  ],
  path: "/api/v1/inbox",
});

/** The one credential request waiting on the reader, which the region above the bands lists. */
export const inboxSearchCredentialRequests = defineGetEntry(inboxSearchState, {
  id: "inbox-search-credential-requests",
  answer: () =>
    credentialRequests({
      pending: [
        {
          approve_url: "https://secrets.internal.example/approve/search",
          dispatch_scopes: null,
          identifiers: ["LEDGER_API_KEY"],
          kind: "agent_secret",
          reason: "",
          record_id: "record-search-alice",
          requested_at: "2026-12-04T17:56:49.667Z",
          session: { enrollment: null, request: null },
        },
      ],
    }),
  compare: [
    { kind: "length", pointer: "/pending" },
    { kind: "value", pointer: "/pending/0/record_id" },
    { kind: "value", pointer: "/pending/0/identifiers" },
  ],
  minted: ["/pending/0/requested_at"],
  path: "/api/v1/credential-requests",
  query: { approver: "me" },
});

/** The two projects, four questions each. */
export const inboxSearchProjects = defineGetEntry(inboxSearchState, {
  id: "inbox-search-projects",
  answer: () =>
    projects([
      {
        key: "LEDGER",
        name: "Ledger service",
        open_asks: 4,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:56:49.518688Z",
      },
      {
        key: "MIRROR",
        name: "Mirror service",
        open_asks: 4,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:56:49.522152Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/open_asks" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/open_asks" },
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: "/api/v1/projects",
});

/** The people the assignee filter's search offers: the reader, bob, and dave, whom MIRROR names. */
export const inboxSearchUsers = defineGetEntry(inboxSearchState, {
  id: "inbox-search-users",
  answer: () => users({ users: [{ login: "alice" }, { login: "bob" }, { login: "dave" }] }),
  compare: [{ kind: "value", pointer: "/users" }],
  path: "/api/v1/users",
});

/** No one subscribed to the issue `key` names, which its questions' cards read. */
function subscribersOf(
  id: string,
  key: "clockIssue" | "retryIssue" | "replayIssue" | "leaseIssue"
) {
  return defineGetEntry(inboxSearchState, {
    id,
    answer: () => issueSubscribers(),
    compare: [{ kind: "length", pointer: "" }],
    path: (ids) => `/api/v1/issues/${ids[key]}/subscribers`,
  });
}

export const inboxSearchLedger1Subscribers = subscribersOf(
  "inbox-search-ledger-1-subscribers",
  "clockIssue"
);
export const inboxSearchLedger2Subscribers = subscribersOf(
  "inbox-search-ledger-2-subscribers",
  "retryIssue"
);
export const inboxSearchMirror1Subscribers = subscribersOf(
  "inbox-search-mirror-1-subscribers",
  "replayIssue"
);
export const inboxSearchMirror2Subscribers = subscribersOf(
  "inbox-search-mirror-2-subscribers",
  "leaseIssue"
);

/** No one subscribed to the project document, whose question's card reads it. */
export const inboxSearchDocumentSubscribers = defineGetEntry(inboxSearchState, {
  id: "inbox-search-document-subscribers",
  answer: () => artifactSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.documentId}/subscribers`,
});

/** The asks part of the sidebar's Inbox number: four of the questions wait on the reader. */
export const inboxSearchAsksWaitingCount = defineGetEntry(inboxSearchState, {
  id: "inbox-search-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 4 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The states of `sessions`, the agents the page names: the deployment lists none of them, so the
 *  answer holds no item. */
function noListedSessions(id: string, sessions: readonly [string, ...string[]]) {
  return defineGetEntry(inboxSearchState, {
    id,
    answer: () => agentStates(),
    compare: [
      { kind: "length", pointer: "/items" },
      { kind: "value", pointer: "/total" },
    ],
    path: "/api/v1/agents/states",
    query: { id: sessions },
  });
}

/** The planner alone. */
export const inboxSearchAgentStates = noListedSessions("inbox-search-agent-states", [PLANNER.id]);
/** The auditor and the planner. */
export const inboxSearchAgentStates2 = noListedSessions("inbox-search-agent-states-2", [
  AUDITOR.id,
  PLANNER.id,
]);
/** All three authors. */
export const inboxSearchAgentStates3 = noListedSessions("inbox-search-agent-states-3", [
  AUDITOR.id,
  PLANNER.id,
  RUNNER.id,
]);
/** The auditor alone. */
export const inboxSearchAgentStates4 = noListedSessions("inbox-search-agent-states-4", [
  AUDITOR.id,
]);
/** The planner and the runner. */
export const inboxSearchAgentStates5 = noListedSessions("inbox-search-agent-states-5", [
  PLANNER.id,
  RUNNER.id,
]);
/** The session no ask names, which the spec's `?agent=` gives the agent filter. */
export const inboxSearchAgentStates6 = noListedSessions("inbox-search-agent-states-6", [
  SILENT_SESSION,
]);

/** Each author's questions as the drawer over the Agents page counts them, by session id. */
export const inboxSearchSessionAskCounts = defineGetEntry(inboxSearchState, {
  id: "inbox-search-session-ask-counts",
  answer: (ids) =>
    sessionAskCounts({
      sessions: [
        {
          session_id: AUDITOR.id,
          waiting_on_you: 2,
          waiting_on_agent: 0,
          issue_keys: [ids.retryIssue],
        },
        {
          session_id: PLANNER.id,
          waiting_on_you: 2,
          waiting_on_agent: 1,
          issue_keys: [ids.clockIssue, ids.retryIssue, ids.replayIssue],
        },
        {
          session_id: RUNNER.id,
          waiting_on_you: 0,
          waiting_on_agent: 0,
          issue_keys: [ids.leaseIssue],
        },
      ],
    }),
  compare: [
    { kind: "length", pointer: "/sessions" },
    ...[0, 1, 2].flatMap((at) =>
      (["session_id", "waiting_on_you", "waiting_on_agent", "issue_keys"] as const).map(
        (field) => ({ kind: "value", pointer: `/sessions/${at}/${field}` }) as const
      )
    ),
  ],
  path: "/api/v1/me/asks/by-session",
});

/** The stepped row's three questions, newest first: the one the column keeps heads the list. */
export const inboxSearchSteppedInbox = defineGetEntry(inboxSearchSteppedState, {
  id: "inbox-search-stepped-inbox",
  answer: (ids) =>
    inbox(
      (
        [
          [
            "topAsk",
            "topIssue",
            "Ledger clock drift",
            "inbox-search-clock-question",
            "2026-12-04T17:57:01.249594Z",
            7,
          ],
          [
            "leaseAsk",
            "leaseIssue",
            "Cold lease handover",
            "inbox-search-stepped-lease-question",
            "2026-12-04T17:57:01.229981Z",
            5,
          ],
          [
            "replayAsk",
            "replayIssue",
            "Cold replay",
            "inbox-search-replay-question",
            "2026-12-04T17:57:01.209094Z",
            3,
          ],
        ] as const
      ).map(([ask, issue, title, question, created, openedEvent]) =>
        openQuestion({
          id: ids[ask] ?? "",
          issueKey: ids[issue] ?? "",
          title,
          question,
          author: PLANNER,
          created,
          openedEvent,
        })
      )
    ),
  compare: [
    { kind: "length", pointer: "" },
    ...[0, 1, 2].flatMap((at) => [
      ...askRowCompare(at),
      { kind: "value", pointer: `/${at}/issue/title` } as const,
    ]),
  ],
  minted: [0, 1, 2].flatMap((at) => askRowMinted(at)),
  path: "/api/v1/inbox",
});

export const inboxSearchSteppedProjects = defineGetEntry(inboxSearchSteppedState, {
  id: "inbox-search-stepped-projects",
  answer: () =>
    projects([
      {
        key: "STEP",
        name: "Step service",
        open_asks: 3,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:57:01.195865Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/open_asks" },
  ],
  minted: ["/0/created_at"],
  path: "/api/v1/projects",
});

/** No one subscribed to `STEP-3`, whose question's card the column opens on. */
export const inboxSearchSteppedTopSubscribers = defineGetEntry(inboxSearchSteppedState, {
  id: "inbox-search-stepped-top-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.topIssue}/subscribers`,
});

/** The asks part of the sidebar's Inbox number: the stepped row's three questions wait on the
 *  reader. */
export const inboxSearchSteppedAsksWaitingCount = defineGetEntry(inboxSearchSteppedState, {
  id: "inbox-search-stepped-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 3 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

export const inboxSearchInventory: readonly InventoryEntry[] = [
  inboxSearchInbox,
  inboxSearchCredentialRequests,
  inboxSearchProjects,
  inboxSearchUsers,
  inboxSearchLedger1Subscribers,
  inboxSearchLedger2Subscribers,
  inboxSearchMirror1Subscribers,
  inboxSearchMirror2Subscribers,
  inboxSearchDocumentSubscribers,
  inboxSearchAsksWaitingCount,
  inboxSearchAgentStates,
  inboxSearchAgentStates2,
  inboxSearchAgentStates3,
  inboxSearchAgentStates4,
  inboxSearchAgentStates5,
  inboxSearchAgentStates6,
  inboxSearchSessionAskCounts,
  inboxSearchSteppedInbox,
  inboxSearchSteppedProjects,
  inboxSearchSteppedTopSubscribers,
  inboxSearchSteppedAsksWaitingCount,
];
