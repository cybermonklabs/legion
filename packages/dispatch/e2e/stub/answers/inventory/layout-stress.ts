/** Inventory entries of the layout families' state (`states/layout-stress.ts`) that more than one
 *  of the three families reads: the shell's reads under the stress layer, the Inbox and the counts
 *  of its asks, the stress issue, and the open approval the Inbox opens.
 *
 *  Each answer is built from what the state writes: the sessions, titles and questions of
 *  `e2e/workspace-texts.ts` and `e2e/layout-seed-texts.ts`, mapped through the builders, with the
 *  server's own words for what it writes itself (an approval's options). What the server mints
 *  that no state can name - a time, an event's number, a count it derives - is the fixed run's
 *  value, and a time or event number is `minted`, not compared.
 *
 *  The layout rows assert layout, so an entry compares what the page draws and its readiness
 *  locators read: every display tree by value, the length of each list the page fills, and the
 *  titles, names and labels a row's text is measured from. */
import type { FakeSession } from "../../../agents";
import {
  ANSWERS_TITLE,
  APPROVAL_TITLE,
  CHILD_PULLS,
  childTitle,
  excludedLongSession,
  FIRST_CHILD_PLAIN_LINKS,
  ISSUE_COMPONENTS,
  inboxStressTitle,
  PLAIN_LINKS,
  PULLS,
  PULLS_REPO,
  plainLinks,
  STRESS_LABELS,
  STRESS_PROJECT,
  STRESS_ROUTE,
  STRESS_TITLE,
  stressSessions,
} from "../../../layout-seed-texts";
import { sessionIds } from "../../../session-ids";
import { WORKSPACE_PROJECTS, WORKSPACE_TITLES, workspaceSessions } from "../../../workspace-texts";
import { agentStates, agents, meAgentsState } from "../builders/agents";
import { artifact, artifactVersion } from "../builders/artifacts";
import { asksWaitingCount, projectAsksWaitingCount, sessionAskCounts } from "../builders/asks";
import { inbox, meReplies } from "../builders/inbox";
import { issueDetail, issueSummaryNotFound } from "../builders/issues";
import { priorities, projects } from "../builders/projects";
import type { AnswerBody } from "../contract";
import { defineGetEntry } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import {
  type DeepReadonly,
  type NonEmptyDisplayTree,
  type StubTreeName,
  textWithTree,
} from "../trees";
import type { AnswerComparison, IdMap, InventoryEntry, JsonCompareKind } from "../types";

export const FIXED = layoutStressState.fixed;
export const alice = { kind: "user", id: "alice", proven: true } as const;
/** The seed's own session, which writes as the agent: the plan's approval, the check's result and
 *  `choices.md`, the document whose `decision` block records the issue's decision. */
export const seedSession = { kind: "session", id: "e2e-seed" } as const;

/** A time of the fixed run, which the server mints: `at("17:56:30.5902")`. */
export const at = (time: string): string => `2026-12-04T${time}Z`;

/** The session of `seat` (from 0) among the stress layer's twelve. */
export function stress(seat: number): FakeSession {
  const session = stressSessions[seat];
  if (session === undefined) throw new Error(`layout-stress: no stress session ${seat}`);
  return session;
}

/** A session as a write it made names its author: its title stamped in `origin`. */
export const sessionAuthor = (session: FakeSession) =>
  ({ kind: "session", id: session.session_id, origin: { session_title: session.title } }) as const;

/** A workspace session by its id. */
export function workspaceSession(id: string): FakeSession {
  const session = workspaceSessions.find((candidate) => candidate.session_id === id);
  if (session === undefined) throw new Error(`layout-stress: no workspace session ${id}`);
  return session;
}

/** One comparison of `kind` at each place `pattern` names in `body`, a `*` step standing for
 *  every element of a list. */
export function each(body: unknown, pattern: string, kind: JsonCompareKind): AnswerComparison[] {
  return places(body, pattern).map((pointer) => ({ kind, pointer }));
}

/** The pointers of each place `pattern` names in `body`, a `*` step standing for every element
 *  of a list. */
export function places(body: unknown, pattern: string): string[] {
  const found: string[] = [];
  const walk = (here: unknown, steps: readonly string[], pointer: string): void => {
    const [step, ...rest] = steps;
    if (step === undefined) {
      found.push(pointer);
      return;
    }
    if (here === null || typeof here !== "object") return;
    if (step === "*") {
      if (Array.isArray(here)) {
        for (const [index, item] of here.entries()) walk(item, rest, `${pointer}/${index}`);
      }
      return;
    }
    if (step in here) walk((here as Record<string, unknown>)[step], rest, `${pointer}/${step}`);
  };
  walk(body, pattern === "" ? [] : pattern.split("/").slice(1), "");
  return found;
}

/** A text read's block comparisons; ids selected by the block's fields are compared, and the
 *  other ids are minted. Attributes are compared wherever the fixed blocks carry them. */
export function textBlockComparisons<Block extends { readonly id: string }>(
  blocks: readonly Block[],
  compareId: (block: Block) => boolean
): { compare: [AnswerComparison, ...AnswerComparison[]]; minted: string[] } {
  const body = { blocks };
  const compare: [AnswerComparison, ...AnswerComparison[]] = [
    { kind: "length", pointer: "/blocks" },
    ...["type", "from", "to", "token", "references", "attributes"].flatMap((field) =>
      each(body, `/blocks/*/${field}`, "value")
    ),
    ...each(body, "/blocks/*/embedding", "type"),
  ];
  const minted: string[] = [];
  for (const [at, block] of blocks.entries()) {
    const pointer = `/blocks/${at}/id`;
    if (compareId(block)) compare.push(...each(body, pointer, "value"));
    else minted.push(...places(body, pointer));
  }
  return { compare, minted };
}

/** A value comparison at every display tree of `body`: each `*_tree` beside its text, each
 *  `*_trees` list beside its texts (an answer's `selected_trees`), and each tree of an event's
 *  `trees` map. */
export function trees(body: unknown): AnswerComparison[] {
  const found: AnswerComparison[] = [];
  const step = (key: string): string => `/${key.replaceAll("~", "~0").replaceAll("/", "~1")}`;
  const walk = (here: unknown, pointer: string): void => {
    if (Array.isArray(here)) {
      for (const [index, item] of here.entries()) walk(item, `${pointer}/${index}`);
      return;
    }
    if (here === null || typeof here !== "object") return;
    for (const [key, value] of Object.entries(here)) {
      const at = `${pointer}${step(key)}`;
      if (key.endsWith("_tree") || key.endsWith("_trees")) {
        found.push({ kind: "value", pointer: at });
      } else if (key === "trees" && value !== null && typeof value === "object") {
        for (const path of Object.keys(value)) {
          found.push({ kind: "value", pointer: `${at}${step(path)}` });
        }
      } else walk(value, at);
    }
  };
  walk(body, "");
  return found;
}

// --- The shell's reads ---------------------------------------------------------------------

type AgentRow = Extract<AnswerBody<"/api/v1/agents", "GET", 200>, readonly unknown[]>[number];

/** When the fake Envoy last saw a session, which it answers as the moment of the read for a
 *  session it holds no `last_seen` for. */
const SEEN_NOW = 1796406991349;

function agentRow(
  session: FakeSession,
  openAsks: number,
  lastActivity: string | null,
  lastSeen = SEEN_NOW
): AgentRow {
  return {
    session_id: session.session_id,
    title: session.title,
    dir: session.dir ?? "",
    machine_id: session.machine_id ?? "",
    host: session.machine_id ?? "",
    ...(session.tmux_place === undefined ? {} : { tmux_place: session.tmux_place }),
    roles: session.roles ?? [],
    capabilities: (session.capabilities ?? []) as AgentRow["capabilities"],
    last_seen: lastSeen,
    state: "live",
    open_asks: openAsks,
    last_activity: lastActivity,
  };
}

/** The open asks and the newest activity of each stress session, which the server derives from
 *  the asks and comments the seed wrote. */
const STRESS_ACTIVITY: readonly (readonly [number, string | null])[] = [
  [0, at("17:56:30.607563")],
  [1, at("17:56:30.503284")],
  [1, at("17:56:30.5902")],
  [1, at("17:56:30.631562")],
  [2, at("17:56:30.878121")],
  [1, at("17:56:30.685961")],
  [1, at("17:56:30.774777")],
  [0, null],
  [0, null],
  [0, null],
  [0, null],
  [0, null],
];

/** The registry the stress layer writes - the workspace's sessions, its twelve and the one that
 *  takes only Steer - live first, in the order written, and the stale Archivist last. */
const agentsAnswer = () =>
  agents([
    agentRow(workspaceSession(sessionIds.planner), 1, at("17:56:30.18256")),
    agentRow(workspaceSession(sessionIds.tester), 2, at("17:56:30.18666")),
    agentRow(workspaceSession(sessionIds.reviewer), 1, at("17:56:30.178501")),
    agentRow(workspaceSession(sessionIds.observer), 0, null),
    ...stressSessions.map((session, seat) => {
      const [openAsks, lastActivity] = STRESS_ACTIVITY[seat] ?? [0, null];
      return agentRow(session, openAsks, lastActivity);
    }),
    agentRow(excludedLongSession, 0, null),
    agentRow(workspaceSession(sessionIds.archivist), 0, null, 1796405788567),
  ]);

export const layoutStressAgents = defineGetEntry(layoutStressState, {
  id: "layout-stress-agents",
  answer: agentsAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(agentsAnswer().body, "/*/title", "value"),
    ...each(agentsAnswer().body, "/*/roles", "value"),
  ],
  minted: [
    ...places(agentsAnswer().body, "/*/last_seen"),
    ...places(agentsAnswer().body, "/*/last_activity"),
  ],
  path: "/api/v1/agents",
});

type AgentStateRow = NonNullable<AnswerBody<"/api/v1/agents/states", "GET", 200>["items"]>[number];

/** The sessions `named` as `GET /api/v1/agents/states` answers them (`api/agents.go`,
 *  `listAgentStates`): each one the registry lists, ordered by session id, without the fields that
 *  work changes, and with no `last_seen` since it is live, as every session `agentsAnswer` lists
 *  is. A name the registry does not list answers nothing. */
const agentStatesAnswer = (named: readonly string[]) => {
  const items = agentsAnswer()
    .body.filter((row) => named.includes(row.session_id))
    .map(
      (row): AgentStateRow => ({
        session_id: row.session_id,
        title: row.title,
        dir: row.dir,
        machine_id: row.machine_id,
        host: row.host,
        roles: row.roles,
        capabilities: row.capabilities,
        state: "live",
        last_seen: null,
      })
    )
    .sort((left, right) => (left.session_id < right.session_id ? -1 : 1));
  return agentStates({ items, total: items.length });
};

/** Entry `id`: the agent states read of a page that names the sessions `named`, which the page
 *  sends with its `id` values sorted (`web/src/features/refs/agent-registry.ts`). The read names
 *  no id of the state, so a row of any state may list it. */
export function agentStatesEntry(id: string, named: readonly string[]) {
  const answer = () => agentStatesAnswer(named);
  const body = answer().body;
  return defineGetEntry(layoutStressState, {
    id,
    answer,
    compare: [
      { kind: "length", pointer: "/items" },
      { kind: "value", pointer: "/total" },
      ...each(body, "/items/*/session_id", "value"),
      ...each(body, "/items/*/title", "value"),
      ...each(body, "/items/*/state", "value"),
    ],
    path: "/api/v1/agents/states",
    query: { id: [...named].sort() },
  });
}

/** The projects: the workspace's two, the delivery fixture's `ACME` (which its SQL writes) and
 *  the stress layer's 80-character one, with each one's open asks. */
export const projectsAnswer = () =>
  projects(
    [
      { key: "ACME", name: "Acme", open_asks: 0, created_at: at("17:56:29.234293") },
      { ...WORKSPACE_PROJECTS[0], open_asks: 11, created_at: at("17:56:28.642292") },
      { ...WORKSPACE_PROJECTS[1], open_asks: 1, created_at: at("17:56:28.64249") },
      { ...STRESS_PROJECT, open_asks: 0, created_at: at("17:56:30.785515") },
    ].map(({ key, name, open_asks, created_at }) => ({
      key: key ?? "",
      name: name ?? "",
      open_asks,
      gated_steps: [],
      proven_sessions: false,
      created_at,
    }))
  );

export const layoutStressProjects = defineGetEntry(layoutStressState, {
  id: "layout-stress-projects",
  answer: projectsAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(projectsAnswer().body, "/*/key", "value"),
    ...each(projectsAnswer().body, "/*/name", "value"),
    ...each(projectsAnswer().body, "/*/open_asks", "value"),
  ],
  minted: places(projectsAnswer().body, "/*/created_at"),
  path: "/api/v1/projects",
});

/** The sidebar's priorities count: six issues in flight under no priority and three parked. */
export const layoutStressPrioritiesSummary = defineGetEntry(layoutStressState, {
  id: "layout-stress-priorities-summary",
  answer: () =>
    priorities({
      work_under_no_priority: { count: 6, by_project: {}, issues: [] },
      priority_work_parked: { count: 3, by_priority: {}, issues: [] },
      // The server writes the empty list's words only where it lists no priority at all.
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

/** The Planner's one unread reply, to the reader's direct message. */
export const layoutStressMeAgentsState = defineGetEntry(layoutStressState, {
  id: "layout-stress-me-agents-state",
  answer: () => meAgentsState({ [sessionIds.planner]: { unread_replies: 1 } }),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/me/agents/state",
});

type ReplyRow = NonNullable<AnswerBody<"/api/v1/me/replies", "GET", 200>["rows"]>[number] & {
  readonly subject_tree: NonEmptyDisplayTree;
};

/** The replying session of the stress layer's mention, and the issue it is on. */
const MENTIONED = 6;

const mentionRow = (ids: IdMap): ReplyRow => ({
  thread_id: ids.mentionCommentCore6221,
  kind: "comment",
  ref: `/issues/CORE-6221/comments/${ids.mentionCommentCore6221}`,
  issue: { key: "CORE-6221", title: ANSWERS_TITLE },
  resolved_priority: null,
  priority_from: null,
  project: "CORE",
  ...textWithTree("subject", "layout-stress-mention-subject"),
  reply: {
    id: ids.mentionReplyCore6221,
    kind: "reply",
    author: sessionAuthor(stress(MENTIONED)),
    // The server's first line of `MENTION_REPLY`, cut at a word and ended with an ellipsis.
    first_line:
      "Re-ran at 360 pixels: the header's rail still scrolls sideways - measured on production at every width from 360 to 1920 pixels, where a row of elements either …",
    created_at: at("17:56:30.777041"),
  },
  root_author: alice,
  read_through: at("17:56:30.767155"),
  unread: true,
  unread_count: 1,
  version: 1,
});

/** The reader's replies: the stress session's reply to the reader's mention of it, the Planner's
 *  replies to the broadcast and to the direct message, and the Tester's reply to its mention. */
export const repliesRows = (ids: IdMap): ReplyRow[] => {
  const planner = workspaceSession(sessionIds.planner);
  const agentRow = (
    thread: string,
    reply: string,
    subject: StubTreeName,
    firstLine: string,
    created: string,
    unread: boolean
  ): ReplyRow => ({
    thread_id: thread,
    kind: "agent",
    ref: `/agents/${sessionIds.planner}/live`,
    resolved_priority: null,
    priority_from: null,
    ...textWithTree("subject", subject),
    reply: {
      id: reply,
      kind: "reply",
      author: sessionAuthor(planner),
      first_line: firstLine,
      created_at: created,
    },
    unread,
    unread_count: unread ? 1 : 0,
    unread_reply_ids: unread ? [reply] : [],
    session: { id: sessionIds.planner, name: planner.title },
  });
  return [
    mentionRow(ids),
    agentRow(
      ids.standDownMessage,
      ids.standDownReply,
      "layout-stress-broadcast-subject",
      "Standing down; build is green.",
      at("17:56:29.213622"),
      false
    ),
    agentRow(
      ids.howFarMessage,
      ids.howFarReply,
      "layout-stress-direct-message-subject",
      "Half-way; the seed is next.",
      at("17:56:29.19602"),
      true
    ),
    {
      thread_id: ids.mentionCommentCore3,
      kind: "comment",
      ref: `/issues/CORE-3/comments/${ids.mentionCommentCore3}`,
      issue: { key: "CORE-3", title: WORKSPACE_TITLES.broadcastOrder },
      resolved_priority: null,
      priority_from: null,
      project: "CORE",
      ...textWithTree("subject", "layout-stress-tester-mention-subject"),
      reply: {
        id: ids.mentionReplyCore3,
        kind: "reply",
        author: sessionAuthor(workspaceSession(sessionIds.tester)),
        first_line: "Re-ran: 2 passed.",
        created_at: at("17:56:29.177049"),
      },
      root_author: alice,
      read_through: at("17:56:29.168152"),
      unread: true,
      unread_count: 1,
      version: 1,
    },
  ];
};

/** The newest of the reader's replies, which the rail's badge reads. */
const latestReplyAnswer = (ids: IdMap) =>
  meReplies({
    rows: repliesRows(ids).slice(0, 1),
    total: 3,
    limit: 1,
    offset: 0,
    as_of: at("17:56:31.140182"),
  });

export const layoutStressLatestReply = defineGetEntry(layoutStressState, {
  id: "layout-stress-latest-reply",
  answer: latestReplyAnswer,
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/rows/0/thread_id" },
    ...trees(latestReplyAnswer(FIXED).body),
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", limit: "1" },
});

/** Every reply in the reader's Inbox list. */
const repliesInboxAnswer = (ids: IdMap) =>
  meReplies({
    rows: repliesRows(ids),
    total: 4,
    limit: 0,
    offset: 0,
    as_of: at("17:56:31.141602"),
  });

export const layoutStressRepliesInbox = defineGetEntry(layoutStressState, {
  id: "layout-stress-replies-inbox",
  answer: repliesInboxAnswer,
  compare: [
    { kind: "length", pointer: "/rows" },
    ...each(repliesInboxAnswer(FIXED).body, "/rows/*/thread_id", "value"),
    ...each(repliesInboxAnswer(FIXED).body, "/rows/*/unread", "value"),
    ...trees(repliesInboxAnswer(FIXED).body),
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

/** A session title names `INFRA-5206`, which the page reads as a reference and Dispatch holds no
 *  issue of. */
export const layoutStressUnknownSummary = defineGetEntry(layoutStressState, {
  id: "layout-stress-unknown-summary",
  answer: () => issueSummaryNotFound(),
  compare: [{ kind: "value", pointer: "/code" }],
  path: "/api/v1/issues/INFRA-5206/summary",
});

// --- The Inbox -----------------------------------------------------------------------------

type InboxRow = Extract<AnswerBody<"/api/v1/inbox", "GET", 200>, readonly unknown[]>[number];
type Thread = InboxRow["thread"];

/** An Inbox thread with no reply, followed by `followers` since the ask's creation. */
const thread = <const Extra extends DeepReadonly<Partial<Thread>>>(
  followers: Thread["followers"],
  extra: Extra
) => {
  const defaults = {
    replies: [],
    edits: [],
    answers: [],
    followers,
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
  return Object.assign(defaults, extra) as Omit<typeof defaults, keyof Extra> & Extra;
};

/** An open question waiting on the reader, as the Inbox lists it. */
const question = <
  const Row extends DeepReadonly<
    Partial<InboxRow> &
      Pick<InboxRow, "id" | "author" | "created_at"> & {
        readonly question: string;
        readonly question_tree: NonEmptyDisplayTree;
      }
  >,
>(
  row: Row
) => {
  const defaults = {
    issue_key: null,
    artifact_id: null,
    block_id: null,
    kind: "question" as const,
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open" as const,
    opened_event_id: 0,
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
    priority: null,
    resolved_priority: null,
    priority_from: null,
    last_reply: null,
    snoozed_until: null,
    thread: thread(
      [{ session_id: row.author.kind === "session" ? row.author.id : "", since: row.created_at }],
      {}
    ),
  };
  return Object.assign(defaults, row) as Omit<typeof defaults, keyof Row> & Row;
};

/** The open asks of Inbox stress ask `ask` (from 1): its session's question on its issue, the
 *  long options of every third, and the claimant's reply under the first two. */
function stressAsk(ask: number, ids: IdMap, event: number, created: string) {
  const key = `CORE-${6221 + ask}`;
  const author = sessionAuthor(stress(ask));
  const reply = ask <= 2 ? STRESS_REPLIES[ask - 1] : undefined;
  return question({
    id: ids[`askCore${6221 + ask}`] ?? "",
    issue_key: key,
    author,
    ...textWithTree("question", `layout-stress-inbox-question-${ask}` as StubTreeName),
    urgency: ask % 2 === 0 ? "med" : "low",
    opened_event_id: event,
    created_at: created,
    options:
      ask % 3 === 0
        ? [
            { id: "b2", ...textWithTree("label", "layout-stress-inbox-option-1") },
            { id: "b3", ...textWithTree("label", "layout-stress-inbox-option-2") },
          ]
        : [],
    issue: { key, title: inboxStressTitle(ask), assignee: "alice" },
    last_reply:
      reply === undefined ? null : { author: sessionAuthor(stress(0)), created_at: reply.created },
    thread:
      reply === undefined
        ? thread([{ session_id: stress(ask).session_id, since: created }], {})
        : thread(
            [
              { session_id: stress(ask).session_id, since: created },
              { session_id: stress(0).session_id, since: reply.following },
            ],
            {
              replies: [
                {
                  id: ids[`replyCore${6221 + ask}`] ?? "",
                  issue_key: key,
                  artifact_id: null,
                  author: sessionAuthor(stress(0)),
                  ...textWithTree("body", "layout-stress-inbox-reply"),
                  anchor: null,
                  reply_to: null,
                  answers: null,
                  ask_id: ids[`askCore${6221 + ask}`] ?? "",
                  turn: "human",
                  resolved: false,
                  resolved_by: null,
                  resolved_at: null,
                  edited_at: null,
                  deleted_at: null,
                  deleted_by: null,
                  suggestion: null,
                  created_at: reply.created,
                  mentions: [],
                  deliveries: [],
                  reply_block: null,
                },
              ],
            }
          ),
  });
}

/** When the claimant replied under the first two stress asks, and when it began to follow each. */
const STRESS_REPLIES = [
  { created: at("17:56:30.549009"), following: at("17:56:30.54727") },
  { created: at("17:56:30.609402"), following: at("17:56:30.607563") },
];

/** The workflow issue's spec decision's question and its two options. */
export const signIn = () => ({
  ...textWithTree("question", "layout-stress-sign-in-question"),
  options: [
    {
      id: "b2",
      ...textWithTree("label", "layout-stress-sign-in-cookie"),
      ...textWithTree("description", "layout-stress-sign-in-cookie-description"),
    },
    {
      id: "b3",
      ...textWithTree("label", "layout-stress-sign-in-header"),
      ...textWithTree("description", "layout-stress-sign-in-header-description"),
    },
  ],
});

/** The workflow issue's spec decision, which waits on the reader. */
export const decisionAsk = (ids: IdMap) =>
  question({
    id: ids.askCore1,
    issue_key: "CORE-1",
    block_id: ids.specCore1Block2,
    block_artifact: { id: ids.specCore1, slug: "spec", primary: true },
    author: alice,
    ...signIn(),
    urgency: "high",
    opened_event_id: 11,
    created_at: at("17:56:28.927361"),
    issue: { key: "CORE-1", title: STRESS_TITLE, assignee: "alice" },
    priority: 1,
    resolved_priority: 1,
    thread: thread([], {
      claimant: stress(0).session_id,
      route: STRESS_ROUTE,
      route_status: "no_holder",
    }),
  });

/** The approval request over the approval issue's spec and its Verification document. */
const approvalAsk = (ids: IdMap) => {
  const document = (artifactId: string, name: string) => ({
    artifact_id: artifactId,
    name,
    version: 1,
    requested_version: 1,
  });
  return question({
    id: ids.inboxApproval,
    issue_key: "CORE-6229",
    author: sessionAuthor(stress(4)),
    kind: "approval",
    ...textWithTree("question", "layout-stress-approval-question"),
    urgency: "high",
    opened_event_id: 192,
    created_at: at("17:56:30.878121"),
    approval: {
      ...document(ids.specCore6229, "spec.md"),
      documents: [
        document(ids.specCore6229, "spec.md"),
        document(ids.verificationCore6229, "verification.md"),
      ],
    },
    approval_artifact: { project: "CORE", slug: "spec", name: "spec.md", primary: true },
    options: [
      {
        id: "b2",
        ...textWithTree("label", "inbox-reading-pane-option-approve"),
        ...textWithTree("description", "inbox-reading-pane-option-approve-description"),
      },
      {
        id: "b3",
        ...textWithTree("label", "inbox-reading-pane-option-request-changes"),
        ...textWithTree("description", "inbox-reading-pane-option-request-changes-description"),
      },
    ],
    issue: { key: "CORE-6229", title: APPROVAL_TITLE, assignee: "alice" },
  });
};

/** The workspace's open asks: the runbook document's, the token rotation's, the snoozed one and
 *  the Planner's blocking one. */
const workspaceAsks = (ids: IdMap) => {
  const tester = sessionAuthor(workspaceSession(sessionIds.tester));
  return [
    question({
      id: ids.askRunbook,
      artifact_id: ids.runbookId,
      author: tester,
      ...textWithTree("question", "layout-stress-runbook-question"),
      opened_event_id: 25,
      created_at: at("17:56:29.12642"),
      document: { project: "CORE", slug: "runbook", name: "Runbook" },
    }),
    question({
      id: ids.askOps1,
      issue_key: "OPS-1",
      author: sessionAuthor(workspaceSession(sessionIds.reviewer)),
      ...textWithTree("question", "layout-stress-rotate-question"),
      opened_event_id: 22,
      created_at: at("17:56:29.10594"),
      issue: { key: "OPS-1", title: WORKSPACE_TITLES.rotate, assignee: "alice" },
    }),
    question({
      id: ids.askCore4,
      issue_key: "CORE-4",
      author: tester,
      ...textWithTree("question", "layout-stress-snooze-question"),
      urgency: "high",
      opened_event_id: 19,
      created_at: at("17:56:29.064418"),
      issue: { key: "CORE-4", title: WORKSPACE_TITLES.snooze, assignee: "alice" },
      snoozed_until: "2026-12-05T17:56:29.124Z",
    }),
    question({
      id: ids.askCore5,
      issue_key: "CORE-5",
      author: {
        kind: "session",
        id: sessionIds.planner,
        origin: { tmux: "legion:1.2", session_title: workspaceSession(sessionIds.planner).title },
      },
      ...textWithTree("question", "layout-stress-folds-question"),
      urgency: "blocking",
      opened_event_id: 18,
      created_at: at("17:56:29.050925"),
      issue: { key: "CORE-5", title: WORKSPACE_TITLES.folds, assignee: "alice" },
    }),
  ];
};

/** The reader's Inbox: the spec decision, the approval, the six stress asks newest first, then
 *  the workspace's. */
const inboxRows = (ids: IdMap) => {
  return [
    decisionAsk(ids),
    approvalAsk(ids),
    stressAsk(6, ids, 181, at("17:56:30.737918")),
    stressAsk(5, ids, 179, at("17:56:30.685961")),
    stressAsk(4, ids, 177, at("17:56:30.658502")),
    stressAsk(3, ids, 175, at("17:56:30.631562")),
    stressAsk(2, ids, 172, at("17:56:30.5902")),
    stressAsk(1, ids, 169, at("17:56:30.503284")),
    ...workspaceAsks(ids),
  ];
};

const inboxAnswer = (ids: IdMap) => inbox(inboxRows(ids));

export const layoutStressInbox = defineGetEntry(layoutStressState, {
  id: "layout-stress-inbox",
  answer: inboxAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(inboxAnswer(FIXED).body, "/*/id", "value"),
    ...each(inboxAnswer(FIXED).body, "/*/issue/title", "value"),
    ...each(inboxAnswer(FIXED).body, "/*/options", "length"),
    ...trees(inboxAnswer(FIXED).body),
  ],
  minted: [
    ...places(inboxAnswer(FIXED).body, "/*/opened_event_id"),
    ...places(inboxAnswer(FIXED).body, "/*/created_at"),
  ],
  path: "/api/v1/inbox",
});

/** CORE keeps the runbook's ask and every issue ask except the workspace's OPS-1 question. */
const projectInboxRows = (ids: IdMap) => inboxRows(ids).filter((ask) => ask.id !== ids.askOps1);

const projectInboxAnswer = (ids: IdMap) => inbox(projectInboxRows(ids));

export const layoutStressProjectInbox = defineGetEntry(layoutStressState, {
  id: "layout-stress-project-inbox",
  answer: projectInboxAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(projectInboxAnswer(FIXED).body, "/*/id", "value"),
    ...each(projectInboxAnswer(FIXED).body, "/*/issue/title", "value"),
    ...each(projectInboxAnswer(FIXED).body, "/*/options", "length"),
    ...trees(projectInboxAnswer(FIXED).body),
  ],
  minted: [
    ...places(projectInboxAnswer(FIXED).body, "/*/opened_event_id"),
    ...places(projectInboxAnswer(FIXED).body, "/*/created_at"),
  ],
  path: "/api/v1/inbox",
  query: { project: "CORE" },
});

/** The agent states read of the Inbox, which names the session that wrote each of its asks. */
export const layoutStressInboxAgentStates = agentStatesEntry("layout-stress-agent-states-4", [
  ...new Set(
    inboxRows(FIXED).flatMap((ask) => (ask.author.kind === "session" ? [ask.author.id] : []))
  ),
]);

// --- The counts of the Inbox's asks ----------------------------------------------------------

/** What the count reads take of an Inbox ask (`api/inbox_counts.go`, `inboxCountRow`). */
interface CountedAsk {
  readonly author: { readonly kind: string; readonly id: string };
  readonly issue_key: string | null;
  readonly waiting_on: string;
  readonly waiting_on_person: string;
  readonly snoozed_until: string | null;
}

/** Whether an ask waits on the reader by the count reads' rule (`waitsOn`): its turn is a
 *  person's, the reader's, and no snooze holds it. The workspace's one snooze ends a day after the
 *  seed, past every read of a run. */
const waitsOnReader = (ask: CountedAsk): boolean =>
  ask.waiting_on === "human" && ask.waiting_on_person === alice.id && ask.snoozed_until === null;

/** The asks part of the sidebar's Inbox number: every ask of the Inbox but the snoozed one. */
export const layoutStressAsksWaitingCount = defineGetEntry(layoutStressState, {
  id: "layout-stress-asks-waiting-count",
  answer: (ids) => asksWaitingCount({ count: inboxRows(ids).filter(waitsOnReader).length }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** CORE's part of that number, which the project's pages draw: every ask of CORE's Inbox but the
 *  snoozed one. */
export const layoutStressProjectAsksWaitingCount = defineGetEntry(layoutStressState, {
  id: "layout-stress-project-asks-waiting-count",
  answer: (ids) =>
    projectAsksWaitingCount({ count: projectInboxRows(ids).filter(waitsOnReader).length }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

type SessionAskCount = NonNullable<
  AnswerBody<"/api/v1/me/asks/by-session", "GET", 200>["sessions"]
>[number];

/** Each session's counts of the asks it wrote among `asks`, as the count reads tally them
 *  (`sessionAskCounts`): a person's ask counts for no session, an ask on a document names no
 *  issue, each session's issues are distinct and ascending, and the sessions are ordered by id. */
function sessionCounts(asks: readonly CountedAsk[]): SessionAskCount[] {
  const counts = new Map<string, { waiting: number; agent: number; keys: Set<string> }>();
  for (const ask of asks) {
    if (ask.author.kind !== "session") continue;
    const count = counts.get(ask.author.id) ?? { waiting: 0, agent: 0, keys: new Set<string>() };
    if (waitsOnReader(ask)) count.waiting += 1;
    if (ask.waiting_on === "agent") count.agent += 1;
    if (ask.issue_key !== null) count.keys.add(ask.issue_key);
    counts.set(ask.author.id, count);
  }
  return [...counts]
    .sort(([left], [right]) => (left < right ? -1 : 1))
    .map(([session, { waiting, agent, keys }]) => ({
      session_id: session,
      waiting_on_you: waiting,
      waiting_on_agent: agent,
      issue_keys: [...keys].sort(),
    }));
}

const sessionAskCountsAnswer = (ids: IdMap) =>
  sessionAskCounts({ sessions: sessionCounts(inboxRows(ids)) });

/** Each session's counts of the asks it wrote that the Inbox lists, which the Agents page, a
 *  machine's page and the Peek drawer draw. */
export const layoutStressSessionAskCounts = defineGetEntry(layoutStressState, {
  id: "layout-stress-session-ask-counts",
  answer: sessionAskCountsAnswer,
  compare: [
    { kind: "length", pointer: "/sessions" },
    ...each(sessionAskCountsAnswer(FIXED).body, "/sessions/*/session_id", "value"),
    ...each(sessionAskCountsAnswer(FIXED).body, "/sessions/*/waiting_on_you", "value"),
    ...each(sessionAskCountsAnswer(FIXED).body, "/sessions/*/waiting_on_agent", "value"),
    ...each(sessionAskCountsAnswer(FIXED).body, "/sessions/*/issue_keys", "value"),
  ],
  path: "/api/v1/me/asks/by-session",
});

// --- The stress issue ----------------------------------------------------------------------

/** A document of an issue, by default written once by the reader and still a draft. */
export const issueDocument = (
  id: string,
  issue: string,
  slug: string,
  name: string,
  created: string,
  versions: readonly (readonly [string, number])[],
  extra: Record<string, unknown> = {},
  author: typeof alice | typeof seedSession = alice
) =>
  artifact({
    id,
    issue_key: issue,
    project: "CORE",
    session_id: null,
    ref_key: `${issue}/${slug}`,
    slug,
    name,
    kind: "doc",
    primary: slug === "spec",
    created_by: author,
    created_at: created,
    versions: versions.map(([versionCreated, size], index) => ({
      number: index + 1,
      named: false,
      summary: null,
      authors: [author],
      created_at: versionCreated,
      size,
    })),
    approval: { state: "draft", latest_version: versions.length, carries_version: null },
    ...extra,
  }).body;

/** The pull requests' address on GitHub. */
const pullUrl = (pull: number): string => `https://github.com/${PULLS_REPO}/pull/${pull}`;

/** The links of the stress issue and its children, as the server lists them: by address. */
const links = (pulls: readonly number[], owner: string, plain: number) =>
  [
    ...pulls.map((pull) => ({ url: pullUrl(pull), kind: "github_pr" })),
    ...plainLinks(owner, plain),
  ].sort((a, b) => (a.url < b.url ? -1 : a.url > b.url ? 1 : 0));

const range = (first: number, count: number): number[] =>
  Array.from({ length: count }, (_, index) => first + index);

/** When each child of the stress issue last moved. */
const CHILD_ACTIVE = [
  at("17:56:30.298004"),
  at("17:56:30.326194"),
  at("17:56:30.347368"),
  at("17:56:30.368138"),
];

/** The stress issue as `GET /api/v1/issues/CORE-1` answers it: every header property the stress
 *  layer writes over the review corpus's workflow issue. */
export const stressIssueAnswer = (ids: IdMap) =>
  issueDetail({
    key: "CORE-1",
    title: STRESS_TITLE,
    status: "in_progress",
    priority: 1,
    resolved_priority: 1,
    labels: [...STRESS_LABELS],
    parent: "CORE-6216",
    advances: [
      { id: ids.priority, inherited: false },
      {
        id: "every-surface-of-dispatch-reads-at-every-width-from-a-phone-to-a-wide-screen",
        inherited: false,
      },
    ],
    advances_revision: 117,
    claim: { actor: sessionAuthor(stress(0)), at: at("17:56:30.275887") },
    components: {
      mode: "explicit",
      ids: [...ISSUE_COMPONENTS].sort(),
      unknown: [],
      reason: null,
      inherited_from: null,
    },
    external_links: links(range(1, PULLS), "stress-issue", PLAIN_LINKS),
    route: STRESS_ROUTE,
    repo: PULLS_REPO,
    resolved_repo: PULLS_REPO,
    created_at: at("17:56:28.650463"),
    updated_at: at("17:56:30.438547"),
    primary_artifact_id: ids.specCore1,
    verification_artifact_id: ids.verificationCore1,
    plan_artifact_id: ids.planCore1,
    last_seq: 21,
    route_status: "no_holder",
    holder_state: "live",
    last_seen: "2026-12-04T17:56:33.627Z",
    progress: { tasks: null, children: { done: 0, total: 5 } },
    pull_request: { repo: PULLS_REPO, number: 1, state: "open", url: pullUrl(1) },
    artifacts: [
      issueDocument(ids.specCore1, "CORE-1", "spec", "spec.md", at("17:56:28.651109"), [
        [at("17:56:28.650463"), 283],
      ]),
      issueDocument(
        ids.requirementsCore1,
        "CORE-1",
        "requirements-md",
        "requirements.md",
        at("17:56:29.256508"),
        [[at("17:56:29.255232"), 208]]
      ),
      issueDocument(
        ids.planCore1,
        "CORE-1",
        "plan-md",
        "plan.md",
        at("17:56:29.269539"),
        [[at("17:56:29.268054"), 311]],
        {
          role: "plan",
          approval: {
            state: "approved",
            latest_version: 1,
            carries_version: null,
            version: 1,
            by: { kind: "session", id: "e2e-seed" },
            at: at("17:56:29.282453"),
            seq: 6,
            content_sha256: "167bfb3e4169627b569d296e084ee565942e6e0894ad21ead84930306a3f61d1",
            content_sha256_source: "insert",
            kind: "plan_review",
          },
        }
      ),
      issueDocument(
        ids.verificationCore1,
        "CORE-1",
        "verification-md",
        "verification.md",
        at("17:56:29.28925"),
        [
          [at("17:56:29.28827"), 610],
          [at("17:56:30.397025"), 999],
        ],
        { role: "verification" }
      ),
      issueDocument(
        ids.choicesCore1,
        "CORE-1",
        "choices-md",
        "choices.md",
        at("17:56:29.328437"),
        [[at("17:56:29.327433"), 271]],
        {},
        seedSession
      ),
    ],
    open_asks: [
      (({ issue, priority, resolved_priority, priority_from, snoozed_until, thread, ...ask }) => ({
        ...ask,
        ...signIn(),
        last_reply: null,
      }))(decisionAsk(ids)),
    ],
    children: [
      {
        key: "CORE-2",
        title: WORKSPACE_TITLES.child,
        status: "triage",
        subtree_done: 0,
        subtree_total: 1,
        active_at: at("17:56:29.031825"),
        external_links: [],
      },
      ...CHILD_ACTIVE.map((activeAt, index) => {
        const child = index + 1;
        return {
          key: `CORE-${6216 + child}`,
          title: childTitle(child),
          status: child % 2 === 0 ? "in_progress" : "todo",
          subtree_done: 0,
          subtree_total: 1,
          active_at: activeAt,
          external_links: links(
            range(PULLS + index * CHILD_PULLS + 1, CHILD_PULLS),
            `child-${child}`,
            child === 1 ? FIRST_CHILD_PLAIN_LINKS : 0
          ),
        };
      }),
    ],
    referenced_by_count: 12,
  });

export const layoutStressIssue = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue",
  answer: stressIssueAnswer,
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/labels" },
    { kind: "value", pointer: "/components/ids" },
    { kind: "value", pointer: "/route" },
    { kind: "value", pointer: "/route_status" },
    { kind: "value", pointer: "/claim/actor" },
    { kind: "length", pointer: "/external_links" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "length", pointer: "/children" },
    ...each(stressIssueAnswer(FIXED).body, "/children/*/title", "value"),
    ...each(stressIssueAnswer(FIXED).body, "/children/*/external_links", "length"),
    ...each(stressIssueAnswer(FIXED).body, "/artifacts/*/name", "value"),
    ...trees(stressIssueAnswer(FIXED).body),
  ],
  minted: ["/created_at", "/updated_at", "/claim/at", "/last_seen", "/open_asks/0/opened_event_id"],
  path: "/api/v1/issues/CORE-1",
});

// --- The open approval ---------------------------------------------------------------------

/** The approval request's state, as each of its documents' reads carries it. */
const approvalState = (ids: IdMap) => ({
  state: "awaiting" as const,
  latest_version: 1,
  carries_version: null,
  ask_id: ids.inboxApproval,
  requested_by: sessionAuthor(stress(4)),
  waiting_on: "human" as const,
  documents: [
    { artifact_id: ids.specCore6229, name: "spec.md", version: 1, requested_version: 1 },
    {
      artifact_id: ids.verificationCore6229,
      name: "verification.md",
      version: 1,
      requested_version: 1,
    },
  ],
});

const approvalSpecAnswer = (ids: IdMap) =>
  artifact(
    issueDocument(
      ids.specCore6229,
      "CORE-6229",
      "spec",
      "spec.md",
      at("17:56:30.841861"),
      [[at("17:56:30.841487"), 1805]],
      { approval: approvalState(ids) }
    )
  );

export const layoutStressApprovalSpec = defineGetEntry(layoutStressState, {
  id: "layout-stress-approval-spec",
  answer: approvalSpecAnswer,
  compare: [
    { kind: "value", pointer: "/name" },
    { kind: "value", pointer: "/approval/state" },
    { kind: "value", pointer: "/approval/ask_id" },
    { kind: "value", pointer: "/approval/documents" },
    { kind: "length", pointer: "/versions" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.specCore6229}`,
});

const approvalVerificationAnswer = (ids: IdMap) =>
  artifact(
    issueDocument(
      ids.verificationCore6229,
      "CORE-6229",
      "verification-md",
      "verification.md",
      at("17:56:30.868837"),
      [[at("17:56:30.867814"), 65]],
      { role: "verification", approval: approvalState(ids) }
    )
  );

export const layoutStressApprovalVerification = defineGetEntry(layoutStressState, {
  id: "layout-stress-approval-verification",
  answer: approvalVerificationAnswer,
  compare: [
    { kind: "value", pointer: "/name" },
    { kind: "value", pointer: "/approval/state" },
    { kind: "value", pointer: "/approval/documents" },
    { kind: "length", pointer: "/versions" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.verificationCore6229}`,
});

/** The approval spec's one version, which the opened request draws under its question. */
export const layoutStressApprovalSpecVersion = defineGetEntry(layoutStressState, {
  id: "layout-stress-approval-spec-version",
  answer: () =>
    artifactVersion({
      ...textWithTree("markdown", "layout-stress-approval-spec-version"),
      created_at: at("17:56:30.841487"),
      size: 1805,
      sha256: "d0947e6d7d2ad9fbbaf7a87c743bee894aa6e1aafd316b439f9fdfffcf11cf01",
    }),
  compare: [
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/number" },
  ],
  minted: ["/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.specCore6229}/versions/1`,
});

export const layoutStressInventory: readonly InventoryEntry[] = [
  layoutStressAgents,
  layoutStressProjects,
  layoutStressPrioritiesSummary,
  layoutStressMeAgentsState,
  layoutStressLatestReply,
  layoutStressRepliesInbox,
  layoutStressUnknownSummary,
  layoutStressProjectInbox,
  layoutStressInbox,
  layoutStressInboxAgentStates,
  layoutStressAsksWaitingCount,
  layoutStressProjectAsksWaitingCount,
  layoutStressSessionAskCounts,
  layoutStressIssue,
  layoutStressApprovalSpec,
  layoutStressApprovalVerification,
  layoutStressApprovalSpecVersion,
];
