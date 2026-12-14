/** Inventory entries for `e2e/keyboard-inbox.stub.e2e.ts`: each state's Inbox and project, the
 *  asks part of its Inbox number and the state of the session its rows name, the subscribers each
 *  question's card reads, the people the assignee filter offers, the issue and spec a hover over
 *  the plain Inbox reads, the reading pane's approval document, and the bulk snooze's refusals.
 *
 *  The refusals are the server's own: the first marked ask's snooze on a session
 *  `POST /auth/logout` signed out is `401 NO_IDENTITY` "unauthorized", and a snooze of an ask the
 *  server does not hold is `404 NOT_FOUND` "no ask <id>". Both requests carry the body the page's
 *  "Tomorrow" sends (`web/src/features/inbox/snooze.ts`), a moment ahead of the state, so neither is
 *  the `400 SNOOZE_INPUT` of a moment that has passed.
 *
 *  `CORE-1`'s and `CORE-2`'s empty subscribers are the theme and inbox-grouping families' entries,
 *  and the project holding two open asks is the keyboard family's, which name no id of a state. */
import { SNOOZE_PRESETS } from "../../../../web/src/features/inbox/snooze";
import { agentStates } from "../builders/agents";
import { artifact, artifactText, artifactVersion } from "../builders/artifacts";
import { asksWaitingCount, snoozeAskMissing, snoozeAskSignedOut } from "../builders/asks";
import { inbox } from "../builders/inbox";
import { issueDetail, issueSubscribers } from "../builders/issues";
import { projects } from "../builders/projects";
import { users } from "../builders/users";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import {
  keyboardInboxAgentFilterState,
  keyboardInboxAnsweringState,
  keyboardInboxAssigneeState,
  keyboardInboxPaneState,
  keyboardInboxState,
  keyboardInboxTwinsState,
  keyboardInboxUnknownAsksState,
  OTHER_AGENT,
} from "../states/keyboard-inbox";
import { textWithTree } from "../trees";
import {
  type AnswerComparison,
  defineHttpEntry,
  type IdMap,
  type InventoryEntry,
  type StateDefinition,
} from "../types";
import {
  alice,
  approvalRow,
  askRowCompare,
  askRowMinted,
  openQuestion,
  sessionAuthor,
} from "./inbox-shapes";

const SESSION = sessionAuthor("e2e-keyboard-inbox");

/** What a list of `count` Inbox rows is read for: its length and each row's ask. */
function rowsCompare(count: number): [AnswerComparison, ...AnswerComparison[]] {
  return [
    { kind: "length", pointer: "" },
    ...Array.from({ length: count }, (_, at) => askRowCompare(at)).flat(),
  ];
}

function rowsMinted(count: number): string[] {
  return Array.from({ length: count }, (_, at) => askRowMinted(at)).flat();
}

/** No one subscribed to an issue whose question's card reads its subscribers. */
function noSubscribers<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  id: string,
  key: string
) {
  return defineGetEntry(state, {
    id,
    answer: () => issueSubscribers(),
    compare: [{ kind: "length", pointer: "" }],
    path: `/api/v1/issues/${key}/subscribers`,
  });
}

/** The asks part of the sidebar's Inbox number: `count` open asks wait on the reader. */
function asksWaiting<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  id: string,
  count: number
) {
  return defineGetEntry(state, {
    id,
    answer: () => asksWaitingCount({ count }),
    compare: [{ kind: "value", pointer: "/count" }],
    path: "/api/v1/me/asks/waiting-count",
  });
}

/** The state of `sessions`, which asked the rows that name them: no session is listed. */
function noSessionStates<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  id: string,
  sessions: string | readonly string[]
) {
  return defineGetEntry(state, {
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

/** The body the page's "Tomorrow" sends for every marked ask, worked out when the request goes:
 *  nine in the morning of the day after, a moment ahead of the state. */
function tomorrow(): { snoozed_until: string } {
  const preset = SNOOZE_PRESETS.find(({ id }) => id === "tomorrow");
  if (preset === undefined) throw new Error("the Snooze menu offers no Tomorrow");
  return { snoozed_until: preset.until(new Date()) };
}

// --- keyboard-inbox: the plain Inbox of three asks ---

const PLAIN = {
  projectCreated: "2026-12-04T17:57:35.316432Z",
  firstCreated: "2026-12-04T17:57:35.320339Z",
  firstSpecCreated: "2026-12-04T17:57:35.320845Z",
  asks: {
    first: { created: "2026-12-04T17:57:35.330155Z", openedEvent: 3 },
    second: { created: "2026-12-04T17:57:35.351274Z", openedEvent: 5 },
    third: { created: "2026-12-04T17:57:35.371255Z", openedEvent: 7 },
  },
} as const;

/** The reader's Inbox: the newest ask first, as the server orders three of one priority that wait
 *  on the reader, so the bulk snooze rows mark `CORE-3`'s and then `CORE-2`'s. */
export const keyboardInboxInbox = defineGetEntry(keyboardInboxState, {
  id: "keyboard-inbox-inbox",
  answer: (ids) =>
    inbox([
      openQuestion({
        id: ids.thirdAskId,
        issueKey: ids.thirdKey,
        title: "Third",
        question: "keyboard-inbox-third-question",
        author: SESSION,
        created: PLAIN.asks.third.created,
        openedEvent: PLAIN.asks.third.openedEvent,
      }),
      openQuestion({
        id: ids.secondAskId,
        issueKey: ids.secondKey,
        title: "Second",
        question: "keyboard-inbox-second-question",
        author: SESSION,
        created: PLAIN.asks.second.created,
        openedEvent: PLAIN.asks.second.openedEvent,
      }),
      openQuestion({
        id: ids.firstAskId,
        issueKey: ids.firstKey,
        title: "First",
        question: "keyboard-inbox-first-question",
        author: SESSION,
        created: PLAIN.asks.first.created,
        openedEvent: PLAIN.asks.first.openedEvent,
      }),
    ]),
  compare: rowsCompare(3),
  minted: rowsMinted(3),
  path: "/api/v1/inbox",
});

/** The one project, holding the three open asks; the twins' seed makes the same. */
export const keyboardInboxProjects = defineGetEntry(keyboardInboxState, {
  id: "keyboard-inbox-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 3,
        gated_steps: [],
        proven_sessions: false,
        created_at: PLAIN.projectCreated,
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

export const keyboardInboxThirdSubscribers = noSubscribers(
  keyboardInboxState,
  "keyboard-inbox-third-subscribers",
  "CORE-3"
);

/** The three asks wait on the reader. */
export const keyboardInboxAsksWaitingCount = asksWaiting(
  keyboardInboxState,
  "keyboard-inbox-asks-waiting-count",
  3
);

/** The session that asked the three asks. */
export const keyboardInboxAgentStates = noSessionStates(
  keyboardInboxState,
  "keyboard-inbox-agent-states",
  SESSION.id
);

/** The people the assignee filter's search offers: the two a reset signs in. */
export const keyboardInboxUsers = defineGetEntry(keyboardInboxState, {
  id: "keyboard-inbox-users",
  answer: () => users({ users: [{ login: "alice" }, { login: "bob" }] }),
  compare: [{ kind: "value", pointer: "/users" }],
  path: "/api/v1/users",
});

/** `CORE-1` as a hover over its row's issue reads it: its empty spec and its one open ask. */
export const keyboardInboxFirstIssue = defineGetEntry(keyboardInboxState, {
  id: "keyboard-inbox-first-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.firstKey,
      title: "First",
      created_by: alice,
      created_at: PLAIN.firstCreated,
      updated_at: PLAIN.asks.first.created,
      primary_artifact_id: ids.firstSpecId,
      last_seq: 2,
      artifacts: [
        artifact({
          id: ids.firstSpecId,
          issue_key: ids.firstKey,
          ref_key: `${ids.firstKey}/spec`,
          created_by: alice,
          created_at: PLAIN.firstSpecCreated,
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: PLAIN.firstCreated,
              size: 0,
            },
          ],
        }).body,
      ],
      open_asks: [
        {
          id: ids.firstAskId,
          issue_key: ids.firstKey,
          artifact_id: null,
          block_id: null,
          author: SESSION,
          kind: "question" as const,
          ...textWithTree("question", "keyboard-inbox-first-question"),
          multiple: false,
          urgency: "med" as const,
          anchor: null,
          state: "open" as const,
          opened_event_id: PLAIN.asks.first.openedEvent,
          created_at: PLAIN.asks.first.created,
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
          last_reply: null,
        },
      ],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/id" },
    { kind: "value", pointer: "/open_asks/0/question_tree" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    "/open_asks/0/created_at",
    "/open_asks/0/opened_event_id",
  ],
  path: (ids) => `/api/v1/issues/${ids.firstKey}`,
});

/** `CORE-1`'s spec as the hover reads it: empty, so it carries no tree. */
export const keyboardInboxFirstSpecText = defineGetEntry(keyboardInboxState, {
  id: "keyboard-inbox-first-spec-text",
  answer: () => artifactText({ unsettled: false, version: 1 }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.firstSpecId}/text`,
  headers: READS_ASKS,
});

/** The first marked ask's snooze, sent on alice's session after `POST /auth/logout` signed it
 *  out: the server's own words, which the bar names as the first reason. */
export const keyboardInboxSnoozeSignedOut = defineHttpEntry(keyboardInboxState, {
  id: "keyboard-inbox-snooze-signed-out",
  answer: () => snoozeAskSignedOut(),
  compare: [
    { kind: "value", pointer: "/code" },
    { kind: "value", pointer: "/error" },
  ],
  minted: [],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/asks/${ids.thirdAskId}/snooze`,
    body: tomorrow(),
    principal: { kind: "loggedOutUser", login: "alice" },
  }),
});

// --- keyboard-inbox-unknown-asks: the marked asks the server holds no ask for ---

/** A marked ask's snooze where the server holds no ask under its id. The words name the id, so
 *  only their type is compared; no row reads them. */
function snoozeMissing(id: string, which: "listedFirstAskId" | "listedSecondAskId") {
  return defineHttpEntry(keyboardInboxUnknownAsksState, {
    id,
    answer: (ids) => snoozeAskMissing({ error: `no ask ${ids[which]}` }),
    compare: [
      { kind: "value", pointer: "/code" },
      { kind: "type", pointer: "/error" },
    ],
    minted: [],
    request: (ids) => ({
      method: "PUT",
      path: `/api/v1/me/asks/${ids[which]}/snooze`,
      body: tomorrow(),
      principal: { kind: "user", login: "alice" },
    }),
  });
}

export const keyboardInboxSnoozeMissingFirst = snoozeMissing(
  "keyboard-inbox-snooze-missing-first",
  "listedFirstAskId"
);
export const keyboardInboxSnoozeMissingSecond = snoozeMissing(
  "keyboard-inbox-snooze-missing-second",
  "listedSecondAskId"
);

// --- keyboard-inbox-twins ---

/** The newest first: the lone ask, then the twins, the later of them first. */
export const keyboardInboxTwinsInbox = defineGetEntry(keyboardInboxTwinsState, {
  id: "keyboard-inbox-twins-inbox",
  answer: (ids) =>
    inbox([
      openQuestion({
        id: ids.aloneAskId,
        issueKey: ids.aloneKey,
        title: "Release checklist",
        question: "keyboard-palette-question",
        author: SESSION,
        created: "2026-12-04T17:57:36.183525Z",
        openedEvent: 6,
      }),
      openQuestion({
        id: ids.twinBAskId,
        issueKey: ids.twinsKey,
        title: "Two asks on one issue",
        question: "keyboard-inbox-twin-b-question",
        author: SESSION,
        created: "2026-12-04T17:57:36.164218Z",
        openedEvent: 4,
      }),
      openQuestion({
        id: ids.twinAAskId,
        issueKey: ids.twinsKey,
        title: "Two asks on one issue",
        question: "keyboard-inbox-twin-a-question",
        author: SESSION,
        created: "2026-12-04T17:57:36.153834Z",
        openedEvent: 3,
      }),
    ]),
  compare: rowsCompare(3),
  minted: rowsMinted(3),
  path: "/api/v1/inbox",
});

/** The lone ask and the twins wait on the reader. */
export const keyboardInboxTwinsAsksWaitingCount = asksWaiting(
  keyboardInboxTwinsState,
  "keyboard-inbox-twins-asks-waiting-count",
  3
);

/** The session that asked the three asks. */
export const keyboardInboxTwinsAgentStates = noSessionStates(
  keyboardInboxTwinsState,
  "keyboard-inbox-twins-agent-states",
  SESSION.id
);

// --- keyboard-inbox-assignee ---

/** Both asks, as the cleared filter lists them: Bob's, the newer, first. The filter narrows them
 *  by the issue's assignee and the person each waits on. */
export const keyboardInboxAssigneeInbox = defineGetEntry(keyboardInboxAssigneeState, {
  id: "keyboard-inbox-assignee-inbox",
  answer: (ids) =>
    inbox([
      openQuestion({
        id: ids.hiddenAskId,
        issueKey: ids.theirsKey,
        title: "Bob answers this",
        question: "keyboard-inbox-hold-question",
        author: SESSION,
        created: "2026-12-04T17:57:36.97562Z",
        openedEvent: 7,
        assignee: "bob",
        person: "bob",
      }),
      openQuestion({
        id: ids.mineAskId,
        issueKey: ids.mineKey,
        title: "Mine to answer",
        question: "keyboard-palette-question",
        author: SESSION,
        created: "2026-12-04T17:57:36.951134Z",
        openedEvent: 4,
      }),
    ]),
  compare: [
    ...rowsCompare(2),
    { kind: "value", pointer: "/0/issue/assignee" },
    { kind: "value", pointer: "/0/waiting_on_person" },
    { kind: "value", pointer: "/1/issue/assignee" },
    { kind: "value", pointer: "/1/waiting_on_person" },
  ],
  minted: rowsMinted(2),
  path: "/api/v1/inbox",
});

/** The reader's own ask waits on the reader; Bob's waits on Bob. */
export const keyboardInboxAssigneeAsksWaitingCount = asksWaiting(
  keyboardInboxAssigneeState,
  "keyboard-inbox-assignee-asks-waiting-count",
  1
);

/** The session that asked both asks. */
export const keyboardInboxAssigneeAgentStates = noSessionStates(
  keyboardInboxAssigneeState,
  "keyboard-inbox-assignee-agent-states",
  SESSION.id
);

// --- keyboard-inbox-agent-filter ---

/** The session's ask, the newer, first; the other agent's after it, which the `?agent=` chip
 *  keeps by its author. */
export const keyboardInboxAgentFilterInbox = defineGetEntry(keyboardInboxAgentFilterState, {
  id: "keyboard-inbox-agent-filter-inbox",
  answer: (ids) =>
    inbox([
      openQuestion({
        id: ids.fromSessionAskId,
        issueKey: ids.issueKey,
        title: "Two agents, one issue",
        question: "keyboard-palette-question",
        author: SESSION,
        created: "2026-12-04T17:57:37.912575Z",
        openedEvent: 5,
      }),
      openQuestion({
        id: ids.fromOtherAskId,
        issueKey: ids.issueKey,
        title: "Two agents, one issue",
        question: "keyboard-inbox-other-agent-question",
        author: sessionAuthor(OTHER_AGENT.actor.id),
        created: "2026-12-04T17:57:37.89959Z",
        openedEvent: 4,
      }),
    ]),
  compare: [
    ...rowsCompare(2),
    { kind: "value", pointer: "/0/author" },
    { kind: "value", pointer: "/1/author" },
  ],
  minted: rowsMinted(2),
  path: "/api/v1/inbox",
});

/** Both agents' asks wait on the reader. */
export const keyboardInboxAgentFilterAsksWaitingCount = asksWaiting(
  keyboardInboxAgentFilterState,
  "keyboard-inbox-agent-filter-asks-waiting-count",
  2
);

/** The other agent, whose ask the `?agent=` chip keeps. */
export const keyboardInboxAgentFilterAgentStates = noSessionStates(
  keyboardInboxAgentFilterState,
  "keyboard-inbox-agent-filter-agent-states",
  OTHER_AGENT.actor.id
);

/** Both agents, once the filter is removed and the session's ask is listed too. */
export const keyboardInboxAgentFilterAgentStates2 = noSessionStates(
  keyboardInboxAgentFilterState,
  "keyboard-inbox-agent-filter-agent-states-2",
  [SESSION.id, OTHER_AGENT.actor.id]
);

// --- keyboard-inbox-answering ---

/** The question with options, the newer, first; the one to mark after it. */
export const keyboardInboxAnsweringInbox = defineGetEntry(keyboardInboxAnsweringState, {
  id: "keyboard-inbox-answering-inbox",
  answer: (ids) =>
    inbox([
      {
        ...openQuestion({
          id: ids.answeringAskId,
          issueKey: ids.answeringKey,
          title: "Answering",
          question: "keyboard-inbox-way-question",
          author: SESSION,
          created: "2026-12-04T17:57:39.523694Z",
          openedEvent: 5,
        }),
        options: [
          { id: "b2", ...textWithTree("label", "polish-option-ship") },
          { id: "b3", ...textWithTree("label", "polish-option-hold") },
        ],
      },
      openQuestion({
        id: ids.markedAskId,
        issueKey: ids.markedKey,
        title: "Marked",
        question: "keyboard-inbox-release-question",
        author: SESSION,
        created: "2026-12-04T17:57:39.504255Z",
        openedEvent: 3,
      }),
    ]),
  compare: [
    ...rowsCompare(2),
    { kind: "length", pointer: "/0/options" },
    { kind: "value", pointer: "/0/options/0/label_tree" },
    { kind: "value", pointer: "/0/options/1/label_tree" },
  ],
  minted: rowsMinted(2),
  path: "/api/v1/inbox",
});

/** Both questions wait on the reader. */
export const keyboardInboxAnsweringAsksWaitingCount = asksWaiting(
  keyboardInboxAnsweringState,
  "keyboard-inbox-answering-asks-waiting-count",
  2
);

/** The session that asked both questions. */
export const keyboardInboxAnsweringAgentStates = noSessionStates(
  keyboardInboxAnsweringState,
  "keyboard-inbox-answering-agent-states",
  SESSION.id
);

// --- keyboard-inbox-pane ---

const PANE = {
  projectCreated: "2026-12-04T17:57:40.815274Z",
  specCreated: "2026-12-04T17:57:40.833451Z",
  approvalCreated: "2026-12-04T17:57:40.857004Z",
  cardCreated: "2026-12-04T17:57:40.878688Z",
} as const;

/** The approval request first, on the issue at the higher priority; the card's question after. */
export const keyboardInboxPaneInbox = defineGetEntry(keyboardInboxPaneState, {
  id: "keyboard-inbox-pane-inbox",
  answer: (ids) =>
    inbox([
      {
        ...approvalRow({
          id: ids.approvalAskId,
          issueKey: ids.approvalKey,
          title: "Ledger handover",
          specId: ids.specId,
          question: "keyboard-inbox-approval-question",
          created: PANE.approvalCreated,
          openedEvent: 4,
          sessionId: SESSION.id,
          priority: 0,
        }),
        approval_artifact: { project: "PANE", slug: "spec", name: "spec.md", primary: true },
      },
      {
        ...openQuestion({
          id: ids.cardAskId,
          issueKey: ids.cardKey,
          title: "Retry budget",
          question: "keyboard-inbox-retry-question",
          author: SESSION,
          created: PANE.cardCreated,
          openedEvent: 7,
          priority: 1,
        }),
        options: [
          { id: "b2", ...textWithTree("label", "inbox-drawer-option-yes") },
          { id: "b3", ...textWithTree("label", "inbox-drawer-option-no") },
        ],
      },
    ]),
  compare: [
    ...rowsCompare(2),
    { kind: "value", pointer: "/0/approval/artifact_id" },
    { kind: "value", pointer: "/0/options/0/label_tree" },
    { kind: "value", pointer: "/0/options/0/description_tree" },
    { kind: "value", pointer: "/0/options/1/label_tree" },
    { kind: "value", pointer: "/0/options/1/description_tree" },
    { kind: "value", pointer: "/1/options/0/label_tree" },
    { kind: "value", pointer: "/1/options/1/label_tree" },
  ],
  minted: rowsMinted(2),
  path: "/api/v1/inbox",
});

export const keyboardInboxPaneProjects = defineGetEntry(keyboardInboxPaneState, {
  id: "keyboard-inbox-pane-projects",
  answer: () =>
    projects([
      {
        key: "PANE",
        name: "Pane keyboard",
        open_asks: 2,
        gated_steps: [],
        proven_sessions: false,
        created_at: PANE.projectCreated,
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

export const keyboardInboxPaneApprovalSubscribers = noSubscribers(
  keyboardInboxPaneState,
  "keyboard-inbox-pane-approval-subscribers",
  "PANE-1"
);

export const keyboardInboxPaneCardSubscribers = noSubscribers(
  keyboardInboxPaneState,
  "keyboard-inbox-pane-card-subscribers",
  "PANE-2"
);

/** The approval request and the question wait on the reader. */
export const keyboardInboxPaneAsksWaitingCount = asksWaiting(
  keyboardInboxPaneState,
  "keyboard-inbox-pane-asks-waiting-count",
  2
);

/** The session that asked the approval request and the question. */
export const keyboardInboxPaneAgentStates = noSessionStates(
  keyboardInboxPaneState,
  "keyboard-inbox-pane-agent-states",
  SESSION.id
);

/** The handover's spec as the pane reads it once its selection settles on the approval request:
 *  one version, awaiting its first approval, read only after the pane's 200 ms settle
 *  (`PaneDocument.tsx#DOCUMENT_SETTLE_MS`). */
export const keyboardInboxPaneSpec = defineGetEntry(keyboardInboxPaneState, {
  id: "keyboard-inbox-pane-spec",
  answer: (ids) =>
    artifact({
      id: ids.specId,
      issue_key: ids.approvalKey,
      project: "PANE",
      ref_key: `${ids.approvalKey}/spec`,
      created_by: alice,
      created_at: PANE.specCreated,
      versions: [
        {
          number: 1,
          named: false,
          summary: null,
          authors: [alice],
          created_at: PANE.specCreated,
          size: 6169,
        },
      ],
      approval: {
        state: "awaiting",
        latest_version: 1,
        carries_version: null,
        ask_id: ids.approvalAskId,
        requested_by: SESSION,
        waiting_on: "human",
      },
    }),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "length", pointer: "/versions" },
    { kind: "value", pointer: "/approval/state" },
    { kind: "value", pointer: "/approval/latest_version" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.specId}`,
});

/** The version the request names, the 80 paragraphs that run past the pane's foot. */
export const keyboardInboxPaneSpecVersion1 = defineGetEntry(keyboardInboxPaneState, {
  id: "keyboard-inbox-pane-spec-version-1",
  answer: () =>
    artifactVersion({
      ...textWithTree("markdown", "keyboard-inbox-handover-version"),
      number: 1,
      named: false,
      summary: null,
      authors: [alice],
      created_at: PANE.specCreated,
      size: 6169,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/number" },
  ],
  minted: ["/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/versions/1`,
});

export const keyboardInboxInventory: readonly InventoryEntry[] = [
  keyboardInboxInbox,
  keyboardInboxProjects,
  keyboardInboxThirdSubscribers,
  keyboardInboxAsksWaitingCount,
  keyboardInboxAgentStates,
  keyboardInboxUsers,
  keyboardInboxFirstIssue,
  keyboardInboxFirstSpecText,
  keyboardInboxSnoozeSignedOut,
  keyboardInboxSnoozeMissingFirst,
  keyboardInboxSnoozeMissingSecond,
  keyboardInboxTwinsInbox,
  keyboardInboxTwinsAsksWaitingCount,
  keyboardInboxTwinsAgentStates,
  keyboardInboxAssigneeInbox,
  keyboardInboxAssigneeAsksWaitingCount,
  keyboardInboxAssigneeAgentStates,
  keyboardInboxAgentFilterInbox,
  keyboardInboxAgentFilterAsksWaitingCount,
  keyboardInboxAgentFilterAgentStates,
  keyboardInboxAgentFilterAgentStates2,
  keyboardInboxAnsweringInbox,
  keyboardInboxAnsweringAsksWaitingCount,
  keyboardInboxAnsweringAgentStates,
  keyboardInboxPaneInbox,
  keyboardInboxPaneProjects,
  keyboardInboxPaneApprovalSubscribers,
  keyboardInboxPaneCardSubscribers,
  keyboardInboxPaneAsksWaitingCount,
  keyboardInboxPaneAgentStates,
  keyboardInboxPaneSpec,
  keyboardInboxPaneSpecVersion1,
];
