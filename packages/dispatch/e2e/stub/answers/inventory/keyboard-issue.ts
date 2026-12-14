/** Inventory entries for `e2e/keyboard-issue.stub.e2e.ts`: the project List's and Board's reads of
 *  each state's issues, and the Spec tab of each issue a row opens (`states/keyboard-issue.ts`).
 *
 *  The shell's reads, the one project, its empty Inbox and architecture sources, and the empty
 *  asks, comments, decisions and subscribers of `CORE-1` are the smoke, layout, keyboard, theme,
 *  strikethrough and polish families' entries, which name no id of a state
 *  (`rows/keyboard-issue.ts`). */
import { projectAsksWaitingCount } from "../builders/asks";
import { issueSummary, issuesList } from "../builders/issues";
import { defineGetEntry } from "../get-entry";
import {
  keyboardIssueBandsState,
  keyboardIssueBoardState,
  keyboardIssueClosedState,
  keyboardIssueCollapsedState,
  keyboardIssueListState,
} from "../states/keyboard-issue";
import type { IdMap, InventoryEntry } from "../types";
import { emptySpecPage } from "./empty-spec-page";

/** One issue of a list, by its name in the state's id map. */
interface ListedIssue {
  readonly name: string;
  readonly title: string;
  readonly status: "backlog" | "todo" | "in_progress" | "done";
  readonly rank: string;
  readonly created: string;
  readonly updated: string;
  readonly closed?: string;
}

/** The project's issues as `GET /api/v1/issues` lists them, by rank: the order they were made. */
function listOf(ids: IdMap, issues: readonly ListedIssue[]) {
  return issuesList(
    issues.map((issue) =>
      issueSummary({
        key: ids[issue.name],
        title: issue.title,
        status: issue.status,
        rank: issue.rank,
        created_at: issue.created,
        updated_at: issue.updated,
        closed_at: issue.closed ?? null,
        last_seq: 2,
        primary_artifact_id: ids[`${issue.name}SpecId`],
      })
    )
  );
}

/** What the List and the Board read of each row: its key and title, which name it, and the status
 *  whose band or column holds it. */
function listCompare(issues: readonly ListedIssue[]) {
  return [
    { kind: "length", pointer: "" },
    ...issues.flatMap(
      (_, place) =>
        [
          { kind: "value", pointer: `/${place}/key` },
          { kind: "value", pointer: `/${place}/title` },
          { kind: "value", pointer: `/${place}/status` },
          { kind: "value", pointer: `/${place}/needs` },
        ] as const
    ),
  ] as const;
}

function listMinted(issues: readonly ListedIssue[]): string[] {
  return issues.flatMap((issue, place) => [
    `/${place}/created_at`,
    `/${place}/updated_at`,
    ...(issue.closed === undefined ? [] : [`/${place}/closed_at`]),
  ]);
}

const LIST: readonly ListedIssue[] = [
  {
    name: "alpha",
    title: "Alpha",
    status: "todo",
    rank: "U",
    created: "2026-12-04T17:57:43.905594Z",
    updated: "2026-12-04T17:57:43.916942Z",
  },
  {
    name: "bravo",
    title: "Bravo",
    status: "todo",
    rank: "V",
    created: "2026-12-04T17:57:43.920352Z",
    updated: "2026-12-04T17:57:43.933422Z",
  },
  {
    name: "charlie",
    title: "Charlie",
    status: "todo",
    rank: "W",
    created: "2026-12-04T17:57:43.936532Z",
    updated: "2026-12-04T17:57:43.946192Z",
  },
];

export const keyboardIssueListIssues = defineGetEntry(keyboardIssueListState, {
  id: "keyboard-issue-list-issues",
  answer: (ids) => listOf(ids, LIST),
  compare: listCompare(LIST),
  minted: listMinted(LIST),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** Alpha's page, which Enter opens: `CORE-1`, whose empty lists other families answer. */
const listAlpha = emptySpecPage(keyboardIssueListState, {
  prefix: "keyboard-issue-list-alpha",
  key: "alpha",
  specId: "alphaSpecId",
  number: 1,
  title: "Alpha",
  status: "todo",
  rank: "U",
  lastSeq: 2,
  created: "2026-12-04T17:57:43.905594Z",
  updated: "2026-12-04T17:57:43.916942Z",
  specCreated: "2026-12-04T17:57:43.906102Z",
});

/** Bravo's page, which `o` opens. */
const listBravo = emptySpecPage(keyboardIssueListState, {
  prefix: "keyboard-issue-list-bravo",
  key: "bravo",
  specId: "bravoSpecId",
  number: 2,
  title: "Bravo",
  status: "todo",
  rank: "V",
  lastSeq: 2,
  created: "2026-12-04T17:57:43.920352Z",
  updated: "2026-12-04T17:57:43.933422Z",
  specCreated: "2026-12-04T17:57:43.920757Z",
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardIssueListProjectAsksWaitingCount = defineGetEntry(keyboardIssueListState, {
  id: "keyboard-issue-list-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

const BANDS: readonly ListedIssue[] = [
  {
    name: "alpha",
    title: "Alpha",
    status: "backlog",
    rank: "U",
    created: "2026-12-04T17:57:45.489604Z",
    updated: "2026-12-04T17:57:45.501895Z",
  },
  {
    name: "bravo",
    title: "Bravo",
    status: "todo",
    rank: "V",
    created: "2026-12-04T17:57:45.505746Z",
    updated: "2026-12-04T17:57:45.516438Z",
  },
  {
    name: "mike",
    title: "Mike",
    status: "in_progress",
    rank: "W",
    created: "2026-12-04T17:57:45.519249Z",
    updated: "2026-12-04T17:57:45.529031Z",
  },
  {
    name: "zulu",
    title: "Zulu",
    status: "done",
    rank: "X",
    created: "2026-12-04T17:57:45.531643Z",
    updated: "2026-12-04T17:57:45.54447Z",
    closed: "2026-12-04T17:57:45.545484Z",
  },
];

/** Every issue of the project, the closed one too, which a table of every status reads. */
export const keyboardIssueBandsIssues = defineGetEntry(keyboardIssueBandsState, {
  id: "keyboard-issue-bands-issues",
  answer: (ids) => listOf(ids, BANDS),
  compare: listCompare(BANDS),
  minted: listMinted(BANDS),
  path: "/api/v1/issues",
  query: { project: "CORE" },
});

const BANDS_OPEN = BANDS.filter((issue) => issue.closed === undefined);

export const keyboardIssueBandsOpenIssues = defineGetEntry(keyboardIssueBandsState, {
  id: "keyboard-issue-bands-open-issues",
  answer: (ids) => listOf(ids, BANDS_OPEN),
  compare: listCompare(BANDS_OPEN),
  minted: listMinted(BANDS_OPEN),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardIssueBandsProjectAsksWaitingCount = defineGetEntry(keyboardIssueBandsState, {
  id: "keyboard-issue-bands-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

/** The closed issue's page, whose header disables what a closed issue cannot change. */
const closed = emptySpecPage(keyboardIssueClosedState, {
  prefix: "keyboard-issue-closed",
  key: "issue",
  specId: "specId",
  number: 1,
  title: "Closed issue",
  status: "done",
  rank: "U",
  lastSeq: 2,
  created: "2026-12-04T17:57:46.242324Z",
  updated: "2026-12-04T17:57:46.257946Z",
  specCreated: "2026-12-04T17:57:46.242648Z",
  closed: "2026-12-04T17:57:46.258662Z",
});

const COLLAPSED: readonly ListedIssue[] = [
  {
    name: "alpha",
    title: "Alpha",
    status: "backlog",
    rank: "U",
    created: "2026-12-04T17:57:46.936989Z",
    updated: "2026-12-04T17:57:46.948005Z",
  },
  {
    name: "bravo",
    title: "Bravo",
    status: "todo",
    rank: "V",
    created: "2026-12-04T17:57:46.951252Z",
    updated: "2026-12-04T17:57:46.962352Z",
  },
];

export const keyboardIssueCollapsedOpenIssues = defineGetEntry(keyboardIssueCollapsedState, {
  id: "keyboard-issue-collapsed-open-issues",
  answer: (ids) => listOf(ids, COLLAPSED),
  compare: listCompare(COLLAPSED),
  minted: listMinted(COLLAPSED),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardIssueCollapsedProjectAsksWaitingCount = defineGetEntry(
  keyboardIssueCollapsedState,
  {
    id: "keyboard-issue-collapsed-project-asks-waiting-count",
    answer: () => projectAsksWaitingCount(),
    compare: [{ kind: "value", pointer: "/count" }],
    path: "/api/v1/projects/CORE/asks/waiting-count",
  }
);

const BOARD: readonly ListedIssue[] = [
  {
    name: "alpha",
    title: "Alpha",
    status: "todo",
    rank: "U",
    created: "2026-12-04T17:57:47.813913Z",
    updated: "2026-12-04T17:57:47.825115Z",
  },
];

/** Every issue of the project, which the Board reads for its Done rail. */
export const keyboardIssueBoardIssues = defineGetEntry(keyboardIssueBoardState, {
  id: "keyboard-issue-board-issues",
  answer: (ids) => listOf(ids, BOARD),
  compare: listCompare(BOARD),
  minted: listMinted(BOARD),
  path: "/api/v1/issues",
  query: { project: "CORE" },
});

export const keyboardIssueBoardOpenIssues = defineGetEntry(keyboardIssueBoardState, {
  id: "keyboard-issue-board-open-issues",
  answer: (ids) => listOf(ids, BOARD),
  compare: listCompare(BOARD),
  minted: listMinted(BOARD),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const keyboardIssueBoardProjectAsksWaitingCount = defineGetEntry(keyboardIssueBoardState, {
  id: "keyboard-issue-board-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

export const keyboardIssueInventory: readonly InventoryEntry[] = [
  keyboardIssueListIssues,
  ...listAlpha.page,
  ...listBravo.page,
  ...listBravo.lists,
  keyboardIssueListProjectAsksWaitingCount,
  keyboardIssueBandsIssues,
  keyboardIssueBandsOpenIssues,
  keyboardIssueBandsProjectAsksWaitingCount,
  ...closed.page,
  keyboardIssueCollapsedOpenIssues,
  keyboardIssueCollapsedProjectAsksWaitingCount,
  keyboardIssueBoardIssues,
  keyboardIssueBoardOpenIssues,
  keyboardIssueBoardProjectAsksWaitingCount,
];
