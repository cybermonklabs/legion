/** Inventory entries of the layout families' state (`states/layout-stress.ts`) for the stress
 *  issue's page beside its detail (`layout-stress-issue`, in `layout-stress.ts`): the Conversation
 *  the page opens on, its asks and their threads, the reader's own state on the issue, and the
 *  shell's reads that only this page makes (the priorities, the architecture source).
 *
 *  Each answer is built from what the state writes: the questions, options and titles of
 *  `e2e/layout-seed-texts.ts` and `e2e/review-seed-texts.ts`, mapped through the builders. A time,
 *  an event's number, a count the server derives and the fake Envoy's clock are the fixed run's,
 *  and a time or the clock is `minted`, not compared. */
import {
  AGED_PRIORITY_TITLE,
  ARCHITECTURE_REPO,
  COMPONENTS,
  PULL_TABLE_QUESTION,
  SECOND_PRIORITY_TITLE,
  STRESS_ROUTE,
  TABLE_OPTIONS,
} from "../../../layout-seed-texts";
import { priorities as corpusPriorities, WORK, type WorkName } from "../../../review-seed-texts";
import { askThread, issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { meReplies } from "../builders/inbox";
import {
  issueEvents,
  issueHandoffs,
  issueMessages,
  issueSubscribers,
  meState,
} from "../builders/issues";
import { architectureSources, priorities } from "../builders/projects";
import { referenceQuestions } from "../builders/references";
import type { AnswerBody } from "../contract";
import { defineGetEntry, deriveCommentThreadPage } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import { displayTree, type StubTreeName, textWithTree } from "../trees";
import type { AnswerComparison, IdMap, InventoryEntry } from "../types";
import {
  agentStatesEntry,
  alice,
  at,
  each,
  FIXED,
  places,
  seedSession,
  sessionAuthor,
  signIn,
  stress,
  trees,
} from "./layout-stress";

// --- The issue's asks ----------------------------------------------------------------------

/** The thread of an ask on the stress issue: the claimant and the route nobody holds. */
const askThreadOf = (extra: Record<string, unknown> = {}) => ({
  replies: [],
  edits: [],
  answers: [],
  followers: [],
  claimant: stress(0).session_id,
  route: STRESS_ROUTE,
  route_status: "no_holder" as const,
  route_holder: null,
  route_status_reason: null,
  ...extra,
});

/** The spec decision's ask, which waits on the reader. */
const signInAsk = (ids: IdMap) => ({
  id: ids.askCore1,
  issue_key: "CORE-1",
  artifact_id: null,
  block_id: ids.specCore1Block2,
  block_artifact: { id: ids.specCore1, slug: "spec", primary: true },
  author: alice,
  kind: "question" as const,
  ...signIn(),
  multiple: false,
  urgency: "high" as const,
  anchor: null,
  state: "open" as const,
  opened_event_id: 11,
  created_at: at("17:56:28.927361"),
  referenced_by_count: 0,
  revision: 1,
  edited_at: null,
  asked_of: null,
  asked_of_by: null,
  asked_of_at: null,
  waiting_on: "human" as const,
  waiting_on_person: "alice",
  answer: null,
});

/** When the lane asked its code owner the table question, and when the reader answered it. */
const TABLE_ASKED = at("17:56:30.53144");
export const TABLE_ANSWERED = at("17:56:30.550467");

/** The table question's answer: the first option, chosen by the reader. */
const tableAnswer = () => ({
  user: "alice",
  selected: [TABLE_OPTIONS[0] ?? ""],
  text: null,
  at: TABLE_ANSWERED,
  selected_trees: [displayTree("issue-header-layout-table-option-1")],
});

const tableOptions = () =>
  TABLE_OPTIONS.map((_, index) => ({
    id: `b${index + 2}`,
    ...textWithTree("label", `issue-header-layout-table-option-${index + 1}` as StubTreeName),
  }));

/** The question a lane put to its code owner, whose table is wider than a phone; answered. */
const tableAsk = (ids: IdMap) => ({
  id: ids.tableAskCore1,
  issue_key: "CORE-1",
  artifact_id: null,
  block_id: null,
  author: sessionAuthor(stress(2)),
  kind: "question" as const,
  ...textWithTree("question", "issue-header-layout-table-question"),
  multiple: false,
  urgency: "low" as const,
  anchor: null,
  state: "answered" as const,
  opened_event_id: 163,
  created_at: TABLE_ASKED,
  referenced_by_count: 0,
  revision: 2,
  edited_at: null,
  asked_of: null,
  asked_of_by: null,
  asked_of_at: null,
  waiting_on_person: "alice",
  options: tableOptions(),
  answer: { id: "b5", ...tableAnswer() },
});

/** The issue's two asks, in the order they were opened, as its asks list and Conversation read
 *  them; `thread` adds each one's thread. */
const asksAnswer = (ids: IdMap, thread: boolean) =>
  issueAsks([
    {
      ...signInAsk(ids),
      last_reply: null,
      ...(thread ? { thread: askThreadOf() } : {}),
    },
    {
      ...tableAsk(ids),
      last_reply: null,
      ...(thread
        ? {
            thread: askThreadOf({
              answers: [tableAnswer()],
              followers: [{ session_id: stress(2).session_id, since: TABLE_ASKED }],
            }),
          }
        : {}),
    },
  ]);

const askComparisons = (thread: boolean): [AnswerComparison, ...AnswerComparison[]] => [
  { kind: "length", pointer: "" },
  ...each(asksAnswer(FIXED, thread).body, "/*/state", "value"),
  ...each(asksAnswer(FIXED, thread).body, "/*/urgency", "value"),
  ...each(asksAnswer(FIXED, thread).body, "/*/answer/selected", "value"),
  ...trees(asksAnswer(FIXED, thread).body),
];

export const layoutStressIssueAsks = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-asks",
  answer: (ids) => asksAnswer(ids, false),
  compare: askComparisons(false),
  minted: [
    ...places(asksAnswer(FIXED, false).body, "/*/created_at"),
    ...places(asksAnswer(FIXED, false).body, "/*/opened_event_id"),
    "/1/answer/at",
  ],
  path: "/api/v1/issues/CORE-1/asks",
  query: { state: "all" },
});

export const layoutStressIssueAskThreads = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-ask-threads",
  answer: (ids) => asksAnswer(ids, true),
  compare: [
    ...askComparisons(true),
    ...each(asksAnswer(FIXED, true).body, "/*/thread/route", "value"),
    ...each(asksAnswer(FIXED, true).body, "/*/thread/claimant", "value"),
    ...each(asksAnswer(FIXED, true).body, "/*/thread/followers", "length"),
  ],
  minted: [
    ...places(asksAnswer(FIXED, true).body, "/*/created_at"),
    ...places(asksAnswer(FIXED, true).body, "/*/opened_event_id"),
    "/1/answer/at",
    "/1/thread/answers/0/at",
    "/1/thread/followers/0/since",
  ],
  path: "/api/v1/issues/CORE-1/asks",
  query: { state: "all", thread: "1" },
});

const askThreadAnswer = (ids: IdMap) => askThread({ ask: signInAsk(ids), ...askThreadOf() });

/** The spec decision's ask with its thread, which the Conversation's ask card reads. */
export const layoutStressIssueAsk = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-ask",
  answer: askThreadAnswer,
  compare: [
    { kind: "value", pointer: "/ask/state" },
    { kind: "value", pointer: "/claimant" },
    { kind: "value", pointer: "/route" },
    { kind: "value", pointer: "/route_status" },
    ...trees(askThreadAnswer(FIXED).body),
  ],
  minted: ["/ask/created_at", "/ask/opened_event_id"],
  path: (ids) => `/api/v1/asks/${ids.askCore1}`,
});

/** Which asks of the spec its ask block holds: the one spec decision, read by the spec and by the
 *  answered ask's reference. */
const specQuestions = (ids: IdMap) =>
  referenceQuestions({
    document: ids.specCore1,
    questions: [
      {
        block_id: ids.specCore1Block2,
        ask: ids.askCore1,
        reference: `dispatch://CORE-1/ask/${ids.askCore1}`,
      },
    ],
  });

export const layoutStressIssueSpecQuestions = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-spec-questions",
  answer: specQuestions,
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/references/questions",
  query: (ids) => ({ id: ids.specCore1, kind: "artifact" }),
});

export const layoutStressIssueTableQuestions = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-table-questions",
  answer: specQuestions,
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/references/questions",
  query: (ids) => ({ id: ids.tableAskCore1, kind: "ask" }),
});

// --- The Conversation ----------------------------------------------------------------------

/** One event of the stress issue's log, by its number on the issue (`seq`) and in the server's
 *  whole log (`id`), carrying the fields of its payload the Activity tab's line reads. */
const event = (
  id: number,
  seq: number,
  type: string,
  actor: AnswerBody<"/api/v1/issues/{key}/events", "GET", 200>[number]["actor"],
  createdAt: string,
  payload: Record<string, unknown>,
  extra: { notify?: boolean; trees?: Record<string, unknown> } = {}
) => ({
  id,
  issue_key: "CORE-1",
  artifact_id: null,
  project: "CORE",
  seq,
  type,
  actor,
  notify: extra.notify ?? true,
  created_at: createdAt,
  payload,
  ...(extra.trees === undefined ? {} : { trees: extra.trees }),
});

/** A payload as an event carries it: its texts' trees stand in the event's `trees` map, never
 *  beside the texts. */
const withoutTrees = (value: object): Record<string, unknown> =>
  JSON.parse(JSON.stringify(value), (key, entry) => (key.endsWith("_tree") ? undefined : entry));

/** The trees of an ask event's question and options. */
const askTrees = (question: StubTreeName, options: readonly StubTreeName[][]) => ({
  "payload.question": displayTree(question),
  ...Object.fromEntries(
    options.flatMap((names, index) =>
      names.map((name, part) => [
        `payload.options.${index}.${part === 0 ? "label" : "description"}`,
        displayTree(name),
      ])
    )
  ),
});

const SIGN_IN_TREES = askTrees("layout-stress-sign-in-question", [
  ["layout-stress-sign-in-cookie", "layout-stress-sign-in-cookie-description"],
  ["layout-stress-sign-in-header", "layout-stress-sign-in-header-description"],
]);

const TABLE_TREES = askTrees(
  "issue-header-layout-table-question",
  TABLE_OPTIONS.map((_, index) => [`issue-header-layout-table-option-${index + 1}` as StubTreeName])
);

/** The table question as an ask event's payload carries it. */
const tablePayload = (ids: IdMap, answered: boolean) => ({
  id: ids.tableAskCore1,
  issue_key: "CORE-1",
  kind: "question",
  question: PULL_TABLE_QUESTION,
  options: TABLE_OPTIONS.map((label, index) => ({ id: `b${index + 2}`, label })),
  multiple: false,
  author: sessionAuthor(stress(2)),
  answer: answered ? { id: "b5", user: "alice", selected: [TABLE_OPTIONS[0]], text: null } : null,
});

/** The issue's first event: the review corpus's workflow issue, created under its first title. */
const firstEvent = () =>
  event(3, 1, "issue.created", alice, at("17:56:28.66456"), {
    key: "CORE-1",
    title: "Local testing workflow for Dispatch",
    status: "triage",
    needs: [],
  });

/** The issue's newest event: the reader's answer to the table question. */
const headEvent = (ids: IdMap) =>
  event(164, 21, "ask.answered", alice, TABLE_ANSWERED, tablePayload(ids, true), {
    trees: TABLE_TREES,
  });

/** The Conversation's unread boundary: the first event past the reader's read mark. The state
 *  holds the mark at the issue's head (`headSeqCore1`), and today's page draws the Conversation
 *  only once `me/state` has answered (`IssuePage.tsx`), so it asks after the head alone and the
 *  server holds nothing there. */
export const layoutStressIssueEventsAfterHead = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-events-after-head",
  answer: () => issueEvents([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/events",
  query: (ids) => ({ after: ids.headSeqCore1, limit: "1" }),
});

export const layoutStressIssueEventsHead = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-events-head",
  answer: (ids) => issueEvents([headEvent(ids)]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    ...trees(issueEvents([headEvent(FIXED)]).body),
  ],
  minted: ["/0/id", "/0/created_at"],
  path: "/api/v1/issues/CORE-1/events",
  query: { limit: "1", order: "desc" },
});

/** The issue's whole log, newest first, as the Activity tab reads it. */
const eventsAnswer = (ids: IdMap) => {
  const fileOf = (artifactId: string, name: string, number: number) => ({
    artifact: { id: artifactId, name, kind: "doc" },
    version: number,
  });
  const childMoved = (id: number, seq: number, created: string, child: number) =>
    event(id, seq, "child.status", alice, at(created), {
      child_key: `CORE-${6216 + child}`,
      from: "triage",
      // The seed moves the even children to work and the odd ones to the next queue.
      to: child % 2 === 0 ? "in_progress" : "todo",
    });
  return issueEvents([
    headEvent(ids),
    event(163, 20, "ask.opened", sessionAuthor(stress(2)), TABLE_ASKED, tablePayload(ids, false), {
      notify: false,
      trees: TABLE_TREES,
    }),
    event(
      162,
      19,
      "artifact.version",
      alice,
      at("17:56:30.519225"),
      { name: "verification.md", artifact_id: ids.verificationCore1, version: { number: 2 } },
      { notify: false }
    ),
    event(
      161,
      18,
      "issue.pull_request_attribution_changed",
      { kind: "system", id: "delivery-attribution" },
      at("17:56:30.511181"),
      {
        repo: "acme/layout-stress",
        number: 1,
        from: null,
        to: "CORE-1",
        source: "external_link",
        url: "https://github.com/acme/layout-stress/pull/1",
        reason: "the external link https://github.com/acme/layout-stress/pull/1 on CORE-1",
      },
      { notify: false }
    ),
    event(
      160,
      17,
      "result.recorded",
      { kind: "session", id: "e2e-seed" },
      at("17:56:30.50261"),
      {
        issue: "CORE-1",
        role: "",
        verdict: "pass",
        check_block_id: "c-routes",
        check_artifact_id: ids.verificationCore1,
        commit_sha: "a".repeat(39).concat("1"),
        result_id: ids.checkResultCore1,
      },
      { notify: false }
    ),
    childMoved(159, 16, "17:56:30.491396", 4),
    childMoved(156, 15, "17:56:30.470781", 3),
    childMoved(153, 14, "17:56:30.449549", 2),
    childMoved(150, 13, "17:56:30.429095", 1),
    event(
      147,
      12,
      "issue.claimed",
      sessionAuthor(stress(0)),
      at("17:56:30.408204"),
      {
        key: "CORE-1",
        claim: { actor: sessionAuthor(stress(0)), at: at("17:56:30.408204") },
        reason: "claimed",
        status: "in_progress",
      },
      { notify: false }
    ),
    event(145, 11, "issue.updated", alice, at("17:56:30.396031"), {
      key: "CORE-1",
      status: "in_progress",
      needs: [],
      changed: [
        "title",
        "parent",
        "labels",
        "route",
        "repo",
        "components",
        "advances",
        "external_links",
      ],
    }),
    event(94, 10, "issue.updated", alice, at("17:56:30.044091"), {
      key: "CORE-1",
      status: "in_progress",
      needs: [],
      changed: ["advances"],
    }),
    event(48, 9, "issue.updated", alice, at("17:56:29.562907"), {
      key: "CORE-1",
      status: "in_progress",
      needs: [],
      changed: ["labels", "route"],
    }),
    event(
      47,
      8,
      "artifact.created",
      seedSession,
      at("17:56:29.554537"),
      { ...fileOf(ids.choicesCore1, "choices.md", 1) },
      { notify: false }
    ),
    event(46, 7, "artifact.created", alice, at("17:56:29.534396"), {
      ...fileOf(ids.verificationCore1, "verification.md", 1),
    }),
    event(
      45,
      6,
      "artifact.approved",
      { kind: "session", id: "e2e-seed" },
      at("17:56:29.530481"),
      { kind: "plan_review", name: "plan.md", version: 1, artifact_id: ids.planCore1 },
      { notify: false }
    ),
    event(44, 5, "artifact.created", alice, at("17:56:29.519309"), {
      ...fileOf(ids.planCore1, "plan.md", 1),
    }),
    event(43, 4, "artifact.created", alice, at("17:56:29.510309"), {
      ...fileOf(ids.requirementsCore1, "requirements.md", 1),
    }),
    event(15, 3, "issue.updated", alice, at("17:56:28.974035"), {
      key: "CORE-1",
      status: "in_progress",
      needs: [],
      changed: ["status", "priority", "resolved_priority", "labels"],
    }),
    event(11, 2, "ask.opened", alice, at("17:56:28.927361"), withoutTrees(signInAsk(ids)), {
      trees: SIGN_IN_TREES,
    }),
    firstEvent(),
  ]);
};

export const layoutStressIssueEvents = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-events",
  answer: eventsAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(eventsAnswer(FIXED).body, "/*/seq", "value"),
    ...each(eventsAnswer(FIXED).body, "/*/type", "value"),
    ...each(eventsAnswer(FIXED).body, "/*/actor", "value"),
    ...each(eventsAnswer(FIXED).body, "/*/payload/needs", "value"),
    ...each(eventsAnswer(FIXED).body, "/*/payload/reason", "value"),
    ...trees(eventsAnswer(FIXED).body),
  ],
  minted: [
    ...places(eventsAnswer(FIXED).body, "/*/id"),
    ...places(eventsAnswer(FIXED).body, "/*/created_at"),
  ],
  path: "/api/v1/issues/CORE-1/events",
  query: { limit: "200", order: "desc" },
});

/** The Conversation's comments, handoffs and messages: the stress layer writes none on the issue. */
export const layoutStressIssueComments = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-comments",
  answer: () => issueComments(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/comments",
});

/** The Conversation's read of the same issue's comments, a page with no thread. */
export const layoutStressIssueCommentsPage = deriveCommentThreadPage(
  layoutStressState,
  layoutStressIssueComments,
  "layout-stress-issue-comments-page"
);

export const layoutStressIssueHandoffs = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-handoffs",
  answer: () => issueHandoffs(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/handoffs",
});

export const layoutStressIssueMessages = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-messages",
  answer: () => issueMessages(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/messages",
});

/** When the fake Envoy answered the subscribers' read, which it gives as each live session's
 *  `last_seen`. */
const SUBSCRIBERS_SEEN = 1796407046084;

/** The five sessions after the claimant follow the issue: the stress layer's architects. */
const subscribersAnswer = () =>
  issueSubscribers(
    [1, 2, 3, 4, 5].map((seat) => ({
      session_id: stress(seat).session_id,
      title: stress(seat).title,
      live: true,
      state: "live" as const,
      last_seen: SUBSCRIBERS_SEEN,
      topics: ["notifications.dispatch.issue.CORE-1.>"],
      removable: true,
    }))
  );

export const layoutStressIssueSubscribers = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-subscribers",
  answer: subscribersAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(subscribersAnswer().body, "/*/session_id", "value"),
    ...each(subscribersAnswer().body, "/*/title", "value"),
  ],
  minted: places(subscribersAnswer().body, "/*/last_seen"),
  path: "/api/v1/issues/CORE-1/subscribers",
});

/** No reply on the issue waits on the reader. */
export const layoutStressIssueReplies = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-replies",
  answer: () =>
    meReplies({ rows: [], total: 0, limit: 200, offset: 0, as_of: at("17:56:31.522725") }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: { issue: "CORE-1", limit: "200" },
});

/** The reader's read mark on the stress issue, at its head (the state makes it). */
const meStateAnswer = (ids: IdMap) =>
  meState({
    "CORE-1": { pinned: false, last_read_seq: Number(ids.headSeqCore1), dismissed: [], seq: 0 },
  });

export const layoutStressMeState = defineGetEntry(layoutStressState, {
  id: "layout-stress-me-state",
  answer: meStateAnswer,
  compare: [
    { kind: "value", pointer: "/CORE-1/last_read_seq" },
    { kind: "value", pointer: "/CORE-1/pinned" },
    { kind: "value", pointer: "/CORE-1/dismissed" },
  ],
  path: "/api/v1/me/state",
});

// --- The shell's reads on this page -------------------------------------------------------

/** A priority's id: its title as the server makes it one, words joined by hyphens. */
export const priorityId = (title: string): string =>
  title
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "");

/** Each priority's work: how many of its issues stand at each status, claimed and asking, and
 *  when the newest of them moved, as the server counts them from the issues the seeds wrote. */
type Work = [
  statuses: Partial<Record<string, number>>,
  claimed: number,
  asks: number,
  newest: string,
];

/** The priorities by rank: the review corpus's thirteen, the stress layer's aged one after the
 *  first, and its second last; each with its rank and work as the server gives them. */
const PRIORITY_ROWS: readonly (readonly [rank: string, work: Work])[] = [
  [
    "U",
    [
      {
        backlog: 1,
        icebox: 1,
        in_progress: 6,
        needs_review: 1,
        retro: 1,
        testing: 2,
        todo: 4,
        triage: 2,
      },
      4,
      2,
      "17:56:30.550467",
    ],
  ],
  ["UU", [{ in_progress: 1 }, 0, 0, "17:44:30.834576"]],
  ["V", [{ todo: 1, triage: 1 }, 0, 1, "17:56:30.129518"]],
  ["W", [{ in_progress: 1, testing: 1, triage: 1 }, 0, 1, "17:56:30.138808"]],
  ["X", [{ needs_review: 1, triage: 1 }, 0, 0, "17:56:30.143162"]],
  ["Y", [{ in_progress: 1, todo: 1 }, 0, 0, "17:56:30.152494"]],
  ["Z", [{ backlog: 1, in_progress: 1 }, 1, 0, "17:56:30.233119"]],
  ["a", [{ todo: 1 }, 0, 0, "17:56:30.165753"]],
  ["b", [{ in_progress: 1, retro: 1 }, 0, 0, "17:56:30.175313"]],
  ["c", [{ testing: 1 }, 0, 0, "17:56:30.179291"]],
  ["d", [{ todo: 1 }, 0, 0, "17:56:30.183028"]],
  ["e", [{ in_progress: 1 }, 0, 0, "17:56:30.187012"]],
  ["f", [{ needs_review: 1 }, 0, 0, "17:56:30.191302"]],
  ["g", [{ triage: 1 }, 0, 0, "17:56:30.195614"]],
  ["h", [{ in_progress: 3, todo: 2, triage: 1 }, 1, 1, "17:56:30.550467"]],
];

const STATUSES = [
  "backlog",
  "done",
  "icebox",
  "in_progress",
  "needs_review",
  "retro",
  "testing",
  "todo",
  "triage",
];

/** The corpus's priorities' titles and owners. Only those are read here: each description names
 *  issue keys the server assigns, so it is the text `texts.json` holds as the server stores it. */
const CORPUS = corpusPriorities(
  Object.fromEntries((Object.keys(WORK) as WorkName[]).map((name) => [name, name])) as Record<
    WorkName,
    string
  >
);

const prioritiesAnswer = () => {
  const stressPriority = (title: string) => ({ title, owner: "alice", description: "" });
  const written = [
    CORPUS[0],
    stressPriority(AGED_PRIORITY_TITLE),
    ...CORPUS.slice(1),
    stressPriority(SECOND_PRIORITY_TITLE),
  ];
  return priorities({
    priorities: written.map((priority, index) => {
      const [rank, [statuses, claimed, asks, newest]] = PRIORITY_ROWS[index] ?? [
        "",
        [{}, 0, 0, ""],
      ];
      // The corpus's first priority leads, and its others follow the aged one, so each corpus
      // priority's text is named by its place in the answer (the first by 1).
      const corpusAt = index === 0 ? 1 : index;
      const row = {
        id: priorityId(priority?.title ?? ""),
        title: priority?.title ?? "",
        owner: priority?.owner ?? "",
        rank,
        state: "live" as const,
        made_at: at("17:56:30.010141"),
        made_by: alice,
        work: {
          by_status: Object.fromEntries(STATUSES.map((status) => [status, statuses[status] ?? 0])),
          claimed,
          open_asks: asks,
          closed_last_7_days: 0,
          newest_event_at: at(newest),
        },
      };
      return priority === undefined || priority.description === ""
        ? { ...row, description: "" as const }
        : {
            ...row,
            ...textWithTree(
              "description",
              `issue-header-layout-priority-${corpusAt}` as StubTreeName
            ),
            description_tree_exact: true,
          };
    }),
    // The issue page draws neither list; the counts are the server's.
    work_under_no_priority: { count: 6, by_project: { CORE: 3, OPS: 3 }, issues: [] },
    priority_work_parked: { count: 3, by_priority: {}, issues: [] },
    empty: undefined,
  });
};

export const layoutStressPriorities = defineGetEntry(layoutStressState, {
  id: "layout-stress-priorities",
  answer: prioritiesAnswer,
  compare: [
    { kind: "length", pointer: "/priorities" },
    ...each(prioritiesAnswer().body, "/priorities/*/id", "value"),
    ...each(prioritiesAnswer().body, "/priorities/*/title", "value"),
    ...each(prioritiesAnswer().body, "/priorities/*/owner", "value"),
    ...each(prioritiesAnswer().body, "/priorities/*/state", "value"),
    ...trees(prioritiesAnswer().body),
  ],
  minted: [
    ...places(prioritiesAnswer().body, "/priorities/*/made_at"),
    ...places(prioritiesAnswer().body, "/priorities/*/work/newest_event_at"),
  ],
  path: "/api/v1/priorities",
});

/** CORE's one architecture source, the fake GitHub's repository of its fifteen components. */
export const architectureAnswer = () =>
  architectureSources([
    {
      project: "CORE",
      repo: ARCHITECTURE_REPO,
      branch: "main",
      enabled: true,
      created_by: alice,
      created_at: at("17:56:30.365089"),
      last_sync_at: at("17:56:30.373268"),
      last_commit: "e55d84bfe384c5da044f6bfaf47307097558dda6",
      last_error: null,
      components: COMPONENTS.length,
    },
  ]);

export const layoutStressArchitectureSources = defineGetEntry(layoutStressState, {
  id: "layout-stress-architecture-sources",
  answer: architectureAnswer,
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/repo" },
    { kind: "value", pointer: "/0/enabled" },
    { kind: "value", pointer: "/0/last_error" },
    { kind: "value", pointer: "/0/components" },
  ],
  minted: ["/0/created_at", "/0/last_sync_at", "/0/last_commit"],
  path: "/api/v1/projects/CORE/architecture-sources",
});

// --- The sessions the page names ------------------------------------------------------------

/** The issue page's agent states read, which names the stress issue's claimant. */
const layoutStressIssueAgentStates = agentStatesEntry("layout-stress-agent-states", [
  stress(0).session_id,
]);

/** The Conversation's agent states read, which adds the session that put the table question. */
const layoutStressConversationAgentStates = agentStatesEntry("layout-stress-agent-states-2", [
  stress(0).session_id,
  stress(2).session_id,
]);

/** The Activity tab's agent states read, which adds the seed's own session, the actor of events
 *  the tab lists; the registry lists no such session, so the read answers the other two. */
const layoutStressActivityAgentStates = agentStatesEntry("layout-stress-agent-states-3", [
  stress(0).session_id,
  stress(2).session_id,
  seedSession.id,
]);

export const layoutStressIssueInventory: readonly InventoryEntry[] = [
  layoutStressIssueAsks,
  layoutStressIssueAskThreads,
  layoutStressIssueAsk,
  layoutStressIssueSpecQuestions,
  layoutStressIssueTableQuestions,
  layoutStressIssueEventsAfterHead,
  layoutStressIssueEventsHead,
  layoutStressIssueEvents,
  layoutStressIssueCommentsPage,
  layoutStressIssueComments,
  layoutStressIssueHandoffs,
  layoutStressIssueMessages,
  layoutStressIssueSubscribers,
  layoutStressIssueReplies,
  layoutStressMeState,
  layoutStressPriorities,
  layoutStressArchitectureSources,
  layoutStressIssueAgentStates,
  layoutStressConversationAgentStates,
  layoutStressActivityAgentStates,
];
