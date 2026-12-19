import { expect, test } from "bun:test";
import type { QueryKey } from "@tanstack/react-query";

import { inboxQuery } from "../features/inbox/inbox-query";
import {
  architectureQuery,
  artifactTextQuery,
  documentSummaryQuery,
  issueSummaryQuery,
  messageQuery,
} from "../features/refs/reference-target";
import {
  type ReloadReason,
  requireBuildReload,
  requireEventReload,
  subscribeReload,
} from "./event-compatibility";
import { unknownEventTargets } from "./event-refresh";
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
  referenceTargetsQuery,
} from "./queries";
import { DispatchQueryClient } from "./query-client";
import { refreshQueries } from "./query-refresh";

const DOCUMENT = "11111111-1111-4111-8111-111111111111";
const OTHER_DOCUMENT = "22222222-2222-4222-8222-222222222222";
/** CORE-1's spec: a document the cache lists for the issue. */
const SPEC = "33333333-3333-4333-8333-333333333333";

/** A cached read: its key and the answer Dispatch gives it. */
interface Cached {
  readonly key: QueryKey;
  readonly data: unknown;
}

/** Caches `entries`, refreshes for an unknown event of `raw`, and answers the keys it reached, in
 *  the order `entries` lists them. */
function refreshedBy(raw: unknown, entries: readonly Cached[]): QueryKey[] {
  const client = new DispatchQueryClient();
  try {
    for (const { key, data } of entries) client.setQueryData(key, data);
    refreshQueries(client, unknownEventTargets(raw));
    return entries.flatMap(({ key }) => (client.getQueryState(key)?.isInvalidated ? [key] : []));
  } finally {
    client.clear();
  }
}

// Reads whose owner is in their answer, as Dispatch answers them. An issue's ask or comment names
// its issue and no owning document (`asks_one_owner` and `comments_one_owner` in the server's
// store/migrations/0009_project_artifacts.up.sql): its anchor, its block's document or the
// documents it asks approval of tie it to one. A question map answers the document its source's
// text belongs to (`referenceQuestions` in the server's api/references.go).
const ON_CORE_1 = { issue_key: "CORE-1", artifact_id: null, anchor: null };
const CONTENT: readonly Cached[] = [
  { key: ["issue-summary", "CORE-1"], data: { key: "CORE-1", documents: [{ id: SPEC }] } },
  { key: ["issue-summary", "CORE-2"], data: { key: "CORE-2", documents: [] } },
  { key: ["issue-messages", "CORE-1"], data: [] },
  { key: ["issue-messages", "CORE-2"], data: [] },
  { key: ["ask", "on-CORE-1"], data: { ask: ON_CORE_1 } },
  { key: ["ask", "on-CORE-2"], data: { ask: { ...ON_CORE_1, issue_key: "CORE-2" } } },
  { key: ["comment", "on-CORE-1"], data: { comment: ON_CORE_1 } },
  { key: ["comment", "on-CORE-2"], data: { comment: { ...ON_CORE_1, issue_key: "CORE-2" } } },
  {
    key: ["ask", "anchored-in-document"],
    data: { ask: { ...ON_CORE_1, anchor: { artifact_id: DOCUMENT } } },
  },
  {
    key: ["ask", "anchored-in-other-document"],
    data: { ask: { ...ON_CORE_1, anchor: { artifact_id: OTHER_DOCUMENT } } },
  },
  {
    key: ["ask-thread", "block-in-document"],
    data: { ask: { ...ON_CORE_1, block_artifact: { id: DOCUMENT } } },
  },
  {
    key: ["comment", "anchored-in-document"],
    data: { comment: { ...ON_CORE_1, anchor: { artifact_id: DOCUMENT } } },
  },
  {
    key: ["ask", "approval-covering-document"],
    data: {
      ask: {
        ...ON_CORE_1,
        approval: {
          artifact_id: OTHER_DOCUMENT,
          documents: [{ artifact_id: OTHER_DOCUMENT }, { artifact_id: DOCUMENT }],
        },
      },
    },
  },
  // A project document's own ask: the one row whose `artifact_id` is set.
  {
    key: ["ask", "on-document"],
    data: { ask: { issue_key: null, artifact_id: DOCUMENT, anchor: null } },
  },
  {
    key: ["references", "to", "dispatch://CORE-1"],
    data: { node: { kind: "issue", issue_key: "CORE-1" } },
  },
  {
    key: ["references", "to", "dispatch://CORE-2"],
    data: { node: { kind: "issue", issue_key: "CORE-2" } },
  },
  {
    key: ["references", "to", "dispatch://CORE/artifact/a"],
    data: { node: { kind: "artifact", id: DOCUMENT, issue_key: null } },
  },
  {
    key: ["references", "to", "dispatch://CORE/artifact/a#b-x"],
    data: {
      node: { kind: "block", id: "x", issue_key: null, parent: { kind: "artifact", id: DOCUMENT } },
    },
  },
  { key: ["artifact", SPEC], data: { id: SPEC, issue_key: "CORE-1" } },
  { key: ["artifact-ref", "CORE/a"], data: { id: DOCUMENT, issue_key: null } },
  { key: ["artifact-ref", "CORE/b"], data: { id: OTHER_DOCUMENT, issue_key: null } },
  { key: ["doc-summary", "CORE", "a"], data: { id: DOCUMENT } },
  { key: ["doc-summary", "CORE", "b"], data: { id: OTHER_DOCUMENT } },
  {
    key: ["references", "questions", "artifact", DOCUMENT],
    data: { document: DOCUMENT, questions: [] },
  },
  {
    key: ["references", "questions", "artifact", OTHER_DOCUMENT],
    data: { document: OTHER_DOCUMENT, questions: [] },
  },
  { key: ["references", "questions", "artifact", SPEC], data: { document: SPEC, questions: [] } },
  { key: ["references", "questions", "comment", "c-1"], data: { document: SPEC, questions: [] } },
  {
    key: ["references", "questions", "comment", "c-2"],
    data: { document: DOCUMENT, questions: [] },
  },
];

const ISSUE_READS: QueryKey[] = [
  ["issue-summary", "CORE-1"],
  ["issue-messages", "CORE-1"],
  ["ask", "on-CORE-1"],
  ["comment", "on-CORE-1"],
  ["ask", "anchored-in-document"],
  ["ask", "anchored-in-other-document"],
  ["ask-thread", "block-in-document"],
  ["comment", "anchored-in-document"],
  ["ask", "approval-covering-document"],
  ["references", "to", "dispatch://CORE-1"],
  ["artifact", SPEC],
  ["references", "questions", "artifact", SPEC],
  ["references", "questions", "comment", "c-1"],
];
const DOCUMENT_READS: QueryKey[] = [
  ["ask", "anchored-in-document"],
  ["ask-thread", "block-in-document"],
  ["comment", "anchored-in-document"],
  ["ask", "approval-covering-document"],
  ["ask", "on-document"],
  ["references", "to", "dispatch://CORE/artifact/a"],
  ["references", "to", "dispatch://CORE/artifact/a#b-x"],
  ["artifact-ref", "CORE/a"],
  ["doc-summary", "CORE", "a"],
  ["references", "questions", "artifact", DOCUMENT],
  ["references", "questions", "comment", "c-2"],
];
// The issue's own keyed reads, and the content in the document, as for the document alone.
const ISSUE_AND_DOCUMENT_READS: QueryKey[] = [
  ["issue-summary", "CORE-1"],
  ["issue-messages", "CORE-1"],
  ["ask", "anchored-in-document"],
  ["ask-thread", "block-in-document"],
  ["comment", "anchored-in-document"],
  ["ask", "approval-covering-document"],
  ["ask", "on-document"],
  ["references", "to", "dispatch://CORE-1"],
  ["references", "to", "dispatch://CORE/artifact/a"],
  ["references", "to", "dispatch://CORE/artifact/a#b-x"],
  ["artifact-ref", "CORE/a"],
  ["doc-summary", "CORE", "a"],
  ["references", "questions", "artifact", DOCUMENT],
  ["references", "questions", "comment", "c-2"],
];

for (const [name, raw, expected] of [
  ["issue", { issue_key: "CORE-1", project: "CORE" }, ISSUE_READS],
  ["issue in the payload", { payload: { issue_key: "CORE-1" } }, ISSUE_READS],
  ["issue as the payload's key", { payload: { key: "CORE-1" } }, ISSUE_READS],
  ["document", { artifact_id: DOCUMENT, project: "CORE" }, DOCUMENT_READS],
  ["document in the payload", { payload: { artifact_id: DOCUMENT } }, DOCUMENT_READS],
  [
    "document as the payload's artifact",
    { payload: { artifact: { id: DOCUMENT } } },
    DOCUMENT_READS,
  ],
  ["anchored payload", { payload: { anchor: { artifact_id: DOCUMENT } } }, DOCUMENT_READS],
  ["block payload", { payload: { block_artifact: { id: DOCUMENT } } }, DOCUMENT_READS],
  ["issue and document", { issue_key: "CORE-1", artifact_id: DOCUMENT }, ISSUE_AND_DOCUMENT_READS],
  [
    "issue and document in the payload",
    { payload: { issue_key: "CORE-1", artifact_id: DOCUMENT } },
    ISSUE_AND_DOCUMENT_READS,
  ],
  ["project", { project: "CORE" }, []],
  ["unscoped", { payload: {} }, []],
  ["invalid identifiers", { issue_key: {}, project: ["CORE"], artifact_id: 42, payload: null }, []],
] as const) {
  test(`unknown ${name} event refreshes exactly the reads it names`, () => {
    expect(refreshedBy(raw, CONTENT)).toEqual([...expected]);
  });
}

// An issue's documents are not in a question map's key or answer: the map answers its document's
// id, which an issue-only event matches against the documents the cache lists for the issue. A map
// of a document no cached read lists stays as it is until Reload.
const NOTES = "44444444-4444-4444-8444-444444444444";
const questionMap = (id: string) => ({
  key: ["references", "questions", "artifact", id],
  data: { document: id },
});
const SPEC_MAP = questionMap(SPEC);
const OTHER_MAP = questionMap(OTHER_DOCUMENT);
const NOTES_MAP = questionMap(NOTES);
// The issue's spec and a document of no role: its details name the spec as their primary
// document too, which a list of the role ids alone would read.
const ISSUE_DOCUMENTS = [{ id: SPEC }, { id: NOTES }];
for (const [lister, listing] of [
  ["its summary", { key: ["issue-summary", "CORE-1"], data: { documents: ISSUE_DOCUMENTS } }],
  [
    "its details",
    { key: ["issue", "CORE-1"], data: { artifacts: ISSUE_DOCUMENTS, primary_artifact_id: SPEC } },
  ],
  ["its documents list", { key: ["artifacts", "CORE-1"], data: ISSUE_DOCUMENTS }],
] as const) {
  test(`unknown issue event refreshes the question maps of the documents ${lister} lists`, () => {
    expect(refreshedBy({ issue_key: "CORE-1" }, [listing, SPEC_MAP, OTHER_MAP, NOTES_MAP])).toEqual(
      [listing.key, SPEC_MAP.key, NOTES_MAP.key]
    );
  });
}

test("unknown issue event leaves the question map of a document no cached read lists", () => {
  expect(refreshedBy({ issue_key: "CORE-1" }, [SPEC_MAP, OTHER_MAP])).toEqual([]);
});

// Every reader the web app keys by an issue, a document or a project: from its query builder
// where one exists, else as its component keys it. A live reader (`meta.live`) is its socket's and
// is left out: a refresh passes it by.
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
  // The names of the references a page holds, one of them under the issue.
  referenceTargetsQuery([`dispatch://${key}/comment/c-1`, "dispatch://OPS-1"]).queryKey,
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
];
// Keyed by their project, but each reads issues or documents in it, which a project id alone does
// not name: a document summary, the related-items search, a board's missing parents, a board.
const projectWideReaders = (project: string): QueryKey[] => [
  documentSummaryQuery(project, "a").queryKey,
  ["related", project, "A title"],
  ["issue-ancestors", project, "CORE-9"],
  projectIssuesQuery(project, []).queryKey,
];
// The Inbox's rows come from its view, so no event refreshes its read, whatever the event names.
const projectOthers = [
  ...projectReaders("OPS"),
  ...projectWideReaders("CORE"),
  ...issueReaders("CORE-1"),
  ...documentReaders(DOCUMENT),
  inboxQuery().queryKey,
];

for (const [owner, raw, own, others] of [
  [
    "issue",
    { issue_key: "CORE-1", project: "CORE" },
    issueReaders("CORE-1"),
    [
      ...issueReaders("CORE-2"),
      ...documentReaders(DOCUMENT),
      ...projectReaders("CORE"),
      inboxQuery().queryKey,
    ],
  ],
  [
    "document",
    { artifact_id: DOCUMENT, project: "CORE" },
    documentReaders(DOCUMENT),
    [
      ...documentReaders(OTHER_DOCUMENT),
      ...issueReaders("CORE-1"),
      ...projectReaders("CORE"),
      inboxQuery().queryKey,
    ],
  ],
  ["project", { project: "CORE" }, projectReaders("CORE"), projectOthers],
  ["payload's project", { payload: { project: "CORE" } }, projectReaders("CORE"), projectOthers],
] as const) {
  test(`unknown ${owner} event refreshes every reader keyed by it, and none of another`, () => {
    const entries = [...own, ...others].map((key) => ({ key, data: {} }));
    const refreshed = refreshedBy(raw, entries);
    const reached = (key: QueryKey) => refreshed.includes(key);
    expect({
      missed: own.filter((key) => !reached(key)),
      widened: others.filter(reached),
    }).toEqual({ missed: [], widened: [] });
  });
}

// Keys and ids Dispatch never writes - a project of one letter or of eleven, an issue numbered 0, a
// document id in upper case - name no scope: contracts' grammar and the stored id's spelling
// decide, not a looser copy of them.
for (const raw of [
  { issue_key: "CORE-0" },
  { issue_key: "C-1" },
  { payload: { key: "ABCDEFGHIJK-1" } },
  { project: "C" },
  { payload: { project: "ABCDEFGHIJK" } },
  { artifact_id: "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA" },
]) {
  test(`unknown event naming ${JSON.stringify(raw)} names no scope`, () => {
    expect(unknownEventTargets(raw)).toEqual([]);
  });
}

test("reload subscriptions hear each reason and stop receiving after cleanup", () => {
  const first: ReloadReason[] = [];
  const second: ReloadReason[] = [];
  const stopFirst = subscribeReload((reason) => {
    first.push(reason);
  });
  const stopSecond = subscribeReload((reason) => {
    second.push(reason);
  });
  try {
    requireEventReload();
    stopFirst();
    requireBuildReload();
    expect({ first, second }).toEqual({
      first: ["unknown-event"],
      second: ["unknown-event", "build-retired"],
    });
  } finally {
    stopFirst();
    stopSecond();
  }
});
