/** Inventory entries for `e2e/keyboard.stub.e2e.ts`: the Inbox of the session's two questions
 *  and the issue page `o` opens from it (`keyboard-asks`), and the board's two issue reads
 *  (`keyboard-board`), in the states of `states/keyboard.ts`.
 *
 *  The chord rows' page reads nothing of a state: the shell's reads and the empty Agents page are
 *  the smoke family's entries, all but the Agents page's empty counts of each session's asks,
 *  which are this family's (`keyboard-chord`). The shell's reads of every other row here are the
 *  smoke family's too; the one project, the empty architecture sources and the issue's empty
 *  comments, handoffs, messages and subscribers are the layout, theme and polish families'
 *  (`rows/keyboard.ts`). The project's empty Inbox, which the project page reads, names no id
 *  either, so the other keyboard families are served it too. */
import { agentStates } from "../builders/agents";
import { artifact } from "../builders/artifacts";
import {
  asksWaitingCount,
  askThread,
  issueAsks,
  projectAsksWaitingCount,
  sessionAskCounts,
} from "../builders/asks";
import { inbox } from "../builders/inbox";
import { issueDetail, issueEvents, issueSummary, issuesList } from "../builders/issues";
import { projects } from "../builders/projects";
import { defineGetEntry } from "../get-entry";
import { keyboardAsksState, keyboardBoardState, keyboardChordState } from "../states/keyboard";
import { displayTree, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;
const SESSION = { kind: "session", id: "e2e-keyboard" } as const;

const PROJECT_CREATED = "2026-12-04T17:58:06.715858Z";
const ISSUE_CREATED = "2026-12-04T17:58:06.718787Z";
const SPEC_CREATED = "2026-12-04T17:58:06.719136Z";

/** The two questions, by the order the session asked them. */
const QUESTIONS = {
  older: {
    id: (ids: IdMap) => ids.olderAskId,
    text: "keyboard-older-question",
    created: "2026-12-04T17:58:06.728873Z",
    openedEvent: 3,
  },
  newest: {
    id: (ids: IdMap) => ids.newestAskId,
    text: "keyboard-newest-question",
    created: "2026-12-04T17:58:06.738928Z",
    openedEvent: 4,
  },
} as const satisfies Record<
  string,
  {
    readonly id: (ids: IdMap) => string;
    readonly text: StubTreeName;
    readonly created: string;
    readonly openedEvent: number;
  }
>;

type Question = keyof typeof QUESTIONS;

/** Ship, Hold and Wait, which the digit keys pick in that order. */
const OPTION_TEXTS = [
  "polish-option-ship",
  "polish-option-hold",
  "keyboard-option-wait",
] as const satisfies readonly StubTreeName[];

/** One of the two questions on the issue, anchored to no document. */
function askRow(ids: IdMap, which: Question) {
  const question = QUESTIONS[which];
  return {
    id: question.id(ids),
    issue_key: ids.issueKey,
    artifact_id: null,
    block_id: null,
    author: SESSION,
    kind: "question" as const,
    ...textWithTree("question", question.text),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "open" as const,
    opened_event_id: question.openedEvent,
    created_at: question.created,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
    options: OPTION_TEXTS.map((text, index) => ({
      id: `b${index + 2}`,
      ...textWithTree("label", text),
    })),
    answer: null,
  };
}

/** A question's thread: nothing but its asking session following it. */
function thread(which: Question) {
  return {
    replies: [],
    edits: [],
    answers: [],
    followers: [{ session_id: SESSION.id, since: QUESTIONS[which].created }],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

/** What a row reads of a question: its id, its words and each option's words. */
const ASK_COMPARE = (at: string) =>
  [
    { kind: "value", pointer: `${at}/id` },
    { kind: "value", pointer: `${at}/issue_key` },
    { kind: "value", pointer: `${at}/question_tree` },
    { kind: "value", pointer: `${at}/state` },
    { kind: "length", pointer: `${at}/options` },
    { kind: "value", pointer: `${at}/options/0/label_tree` },
    { kind: "value", pointer: `${at}/options/1/label_tree` },
    { kind: "value", pointer: `${at}/options/2/label_tree` },
  ] as const;

const ASK_MINTED = (at: string) => [`${at}/created_at`, `${at}/opened_event_id`];

/** Each session's counts of the open asks it wrote, which the Agents page reads: no session wrote
 *  one. */
export const keyboardChordSessionAskCounts = defineGetEntry(keyboardChordState, {
  id: "keyboard-chord-session-ask-counts",
  answer: () => sessionAskCounts(),
  compare: [{ kind: "length", pointer: "/sessions" }],
  path: "/api/v1/me/asks/by-session",
});

/** The one project, holding the two open questions. */
export const keyboardAsksProjects = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 2,
        gated_steps: [],
        proven_sessions: false,
        created_at: PROJECT_CREATED,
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

/** The reader's Inbox: the newest question first, as the server orders two of one priority and
 *  one wait by the newer ask. */
export const keyboardAsksInbox = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-inbox",
  answer: (ids) =>
    inbox(
      (["newest", "older"] as const).map((which) => ({
        ...askRow(ids, which),
        issue: { key: ids.issueKey, title: "Keyboard decision", assignee: "alice" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        last_reply: null,
        snoozed_until: null,
        thread: thread(which),
      }))
    ),
  compare: [
    { kind: "length", pointer: "" },
    ...ASK_COMPARE("/0"),
    { kind: "value", pointer: "/0/issue/title" },
    ...ASK_COMPARE("/1"),
  ],
  minted: [
    ...ASK_MINTED("/0"),
    "/0/thread/followers/0/since",
    ...ASK_MINTED("/1"),
    "/1/thread/followers/0/since",
  ],
  path: "/api/v1/inbox",
});

/** The asks part of the sidebar's Inbox number: the two questions wait on the reader. */
export const keyboardAsksAsksWaitingCount = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 2 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the session that asked both questions, which their rows name: no session is
 *  listed. */
export const keyboardAsksAgentStates = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: SESSION.id },
});

/** The issue `o` opens: its empty spec and its two open questions. */
export const keyboardAsksIssue = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Keyboard decision",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: QUESTIONS.newest.created,
      primary_artifact_id: ids.specId,
      last_seq: 3,
      artifacts: [
        artifact({
          id: ids.specId,
          issue_key: ids.issueKey,
          ref_key: `${ids.issueKey}/spec`,
          created_by: alice,
          created_at: SPEC_CREATED,
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: ISSUE_CREATED,
              size: 0,
            },
          ],
        }).body,
      ],
      open_asks: (["older", "newest"] as const).map((which) => ({
        ...askRow(ids, which),
        last_reply: null,
      })),
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "length", pointer: "/open_asks" },
    ...ASK_COMPARE("/open_asks/0"),
    ...ASK_COMPARE("/open_asks/1"),
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    ...ASK_MINTED("/open_asks/0"),
    ...ASK_MINTED("/open_asks/1"),
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const keyboardAsksIssueAsks = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-issue-asks",
  answer: (ids) =>
    issueAsks(
      (["older", "newest"] as const).map((which) => ({ ...askRow(ids, which), last_reply: null }))
    ),
  compare: [{ kind: "length", pointer: "" }, ...ASK_COMPARE("/0"), ...ASK_COMPARE("/1")],
  minted: [...ASK_MINTED("/0"), ...ASK_MINTED("/1")],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all" },
});

/** The Conversation's read of the questions, each with its thread. */
export const keyboardAsksIssueAskThreads = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-issue-ask-threads",
  answer: (ids) =>
    issueAsks(
      (["older", "newest"] as const).map((which) => ({
        ...askRow(ids, which),
        last_reply: null,
        thread: thread(which),
      }))
    ),
  compare: [
    { kind: "length", pointer: "" },
    ...ASK_COMPARE("/0"),
    { kind: "length", pointer: "/0/thread/followers" },
    ...ASK_COMPARE("/1"),
    { kind: "length", pointer: "/1/thread/followers" },
  ],
  minted: [
    ...ASK_MINTED("/0"),
    "/0/thread/followers/0/since",
    ...ASK_MINTED("/1"),
    "/1/thread/followers/0/since",
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all", thread: "1" },
});

/** The question the issue page opens on: the newest, the row the Inbox had in hand. */
export const keyboardAsksAsk = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-ask",
  answer: (ids) => askThread({ ask: askRow(ids, "newest"), ...thread("newest") }),
  compare: [...ASK_COMPARE("/ask"), { kind: "length", pointer: "/followers" }],
  minted: [...ASK_MINTED("/ask"), "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.newestAskId}`,
});

/** The issue's first event, which the Conversation reads to know where its history starts. */
export const keyboardAsksIssueEventsFirst = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-issue-events-first",
  answer: (ids) =>
    issueEvents([
      {
        id: 2,
        issue_key: ids.issueKey,
        artifact_id: null,
        project: "CORE",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: ISSUE_CREATED,
        payload: { key: ids.issueKey, title: "Keyboard decision", status: "triage", needs: [] },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/issue_key" },
    { kind: "value", pointer: "/0/payload/needs" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
  query: { after: "0", limit: "1" },
});

/** The issue's latest event, the newest question's asking, which the Conversation reads to know
 *  where its history ends. */
export const keyboardAsksIssueEventsHead = defineGetEntry(keyboardAsksState, {
  id: "keyboard-asks-issue-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 4,
        issue_key: ids.issueKey,
        artifact_id: null,
        project: "CORE",
        seq: 3,
        type: "ask.opened",
        actor: SESSION,
        notify: false,
        created_at: QUESTIONS.newest.created,
        payload: {
          id: ids.newestAskId,
          issue_key: ids.issueKey,
          kind: "question",
          author: SESSION,
          question: "Newest ask",
          options: [
            { id: "b2", label: "Ship" },
            { id: "b3", label: "Hold" },
            { id: "b4", label: "Wait" },
          ],
          state: "open",
          answer: null,
        },
        trees: {
          "payload.question": displayTree("keyboard-newest-question"),
          "payload.options.0.label": displayTree("polish-option-ship"),
          "payload.options.1.label": displayTree("polish-option-hold"),
          "payload.options.2.label": displayTree("keyboard-option-wait"),
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/payload/id" },
    { kind: "value", pointer: "/0/trees/payload.question" },
    { kind: "value", pointer: "/0/trees/payload.options.0.label" },
    { kind: "value", pointer: "/0/trees/payload.options.1.label" },
    { kind: "value", pointer: "/0/trees/payload.options.2.label" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
  query: { limit: "1", order: "desc" },
});

const BOARD_CREATED = {
  alpha: ["2026-12-04T17:58:07.717204Z", "2026-12-04T17:58:07.728188Z"],
  bravo: ["2026-12-04T17:58:07.731409Z", "2026-12-04T17:58:07.743337Z"],
  charlie: ["2026-12-04T17:58:07.745837Z", "2026-12-04T17:58:07.757026Z"],
  delta: ["2026-12-04T17:58:07.759825Z", "2026-12-04T17:58:07.770737Z"],
  echo: ["2026-12-04T17:58:07.773493Z", "2026-12-04T17:58:07.783537Z"],
  foxtrot: ["2026-12-04T17:58:07.786349Z", "2026-12-04T17:58:07.796899Z"],
} as const;

/** The six cards in the order the project lists them, by rank: the order they were made in. */
const BOARD_ROWS = [
  { name: "alpha", title: "Alpha", status: "todo", rank: "U" },
  { name: "bravo", title: "Bravo", status: "todo", rank: "V" },
  { name: "charlie", title: "Charlie", status: "todo", rank: "W" },
  { name: "delta", title: "Delta", status: "in_progress", rank: "X" },
  { name: "echo", title: "Echo", status: "retro", rank: "Y" },
  { name: "foxtrot", title: "Foxtrot", status: "retro", rank: "Z" },
] as const;

function boardIssues(ids: IdMap) {
  return issuesList(
    BOARD_ROWS.map(({ name, title, status, rank }) =>
      issueSummary({
        key: ids[name],
        title,
        status,
        rank,
        created_at: BOARD_CREATED[name][0],
        updated_at: BOARD_CREATED[name][1],
        last_seq: 2,
        primary_artifact_id: ids[`${name}SpecId`],
      })
    )
  );
}

/** What the board reads of each card: its key and title, which name it, and the status that
 *  places it in its column. */
const BOARD_COMPARE = [
  { kind: "length", pointer: "" },
  ...BOARD_ROWS.flatMap(
    (_, place) =>
      [
        { kind: "value", pointer: `/${place}/key` },
        { kind: "value", pointer: `/${place}/title` },
        { kind: "value", pointer: `/${place}/status` },
        { kind: "value", pointer: `/${place}/needs` },
      ] as const
  ),
] as const;

const BOARD_MINTED = BOARD_ROWS.flatMap((_, place) => [
  `/${place}/created_at`,
  `/${place}/updated_at`,
]);

/** Every issue of the project, which the board reads for its Done rail. */
export const keyboardBoardIssues = defineGetEntry(keyboardBoardState, {
  id: "keyboard-board-issues",
  answer: boardIssues,
  compare: BOARD_COMPARE,
  minted: BOARD_MINTED,
  path: "/api/v1/issues",
  query: { project: "CORE" },
});

/** The project's open issues: the same six, since none is closed. */
export const keyboardBoardOpenIssues = defineGetEntry(keyboardBoardState, {
  id: "keyboard-board-open-issues",
  answer: boardIssues,
  compare: BOARD_COMPARE,
  minted: BOARD_MINTED,
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project's Inbox, which its page reads: no question is open in it. */
export const keyboardBoardProjectInbox = defineGetEntry(keyboardBoardState, {
  id: "keyboard-board-project-inbox",
  answer: () => inbox(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/inbox",
  query: { project: "CORE" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardBoardProjectAsksWaitingCount = defineGetEntry(keyboardBoardState, {
  id: "keyboard-board-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

export const keyboardInventory: readonly InventoryEntry[] = [
  keyboardChordSessionAskCounts,
  keyboardAsksProjects,
  keyboardAsksInbox,
  keyboardAsksAsksWaitingCount,
  keyboardAsksAgentStates,
  keyboardAsksIssue,
  keyboardAsksIssueAsks,
  keyboardAsksIssueAskThreads,
  keyboardAsksAsk,
  keyboardAsksIssueEventsFirst,
  keyboardAsksIssueEventsHead,
  keyboardBoardIssues,
  keyboardBoardOpenIssues,
  keyboardBoardProjectInbox,
  keyboardBoardProjectAsksWaitingCount,
];
