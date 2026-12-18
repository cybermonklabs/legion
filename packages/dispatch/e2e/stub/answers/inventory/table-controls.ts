/** Inventory entries for `e2e/table-controls.stub.e2e.ts`: every page on the bar's slots over the
 *  `table-controls` state - the Inbox and its drawer, the project's List and Board, the search bar,
 *  `CORE-1`'s Artifacts tab, the priorities page and the priority's own page - and the phone Inbox
 *  over each `seedPhoneBar` state.
 *
 *  The rows measure what each page draws, so an entry compares what the page needs to draw it:
 *  the length of each list a page fills, each row's key, title, status and labels, the ask each
 *  question row is, and every tree beside a text. The search bar's hits come in the server's
 *  order: score first, then the newer issue, then the hit's id (`api/search.go`), so `CORE-1`'s
 *  three documents and its ask, which tie on the first two, come in the order of their ids, which
 *  the builder sorts by the state's id map as the server does. The empty lists, the shell's reads
 *  and `CORE-1` to `CORE-3`'s empty subscribers are the smoke, theme, inbox-grouping and
 *  keyboard-inbox families' entries, which name no id of a state. */
import { everyBuildReadsSearch } from "@legion/contracts";

import { sessionIds } from "../../../session-ids";
import {
  PHONE_BAR,
  SURFACE_ARTIFACTS,
  SURFACE_PRIORITY,
  SURFACE_TITLES,
  surfaceLabels,
} from "../../../table-controls-texts";
import { agentStates } from "../builders/agents";
import { artifact, artifactText } from "../builders/artifacts";
import { asksWaitingCount, askThread, issueAsks, projectAsksWaitingCount } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { issueArtifacts, issueReferences } from "../builders/documents";
import { inbox, meReplies } from "../builders/inbox";
import {
  issueDetail,
  issueReferenceSummary,
  issueSubscribers,
  issueSummary,
  issuesList,
} from "../builders/issues";
import { priorities, priorityHistory, projects } from "../builders/projects";
import { searchResults, searchUnnarrowed } from "../builders/search";
import { defineGetEntry, deriveIssueSummaryPage, READS_ASKS } from "../get-entry";
import { deriveReferenceReads } from "../reference-reads";
import {
  PHONE_LIST_COUNT,
  PHONE_OPTIONS_COUNT,
  SURFACE_PRIORITY_ID,
  tableControlsPhoneListState,
  tableControlsPhoneOptionsState,
  tableControlsState,
} from "../states/table-controls";
import { displayTree, emptyTextField, type StubTreeName, textWithTree } from "../trees";
import type { AnswerComparison, IdMap, InventoryEntry } from "../types";
import {
  alice,
  askRowCompare,
  askRowMinted,
  openQuestion,
  replyThreadRow,
  sessionAuthor,
  threadRowCompare,
  threadRowMinted,
} from "./inbox-shapes";
import { trees } from "./layout-stress";

const SESSION = sessionAuthor("e2e-table-controls");
/** The session that answers each seeded thread (`inbox-threads.ts#THREAD_SESSION`). */
const THREAD_SESSION = sessionAuthor(sessionIds.planner);

/** The times the seed's writes took, fixed here; the server mints each. */
const AT = {
  core: "2026-12-04T18:09:44.943438Z",
  books: "2026-12-04T18:09:45.125624Z",
  threadRoot: "2026-12-04T18:09:44.960835Z",
  threadReply: "2026-12-04T18:09:44.967336Z",
  spec: "2026-12-04T18:09:44.94677Z",
  priority: "2026-12-04T18:09:45.127519Z",
  parkedMoved: "2026-12-04T18:09:45.173871Z",
} as const;

/** Each issue of CORE by its place: when it was made and last changed, its rank, its ask's
 *  time and event, and its count of events. */
const CORE = [
  {
    created: "2026-12-04T18:09:44.946274Z",
    updated: "2026-12-04T18:09:45.119396Z",
    asked: "2026-12-04T18:09:44.972685Z",
    event: 6,
    rank: "U",
    lastSeq: 8,
  },
  {
    created: "2026-12-04T18:09:44.983345Z",
    updated: "2026-12-04T18:09:45.005902Z",
    asked: "2026-12-04T18:09:45.005902Z",
    event: 9,
    rank: "V",
    lastSeq: 3,
  },
  {
    created: "2026-12-04T18:09:45.018439Z",
    updated: "2026-12-04T18:09:45.03092Z",
    asked: "2026-12-04T18:09:45.03092Z",
    event: 12,
    rank: "W",
    lastSeq: 3,
  },
  {
    created: "2026-12-04T18:09:45.040934Z",
    updated: "2026-12-04T18:09:45.051617Z",
    asked: "2026-12-04T18:09:45.051617Z",
    event: 15,
    rank: "X",
    lastSeq: 3,
  },
  {
    created: "2026-12-04T18:09:45.062992Z",
    updated: "2026-12-04T18:09:45.073914Z",
    asked: "2026-12-04T18:09:45.073914Z",
    event: 18,
    rank: "Y",
    lastSeq: 3,
  },
  {
    created: "2026-12-04T18:09:45.085226Z",
    updated: "2026-12-04T18:09:45.096963Z",
    asked: "2026-12-04T18:09:45.096963Z",
    event: 21,
    rank: "Z",
    lastSeq: 3,
  },
] as const;

/** The three artifacts of `CORE-1`, by name, with the id each has in the state's id map, its
 *  times and its size. */
const ARTIFACTS = [
  {
    id: "plan",
    made: "2026-12-04T18:09:45.107484Z",
    version: "2026-12-04T18:09:45.106862Z",
    size: 45,
  },
  {
    id: "notes",
    made: "2026-12-04T18:09:45.113871Z",
    version: "2026-12-04T18:09:45.113109Z",
    size: 46,
  },
  {
    id: "budget",
    made: "2026-12-04T18:09:45.120128Z",
    version: "2026-12-04T18:09:45.119396Z",
    size: 47,
  },
] as const;

const key = (place: number) => `CORE-${place + 1}`;
const title = (place: number) => SURFACE_TITLES[place] ?? "";
const question = (place: number) => `table-controls-question-${place + 1}` as StubTreeName;

// --- the Inbox ---

/** The six asks, the newest first. */
function surfaceInbox(ids: IdMap) {
  return inbox(
    [5, 4, 3, 2, 1, 0].map((place) =>
      openQuestion({
        id: ids[`core${place + 1}Ask`] ?? "",
        issueKey: key(place),
        title: title(place),
        question: question(place),
        author: SESSION,
        created: CORE[place]?.asked ?? "",
        openedEvent: CORE[place]?.event ?? 0,
      })
    )
  );
}

const INBOX_COMPARE: [AnswerComparison, ...AnswerComparison[]] = [
  { kind: "length", pointer: "" },
  ...[0, 1, 2, 3, 4, 5].flatMap((at) => askRowCompare(at)),
];
const INBOX_MINTED = [0, 1, 2, 3, 4, 5].flatMap((at) => askRowMinted(at));

export const tableControlsInbox = defineGetEntry(tableControlsState, {
  id: "table-controls-inbox",
  answer: surfaceInbox,
  compare: INBOX_COMPARE,
  minted: INBOX_MINTED,
  path: "/api/v1/inbox",
});

/** The Inbox narrowed to CORE, which holds every ask. */
export const tableControlsProjectInbox = defineGetEntry(tableControlsState, {
  id: "table-controls-project-inbox",
  answer: surfaceInbox,
  compare: INBOX_COMPARE,
  minted: INBOX_MINTED,
  path: "/api/v1/inbox",
  query: { project: "CORE" },
});

/** The thread on `CORE-1`, the reader's own with the session's unread reply. */
function surfaceThread(ids: IdMap) {
  return replyThreadRow({
    threadId: ids.threadRoot ?? "",
    kind: "comment",
    issueKey: "CORE-1",
    issueTitle: title(0),
    subject: "table-controls-thread-root",
    replyId: ids.threadReply ?? "",
    replyAuthor: THREAD_SESSION,
    firstLine: "It moved to the weekend.",
    replyAt: AT.threadReply,
    rootAuthor: alice,
    readThrough: AT.threadRoot,
  });
}

const THREAD_COMPARE: [AnswerComparison, ...AnswerComparison[]] = [
  { kind: "value", pointer: "/total" },
  ...threadRowCompare(0),
];

/** The sidebar's count of unread replies. */
export const tableControlsRepliesCount = defineGetEntry(tableControlsState, {
  id: "table-controls-replies-count",
  answer: (ids) =>
    meReplies({ rows: [surfaceThread(ids)], total: 1, limit: 1, offset: 0, as_of: AT.priority }),
  compare: THREAD_COMPARE,
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", limit: "1" },
});

/** The Inbox's thread rows, which hold Mark all read in its bar's More. */
export const tableControlsRepliesInbox = defineGetEntry(tableControlsState, {
  id: "table-controls-replies-inbox",
  answer: (ids) =>
    meReplies({ rows: [surfaceThread(ids)], total: 1, limit: 0, offset: 0, as_of: AT.priority }),
  compare: THREAD_COMPARE,
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

const COUNT_COMPARE: [AnswerComparison, ...AnswerComparison[]] = [
  { kind: "value", pointer: "/count" },
];

/** The asks part of the sidebar's Inbox number: each of the six asks waits on the reader. */
export const tableControlsAsksWaitingCount = defineGetEntry(tableControlsState, {
  id: "table-controls-asks-waiting-count",
  answer: () => asksWaitingCount({ count: SURFACE_TITLES.length }),
  compare: COUNT_COMPARE,
  path: "/api/v1/me/asks/waiting-count",
});

/** The project page's Blocked on you count: each of CORE's six asks waits on the reader. */
export const tableControlsProjectAsksWaitingCount = defineGetEntry(tableControlsState, {
  id: "table-controls-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount({ count: SURFACE_TITLES.length }),
  compare: COUNT_COMPARE,
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

/** What a page reads of the states of the sessions it names: the rows and their total. */
const NO_AGENT_STATES_COMPARE: [AnswerComparison, ...AnswerComparison[]] = [
  { kind: "length", pointer: "/items" },
  { kind: "value", pointer: "/total" },
];

/** The agent states query of a page that names the asks' session alone. */
const ASKS_SESSION_STATES = { id: SESSION.id };

/** The query once the page names the thread's answering session too, in session id order. */
const BOTH_SESSION_STATES = { id: [THREAD_SESSION.id, SESSION.id] };

/** The state of the asks' session, which the pages name: the deployment lists no such session. */
export const tableControlsAgentStates = defineGetEntry(tableControlsState, {
  id: "table-controls-agent-states",
  answer: () => agentStates(),
  compare: NO_AGENT_STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: ASKS_SESSION_STATES,
});

/** The states of the thread's answering session and the asks' session: neither is listed. */
export const tableControlsAgentStates2 = defineGetEntry(tableControlsState, {
  id: "table-controls-agent-states-2",
  answer: () => agentStates(),
  compare: NO_AGENT_STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: BOTH_SESSION_STATES,
});

/** CORE with its six open asks, and BOOKS. */
export const tableControlsProjects = defineGetEntry(tableControlsState, {
  id: "table-controls-projects",
  answer: () =>
    projects([
      {
        key: "BOOKS",
        name: "Books",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: AT.books,
      },
      {
        key: "CORE",
        name: "Core",
        open_asks: 6,
        gated_steps: [],
        proven_sessions: false,
        created_at: AT.core,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/open_asks" },
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: "/api/v1/projects",
});

/** The sidebar's priorities: none live in its summary, one issue in flight under none and one
 *  parked. */
export const tableControlsPrioritiesSummary = defineGetEntry(tableControlsState, {
  id: "table-controls-priorities-summary",
  answer: () =>
    priorities({
      priorities: [],
      work_under_no_priority: { count: 1, by_project: {}, issues: [] },
      priority_work_parked: { count: 1, by_priority: {}, issues: [] },
      // The server writes the empty list's words only where it lists no work at all.
      empty: undefined,
    }),
  compare: [
    { kind: "length", pointer: "/priorities" },
    { kind: "value", pointer: "/work_under_no_priority/count" },
    { kind: "value", pointer: "/priority_work_parked/count" },
  ],
  path: "/api/v1/priorities",
  query: { summary: "true" },
});

function noSubscribers(place: number) {
  return defineGetEntry(tableControlsState, {
    id: `table-controls-core-${place + 1}-subscribers`,
    answer: () => issueSubscribers(),
    compare: [{ kind: "length", pointer: "" }],
    path: `/api/v1/issues/${key(place)}/subscribers`,
  });
}

export const tableControlsCore4Subscribers = noSubscribers(3);
export const tableControlsCore5Subscribers = noSubscribers(4);
export const tableControlsCore6Subscribers = noSubscribers(5);

// --- the project's List and Board, and the priority's issues ---

/** One issue of CORE as a list reads it. */
function coreRow(ids: IdMap, place: number) {
  const row = CORE[place];
  return issueSummary({
    key: key(place),
    title: title(place),
    status: "todo",
    rank: row?.rank ?? "",
    labels: surfaceLabels(place),
    created_at: row?.created ?? "",
    updated_at: row?.updated ?? "",
    last_seq: row?.lastSeq ?? 0,
    primary_artifact_id: ids[`core${place + 1}Spec`] ?? "",
    open_asks: 1,
  });
}

/** What a list of issues is read for at row `at`: which issue, its title, status and labels,
 *  and its open asks, which the Needs you narrowing keeps it by. */
function issueRowCompare(at: number): AnswerComparison[] {
  return [
    { kind: "value", pointer: `/${at}/key` },
    { kind: "value", pointer: `/${at}/title` },
    { kind: "value", pointer: `/${at}/status` },
    { kind: "value", pointer: `/${at}/labels` },
    { kind: "value", pointer: `/${at}/needs` },
    { kind: "value", pointer: `/${at}/open_asks` },
  ];
}

function issueRowMinted(at: number): string[] {
  return [`/${at}/created_at`, `/${at}/updated_at`];
}

const CORE_LIST_COMPARE: [AnswerComparison, ...AnswerComparison[]] = [
  { kind: "length", pointer: "" },
  ...[0, 1, 2, 3, 4, 5].flatMap(issueRowCompare),
];
const CORE_LIST_MINTED = [0, 1, 2, 3, 4, 5].flatMap(issueRowMinted);

/** The project's issues, by rank: the order they were made in. */
export const tableControlsProjectIssues = defineGetEntry(tableControlsState, {
  id: "table-controls-project-issues",
  answer: (ids) => issuesList([0, 1, 2, 3, 4, 5].map((place) => coreRow(ids, place))),
  compare: CORE_LIST_COMPARE,
  minted: CORE_LIST_MINTED,
  path: "/api/v1/issues",
  query: { project: "CORE" },
});

/** The project's open issues: the same six, since none is closed. */
export const tableControlsProjectOpenIssues = defineGetEntry(tableControlsState, {
  id: "table-controls-project-open-issues",
  answer: (ids) => issuesList([0, 1, 2, 3, 4, 5].map((place) => coreRow(ids, place))),
  compare: CORE_LIST_COMPARE,
  minted: CORE_LIST_MINTED,
  path: "/api/v1/issues",
  query: { open: "true", project: "CORE" },
});

/** The List narrowed to both labels at once, which no issue carries together. */
export const tableControlsBothLabelsIssues = defineGetEntry(tableControlsState, {
  id: "table-controls-both-labels-issues",
  answer: () => issuesList([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues",
  query: { label: ["frontend", "backend"], project: "CORE" },
});

const BOOKS = {
  work: {
    key: "BOOKS-1",
    title: "Audit the books",
    status: "in_progress",
    rank: "U",
    created: "2026-12-04T18:09:45.130307Z",
    updated: "2026-12-04T18:09:45.14056Z",
    revision: 7,
  },
  loose: {
    key: "BOOKS-2",
    title: "Ledger cleanup",
    status: "in_progress",
    rank: "V",
    created: "2026-12-04T18:09:45.145453Z",
    updated: "2026-12-04T18:09:45.157572Z",
    revision: 0,
  },
  parked: {
    key: "BOOKS-3",
    title: "File the audit notes",
    status: "backlog",
    rank: "W",
    created: "2026-12-04T18:09:45.160934Z",
    updated: "2026-12-04T18:09:45.174626Z",
    revision: 8,
  },
} as const;

const ADVANCES = [{ id: SURFACE_PRIORITY_ID, inherited: false }];

/** One issue of BOOKS as a list reads it. */
function bookRow(ids: IdMap, book: keyof typeof BOOKS, spec: string, advances: boolean) {
  const row = BOOKS[book];
  return issueSummary({
    key: row.key,
    title: row.title,
    status: row.status,
    rank: row.rank,
    advances: advances ? ADVANCES : [],
    advances_revision: row.revision,
    created_at: row.created,
    updated_at: row.updated,
    last_seq: 2,
    primary_artifact_id: ids[spec] ?? "",
  });
}

const BOOK_COMPARE = (count: number): [AnswerComparison, ...AnswerComparison[]] => [
  { kind: "length", pointer: "" },
  ...Array.from({ length: count }, (_, at) => [
    { kind: "value", pointer: `/${at}/key` } as const,
    { kind: "value", pointer: `/${at}/title` } as const,
    { kind: "value", pointer: `/${at}/status` } as const,
    { kind: "value", pointer: `/${at}/needs` } as const,
  ]).flat(),
];

/** The priority's own page: the two issues that advance it, the newer first. */
export const tableControlsPriorityIssues = defineGetEntry(tableControlsState, {
  id: "table-controls-priority-issues",
  answer: (ids) =>
    issuesList([
      bookRow(ids, "parked", "books3Spec", true),
      bookRow(ids, "work", "books1Spec", true),
    ]),
  compare: BOOK_COMPARE(2),
  minted: [...issueRowMinted(0), ...issueRowMinted(1)],
  path: "/api/v1/issues",
  query: { advances: SURFACE_PRIORITY_ID, open: "true" },
});

/** The priorities page's tab of work in flight under no priority. */
export const tableControlsLooseIssues = defineGetEntry(tableControlsState, {
  id: "table-controls-loose-issues",
  answer: (ids) => issuesList([bookRow(ids, "loose", "books2Spec", false)]),
  compare: BOOK_COMPARE(1),
  minted: issueRowMinted(0),
  path: "/api/v1/issues",
  query: {
    advances: "none",
    open: "true",
    status: ["in_progress", "testing", "needs_review", "retro"],
  },
});

/** The first pages the two tables read in pages ask for beside their whole reads
 *  (`readsInPages`): the priority's own work, and the work in flight under no priority. */
const tableControlsPriorityIssuesPage = deriveIssueSummaryPage(
  tableControlsState,
  tableControlsPriorityIssues,
  "table-controls-priority-issues-page"
);
const tableControlsLooseIssuesPage = deriveIssueSummaryPage(
  tableControlsState,
  tableControlsLooseIssues,
  "table-controls-loose-issues-page"
);

/** The priorities page's tab of the reader's priority work parked in backlog or icebox, with
 *  when it was moved there. */
export const tableControlsParkedIssues = defineGetEntry(tableControlsState, {
  id: "table-controls-parked-issues",
  answer: (ids) =>
    issuesList([
      {
        ...bookRow(ids, "parked", "books3Spec", true),
        moved_at: AT.parkedMoved,
        moved_by: alice,
      },
    ]),
  compare: BOOK_COMPARE(1),
  minted: [...issueRowMinted(0), "/0/moved_at"],
  path: "/api/v1/issues",
  query: {
    advances: "any",
    moved: "true",
    open: "true",
    own: "true",
    status: ["backlog", "icebox"],
  },
});

/** The priorities table: the one live priority, with its work by status, and the two tabs'
 *  issues. */
export const tableControlsPriorities = defineGetEntry(tableControlsState, {
  id: "table-controls-priorities",
  answer: () =>
    priorities({
      priorities: [
        {
          id: SURFACE_PRIORITY_ID,
          title: SURFACE_PRIORITY.title,
          description: "",
          owner: SURFACE_PRIORITY.owner,
          rank: "U",
          state: "live",
          made_at: AT.priority,
          made_by: alice,
          work: {
            by_status: {
              backlog: 1,
              done: 0,
              icebox: 0,
              in_progress: 1,
              needs_review: 0,
              retro: 0,
              testing: 0,
              todo: 0,
              triage: 0,
            },
            claimed: 0,
            open_asks: 0,
            closed_last_7_days: 0,
            newest_event_at: AT.parkedMoved,
          },
        },
      ],
      work_under_no_priority: {
        count: 1,
        by_project: { BOOKS: 1 },
        issues: [
          {
            key: BOOKS.loose.key,
            title: BOOKS.loose.title,
            project: "BOOKS",
            status: BOOKS.loose.status,
            assignee: "alice",
            claim: null,
            changed_at: BOOKS.loose.updated,
            advances: [],
            moved_at: null,
            moved_by: null,
          },
        ],
      },
      priority_work_parked: {
        count: 1,
        by_priority: { [SURFACE_PRIORITY_ID]: 1 },
        issues: [
          {
            key: BOOKS.parked.key,
            title: BOOKS.parked.title,
            project: "BOOKS",
            status: BOOKS.parked.status,
            assignee: "alice",
            claim: null,
            changed_at: BOOKS.parked.updated,
            advances: ADVANCES,
            moved_at: AT.parkedMoved,
            moved_by: alice,
          },
        ],
      },
      empty: undefined,
    }),
  compare: [
    { kind: "length", pointer: "/priorities" },
    { kind: "value", pointer: "/priorities/0/id" },
    { kind: "value", pointer: "/priorities/0/title" },
    { kind: "value", pointer: "/priorities/0/owner" },
    { kind: "value", pointer: "/priorities/0/state" },
    { kind: "value", pointer: "/work_under_no_priority/count" },
    { kind: "value", pointer: "/work_under_no_priority/issues/0/key" },
    { kind: "value", pointer: "/priority_work_parked/count" },
    { kind: "value", pointer: "/priority_work_parked/issues/0/key" },
  ],
  minted: [
    "/priorities/0/made_at",
    "/priorities/0/work/newest_event_at",
    "/work_under_no_priority/issues/0/changed_at",
    "/priority_work_parked/issues/0/changed_at",
    "/priority_work_parked/issues/0/moved_at",
  ],
  path: "/api/v1/priorities",
});

/** The priority's history, newest first: the two issues that took it up, then its own fields as
 *  it was made. */
export const tableControlsPriorityHistory = defineGetEntry(tableControlsState, {
  id: "table-controls-priority-history",
  answer: () =>
    priorityHistory([
      {
        field: "advances",
        value: "",
        issue: BOOKS.parked.key,
        asserted: true,
        actor: alice,
        at: "2026-12-04T18:09:45.174798Z",
      },
      {
        field: "advances",
        value: "",
        issue: BOOKS.work.key,
        asserted: true,
        actor: alice,
        at: "2026-12-04T18:09:45.140697Z",
      },
      ...(
        [
          ["title", SURFACE_PRIORITY.title],
          ["rank", "U"],
          ["owner", SURFACE_PRIORITY.owner],
          ["description", ""],
          ["state", "live"],
          ["visibility", "project"],
        ] as const
      ).map(([field, value]) => ({
        field,
        value,
        issue: "",
        asserted: true,
        actor: alice,
        at: AT.priority,
      })),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/issue" },
    { kind: "value", pointer: "/1/issue" },
  ],
  minted: [0, 1, 2, 3, 4, 5, 6, 7].map((at) => `/${at}/at`),
  path: `/api/v1/priorities/${SURFACE_PRIORITY_ID}/history`,
});

// --- CORE-1's Artifacts tab ---

/** `CORE-1`'s spec and its three artifacts, the first of which takes the plan's role. */
function core1Artifacts(ids: IdMap) {
  return [
    artifact({
      id: ids.core1Spec,
      issue_key: "CORE-1",
      ref_key: "CORE-1/spec",
      created_by: alice,
      created_at: AT.spec,
      versions: [
        {
          number: 1,
          named: false,
          summary: null,
          authors: [alice],
          created_at: CORE[0].created,
          size: 0,
        },
      ],
    }).body,
    ...ARTIFACTS.map((made, place) => {
      const name = SURFACE_ARTIFACTS[place] ?? "";
      const slug = name.replace(".", "-");
      return {
        ...artifact({
          id: ids[made.id],
          issue_key: "CORE-1",
          ref_key: `CORE-1/${slug}`,
          slug,
          name,
          primary: false,
          created_by: alice,
          created_at: made.made,
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: made.version,
              size: made.size,
            },
          ],
        }).body,
        ...(place === 0 ? { role: "plan" as const } : {}),
      };
    }),
  ];
}

const ARTIFACTS_COMPARE = (at: string): [AnswerComparison, ...AnswerComparison[]] => [
  { kind: "length", pointer: at },
  ...[0, 1, 2, 3].flatMap((place) => [
    { kind: "value", pointer: `${at}/${place}/id` } as const,
    { kind: "value", pointer: `${at}/${place}/name` } as const,
  ]),
];

const ARTIFACTS_MINTED = (at: string) =>
  [0, 1, 2, 3].flatMap((place) => [
    `${at}/${place}/created_at`,
    `${at}/${place}/versions/0/created_at`,
  ]);

export const tableControlsIssueArtifacts = defineGetEntry(tableControlsState, {
  id: "table-controls-issue-artifacts",
  answer: (ids) => issueArtifacts(core1Artifacts(ids)),
  compare: ARTIFACTS_COMPARE(""),
  minted: ARTIFACTS_MINTED(""),
  path: "/api/v1/issues/CORE-1/artifacts",
});

/** An open ask on `CORE-1` as the issue and its asks carry it, with no Inbox row around it. */
function openAsk(o: {
  readonly id: string;
  readonly question: StubTreeName;
  readonly created: string;
  readonly openedEvent: number;
  readonly urgency?: "med" | "high";
}) {
  return {
    id: o.id,
    issue_key: "CORE-1",
    artifact_id: null,
    block_id: null,
    author: SESSION,
    kind: "question" as const,
    ...textWithTree("question", o.question),
    multiple: false,
    urgency: o.urgency ?? "med",
    anchor: null,
    state: "open" as const,
    opened_event_id: o.openedEvent,
    created_at: o.created,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
    options: [],
    answer: null,
  };
}

/** `CORE-1`'s one open ask. */
function core1Ask(ids: IdMap) {
  return openAsk({
    id: ids.core1Ask ?? "",
    question: question(0),
    created: CORE[0].asked,
    openedEvent: CORE[0].event,
  });
}

/** `CORE-1` as its page reads it: its spec and artifacts, the plan among them, its ask and its
 *  thread's two comments. */
export const tableControlsIssue = defineGetEntry(tableControlsState, {
  id: "table-controls-issue",
  answer: (ids) =>
    issueDetail({
      key: "CORE-1",
      title: title(0),
      status: "todo",
      labels: surfaceLabels(0),
      created_by: alice,
      created_at: CORE[0].created,
      updated_at: CORE[0].updated,
      primary_artifact_id: ids.core1Spec,
      plan_artifact_id: ids.plan,
      last_seq: CORE[0].lastSeq,
      comment_count: 2,
      artifacts: core1Artifacts(ids),
      open_asks: [{ ...core1Ask(ids), last_reply: null }],
      referenced_by_count: 4,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    ...ARTIFACTS_COMPARE("/artifacts"),
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/question_tree" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    ...ARTIFACTS_MINTED("/artifacts"),
    "/open_asks/0/created_at",
    "/open_asks/0/opened_event_id",
  ],
  path: "/api/v1/issues/CORE-1",
});

export const tableControlsIssueAsks = defineGetEntry(tableControlsState, {
  id: "table-controls-issue-asks",
  answer: (ids) => issueAsks([{ ...core1Ask(ids), last_reply: null }]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question_tree" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id"],
  path: "/api/v1/issues/CORE-1/asks",
  query: { state: "all" },
});

/** `CORE-1`'s ask with its thread: its asking session following it. */
export const tableControlsAsk = defineGetEntry(tableControlsState, {
  id: "table-controls-ask",
  answer: (ids) =>
    askThread({
      ask: core1Ask(ids),
      followers: [{ session_id: SESSION.id, since: CORE[0].asked }],
    }),
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/question_tree" },
  ],
  minted: ["/ask/created_at", "/ask/opened_event_id", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.core1Ask}`,
});

/** A comment of a seeded thread: the reader's root, or the session's reply under it. */
function threadComment(o: {
  readonly id: string;
  readonly issueKey: string;
  readonly body: StubTreeName;
  readonly root?: string;
  readonly at: string;
}) {
  return {
    id: o.id,
    issue_key: o.issueKey,
    artifact_id: null,
    author: o.root === undefined ? alice : THREAD_SESSION,
    ...textWithTree("body", o.body),
    anchor: null,
    reply_to: o.root ?? null,
    answers: o.root ?? null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    created_at: o.at,
    mentions: [],
    deliveries: [],
    reply_block: null,
  };
}

const COMMENTS_COMPARE: [AnswerComparison, ...AnswerComparison[]] = [
  { kind: "length", pointer: "" },
  { kind: "value", pointer: "/0/id" },
  { kind: "value", pointer: "/0/body_tree" },
  { kind: "value", pointer: "/1/id" },
  { kind: "value", pointer: "/1/reply_to" },
  { kind: "value", pointer: "/1/body_tree" },
];

export const tableControlsIssueComments = defineGetEntry(tableControlsState, {
  id: "table-controls-issue-comments",
  answer: (ids) =>
    issueComments([
      threadComment({
        id: ids.threadRoot ?? "",
        issueKey: "CORE-1",
        body: "table-controls-thread-root",
        at: AT.threadRoot,
      }),
      threadComment({
        id: ids.threadReply ?? "",
        issueKey: "CORE-1",
        body: "table-controls-thread-reply",
        root: ids.threadRoot ?? "",
        at: AT.threadReply,
      }),
    ]),
  compare: COMMENTS_COMPARE,
  minted: ["/0/created_at", "/1/created_at"],
  path: "/api/v1/issues/CORE-1/comments",
});

/** `CORE-1`'s thread, which its page reads by the issue. */
export const tableControlsIssueReplies = defineGetEntry(tableControlsState, {
  id: "table-controls-issue-replies",
  answer: (ids) =>
    meReplies({ rows: [surfaceThread(ids)], total: 1, limit: 200, offset: 0, as_of: AT.priority }),
  compare: THREAD_COMPARE,
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: { issue: "CORE-1", limit: "200" },
});

/** No document of `CORE-1`'s reaches another. */
export const tableControlsIssueReferences = defineGetEntry(tableControlsState, {
  id: "table-controls-issue-references",
  answer: () => issueReferences(),
  compare: [
    { kind: "length", pointer: "/members" },
    { kind: "length", pointer: "/links" },
  ],
  path: "/api/v1/issues/CORE-1/references",
  query: { versions: "latest" },
});

/** What a reference to `CORE-1` shows: its four documents. */
export const tableControlsIssueSummary = defineGetEntry(tableControlsState, {
  id: "table-controls-issue-summary",
  answer: (ids) =>
    issueReferenceSummary({
      key: "CORE-1",
      title: title(0),
      status: "todo",
      documents: [
        {
          id: ids.core1Spec ?? "",
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          latest_version: 1,
          primary: true,
        },
        ...ARTIFACTS.map((made, place) => {
          const name = SURFACE_ARTIFACTS[place] ?? "";
          return {
            id: ids[made.id] ?? "",
            slug: name.replace(".", "-"),
            name,
            kind: "doc" as const,
            latest_version: 1,
            primary: false,
          };
        }),
      ],
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "length", pointer: "/documents" },
  ],
  path: "/api/v1/issues/CORE-1/summary",
});

/** An artifact's text, which a pointer over its row in the Artifacts tab reads. */
function artifactTextEntry(place: number) {
  const made = ARTIFACTS[place];
  return defineGetEntry(tableControlsState, {
    id: `table-controls-${made?.id}-text`,
    answer: () =>
      artifactText({
        ...textWithTree("markdown", `table-controls-${made?.id}-text` as StubTreeName),
        unsettled: false,
        version: 1,
      }),
    compare: [
      { kind: "value", pointer: "/markdown" },
      { kind: "value", pointer: "/markdown_tree" },
      { kind: "value", pointer: "/version" },
    ],
    minted: ["/token"],
    path: (ids) => `/api/v1/artifacts/${ids[made?.id ?? ""]}/text`,
    headers: READS_ASKS,
  });
}

export const tableControlsPlanText = artifactTextEntry(0);
export const tableControlsNotesText = artifactTextEntry(1);
export const tableControlsBudgetText = artifactTextEntry(2);

/** `CORE-1`'s spec, which no seed writes, so empty at its first version: what a pointer over
 *  `CORE-1`'s hit in the search bar reads. */
export const tableControlsCore1SpecText = defineGetEntry(tableControlsState, {
  id: "table-controls-core-1-spec-text",
  answer: () => artifactText({ ...emptyTextField("markdown"), unsettled: false, version: 1 }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.core1Spec}/text`,
  headers: READS_ASKS,
});

/** `CORE-2`'s ask with its thread, its asking session following it: what a pointer over the ask's
 *  hit in the search bar reads. */
export const tableControlsCore2Ask = defineGetEntry(tableControlsState, {
  id: "table-controls-core-2-ask",
  answer: (ids) =>
    askThread({
      ask: openAsk({
        id: ids.core2Ask ?? "",
        question: question(1),
        created: CORE[1].asked,
        openedEvent: CORE[1].event,
      }),
      followers: [{ session_id: SESSION.id, since: CORE[1].asked }],
    }),
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/question_tree" },
  ],
  minted: ["/ask/created_at", "/ask/opened_event_id", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.core2Ask}`,
});

// --- the search bar ---

/** The issue hit of `CORE-1` or `CORE-2`, whose title holds the term. */
function issueHit(place: 0 | 1) {
  const owner = { key: key(place), title: title(place), status: "todo" as const };
  return {
    kind: "issue" as const,
    owner: { kind: "issue" as const, ...owner },
    issue: owner,
    id: key(place),
    snippet: `<mark>Rollout</mark> ${place === 0 ? "order" : "budget"}`,
    snippet_tree: displayTree(`table-controls-issue-${place + 1}-snippet` as StubTreeName),
    rank: 0.00819672131147541,
    href: `/issues/${key(place)}`,
  };
}

const CORE1_OWNER = { key: "CORE-1", title: title(0), status: "todo" as const };

/** One of `CORE-1`'s artifacts, whose text holds the term. */
function documentHit(ids: IdMap, place: number) {
  const made = ARTIFACTS[place];
  const name = SURFACE_ARTIFACTS[place] ?? "";
  const slug = name.replace(".", "-");
  return {
    kind: "document" as const,
    owner: { kind: "issue" as const, ...CORE1_OWNER },
    issue: CORE1_OWNER,
    artifact: { slug, name },
    id: ids[made?.id ?? ""] ?? "",
    snippet: `# ${name}\n\nThe <mark>rollout</mark> note this file holds.\n`,
    snippet_tree: displayTree(`table-controls-${made?.id}-snippet` as StubTreeName),
    rank: 0.0014903130101375892,
    href: `/issues/CORE-1/artifacts/${slug}?q=rollout`,
  };
}

/** The ask of `CORE-1` or `CORE-2`, whose question holds the term. */
function askHit(ids: IdMap, place: 0 | 1) {
  const owner = { key: key(place), title: title(place), status: "todo" as const };
  const id = ids[`core${place + 1}Ask`] ?? "";
  return {
    kind: "ask" as const,
    owner: { kind: "issue" as const, ...owner },
    issue: owner,
    id,
    snippet: `<mark>Rollout</mark> ${place === 0 ? "order" : "budget"}: what is the rule?   `,
    snippet_tree: displayTree(`table-controls-ask-${place + 1}-snippet` as StubTreeName),
    rank: 0.0014903130101375892,
    href: `/issues/${key(place)}/asks/${id}`,
    ask: { state: "open" as const },
    author: SESSION,
  };
}

/** The hits for the term, in the server's order: the two issues, `CORE-2`'s first; then, where
 *  the narrowing keeps the session's asks, the two asks, `CORE-2`'s first; then `CORE-1`'s three
 *  documents, the last made first. The items of each kind hold the term once in texts of one
 *  length, so they tie on BM25, and the keyword read breaks a tie by the time of each item's last
 *  write, newest first (`api/search_bm25.go`, `searchBM25ReadSQL`): the order of the seed's writes
 *  decides, and no minted id does. */
function rolloutHits(ids: IdMap, asks: boolean) {
  return [
    issueHit(1),
    issueHit(0),
    ...(asks ? [askHit(ids, 1), askHit(ids, 0)] : []),
    ...[2, 1, 0].map((place) => documentHit(ids, place)),
  ];
}

/** Each hit's kind, id, owner and drawn snippet, which the bar lists under its kind's heading. */
function hitsCompare(count: number): AnswerComparison[] {
  return Array.from({ length: count }, (_, at) => [
    { kind: "value", pointer: `/results/${at}/kind` } as const,
    { kind: "value", pointer: `/results/${at}/id` } as const,
    { kind: "value", pointer: `/results/${at}/owner` } as const,
    { kind: "value", pointer: `/results/${at}/snippet` } as const,
    { kind: "value", pointer: `/results/${at}/snippet_tree` } as const,
  ]).flat();
}

/** One search the bar sends for the term under `filters`: its keyword tier where `keywords`. The
 *  route is the one the web client picks for it (`everyBuildReadsSearch`, `api/client.ts#search`):
 *  the plain search by meaning names only members every build reads, so it goes to
 *  `GET /api/v1/search`, and every other one to `GET /api/v1/search/results`. */
function rolloutSearch(
  id: string,
  narrowing: {
    readonly project?: string;
    readonly status?: string;
    readonly author?: string;
    readonly updatedSince?: boolean;
  },
  keywords: boolean
) {
  const asks = narrowing.author === undefined;
  const count = asks ? 7 : 5;
  const filters = {
    ...(narrowing.project === undefined ? {} : { project: narrowing.project }),
    ...(narrowing.status === undefined ? {} : { status: narrowing.status }),
    ...(narrowing.author === undefined ? {} : { author: narrowing.author }),
    ...(narrowing.updatedSince === true ? { updated_since: "2020-01-01T00:00:00Z" } : {}),
  };
  const query = {
    q: "rollout",
    ...(narrowing.project === undefined ? {} : { project: narrowing.project }),
    ...(narrowing.status === undefined ? {} : { status: narrowing.status }),
    ...(narrowing.author === undefined ? {} : { author: narrowing.author }),
    ...(narrowing.updatedSince === true ? { updated_since: "2020-01-01T00:00:00.000Z" } : {}),
    ...(keywords ? { keywords_only: "true" } : {}),
  };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(tableControlsState, {
    id,
    answer: (ids) =>
      build({
        results: rolloutHits(ids, asks),
        total: count,
        reachable: count,
        limit: 20,
        offset: 0,
        took_ms: 8,
        query: { operators: [], broadened: false },
        filters,
        search_id: "bd8dbd39-7956-4f2d-885e-72123bc03441",
        // The full tier says its embedder is unavailable: the server runs it on keywords alone
        // when it has no embedding of the query (`runKeywordOnlyDegraded`, `api/search.go`), and
        // the entry compares that (`/degraded`). The bar draws it; the keyword tier asks no
        // embedder.
        ...(keywords ? {} : { degraded: "embedder_unavailable" as const }),
      }),
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      { kind: "value", pointer: "/filters" },
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
      ...hitsCompare(count),
    ],
    minted: ["/search_id", "/took_ms"],
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

/** The narrowings the bar is driven through, in the order the rows add them: none, the status
 *  every seeded issue holds, the project, the reader as author, and a date before the seed. */
const NARROWINGS = {
  plain: {},
  todo: { status: "todo" },
  project: { project: "CORE", status: "todo" },
  author: { project: "CORE", status: "todo", author: "alice" },
  since: { project: "CORE", status: "todo", author: "alice", updatedSince: true },
} as const;

export const tableControlsSearchEntries = Object.entries(NARROWINGS).flatMap(
  ([name, narrowing]) => [
    rolloutSearch(`table-controls-search-${name}-keywords`, narrowing, true),
    rolloutSearch(`table-controls-search-${name}`, narrowing, false),
  ]
);

// --- the phone Inbox ---

const PHONE_AT = {
  list: {
    created: "2026-12-04T18:12:38.562371Z",
    spec: "2026-12-04T18:12:38.562682Z",
    threadRoot: "2026-12-04T18:12:38.579071Z",
    threadReply: "2026-12-04T18:12:38.589378Z",
    firstAsk: "2026-12-04T18:12:38.595404Z",
    lastAsk: "2026-12-04T18:12:38.813248Z",
  },
  options: {
    threadRoot: "2026-12-04T18:12:41.12704Z",
    threadReply: "2026-12-04T18:12:41.138194Z",
    firstAsk: "2026-12-04T18:12:41.145193Z",
  },
} as const;

/** The phone Inbox's `place`th ask: the open one first, then each asked after it. */
function phoneQuestion(ids: IdMap, place: number, at: string) {
  return openQuestion({
    id: ids[`ask${place}`] ?? "",
    issueKey: "CORE-1",
    title: PHONE_BAR.title,
    question: (place === 0
      ? "table-controls-phone-question"
      : `table-controls-phone-check-${place}`) as StubTreeName,
    author: SESSION,
    created: at,
    openedEvent: place + 6,
    priority: PHONE_BAR.priority,
    urgency: PHONE_BAR.urgency,
  });
}

/** The phone Inbox of `count` asks, the newest first. */
function phoneInbox(ids: IdMap, count: number, firstAsk: string) {
  return inbox(
    Array.from({ length: count }, (_, at) => count - 1 - at).map((place) =>
      phoneQuestion(ids, place, firstAsk)
    )
  );
}

function phoneInboxCompare(count: number): [AnswerComparison, ...AnswerComparison[]] {
  return [
    { kind: "length", pointer: "" },
    ...Array.from({ length: count }, (_, at) => askRowCompare(at)).flat(),
  ];
}

function phoneInboxMinted(count: number): string[] {
  return Array.from({ length: count }, (_, at) => askRowMinted(at)).flat();
}

/** The phone Inbox's thread, the reader's own with the session's unread reply. */
function phoneThread(ids: IdMap, at: { threadRoot: string; threadReply: string }) {
  return replyThreadRow({
    threadId: ids.threadRoot ?? "",
    kind: "comment",
    issueKey: "CORE-1",
    issueTitle: PHONE_BAR.title,
    subject: "table-controls-phone-thread-root",
    replyId: ids.threadReply ?? "",
    replyAuthor: THREAD_SESSION,
    firstLine: PHONE_BAR.thread.reply,
    replyAt: at.threadReply,
    rootAuthor: alice,
    readThrough: at.threadRoot,
    priority: PHONE_BAR.priority,
  });
}

export const tableControlsPhoneListInbox = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-inbox",
  answer: (ids) => phoneInbox(ids, PHONE_LIST_COUNT, PHONE_AT.list.firstAsk),
  compare: phoneInboxCompare(PHONE_LIST_COUNT),
  minted: phoneInboxMinted(PHONE_LIST_COUNT),
  path: "/api/v1/inbox",
});

export const tableControlsPhoneListRepliesCount = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-replies-count",
  answer: (ids) =>
    meReplies({
      rows: [phoneThread(ids, PHONE_AT.list)],
      total: 1,
      limit: 1,
      offset: 0,
      as_of: PHONE_AT.list.lastAsk,
    }),
  compare: THREAD_COMPARE,
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", limit: "1" },
});

export const tableControlsPhoneListRepliesInbox = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-replies-inbox",
  answer: (ids) =>
    meReplies({
      rows: [phoneThread(ids, PHONE_AT.list)],
      total: 1,
      limit: 0,
      offset: 0,
      as_of: PHONE_AT.list.lastAsk,
    }),
  compare: THREAD_COMPARE,
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

/** The phone row's issue, which the opened ask's card reads: its spec and its open asks, the
 *  oldest first. */
const phoneListIssue = (ids: IdMap) =>
  issueDetail({
    key: "CORE-1",
    title: PHONE_BAR.title,
    priority: PHONE_BAR.priority,
    resolved_priority: PHONE_BAR.priority,
    created_by: alice,
    created_at: PHONE_AT.list.created,
    updated_at: PHONE_AT.list.lastAsk,
    primary_artifact_id: ids.spec ?? "",
    last_seq: 30,
    comment_count: 2,
    artifacts: [
      artifact({
        id: ids.spec,
        created_by: alice,
        created_at: PHONE_AT.list.spec,
        versions: [
          {
            number: 1,
            named: false,
            summary: null,
            authors: [alice],
            created_at: PHONE_AT.list.created,
            size: 0,
          },
        ],
      }).body,
    ],
    open_asks: Array.from({ length: PHONE_LIST_COUNT }, (_, place) => ({
      ...openAsk({
        id: ids[`ask${place}`] ?? "",
        question: (place === 0
          ? "table-controls-phone-question"
          : `table-controls-phone-check-${place}`) as StubTreeName,
        created: PHONE_AT.list.firstAsk,
        openedEvent: place + 6,
        urgency: PHONE_BAR.urgency,
      }),
      last_reply: null,
    })),
    referenced_by_count: 1,
  });

export const tableControlsPhoneListIssue = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-issue",
  answer: phoneListIssue,
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/id" },
    ...trees(phoneListIssue(tableControlsPhoneListState.fixed).body),
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    ...Array.from({ length: PHONE_LIST_COUNT }, (_, at) => [
      `/open_asks/${at}/created_at`,
      `/open_asks/${at}/opened_event_id`,
    ]).flat(),
  ],
  path: "/api/v1/issues/CORE-1",
});

export const tableControlsPhoneListComments = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-comments",
  answer: (ids) =>
    issueComments([
      threadComment({
        id: ids.threadRoot ?? "",
        issueKey: "CORE-1",
        body: "table-controls-phone-thread-root",
        at: PHONE_AT.list.threadRoot,
      }),
      threadComment({
        id: ids.threadReply ?? "",
        issueKey: "CORE-1",
        body: "table-controls-phone-thread-reply",
        root: ids.threadRoot ?? "",
        at: PHONE_AT.list.threadReply,
      }),
    ]),
  compare: COMMENTS_COMPARE,
  minted: ["/0/created_at", "/1/created_at"],
  path: "/api/v1/issues/CORE-1/comments",
});

export const tableControlsPhoneListIssueReplies = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-issue-replies",
  answer: (ids) =>
    meReplies({
      rows: [phoneThread(ids, PHONE_AT.list)],
      total: 1,
      limit: 200,
      offset: 0,
      as_of: PHONE_AT.list.lastAsk,
    }),
  compare: THREAD_COMPARE,
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: { issue: "CORE-1", limit: "200" },
});

/** The asks part of the phone header's Inbox number: each of the phone Inbox's asks waits on the
 *  reader. */
export const tableControlsPhoneListAsksWaitingCount = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-asks-waiting-count",
  answer: () => asksWaitingCount({ count: PHONE_LIST_COUNT }),
  compare: COUNT_COMPARE,
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the asks' session, which the phone Inbox names: no such session is listed. */
export const tableControlsPhoneListAgentStates = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-agent-states",
  answer: () => agentStates(),
  compare: NO_AGENT_STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: ASKS_SESSION_STATES,
});

/** The states of the thread's answering session and the asks' session: neither is listed. */
export const tableControlsPhoneListAgentStates2 = defineGetEntry(tableControlsPhoneListState, {
  id: "table-controls-phone-list-agent-states-2",
  answer: () => agentStates(),
  compare: NO_AGENT_STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: BOTH_SESSION_STATES,
});

export const tableControlsPhoneOptionsInbox = defineGetEntry(tableControlsPhoneOptionsState, {
  id: "table-controls-phone-options-inbox",
  answer: (ids) => phoneInbox(ids, PHONE_OPTIONS_COUNT, PHONE_AT.options.firstAsk),
  compare: phoneInboxCompare(PHONE_OPTIONS_COUNT),
  minted: phoneInboxMinted(PHONE_OPTIONS_COUNT),
  path: "/api/v1/inbox",
});

export const tableControlsPhoneOptionsRepliesCount = defineGetEntry(
  tableControlsPhoneOptionsState,
  {
    id: "table-controls-phone-options-replies-count",
    answer: (ids) =>
      meReplies({
        rows: [phoneThread(ids, PHONE_AT.options)],
        total: 1,
        limit: 1,
        offset: 0,
        as_of: PHONE_AT.options.firstAsk,
      }),
    compare: THREAD_COMPARE,
    minted: ["/as_of", ...threadRowMinted(0)],
    path: "/api/v1/me/replies",
    query: { kind: "reply,agent", limit: "1" },
  }
);

export const tableControlsPhoneOptionsRepliesInbox = defineGetEntry(
  tableControlsPhoneOptionsState,
  {
    id: "table-controls-phone-options-replies-inbox",
    answer: (ids) =>
      meReplies({
        rows: [phoneThread(ids, PHONE_AT.options)],
        total: 1,
        limit: 0,
        offset: 0,
        as_of: PHONE_AT.options.firstAsk,
      }),
    compare: THREAD_COMPARE,
    minted: ["/as_of", ...threadRowMinted(0)],
    path: "/api/v1/me/replies",
    query: { kind: "reply,agent", state: "inbox" },
  }
);

/** The asks part of the phone header's Inbox number: each of the phone Inbox's asks waits on the
 *  reader. */
export const tableControlsPhoneOptionsAsksWaitingCount = defineGetEntry(
  tableControlsPhoneOptionsState,
  {
    id: "table-controls-phone-options-asks-waiting-count",
    answer: () => asksWaitingCount({ count: PHONE_OPTIONS_COUNT }),
    compare: COUNT_COMPARE,
    path: "/api/v1/me/asks/waiting-count",
  }
);

/** The state of the asks' session, which the phone Inbox names: no such session is listed. */
export const tableControlsPhoneOptionsAgentStates = defineGetEntry(tableControlsPhoneOptionsState, {
  id: "table-controls-phone-options-agent-states",
  answer: () => agentStates(),
  compare: NO_AGENT_STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: ASKS_SESSION_STATES,
});

/** The states of the thread's answering session and the asks' session: neither is listed. */
export const tableControlsPhoneOptionsAgentStates2 = defineGetEntry(
  tableControlsPhoneOptionsState,
  {
    id: "table-controls-phone-options-agent-states-2",
    answer: () => agentStates(),
    compare: NO_AGENT_STATES_COMPARE,
    path: "/api/v1/agents/states",
    query: BOTH_SESSION_STATES,
  }
);

/** The read of several records the pages send for the margin's and a hit's ask cards: `CORE-1`'s
 *  and `CORE-2`'s asks, batched however the page asks them (`reference-reads.ts`). */
export const tableControlsAskReads = deriveReferenceReads(
  tableControlsState,
  "table-controls-ask-reads",
  [tableControlsAsk, tableControlsCore2Ask]
);

export const tableControlsInventory: readonly InventoryEntry[] = [
  tableControlsAskReads,
  tableControlsInbox,
  tableControlsProjectInbox,
  tableControlsRepliesCount,
  tableControlsRepliesInbox,
  tableControlsAsksWaitingCount,
  tableControlsProjectAsksWaitingCount,
  tableControlsAgentStates,
  tableControlsAgentStates2,
  tableControlsProjects,
  tableControlsPrioritiesSummary,
  tableControlsCore4Subscribers,
  tableControlsCore5Subscribers,
  tableControlsCore6Subscribers,
  tableControlsProjectIssues,
  tableControlsProjectOpenIssues,
  tableControlsBothLabelsIssues,
  tableControlsPriorityIssuesPage,
  tableControlsPriorityIssues,
  tableControlsLooseIssuesPage,
  tableControlsLooseIssues,
  tableControlsParkedIssues,
  tableControlsPriorities,
  tableControlsPriorityHistory,
  tableControlsIssueArtifacts,
  tableControlsIssue,
  tableControlsIssueAsks,
  tableControlsAsk,
  tableControlsCore2Ask,
  tableControlsIssueComments,
  tableControlsIssueReplies,
  tableControlsIssueReferences,
  tableControlsIssueSummary,
  tableControlsPlanText,
  tableControlsNotesText,
  tableControlsBudgetText,
  tableControlsCore1SpecText,
  ...tableControlsSearchEntries,
  tableControlsPhoneListInbox,
  tableControlsPhoneListRepliesCount,
  tableControlsPhoneListRepliesInbox,
  tableControlsPhoneListIssue,
  tableControlsPhoneListComments,
  tableControlsPhoneListIssueReplies,
  tableControlsPhoneListAsksWaitingCount,
  tableControlsPhoneListAgentStates,
  tableControlsPhoneListAgentStates2,
  tableControlsPhoneOptionsInbox,
  tableControlsPhoneOptionsRepliesCount,
  tableControlsPhoneOptionsRepliesInbox,
  tableControlsPhoneOptionsAsksWaitingCount,
  tableControlsPhoneOptionsAgentStates,
  tableControlsPhoneOptionsAgentStates2,
];
