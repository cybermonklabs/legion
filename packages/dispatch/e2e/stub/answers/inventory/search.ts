/** Inventory entries for `e2e/search.stub.e2e.ts`: the palette's searches in the three search
 *  states (`states/search.ts`), the hit the phone row opens from its search, and the
 *  Conversation that hit lands on.
 *
 *  A search's answer carries its record's id (`search_id`) and each hit's score, which the server
 *  mints per search; each hit's snippet is the server's highlighted headline, and its tree is the
 *  reading `pmdoc.DisplaySnippetJSON` gives it (`texts.json`). The shell's reads, the one project
 *  and the empty agent list are the smoke, layout and theme families'. */
import { everyBuildReadsSearch } from "@legion/contracts";

import { issueAsks } from "../builders/asks";
import { commentThread, issueComments } from "../builders/comments";
import {
  issueDetail,
  issueEvents,
  issueHandoffs,
  issueMessages,
  issueSubscribers,
} from "../builders/issues";
import { searchOpenedHit, searchResults, searchUnnarrowed } from "../builders/search";
import { defineGetEntry, deriveCommentThreadPage } from "../get-entry";
import { searchGroupState, searchPhoneState, searchState } from "../states/search";
import { displayTree, textWithTree } from "../trees";
import { defineHttpEntry, type IdMap, type InventoryEntry } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;

const FIRST = { kind: "issue", title: "Navigation instruments", status: "triage" } as const;
const SECOND = { kind: "issue", title: "Other work", status: "triage" } as const;

/** The first issue's own hit: its title, with no word of the query in it. */
function issueHit(ids: IdMap) {
  return {
    kind: "issue" as const,
    owner: { ...FIRST, key: ids.firstIssueKey },
    issue: { key: ids.firstIssueKey, title: FIRST.title, status: FIRST.status },
    id: ids.firstIssueKey,
    snippet: "Navigation instruments",
    snippet_tree: displayTree("search-issue-snippet"),
    rank: 0.016129033258064515,
    href: `/issues/${ids.firstIssueKey}`,
  };
}

/** The first issue's spec, which holds the term once. */
function documentHit(ids: IdMap) {
  return {
    kind: "document" as const,
    owner: { ...FIRST, key: ids.firstIssueKey },
    issue: { key: ids.firstIssueKey, title: FIRST.title, status: FIRST.status },
    artifact: { slug: "spec", name: "spec.md" },
    id: ids.specId,
    snippet: "# Instruments\n\nThe <mark>astrolabe</mark> measures altitude.\n",
    snippet_tree: displayTree("search-document-snippet"),
    rank: 0.016129032258064516,
    href: `/issues/${ids.firstIssueKey}/spec?q=astrolabe`,
  };
}

/** The reader's comment on the second issue. */
function commentHit(ids: IdMap) {
  return {
    kind: "comment" as const,
    owner: { ...SECOND, key: ids.commentIssueKey },
    issue: { key: ids.commentIssueKey, title: SECOND.title, status: SECOND.status },
    id: ids.commentId,
    snippet: "Move the <mark>astrolabe</mark> diagram.",
    snippet_tree: displayTree("search-comment-snippet"),
    rank: 0.01639344262295082,
    href: `/issues/${ids.commentIssueKey}/comments/${ids.commentId}`,
    author: alice,
  };
}

/** What a search's answer carries beside its hits, the record's id among them. */
function answerParts(total: number, searchId: string, keywords: boolean) {
  return {
    total,
    reachable: total,
    limit: 20,
    offset: 0,
    took_ms: 10,
    query: { operators: [], broadened: false },
    filters: {},
    search_id: searchId,
    ...(keywords ? {} : { degraded: "embedder_unavailable" as const }),
  };
}

/** Each hit's kind, id and drawn snippet, which the palette lists. */
function hitCompare(place: number) {
  return [
    { kind: "value", pointer: `/results/${place}/kind` },
    { kind: "value", pointer: `/results/${place}/id` },
    { kind: "value", pointer: `/results/${place}/owner` },
    { kind: "value", pointer: `/results/${place}/snippet` },
    { kind: "value", pointer: `/results/${place}/snippet_tree` },
  ] as const;
}

function termSearch(keywords: boolean) {
  const query = { q: "astrolabe", ...(keywords ? { keywords_only: "true" } : {}) };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(searchState, {
    id: keywords ? "search-term-results" : "search-term-whole",
    answer: (ids) =>
      build({
        results: [commentHit(ids), issueHit(ids), documentHit(ids)],
        ...answerParts(3, "62f87919-1cec-498e-891a-0987f45281d9", keywords),
      }),
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      ...hitCompare(0),
      ...hitCompare(1),
      ...hitCompare(2),
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
    ],
    minted: ["/search_id", "/took_ms"],
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

export const searchTermResults = termSearch(true);
export const searchTermWhole = termSearch(false);

function missingSearch(keywords: boolean) {
  const query = { q: "zzqqxx", ...(keywords ? { keywords_only: "true" } : {}) };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(searchState, {
    id: keywords ? "search-missing-results" : "search-missing-whole",
    answer: () => build(answerParts(0, "b22afecd-51b2-4ff9-9c88-904e19672e02", keywords)),
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
    ],
    minted: ["/search_id", "/took_ms"],
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

export const searchMissingResults = missingSearch(true);
export const searchMissingWhole = missingSearch(false);

function groupSearch(keywords: boolean) {
  const query = { q: "conversation", ...(keywords ? { keywords_only: "true" } : {}) };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(searchGroupState, {
    id: keywords ? "search-group-results" : "search-group-whole",
    answer: (ids) =>
      build({
        results: [
          {
            kind: "issue",
            owner: { kind: "issue", key: ids.issue, title: "Conversation view", status: "triage" },
            issue: { key: ids.issue, title: "Conversation view", status: "triage" },
            id: ids.issue,
            snippet: "<mark>Conversation</mark> view",
            snippet_tree: displayTree("search-group-snippet"),
            rank: 0.00819672131147541,
            href: `/issues/${ids.issue}`,
          },
        ],
        ...answerParts(1, "f01c3dae-82fb-474b-93b2-c47aea50a536", keywords),
      }),
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      ...hitCompare(0),
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
    ],
    minted: ["/search_id", "/took_ms"],
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

export const searchGroupResults = groupSearch(true);
export const searchGroupWhole = groupSearch(false);

const ASK_ANSWERED = "2026-12-04T18:11:47.887321Z";

/** The phone state's answered ask, whose answer runs past its three-line clamp. Its text is the
 *  longest that holds the term, so BM25 places it last (`states/search.ts#LONG_ANSWER`). */
function askHit(ids: IdMap) {
  return {
    kind: "ask" as const,
    owner: { ...FIRST, key: ids.firstIssueKey },
    issue: { key: ids.firstIssueKey, title: FIRST.title, status: FIRST.status },
    id: ids.askId,
    snippet:
      "Where does the <mark>astrolabe</mark> live between voyages? On the chart table In the captain&#39;s cabin Keep the instrument on the chart table during",
    snippet_tree: displayTree("search-ask-snippet"),
    rank: 0.015625,
    href: `/issues/${ids.firstIssueKey}/asks/${ids.askId}`,
    ask: {
      state: "answered" as const,
      answer: {
        user: "alice",
        selected: ["On the chart table"],
        ...textWithTree("text", "search-ask-answer"),
        at: ASK_ANSWERED,
        selected_trees: [displayTree("search-option-chart")],
      },
    },
    author: { kind: "session" as const, id: "e2e-search" },
  };
}

/** The phone row's search: the comment, the issue, the spec and the ask, in the order of their
 *  scores, which no two of them share, and the record the opened hit names. BM25 weighs a match by
 *  the length of the text that holds it, so the one-line comment leads and the long ask comes
 *  last; the issue's text holds its spec's, and the server scores an issue a hair above its own
 *  matching document (`api/search_bm25.go`, `searchIssueAboveItsDocument`). */
function phoneSearch(keywords: boolean) {
  const query = { q: "astrolabe", ...(keywords ? { keywords_only: "true" } : {}) };
  const unnarrowed = everyBuildReadsSearch(query);
  const build = unnarrowed ? searchUnnarrowed : searchResults;
  return defineGetEntry(searchPhoneState, {
    id: keywords ? "search-phone-results" : "search-phone-whole",
    answer: (ids) =>
      build({
        results: [commentHit(ids), issueHit(ids), documentHit(ids), askHit(ids)],
        ...answerParts(4, ids.searchRecordId, keywords),
      }),
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "length", pointer: "/results" },
      ...hitCompare(0),
      ...hitCompare(1),
      ...hitCompare(2),
      ...hitCompare(3),
      { kind: "value", pointer: "/results/3/ask/state" },
      { kind: "value", pointer: "/results/3/ask/answer/selected" },
      { kind: "value", pointer: "/results/3/ask/answer/text" },
      { kind: "value", pointer: "/results/3/ask/answer/text_tree" },
      { kind: "value", pointer: "/results/3/ask/answer/selected_trees" },
      ...(keywords ? [] : [{ kind: "value", pointer: "/degraded" } as const]),
    ],
    minted: ["/search_id", "/took_ms", "/results/3/ask/answer/at"],
    varies: ["/took_ms"],
    path: unnarrowed ? "/api/v1/search" : "/api/v1/search/results",
    query,
  });
}

export const searchPhoneResults = phoneSearch(true);
export const searchPhoneWhole = phoneSearch(false);

/** The comment hit the phone row opens, at its rank in the search's answer: the first. */
export const searchPhoneOpenedHit = defineHttpEntry(searchPhoneState, {
  id: "search-phone-opened-hit",
  answer: (ids) =>
    searchOpenedHit({
      search_id: ids.searchRecordId,
      rank: 1,
      kind: "comment",
      id: ids.commentId,
      opened_at: "2026-12-04T18:11:48.63246Z",
    }),
  compare: [
    { kind: "value", pointer: "/search_id" },
    { kind: "value", pointer: "/rank" },
    { kind: "value", pointer: "/kind" },
    { kind: "value", pointer: "/id" },
  ],
  minted: ["/opened_at"],
  request: (ids) => ({
    method: "POST",
    path: `/api/v1/search-records/${ids.searchRecordId}/opened-hits`,
    body: { id: ids.commentId, kind: "comment", rank: 1 },
    principal: { kind: "user", login: "alice" },
  }),
});

const COMMENT_ISSUE_CREATED = "2026-12-04T18:11:47.844764Z";
const COMMENT_CREATED = "2026-12-04T18:11:47.854964Z";
const COMMENT_EVENT = "2026-12-04T18:11:47.854666Z";

/** The reader's comment on the second issue, as its issue's comments and its own read carry it. */
function comment(ids: IdMap) {
  return {
    id: ids.commentId,
    issue_key: ids.commentIssueKey,
    artifact_id: null,
    author: alice,
    ...textWithTree("body", "search-comment-body"),
    anchor: null,
    reply_to: null,
    answers: null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    created_at: COMMENT_CREATED,
    mentions: [],
    deliveries: [],
    reply_block: null,
  };
}

export const searchPhoneComment = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment",
  answer: (ids) => commentThread({ comment: comment(ids), replies: [] }),
  compare: [
    { kind: "value", pointer: "/comment/id" },
    { kind: "value", pointer: "/comment/body" },
    { kind: "value", pointer: "/comment/body_tree" },
    { kind: "length", pointer: "/replies" },
  ],
  minted: ["/comment/created_at"],
  path: (ids) => `/api/v1/comments/${ids.commentId}`,
});

export const searchPhoneCommentIssue = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.commentIssueKey,
      number: 2,
      title: "Other work",
      rank: "V",
      created_by: alice,
      created_at: COMMENT_ISSUE_CREATED,
      updated_at: COMMENT_EVENT,
      primary_artifact_id: ids.commentSpecId,
      last_seq: 2,
      comment_count: 1,
      artifacts: [
        {
          id: ids.commentSpecId,
          issue_key: ids.commentIssueKey,
          project: "CORE",
          session_id: null,
          ref_key: `${ids.commentIssueKey}/spec`,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          primary: true,
          created_by: alice,
          created_at: "2026-12-04T18:11:47.845114Z",
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: COMMENT_ISSUE_CREATED,
              size: 0,
            },
          ],
          approval: { state: "draft", latest_version: 1, carries_version: null },
        },
      ],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/last_seq" },
    { kind: "value", pointer: "/comment_count" },
    { kind: "value", pointer: "/primary_artifact_id" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
  ],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}`,
});

export const searchPhoneCommentIssueAsks = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-asks",
  answer: () => issueAsks(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/asks`,
  query: { state: "all" },
});

export const searchPhoneCommentIssueAskThreads = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-ask-threads",
  answer: () => issueAsks(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/asks`,
  query: { state: "all", thread: "1" },
});

export const searchPhoneCommentIssueComments = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-comments",
  answer: (ids) => issueComments([comment(ids)]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/body" },
    { kind: "value", pointer: "/0/body_tree" },
  ],
  minted: ["/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/comments`,
});

/** The Conversation's read of the same issue's comments, as a page of their threads. */
export const searchPhoneCommentIssueCommentsPage = deriveCommentThreadPage(
  searchPhoneState,
  searchPhoneCommentIssueComments,
  "search-phone-comment-issue-comments-page"
);

export const searchPhoneCommentIssueEventsFirst = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-events-first",
  answer: (ids) =>
    issueEvents([
      {
        id: 3,
        issue_key: ids.commentIssueKey,
        artifact_id: null,
        project: "CORE",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: COMMENT_ISSUE_CREATED,
        payload: { key: ids.commentIssueKey, title: "Other work", status: "triage", needs: [] },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/payload/needs" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/events`,
  query: { after: "0", limit: "1" },
});

/** The Conversation's head: the reader's comment the hit opens. */
export const searchPhoneCommentIssueEventsHead = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 4,
        issue_key: ids.commentIssueKey,
        artifact_id: null,
        project: "CORE",
        seq: 2,
        type: "comment.created",
        actor: alice,
        notify: true,
        created_at: COMMENT_EVENT,
        payload: {
          id: ids.commentId,
          body: "Move the astrolabe diagram.",
          issue_key: ids.commentIssueKey,
          author: alice,
          anchor: null,
        },
        trees: { "payload.body": displayTree("search-comment-body") },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/trees/payload.body" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/events`,
  query: { limit: "1", order: "desc" },
});

export const searchPhoneCommentIssueHandoffs = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-handoffs",
  answer: () => issueHandoffs(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/handoffs`,
});

export const searchPhoneCommentIssueMessages = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-messages",
  answer: () => issueMessages(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/messages`,
});

export const searchPhoneCommentIssueSubscribers = defineGetEntry(searchPhoneState, {
  id: "search-phone-comment-issue-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.commentIssueKey}/subscribers`,
});

export const searchInventory: readonly InventoryEntry[] = [
  searchTermResults,
  searchTermWhole,
  searchMissingResults,
  searchMissingWhole,
  searchGroupResults,
  searchGroupWhole,
  searchPhoneResults,
  searchPhoneWhole,
  searchPhoneOpenedHit,
  searchPhoneComment,
  searchPhoneCommentIssue,
  searchPhoneCommentIssueAsks,
  searchPhoneCommentIssueAskThreads,
  searchPhoneCommentIssueCommentsPage,
  searchPhoneCommentIssueComments,
  searchPhoneCommentIssueEventsFirst,
  searchPhoneCommentIssueEventsHead,
  searchPhoneCommentIssueHandoffs,
  searchPhoneCommentIssueMessages,
  searchPhoneCommentIssueSubscribers,
];
