import { expect, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";

import {
  architectureQuery,
  artifactTextQuery,
  documentSummaryQuery,
  issueSummaryQuery,
  messageQuery,
} from "../features/refs/reference-target";
import { requireEventReload, subscribeEventReload } from "./event-compatibility";
import { unknownEventTargets } from "./event-refresh";
import { legionIssueQuery } from "./legion-issue";
import {
  artifactBlocksQuery,
  handoffsQuery,
  issueCollaboratorsQuery,
  issueCoverageQuery,
  issueQuery,
  issueResultsQuery,
  issueStepsQuery,
  legionDaemonQuery,
  myRepliesKey,
  myRepliesOwnerQuery,
  projectArchitectureSourcesQuery,
  projectIssuesQuery,
} from "./queries";
import { refreshQueries } from "./query-refresh";

const DOCUMENT = "11111111-1111-4111-8111-111111111111";
const OTHER_DOCUMENT = "22222222-2222-4222-8222-222222222222";

// Literal reader keys, not the selector being checked. An issue's ask or comment names its issue
// and no owning document (`asks_one_owner` and `comments_one_owner` in the server's
// store/migrations/0009_project_artifacts.up.sql): its anchor, its block's document or the
// document it asks approval of is what ties it to a document.
const cached = [
  { key: ["issue-summary", "CORE-1"], data: {} },
  { key: ["issue-summary", "CORE-2"], data: {} },
  { key: ["ask", "a"], data: { ask: { issue_key: "CORE-1", artifact_id: null, anchor: null } } },
  { key: ["ask", "b"], data: { ask: { issue_key: "CORE-2", artifact_id: null, anchor: null } } },
  {
    key: ["comment", "a"],
    data: { comment: { issue_key: "CORE-1", artifact_id: null, anchor: null } },
  },
  {
    key: ["comment", "b"],
    data: { comment: { issue_key: "CORE-2", artifact_id: null, anchor: null } },
  },
  { key: ["references", "to", "dispatch://CORE-1"], data: { node: { issue_key: "CORE-1" } } },
  { key: ["references", "to", "dispatch://CORE-2"], data: { node: { issue_key: "CORE-2" } } },
  { key: ["artifact-ref", "CORE/a"], data: { id: DOCUMENT, issue_key: null } },
  { key: ["artifact-ref", "CORE/b"], data: { id: OTHER_DOCUMENT, issue_key: null } },
  { key: documentSummaryQuery("CORE", "a").queryKey, data: { id: DOCUMENT } },
  { key: documentSummaryQuery("CORE", "b").queryKey, data: { id: OTHER_DOCUMENT } },
  { key: ["references", "questions", "artifact", DOCUMENT], data: { document: { id: DOCUMENT } } },
  {
    key: ["references", "questions", "artifact", OTHER_DOCUMENT],
    data: { document: { id: OTHER_DOCUMENT } },
  },
  {
    key: ["ask", "anchored-a"],
    data: { ask: { issue_key: "CORE-1", artifact_id: null, anchor: { artifact_id: DOCUMENT } } },
  },
  {
    key: ["ask", "anchored-b"],
    data: {
      ask: { issue_key: "CORE-1", artifact_id: null, anchor: { artifact_id: OTHER_DOCUMENT } },
    },
  },
  { key: ["issue-messages", "CORE-1"], data: [] },
  { key: ["issue-messages", "CORE-2"], data: [] },
  {
    key: ["ask-thread", "block-a"],
    data: {
      ask: {
        issue_key: "CORE-1",
        artifact_id: null,
        anchor: null,
        block_artifact: { id: DOCUMENT },
      },
    },
  },
  {
    key: ["comment", "anchored-a"],
    data: {
      comment: { issue_key: "CORE-1", artifact_id: null, anchor: { artifact_id: DOCUMENT } },
    },
  },
  // A project document's own ask: the one row whose `artifact_id` is set.
  { key: ["ask", "on-document"], data: { ask: { issue_key: null, artifact_id: DOCUMENT } } },
  // An approval request on the spec that also covers DOCUMENT, the issue's Verification document.
  {
    key: ["ask", "approval"],
    data: {
      ask: {
        issue_key: "CORE-1",
        artifact_id: null,
        anchor: null,
        approval: {
          artifact_id: OTHER_DOCUMENT,
          documents: [{ artifact_id: OTHER_DOCUMENT }, { artifact_id: DOCUMENT }],
        },
      },
    },
  },
] as const;

const IN_DOCUMENT = [8, 10, 12, 14, 18, 19, 20, 21];

for (const [name, raw, selected] of [
  ["issue", { issue_key: "CORE-1", project: "CORE" }, [0, 2, 4, 6, 14, 15, 16, 18, 19, 21]],
  ["document", { artifact_id: DOCUMENT, project: "CORE" }, IN_DOCUMENT],
  ["anchored payload", { payload: { anchor: { artifact_id: DOCUMENT } } }, IN_DOCUMENT],
  ["block payload", { payload: { block_artifact: { id: DOCUMENT } } }, IN_DOCUMENT],
  [
    "document narrows cached content to the document",
    { issue_key: "CORE-1", artifact_id: DOCUMENT },
    [0, 6, 8, 10, 12, 14, 16, 18, 19, 20, 21],
  ],
  ["unscoped", { payload: {} }, []],
] as const) {
  test(`unknown ${name} invalidates exactly its cached readers`, () => {
    const client = new QueryClient();
    try {
      for (const { key, data } of cached) client.setQueryData(key, data);
      refreshQueries(client, unknownEventTargets(raw));
      expect(
        cached.flatMap(({ key }, index) =>
          client.getQueryState(key)?.isInvalidated ? [index] : []
        )
      ).toEqual([...selected]);
    } finally {
      client.clear();
    }
  });
}

// Every reader the web app keys by an issue, a document or a project: from its query builder
// where one exists, else as its component keys it.
const issueReaders = (key: string): QueryKey[] => [
  issueQuery(key).queryKey,
  issueCoverageQuery(key).queryKey,
  issueResultsQuery(key).queryKey,
  issueCollaboratorsQuery(key).queryKey,
  issueStepsQuery(key).queryKey,
  ["issue", key, "references"],
  issueSummaryQuery(key).queryKey,
  ["asks", key],
  ["asks", key, "open"],
  ["asks", key, "thread"],
  ["comments", key],
  ["events", key],
  ["events", key, "head"],
  ["issue-messages", key],
  messageQuery(key, "m-1").queryKey,
  ["artifacts", key],
  handoffsQuery(key).queryKey,
  ["subscribers", key],
  ["decisions", key],
  myRepliesOwnerQuery({ issue: key }).queryKey,
  [...myRepliesKey, "dashboard", key],
];
const documentReaders = (id: string): QueryKey[] => [
  ["artifact", id],
  artifactBlocksQuery(id).queryKey,
  artifactTextQuery(id, undefined).queryKey,
  artifactTextQuery(id, 2).queryKey,
  ["artifact", id, "asks"],
  ["subscribers", id],
  ["artifact-reviews", id],
  ["references", "questions", "artifact", id],
  myRepliesOwnerQuery({ artifact: id }).queryKey,
  // A decisions document's comments, read through its issue's route (`useWaitingItems.ts`).
  ["comments", "CORE-9", { artifact: id }],
];
const projectReaders = (project: string): QueryKey[] => [
  ["project", project],
  ["project", project, "artifacts"],
  architectureQuery(project).queryKey,
  ["components", project],
  projectArchitectureSourcesQuery(project).queryKey,
  legionDaemonQuery(project).queryKey,
  ["inbox", project],
];
// Keyed by their project, but each reads issues or documents in it, which a project id alone does
// not name: a document summary, the related-items search, a board's missing parents, a board.
const projectWideReaders = (project: string): QueryKey[] => [
  documentSummaryQuery(project, "a").queryKey,
  ["related", project, "A title"],
  ["issue-ancestors", project, "CORE-9"],
  projectIssuesQuery(project, []).queryKey,
];

for (const [owner, raw, own, others] of [
  [
    "issue",
    { issue_key: "CORE-1", project: "CORE" },
    issueReaders("CORE-1"),
    [...issueReaders("CORE-2"), ...documentReaders(DOCUMENT), ...projectReaders("CORE")],
  ],
  [
    "document",
    { artifact_id: DOCUMENT, project: "CORE" },
    documentReaders(DOCUMENT),
    [...documentReaders(OTHER_DOCUMENT), ...issueReaders("CORE-1"), ...projectReaders("CORE")],
  ],
  [
    "project",
    { project: "CORE" },
    projectReaders("CORE"),
    [
      ...projectReaders("OPS"),
      ...projectWideReaders("CORE"),
      ...issueReaders("CORE-1"),
      ...documentReaders(DOCUMENT),
    ],
  ],
] as const) {
  test(`unknown ${owner} event refreshes every reader keyed by it, and none of another`, () => {
    const client = new QueryClient();
    try {
      for (const key of [...own, ...others]) client.setQueryData(key, {});
      refreshQueries(client, unknownEventTargets(raw));
      const refreshed = (key: QueryKey) => client.getQueryState(key)?.isInvalidated === true;
      expect({
        missed: own.filter((key) => !refreshed(key)),
        widened: others.filter(refreshed),
      }).toEqual({ missed: [], widened: [] });
    } finally {
      client.clear();
    }
  });
}

// A live reader keyed by the issue is the socket's (`meta.live`), which keeps it current: a refresh
// passes it by. The control is the same key without the live options, which the selector reaches.
test("unknown issue event leaves the issue's live Legion state to its socket", () => {
  const live = new QueryClient();
  const plain = new QueryClient();
  try {
    const legion = legionIssueQuery("CORE-1");
    live.getQueryCache().build(live, legion);
    live.setQueryData(legion.queryKey, {});
    plain.setQueryData(legion.queryKey, {});
    refreshQueries(live, unknownEventTargets({ issue_key: "CORE-1" }));
    refreshQueries(plain, unknownEventTargets({ issue_key: "CORE-1" }));
    expect({
      live: live.getQueryState(legion.queryKey)?.isInvalidated,
      plain: plain.getQueryState(legion.queryKey)?.isInvalidated,
    }).toEqual({ live: false, plain: true });
  } finally {
    live.clear();
    plain.clear();
  }
});

// Keys Dispatch never writes - a project of one letter or of eleven, an issue numbered 0 - name
// no scope: contracts' grammar decides, not a looser copy of it.
for (const raw of [
  { issue_key: "CORE-0" },
  { issue_key: "C-1" },
  { payload: { key: "ABCDEFGHIJK-1" } },
  { project: "C" },
  { payload: { project: "ABCDEFGHIJK" } },
]) {
  test(`unknown event naming ${JSON.stringify(raw)} names no scope`, () => {
    expect(unknownEventTargets(raw)).toEqual([]);
  });
}

test("reload subscriptions stop receiving events after cleanup", () => {
  let first = 0;
  let second = 0;
  const stopFirst = subscribeEventReload(() => {
    first += 1;
  });
  const stopSecond = subscribeEventReload(() => {
    second += 1;
  });
  try {
    requireEventReload();
    stopFirst();
    requireEventReload();
    expect([first, second]).toEqual([1, 2]);
  } finally {
    stopFirst();
    stopSecond();
  }
});
