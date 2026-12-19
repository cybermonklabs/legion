/** The reads an issue's page makes on its Spec tab when the issue's one document is its empty spec
 *  at its first version, as every issue the keyboard families' rows open is: the issue, its spec,
 *  the spec's blocks and text, the reader's read of the spec, the issue's coverage, and its empty
 *  asks, comments, decisions and subscribers.
 *
 *  It holds no entry of its own: a family's inventory makes the entries of each issue its rows
 *  open, in that family's state, and registers them. The four empty lists of an issue keyed
 *  `CORE-1` are the strikethrough, polish and theme families' entries, which name no id of a state,
 *  so a family makes those of its other issues alone (`lists`). */
import { artifact, artifactBlocks, artifactText, meDocumentRead } from "../builders/artifacts";
import { issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import {
  type IssueSummaryRow,
  issueCoverage,
  issueDecisions,
  issueDetail,
  issueSubscribers,
} from "../builders/issues";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import type { IdMap, InventoryEntry, StateDefinition } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;

/** One issue a row opens, as its state made it. */
export interface EmptySpecIssue {
  /** Every entry's id starts `<prefix>-`. */
  readonly prefix: string;
  /** The names in the state's id map of the issue's key and of its spec's id. */
  readonly key: string;
  readonly specId: string;
  readonly number: number;
  readonly title: string;
  readonly status: IssueSummaryRow["status"];
  readonly rank: string;
  readonly lastSeq: number;
  /** When the issue was made, which its spec's first version was made at too; when it last
   *  changed; when its spec was made; and when it was closed, where it is. */
  readonly created: string;
  readonly updated: string;
  readonly specCreated: string;
  readonly closed?: string;
  /** The spec version the reader holds as read, where the state made that mark; none otherwise. */
  readonly read?: { readonly version: number; readonly at: string };
}

/** The issue's empty spec, as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it. */
function spec(ids: IdMap, issue: EmptySpecIssue) {
  return artifact({
    id: ids[issue.specId],
    issue_key: ids[issue.key],
    ref_key: `${ids[issue.key]}/spec`,
    created_by: alice,
    created_at: issue.specCreated,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: issue.created,
        size: 0,
      },
    ],
  });
}

/** The entries of one issue's Spec tab (`page`), and those of its four empty lists (`lists`),
 *  which a row of an issue keyed `CORE-1` takes from the families that already answer them. */
export function emptySpecPage<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  issue: EmptySpecIssue
): { readonly page: readonly InventoryEntry[]; readonly lists: readonly InventoryEntry[] } {
  const key = (ids: IdMap) => ids[issue.key];
  const specId = (ids: IdMap) => ids[issue.specId];
  const page = [
    defineGetEntry(state, {
      id: `${issue.prefix}-issue`,
      answer: (ids) =>
        issueDetail({
          key: key(ids),
          number: issue.number,
          title: issue.title,
          status: issue.status,
          rank: issue.rank,
          created_by: alice,
          created_at: issue.created,
          updated_at: issue.updated,
          closed_at: issue.closed ?? null,
          primary_artifact_id: specId(ids),
          last_seq: issue.lastSeq,
          artifacts: [spec(ids, issue).body],
          referenced_by_count: 1,
        }),
      compare: [
        { kind: "value", pointer: "/key" },
        { kind: "value", pointer: "/title" },
        { kind: "value", pointer: "/status" },
        { kind: "value", pointer: "/needs" },
        { kind: "value", pointer: "/primary_artifact_id" },
        { kind: "value", pointer: "/artifacts/0/id" },
        { kind: "length", pointer: "/open_asks" },
      ],
      minted: [
        "/created_at",
        "/updated_at",
        ...(issue.closed === undefined ? [] : ["/closed_at"]),
        "/artifacts/0/created_at",
        "/artifacts/0/versions/0/created_at",
      ],
      path: (ids) => `/api/v1/issues/${key(ids)}`,
    }),
    defineGetEntry(state, {
      id: `${issue.prefix}-coverage`,
      answer: (ids) => issueCoverage({ issue: key(ids), spec_artifact_id: specId(ids) }),
      compare: [
        { kind: "value", pointer: "/issue" },
        { kind: "value", pointer: "/spec_artifact_id" },
        { kind: "value", pointer: "/gaps" },
      ],
      path: (ids) => `/api/v1/issues/${key(ids)}/coverage`,
    }),
    defineGetEntry(state, {
      id: `${issue.prefix}-spec`,
      answer: (ids) => spec(ids, issue),
      compare: [
        { kind: "value", pointer: "/id" },
        { kind: "value", pointer: "/issue_key" },
        { kind: "value", pointer: "/slug" },
        { kind: "value", pointer: "/primary" },
        { kind: "value", pointer: "/versions/0/number" },
      ],
      minted: ["/created_at", "/versions/0/created_at"],
      path: (ids) => `/api/v1/artifacts/${specId(ids)}`,
    }),
    defineGetEntry(state, {
      id: `${issue.prefix}-spec-blocks`,
      answer: () => artifactBlocks([]),
      compare: [{ kind: "length", pointer: "" }],
      path: (ids) => `/api/v1/artifacts/${specId(ids)}/blocks`,
    }),
    defineGetEntry(state, {
      id: `${issue.prefix}-spec-text`,
      answer: () => artifactText({ unsettled: false, version: 1 }),
      compare: [
        { kind: "value", pointer: "/markdown" },
        { kind: "value", pointer: "/version" },
      ],
      minted: ["/token"],
      path: (ids) => `/api/v1/artifacts/${specId(ids)}/text`,
      headers: READS_ASKS,
    }),
    issue.read === undefined
      ? defineGetEntry(state, {
          id: `${issue.prefix}-document-read`,
          answer: (ids) =>
            meDocumentRead({ artifact_id: specId(ids), version: null, read_at: null }),
          compare: [
            { kind: "value", pointer: "/artifact_id" },
            { kind: "value", pointer: "/version" },
            { kind: "value", pointer: "/read_at" },
          ],
          path: (ids) => `/api/v1/me/documents/${specId(ids)}/read`,
        })
      : defineGetEntry(state, {
          id: `${issue.prefix}-document-read`,
          answer: (ids) =>
            meDocumentRead({
              artifact_id: specId(ids),
              version: issue.read?.version ?? null,
              read_at: issue.read?.at ?? null,
            }),
          compare: [
            { kind: "value", pointer: "/artifact_id" },
            { kind: "value", pointer: "/version" },
          ],
          minted: ["/read_at"],
          path: (ids) => `/api/v1/me/documents/${specId(ids)}/read`,
        }),
  ];
  const lists = [
    defineGetEntry(state, {
      id: `${issue.prefix}-asks`,
      answer: () => issueAsks([]),
      compare: [{ kind: "length", pointer: "" }],
      path: (ids) => `/api/v1/issues/${key(ids)}/asks`,
      query: { state: "all" },
    }),
    defineGetEntry(state, {
      id: `${issue.prefix}-comments`,
      answer: () => issueComments([]),
      compare: [{ kind: "length", pointer: "" }],
      path: (ids) => `/api/v1/issues/${key(ids)}/comments`,
    }),
    defineGetEntry(state, {
      id: `${issue.prefix}-decisions`,
      answer: () => issueDecisions(),
      compare: [
        { kind: "value", pointer: "/entries" },
        { kind: "value", pointer: "/document" },
        { kind: "length", pointer: "/decisions" },
        { kind: "length", pointer: "/open_questions" },
      ],
      path: (ids) => `/api/v1/issues/${key(ids)}/decisions`,
    }),
    defineGetEntry(state, {
      id: `${issue.prefix}-subscribers`,
      answer: () => issueSubscribers(),
      compare: [{ kind: "length", pointer: "" }],
      path: (ids) => `/api/v1/issues/${key(ids)}/subscribers`,
    }),
  ];
  return { page, lists };
}

/** The ids of the entries `emptySpecPage` makes for an issue of `prefix`: its Spec tab's, and with
 *  `lists` those of its four empty lists. */
export function emptySpecPageIds(prefix: string, lists: boolean): string[] {
  const page = ["issue", "coverage", "spec", "spec-blocks", "spec-text", "document-read"];
  const empty = lists ? ["asks", "comments", "decisions", "subscribers"] : [];
  return [...page, ...empty].map((part) => `${prefix}-${part}`);
}
