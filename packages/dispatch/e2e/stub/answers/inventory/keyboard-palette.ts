/** Inventory entries for `e2e/keyboard-palette.stub.e2e.ts`, in the states of
 *  `states/keyboard-palette.ts`: the Spec tab of each issue a row opens, the project pages `g d`
 *  and `g p` reach, the searches the palette sends as a row types, the search that fails, the
 *  Inbox question and the issue page it opens, the board's and the list's one issue, and the two
 *  architecture trees.
 *
 *  The shell's reads, the project's empty Inbox, the one project with one question in it, the
 *  empty architecture sources and the empty lists of `CORE-1` are the smoke, keyboard, theme,
 *  layout, strikethrough and polish families' entries, which name no id of a state
 *  (`rows/keyboard-palette.ts`). */
import { everyBuildReadsSearch } from "@legion/contracts";

import { agentStates } from "../builders/agents";
import { asksWaitingCount, askThread, issueAsks, projectAsksWaitingCount } from "../builders/asks";
import { projectArtifacts } from "../builders/documents";
import { inbox } from "../builders/inbox";
import { issueDetail, issueEvents, issueSummary, issuesList } from "../builders/issues";
import { architectureSources, projectArchitecture, projects } from "../builders/projects";
import { references } from "../builders/references";
import { searchResults, searchResultsFailed, searchUnnarrowed } from "../builders/search";
import { defineGetEntry } from "../get-entry";
import {
  ARCHITECTURE_REPO,
  keyboardPaletteArchitectureState,
  keyboardPaletteBoardState,
  keyboardPaletteInboxState,
  keyboardPaletteListState,
  keyboardPaletteNestedArchitectureState,
  keyboardPaletteSearchFaultState,
  keyboardPaletteState,
} from "../states/keyboard-palette";
import { displayTree, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import { emptySpecPage } from "./empty-spec-page";

const alice = { kind: "user", id: "alice", proven: true } as const;
const SESSION = { kind: "session", id: "e2e-palette" } as const;

/** The issues of `keyboard-palette`, in the order the state makes them, so each holds the key and
 *  rank of its place. Each was made and last changed at one time, and its spec with it. */
const ISSUES = [
  {
    name: "astrolabe",
    prefix: "astrolabe",
    title: "Astrolabe calibration",
    rank: "U",
    created: "2026-12-04T17:57:54.201689Z",
  },
  {
    name: "compactMargin",
    prefix: "compact-margin",
    title: "Compact margin",
    rank: "V",
    created: "2026-12-04T17:57:54.223393Z",
  },
  {
    name: "documents",
    prefix: "documents",
    title: "Documents from an issue",
    rank: "W",
    created: "2026-12-04T17:57:54.239943Z",
  },
  {
    name: "failedSearch",
    prefix: "failed-search",
    title: "Failed palette search",
    rank: "X",
    created: "2026-12-04T17:57:54.251449Z",
  },
  {
    name: "longList",
    prefix: "long-list",
    title: "Long list",
    rank: "Y",
    created: "2026-12-04T17:57:54.25989Z",
  },
  {
    name: "openers",
    prefix: "openers",
    title: "Openers",
    rank: "Z",
    created: "2026-12-04T17:57:54.26846Z",
  },
  {
    name: "panels",
    prefix: "panels",
    title: "Panel toggles",
    rank: "a",
    created: "2026-12-04T17:57:54.277827Z",
  },
  {
    name: "railSearch",
    prefix: "rail-search",
    title: "Rail search",
    rank: "b",
    created: "2026-12-04T17:57:54.287118Z",
  },
  {
    name: "shortWindow",
    prefix: "short-window",
    title: "Short window",
    rank: "c",
    created: "2026-12-04T17:57:54.308818Z",
  },
  {
    name: "shrinkingWindow",
    prefix: "shrinking-window",
    title: "Shrinking window",
    rank: "d",
    created: "2026-12-04T17:57:54.318079Z",
  },
] as const;

/** When the state makes Panel toggles' read mark. */
const PANELS_READ_AT = "2026-12-04T17:57:54.33Z";

/** Each issue's Spec tab. Panel toggles' reader holds the read version, so that tab reads the
 *  spec's blocks as parts of it too (`panels-references`) and sends no mark. */
const pages = ISSUES.map((issue, place) => ({
  prefix: issue.prefix,
  ...emptySpecPage(keyboardPaletteState, {
    prefix: `keyboard-palette-${issue.prefix}`,
    key: issue.name,
    specId: `${issue.name}SpecId`,
    number: place + 1,
    title: issue.title,
    status: "triage",
    rank: issue.rank,
    lastSeq: 1,
    created: issue.created,
    updated: issue.created,
    specCreated: issue.created,
    ...(issue.name === "panels" ? { read: { version: 1, at: PANELS_READ_AT } } : {}),
  }),
}));

export const keyboardPaletteProjects = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:57:54.193263Z",
      },
      {
        key: "OPS",
        name: "Operations",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:57:54.195461Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/name" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/name" },
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: "/api/v1/projects",
});

/** The project's open issues, which the List draws and a row's link opens from. */
export const keyboardPaletteIssues = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-issues",
  answer: (ids) =>
    issuesList(
      ISSUES.map((issue) =>
        issueSummary({
          key: ids[issue.name],
          title: issue.title,
          rank: issue.rank,
          created_at: issue.created,
          updated_at: issue.created,
          primary_artifact_id: ids[`${issue.name}SpecId`],
        })
      )
    ),
  compare: [
    { kind: "length", pointer: "" },
    ...ISSUES.flatMap(
      (_, place) =>
        [
          { kind: "value", pointer: `/${place}/key` },
          { kind: "value", pointer: `/${place}/title` },
          { kind: "value", pointer: `/${place}/needs` },
        ] as const
    ),
  ],
  minted: ISSUES.flatMap((_, place) => [`/${place}/created_at`, `/${place}/updated_at`]),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The spec's blocks as its `part_of` edges, which the Spec tab reads once the reader holds a
 *  read version: none, the spec being empty. */
export const keyboardPalettePanelsReferences = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-panels-references",
  answer: (ids) =>
    references({
      node: {
        kind: "artifact",
        id: ids.panelsSpecId,
        issue_key: ids.panels,
        project: "CORE",
        ref: `dispatch://${ids.panels}/spec`,
        made_by: [alice],
        made_at: ISSUES[6].created,
        changed_by: [alice],
        changed_at: ISSUES[6].created,
        parent: { kind: "issue", id: ids.panels, ref: `dispatch://${ids.panels}` },
        parent_version: null,
      },
      edges: [],
    }),
  compare: [
    { kind: "value", pointer: "/node/id" },
    { kind: "value", pointer: "/node/ref" },
    { kind: "length", pointer: "/edges" },
  ],
  minted: ["/node/made_at", "/node/changed_at"],
  path: "/api/v1/references",
  query: (ids) => ({ kind: "part_of", to: `dispatch://${ids.panels}/spec` }),
});

/** What a search answers beside its hits; the record's id and the time it took are the server's. */
function searchParts(total: number, keywords: boolean) {
  return {
    total,
    reachable: total,
    limit: 20,
    offset: 0,
    took_ms: 11,
    query: { operators: [], broadened: false },
    filters: {},
    search_id: "9853791f-1f53-4332-bf2e-d970c1cbec9d",
    ...(keywords ? {} : { degraded: "embedder_unavailable" as const }),
  };
}

const SEARCH_MINTED = ["/search_id", "/took_ms"];

/** Both tiers of "astrolabe" on the project page: the one issue whose title holds the word. */
function astrolabeSearch(keywords: boolean) {
  const query = {
    q: "astrolabe",
    number_project: "CORE",
    ...(keywords ? { keywords_only: "true" } : {}),
  };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(keyboardPaletteState, {
    id: keywords ? "keyboard-palette-astrolabe-keywords" : "keyboard-palette-astrolabe-whole",
    answer: (ids) => {
      const issue = {
        key: ids.astrolabe,
        title: "Astrolabe calibration",
        status: "triage",
      } as const;
      return build({
        results: [
          {
            kind: "issue",
            owner: { kind: "issue", ...issue },
            issue,
            id: ids.astrolabe,
            snippet: "<mark>Astrolabe</mark> calibration",
            snippet_tree: displayTree("keyboard-palette-astrolabe-snippet"),
            rank: 0.00819672131147541,
            href: `/issues/${ids.astrolabe}`,
          },
        ],
        ...searchParts(1, keywords),
      });
    },
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      { kind: "value", pointer: "/results/0/kind" },
      { kind: "value", pointer: "/results/0/id" },
      { kind: "value", pointer: "/results/0/owner" },
      { kind: "value", pointer: "/results/0/snippet" },
      { kind: "value", pointer: "/results/0/snippet_tree" },
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
    ],
    minted: SEARCH_MINTED,
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

export const keyboardPaletteAstrolabeKeywords = astrolabeSearch(true);
export const keyboardPaletteAstrolabeWhole = astrolabeSearch(false);

/** The search of "operations" on an issue of `CORE`: no issue, document or comment holds the
 *  word, and a project is no hit of the search. Both tiers can run before the row picks it. */
function operationsSearch(keywords: boolean) {
  const query = {
    q: "operations",
    number_project: "CORE",
    ...(keywords ? { keywords_only: "true" } : {}),
  };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(keyboardPaletteState, {
    id: keywords ? "keyboard-palette-operations-keywords" : "keyboard-palette-operations-whole",
    answer: () => build(searchParts(0, keywords)),
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
    ],
    minted: SEARCH_MINTED,
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

export const keyboardPaletteOperationsKeywords = operationsSearch(true);
export const keyboardPaletteOperationsWhole = operationsSearch(false);

/** A project's documents no issue holds: `CORE` has none. */
export const keyboardPaletteCoreDocuments = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-core-documents",
  answer: () => projectArtifacts([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/CORE/artifacts",
  query: { unlinked: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardPaletteCoreProjectAsksWaitingCount = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-core-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

/** `OPS` has no document, no issue, nothing in its Inbox and no architecture source. */
export const keyboardPaletteOpsDocuments = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-ops-documents",
  answer: () => projectArtifacts([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/OPS/artifacts",
  query: { unlinked: "true" },
});

export const keyboardPaletteOpsIssues = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-ops-issues",
  answer: () => issuesList([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues",
  query: { project: "OPS", open: "true" },
});

export const keyboardPaletteOpsInbox = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-ops-inbox",
  answer: () => inbox(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/inbox",
  query: { project: "OPS" },
});

export const keyboardPaletteOpsArchitectureSources = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-ops-architecture-sources",
  answer: () => architectureSources([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/OPS/architecture-sources",
});

/** The Blocked on you count of `OPS`'s page: no ask of `OPS` waits on the reader. */
export const keyboardPaletteOpsProjectAsksWaitingCount = defineGetEntry(keyboardPaletteState, {
  id: "keyboard-palette-ops-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/OPS/asks/waiting-count",
});

/** The search of a server whose results read fails, at both tiers the palette asks: the keyword
 *  search as the row types, and the whole search once it pauses. Each answers the route's own
 *  500, whose words the row's alert does not draw. */
const FAILED_COMPARE = [
  { kind: "value", pointer: "/code" },
  { kind: "value", pointer: "/error" },
] as const;

export const keyboardPaletteSearchFaultKeywords = defineGetEntry(keyboardPaletteSearchFaultState, {
  id: "keyboard-palette-search-fault-keywords",
  answer: () => searchResultsFailed(),
  compare: FAILED_COMPARE,
  path: "/api/v1/search/results",
  query: { q: "astrolabe", number_project: "CORE", keywords_only: "true" },
});

export const keyboardPaletteSearchFaultWhole = defineGetEntry(keyboardPaletteSearchFaultState, {
  id: "keyboard-palette-search-fault-whole",
  answer: () => searchResultsFailed(),
  compare: FAILED_COMPARE,
  path: "/api/v1/search/results",
  query: { q: "astrolabe", number_project: "CORE" },
});

const INBOX_ISSUE_CREATED = "2026-12-04T17:57:52.614832Z";
const INBOX_SPEC_CREATED = "2026-12-04T17:57:52.615428Z";
const INBOX_ASK_CREATED = "2026-12-04T17:57:52.636727Z";

/** The question on "Inbox palette", offering Ship and Hold. */
function question(ids: IdMap) {
  return {
    id: ids.askId,
    issue_key: ids.issue,
    artifact_id: null,
    block_id: null,
    author: SESSION,
    kind: "question" as const,
    ...textWithTree("question", "keyboard-palette-question"),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "open" as const,
    opened_event_id: 3,
    created_at: INBOX_ASK_CREATED,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
    options: [
      { id: "b2", ...textWithTree("label", "polish-option-ship") },
      { id: "b3", ...textWithTree("label", "polish-option-hold") },
    ],
    answer: null,
  };
}

/** The question's thread: nothing but its asking session following it. */
const THREAD = {
  replies: [],
  edits: [],
  answers: [],
  followers: [{ session_id: SESSION.id, since: INBOX_ASK_CREATED }],
  claimant: null,
  route: null,
  route_status: null,
  route_holder: null,
  route_status_reason: null,
};

/** What a row reads of the question: its id, which names its Inbox row, and its words. */
const QUESTION_COMPARE = (at: string) =>
  [
    { kind: "value", pointer: `${at}/id` },
    { kind: "value", pointer: `${at}/issue_key` },
    { kind: "value", pointer: `${at}/question_tree` },
    { kind: "value", pointer: `${at}/state` },
    { kind: "length", pointer: `${at}/options` },
    { kind: "value", pointer: `${at}/options/0/label_tree` },
    { kind: "value", pointer: `${at}/options/1/label_tree` },
  ] as const;

const QUESTION_MINTED = (at: string) => [`${at}/created_at`, `${at}/opened_event_id`];

/** The reader's Inbox: the one question. */
export const keyboardPaletteInbox = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox",
  answer: (ids) =>
    inbox([
      {
        ...question(ids),
        issue: { key: ids.issue, title: "Inbox palette", assignee: "alice" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        last_reply: null,
        snoozed_until: null,
        thread: THREAD,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...QUESTION_COMPARE("/0"),
    { kind: "value", pointer: "/0/issue/title" },
    { kind: "value", pointer: "/0/snoozed_until" },
  ],
  minted: [...QUESTION_MINTED("/0"), "/0/thread/followers/0/since"],
  path: "/api/v1/inbox",
});

/** The asks part of the sidebar's Inbox number: the one question waits on the reader. */
export const keyboardPaletteInboxAsksWaitingCount = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 1 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the question's asking session, which its Inbox row names: no session is listed. */
export const keyboardPaletteInboxAgentStates = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: SESSION.id },
});

/** The issue the palette's Open row lands on, at its question. */
export const keyboardPaletteInboxIssue = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issue,
      title: "Inbox palette",
      created_by: alice,
      created_at: INBOX_ISSUE_CREATED,
      updated_at: INBOX_ASK_CREATED,
      primary_artifact_id: ids.specId,
      last_seq: 2,
      artifacts: [
        {
          id: ids.specId,
          issue_key: ids.issue,
          project: "CORE",
          session_id: null,
          ref_key: `${ids.issue}/spec`,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          primary: true,
          created_by: alice,
          created_at: INBOX_SPEC_CREATED,
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: INBOX_ISSUE_CREATED,
              size: 0,
            },
          ],
          approval: { state: "draft", latest_version: 1, carries_version: null },
        },
      ],
      open_asks: [{ ...question(ids), last_reply: null }],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "length", pointer: "/open_asks" },
    ...QUESTION_COMPARE("/open_asks/0"),
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    ...QUESTION_MINTED("/open_asks/0"),
  ],
  path: (ids) => `/api/v1/issues/${ids.issue}`,
});

export const keyboardPaletteInboxIssueAsks = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-issue-asks",
  answer: (ids) => issueAsks([{ ...question(ids), last_reply: null }]),
  compare: [{ kind: "length", pointer: "" }, ...QUESTION_COMPARE("/0")],
  minted: QUESTION_MINTED("/0"),
  path: (ids) => `/api/v1/issues/${ids.issue}/asks`,
  query: { state: "all" },
});

/** The Conversation's read of the question with its thread. */
export const keyboardPaletteInboxIssueAskThreads = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-issue-ask-threads",
  answer: (ids) => issueAsks([{ ...question(ids), last_reply: null, thread: THREAD }]),
  compare: [
    { kind: "length", pointer: "" },
    ...QUESTION_COMPARE("/0"),
    { kind: "length", pointer: "/0/thread/followers" },
  ],
  minted: [...QUESTION_MINTED("/0"), "/0/thread/followers/0/since"],
  path: (ids) => `/api/v1/issues/${ids.issue}/asks`,
  query: { state: "all", thread: "1" },
});

/** The question the issue page opens on, the row that opened the palette. */
export const keyboardPaletteInboxAsk = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-ask",
  answer: (ids) => askThread({ ask: question(ids), ...THREAD }),
  compare: [...QUESTION_COMPARE("/ask"), { kind: "length", pointer: "/followers" }],
  minted: [...QUESTION_MINTED("/ask"), "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.askId}`,
});

/** The issue's first event, which the Conversation reads to know where its history starts. */
export const keyboardPaletteInboxIssueEventsFirst = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-issue-events-first",
  answer: (ids) =>
    issueEvents([
      {
        id: 2,
        issue_key: ids.issue,
        artifact_id: null,
        project: "CORE",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: INBOX_ISSUE_CREATED,
        payload: { key: ids.issue, title: "Inbox palette", status: "triage", needs: [] },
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
  path: (ids) => `/api/v1/issues/${ids.issue}/events`,
  query: { after: "0", limit: "1" },
});

/** The issue's latest event, the question's asking, which the Conversation reads to know where
 *  its history ends. */
export const keyboardPaletteInboxIssueEventsHead = defineGetEntry(keyboardPaletteInboxState, {
  id: "keyboard-palette-inbox-issue-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 3,
        issue_key: ids.issue,
        artifact_id: null,
        project: "CORE",
        seq: 2,
        type: "ask.opened",
        actor: SESSION,
        notify: false,
        created_at: INBOX_ASK_CREATED,
        payload: {
          id: ids.askId,
          issue_key: ids.issue,
          kind: "question",
          author: SESSION,
          question: "Ship it?",
          options: [
            { id: "b2", label: "Ship" },
            { id: "b3", label: "Hold" },
          ],
          state: "open",
          answer: null,
        },
        trees: {
          "payload.question": displayTree("keyboard-palette-question"),
          "payload.options.0.label": displayTree("polish-option-ship"),
          "payload.options.1.label": displayTree("polish-option-hold"),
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
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issue}/events`,
  query: { limit: "1", order: "desc" },
});

/** Both tiers of "open the row" over the Inbox, if the row has not run the Open row by
 *  their 150 ms and 500 ms waits: nothing holds those words. */
function openTheRowSearch(keywords: boolean) {
  const query = { q: "open the row", ...(keywords ? { keywords_only: "true" } : {}) };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(keyboardPaletteInboxState, {
    id: keywords
      ? "keyboard-palette-inbox-open-the-row-keywords"
      : "keyboard-palette-inbox-open-the-row-whole",
    answer: () => build(searchParts(0, keywords)),
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
    ],
    minted: SEARCH_MINTED,
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

export const keyboardPaletteInboxOpenTheRowKeywords = openTheRowSearch(true);
export const keyboardPaletteInboxOpenTheRowWhole = openTheRowSearch(false);

/** The one issue of the board and the list states, as the project's issue reads list it. */
function oneIssueList(ids: IdMap, title: string, created: string) {
  return issuesList([
    issueSummary({
      key: ids.issue,
      title,
      created_at: created,
      updated_at: created,
      primary_artifact_id: ids.specId,
    }),
  ]);
}

const ONE_ISSUE_COMPARE = [
  { kind: "length", pointer: "" },
  { kind: "value", pointer: "/0/key" },
  { kind: "value", pointer: "/0/title" },
  { kind: "value", pointer: "/0/status" },
  { kind: "value", pointer: "/0/needs" },
] as const;

const ONE_ISSUE_MINTED = ["/0/created_at", "/0/updated_at"];

const BOARD_CREATED = "2026-12-04T17:57:53.383371Z";
const LIST_CREATED = "2026-12-04T17:57:55.684536Z";

/** Every issue of the project, which the Board reads for its Done rail. */
export const keyboardPaletteBoardIssues = defineGetEntry(keyboardPaletteBoardState, {
  id: "keyboard-palette-board-issues",
  answer: (ids) => oneIssueList(ids, "Board palette", BOARD_CREATED),
  compare: ONE_ISSUE_COMPARE,
  minted: ONE_ISSUE_MINTED,
  path: "/api/v1/issues",
  query: { project: "CORE" },
});

export const keyboardPaletteBoardOpenIssues = defineGetEntry(keyboardPaletteBoardState, {
  id: "keyboard-palette-board-open-issues",
  answer: (ids) => oneIssueList(ids, "Board palette", BOARD_CREATED),
  compare: ONE_ISSUE_COMPARE,
  minted: ONE_ISSUE_MINTED,
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The card's page, which the palette's Open issue row opens. */
const boardPage = emptySpecPage(keyboardPaletteBoardState, {
  prefix: "keyboard-palette-board",
  key: "issue",
  specId: "specId",
  number: 1,
  title: "Board palette",
  status: "triage",
  rank: "U",
  lastSeq: 1,
  created: BOARD_CREATED,
  updated: BOARD_CREATED,
  specCreated: "2026-12-04T17:57:53.383958Z",
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardPaletteBoardProjectAsksWaitingCount = defineGetEntry(
  keyboardPaletteBoardState,
  {
    id: "keyboard-palette-board-project-asks-waiting-count",
    answer: () => projectAsksWaitingCount(),
    compare: [{ kind: "value", pointer: "/count" }],
    path: "/api/v1/projects/CORE/asks/waiting-count",
  }
);

export const keyboardPaletteListOpenIssues = defineGetEntry(keyboardPaletteListState, {
  id: "keyboard-palette-list-open-issues",
  answer: (ids) => oneIssueList(ids, "List palette", LIST_CREATED),
  compare: ONE_ISSUE_COMPARE,
  minted: ONE_ISSUE_MINTED,
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The row's page, which the palette's Open issue row opens. */
const listPage = emptySpecPage(keyboardPaletteListState, {
  prefix: "keyboard-palette-list",
  key: "issue",
  specId: "specId",
  number: 1,
  title: "List palette",
  status: "triage",
  rank: "U",
  lastSeq: 1,
  created: LIST_CREATED,
  updated: LIST_CREATED,
  specCreated: "2026-12-04T17:57:55.685004Z",
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardPaletteListProjectAsksWaitingCount = defineGetEntry(keyboardPaletteListState, {
  id: "keyboard-palette-list-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

/** One synced source of each architecture state: the repository, its branch and the commit the
 *  fake GitHub derives from the files, when the sync read it, and how many components it holds. */
interface SyncedSource {
  readonly created: string;
  readonly synced: string;
  readonly commit: string;
  readonly components: number;
}

/** One component of the source, with no dependency, path or issue. */
function component(id: string, title: string, parent: string | null, prose: StubTreeName) {
  return {
    id,
    source: ARCHITECTURE_REPO,
    title,
    parent,
    depends_on: [],
    paths: [],
    external: false,
    ...textWithTree("prose", prose),
    done: 0,
    total: 0,
    own_done: 0,
    own_total: 0,
    issues: [],
  };
}

const PLATFORM = component("platform", "Platform", null, "keyboard-palette-platform-prose");
const WEB = component("web", "Web", "platform", "keyboard-palette-web-prose");

function architectureTree(source: SyncedSource, components: readonly (typeof PLATFORM)[]) {
  return projectArchitecture({
    sources: [
      {
        repo: ARCHITECTURE_REPO,
        branch: "main",
        last_commit: source.commit,
        last_sync_at: source.synced,
        last_error: null,
      },
    ],
    totals: {
      issues_done: 0,
      issues_total: 0,
      unassigned: 0,
      not_architectural: 0,
      components_without_work: components.length,
      retired_links: 0,
    },
    components: [...components],
  });
}

/** What the Architecture tab reads of each component: its id, which names its row and its
 *  address, its title, the parent its level sits under, and its words. */
function treeCompare(count: number) {
  return [
    { kind: "length", pointer: "/sources" },
    { kind: "value", pointer: "/sources/0/repo" },
    { kind: "value", pointer: "/sources/0/last_error" },
    { kind: "length", pointer: "/components" },
    ...Array.from(
      { length: count },
      (_, place) =>
        [
          { kind: "value", pointer: `/components/${place}/id` },
          { kind: "value", pointer: `/components/${place}/title` },
          { kind: "value", pointer: `/components/${place}/parent` },
          { kind: "value", pointer: `/components/${place}/prose_tree` },
        ] as const
    ).flat(),
  ] as const;
}

const TREE_MINTED = ["/sources/0/last_commit", "/sources/0/last_sync_at"];

function sources(source: SyncedSource) {
  return architectureSources([
    {
      project: "CORE",
      repo: ARCHITECTURE_REPO,
      branch: "main",
      enabled: true,
      created_by: alice,
      created_at: source.created,
      last_sync_at: source.synced,
      last_commit: source.commit,
      last_error: null,
      components: source.components,
    },
  ]);
}

const SOURCES_COMPARE = [
  { kind: "length", pointer: "" },
  { kind: "value", pointer: "/0/repo" },
  { kind: "value", pointer: "/0/branch" },
  { kind: "value", pointer: "/0/enabled" },
  { kind: "value", pointer: "/0/last_error" },
  { kind: "value", pointer: "/0/components" },
] as const;

const SOURCES_MINTED = ["/0/created_at", "/0/last_sync_at", "/0/last_commit"];

const ONE_COMPONENT: SyncedSource = {
  created: "2026-12-04T17:57:58.311185Z",
  synced: "2026-12-04T17:57:58.316079Z",
  commit: "82565cf607c8cca27ed7d419e2e3cd23753d897f",
  components: 1,
};

const TWO_COMPONENTS: SyncedSource = {
  created: "2026-12-04T17:58:00.755159Z",
  synced: "2026-12-04T17:58:00.760269Z",
  commit: "c32cb2e62cb82f1c5d6d22a481b0a5d1c3e9f852",
  components: 2,
};

export const keyboardPaletteArchitectureTree = defineGetEntry(keyboardPaletteArchitectureState, {
  id: "keyboard-palette-architecture-tree",
  answer: () => architectureTree(ONE_COMPONENT, [PLATFORM]),
  compare: treeCompare(1),
  minted: TREE_MINTED,
  path: "/api/v1/projects/CORE/architecture",
});

export const keyboardPaletteArchitectureSources = defineGetEntry(keyboardPaletteArchitectureState, {
  id: "keyboard-palette-architecture-sources",
  answer: () => sources(ONE_COMPONENT),
  compare: SOURCES_COMPARE,
  minted: SOURCES_MINTED,
  path: "/api/v1/projects/CORE/architecture-sources",
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardPaletteArchitectureProjectAsksWaitingCount = defineGetEntry(
  keyboardPaletteArchitectureState,
  {
    id: "keyboard-palette-architecture-project-asks-waiting-count",
    answer: () => projectAsksWaitingCount(),
    compare: [{ kind: "value", pointer: "/count" }],
    path: "/api/v1/projects/CORE/asks/waiting-count",
  }
);

export const keyboardPaletteNestedArchitectureTree = defineGetEntry(
  keyboardPaletteNestedArchitectureState,
  {
    id: "keyboard-palette-nested-architecture-tree",
    answer: () => architectureTree(TWO_COMPONENTS, [PLATFORM, WEB]),
    compare: treeCompare(2),
    minted: TREE_MINTED,
    path: "/api/v1/projects/CORE/architecture",
  }
);

export const keyboardPaletteNestedArchitectureSources = defineGetEntry(
  keyboardPaletteNestedArchitectureState,
  {
    id: "keyboard-palette-nested-architecture-sources",
    answer: () => sources(TWO_COMPONENTS),
    compare: SOURCES_COMPARE,
    minted: SOURCES_MINTED,
    path: "/api/v1/projects/CORE/architecture-sources",
  }
);

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardPaletteNestedArchitectureProjectAsksWaitingCount = defineGetEntry(
  keyboardPaletteNestedArchitectureState,
  {
    id: "keyboard-palette-nested-architecture-project-asks-waiting-count",
    answer: () => projectAsksWaitingCount(),
    compare: [{ kind: "value", pointer: "/count" }],
    path: "/api/v1/projects/CORE/asks/waiting-count",
  }
);

export const keyboardPaletteInventory: readonly InventoryEntry[] = [
  keyboardPaletteProjects,
  keyboardPaletteIssues,
  // Astrolabe calibration is `CORE-1`, whose empty lists other families answer.
  ...pages.flatMap(({ prefix, page, lists }) =>
    prefix === "astrolabe" ? page : [...page, ...lists]
  ),
  keyboardPalettePanelsReferences,
  keyboardPaletteAstrolabeKeywords,
  keyboardPaletteAstrolabeWhole,
  keyboardPaletteOperationsKeywords,
  keyboardPaletteOperationsWhole,
  keyboardPaletteCoreDocuments,
  keyboardPaletteCoreProjectAsksWaitingCount,
  keyboardPaletteOpsDocuments,
  keyboardPaletteOpsIssues,
  keyboardPaletteOpsInbox,
  keyboardPaletteOpsArchitectureSources,
  keyboardPaletteOpsProjectAsksWaitingCount,
  keyboardPaletteSearchFaultKeywords,
  keyboardPaletteSearchFaultWhole,
  keyboardPaletteInbox,
  keyboardPaletteInboxAsksWaitingCount,
  keyboardPaletteInboxAgentStates,
  keyboardPaletteInboxIssue,
  keyboardPaletteInboxIssueAsks,
  keyboardPaletteInboxIssueAskThreads,
  keyboardPaletteInboxAsk,
  keyboardPaletteInboxIssueEventsFirst,
  keyboardPaletteInboxIssueEventsHead,
  keyboardPaletteInboxOpenTheRowKeywords,
  keyboardPaletteInboxOpenTheRowWhole,
  keyboardPaletteBoardIssues,
  keyboardPaletteBoardOpenIssues,
  ...boardPage.page,
  keyboardPaletteBoardProjectAsksWaitingCount,
  keyboardPaletteListOpenIssues,
  ...listPage.page,
  keyboardPaletteListProjectAsksWaitingCount,
  keyboardPaletteArchitectureTree,
  keyboardPaletteArchitectureSources,
  keyboardPaletteArchitectureProjectAsksWaitingCount,
  keyboardPaletteNestedArchitectureTree,
  keyboardPaletteNestedArchitectureSources,
  keyboardPaletteNestedArchitectureProjectAsksWaitingCount,
];
