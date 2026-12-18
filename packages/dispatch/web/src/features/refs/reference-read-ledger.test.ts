import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import {
  type QueryClient,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
  type QueryObserverOptions,
} from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { appQueryClient } from "../../__tests__/app-query-client";
import { graphNode } from "../../__tests__/graph-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { api } from "../../__tests__/shared-api";
import { eventRefreshTargets } from "../../api/event-refresh";
import { DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import type {
  ArtifactText,
  AskRead,
  CommentRead,
  DispatchEvent,
  EventType,
  GraphReferences,
  IssueReferenceSummary,
  MessageRead,
} from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { refocus } from "../issue-page/window-focus-fixture";
import { anchoredAsk, comment as commentFixture } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  askQuery,
  blockQuery,
  commentQuery,
  issueSummaryQuery,
  prefetchReference,
  referencesQuery,
  useReferenceTarget,
} from "./reference-target";
import { type DispatchReferenceRoute, parseNodeReference } from "./routes";

/**
 * The request ledger of the four reference-read families an event refreshes: issue
 * summaries (`GET /issues/{key}/summary`), asks (`GET /asks/{id}`), comments (`GET
 * /comments/{id}`) and reference lists (`GET /references`, every backlink panel and block read).
 * One page holds a read of each family under its own builder, observed as a page observes it, and
 * each event class below is handed to the real scheduler (`refreshQueries` of
 * `eventRefreshTargets`). The ledger counts the requests each read sends. What each read should
 * send is written here by hand, from what the event changes of what the read answers, never from
 * the rule under test: one request for a read the event can change, however many things on the
 * page observe it, and none for any other.
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};

afterEach(() => {
  restore();
  restore = () => {};
  setSystemTime();
});

/** A read the page holds: its builder's options, what sends its request, and how many things on
 *  the page observe it. */
interface PageRead {
  readonly options: { readonly queryKey: QueryKey };
  readonly request: string;
  readonly observers?: number;
}

/** The node of an issue of this page, as a graph read answers it. */
function issueNode(key: string) {
  return graphNode({ id: key, issue_key: key, kind: "issue", project: issueProject(key) });
}

type GraphEdge = NonNullable<GraphReferences["edges"]>[number];

/** One inbound edge of `kind` from `node`, as a backlink panel lists it. */
function edgeFrom(kind: string, node: GraphReferences["node"]): GraphEdge {
  return {
    created_at: "2026-11-29T00:00:00Z",
    direction: "in",
    kind,
    node,
    source_seq: kind === "mentions" ? 1 : null,
  } as GraphEdge;
}

/** CORE-1's spec (artifact-3), its notes (artifact-4), and a draft (artifact-6), each as its own
 *  node. The draft is the document the delete and the restore name: Dispatch keeps a deleted
 *  document's node and marks it, so each of the two moves what the draft's own panel reads. */
const SPEC = graphNode({
  id: "artifact-3",
  issue_key: "CORE-1",
  kind: "artifact",
  project: "CORE",
});
const NOTES = graphNode({
  id: "artifact-4",
  issue_key: "CORE-1",
  kind: "artifact",
  project: "CORE",
});
const DRAFT = graphNode({
  id: "artifact-6",
  issue_key: "CORE-1",
  kind: "artifact",
  project: "CORE",
});

/** What every graph read of the page answers, by the reference it asks for. */
const GRAPH: Readonly<Record<string, GraphReferences>> = {
  "dispatch://CORE-1": { edges: [], node: issueNode("CORE-1") },
  // CORE-1 is CORE-0's child: CORE-0's panel lists the edge, under CORE-1's title.
  "dispatch://CORE-0": {
    edges: [edgeFrom("child_of", issueNode("CORE-1"))],
    node: issueNode("CORE-0"),
  },
  // CORE-1's notes cite CORE-2.
  "dispatch://CORE-2": { edges: [edgeFrom("mentions", NOTES)], node: issueNode("CORE-2") },
  "dispatch://CORE-9": { edges: [], node: issueNode("CORE-9") },
  "dispatch://OTHER-1": { edges: [], node: issueNode("OTHER-1") },
  "dispatch://CORE-1/spec": { edges: [], node: SPEC },
  "dispatch://CORE-1/artifact/notes-md": { edges: [], node: NOTES },
  "dispatch://CORE-1/artifact/draft-md": { edges: [], node: DRAFT },
  "dispatch://CORE-1/spec#b-intro": {
    edges: [],
    node: graphNode({
      block_id: "intro",
      document: "dispatch://CORE-1/spec",
      id: "CORE-1/spec#intro",
      issue_key: "CORE-1",
      kind: "block",
      parent: { id: "artifact-3", kind: "artifact" },
      text: "Intro.",
    }),
  },
  "dispatch://CORE-1/artifact/notes-md#b-lead": {
    edges: [],
    node: graphNode({
      block_id: "lead",
      document: "dispatch://CORE-1/artifact/notes-md",
      id: "CORE-1/notes-md#lead",
      issue_key: "CORE-1",
      kind: "block",
      parent: { id: "artifact-4", kind: "artifact" },
      text: "Lead.",
    }),
  },
  "dispatch://CORE-1/comment/comment-1#b-b2": {
    edges: [],
    node: graphNode({
      block_id: "b2",
      id: "comment/comment-1#b2",
      issue_key: "CORE-1",
      kind: "block",
      parent: { id: "comment-1", kind: "comment" },
      text: "Beta.",
    }),
  },
};

/** The issue each ask of the page is on. */
const ASKS: Readonly<Record<string, string>> = {
  "ask-1": "CORE-1",
  "ask-6": "OTHER-1",
  "ask-7": "OTHER-1",
  "ask-9": "CORE-9",
};

/** The asks something cites, by how many references to each the read counts: ask-7 of OTHER-1,
 *  which CORE-1's notes cite twice. */
const CITED_ASKS: Readonly<Record<string, number>> = { "ask-7": 2 };

/** The issue each comment of the page is on, and the root it replies to. */
const COMMENTS: Readonly<
  Record<string, { readonly issue: string; readonly reply_to: string | null }>
> = {
  "comment-1": { issue: "CORE-1", reply_to: "root-1" },
  "comment-9": { issue: "CORE-9", reply_to: null },
  "root-1": { issue: "CORE-1", reply_to: null },
};

/** CORE-1's documents, as its summary lists them. */
const CORE_1_DOCUMENTS: IssueReferenceSummary["documents"] = [
  {
    id: "artifact-3",
    kind: "doc",
    latest_version: 2,
    name: "spec.md",
    primary: true,
    slug: "spec",
  },
  {
    id: "artifact-4",
    kind: "doc",
    latest_version: 3,
    name: "notes.md",
    primary: false,
    slug: "notes-md",
  },
  {
    id: "artifact-6",
    kind: "doc",
    latest_version: 1,
    name: "draft.md",
    primary: false,
    slug: "draft-md",
  },
];

function summaryOf(key: string): IssueReferenceSummary {
  const documents = key === "CORE-1" ? CORE_1_DOCUMENTS : [];
  return { documents, key, project: issueProject(key), status: "in_progress", title: `${key}` };
}

function askReadOf(id: string): AskRead {
  return {
    answers: [],
    ask: {
      ...anchoredAsk,
      anchor: null,
      id,
      issue_key: ASKS[id] ?? null,
      referenced_by_count: CITED_ASKS[id] ?? 0,
    },
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  } as unknown as AskRead;
}

function commentReadOf(id: string): CommentRead {
  const owner = COMMENTS[id];
  return {
    comment: {
      ...commentFixture,
      anchor: null,
      id,
      issue_key: owner?.issue ?? null,
      reply_to: owner?.reply_to ?? null,
    },
    replies: [],
  } as unknown as CommentRead;
}

/** An issue message of `key` by bob, as its read answers it. */
function messageReadOf(key: string, id: string): MessageRead {
  return {
    message: {
      author: { id: "bob", kind: "user" },
      body: "Ship on Friday.",
      broadcast_id: null,
      created_at: "2026-11-30T00:00:00Z",
      deliveries: [],
      id,
      in_reply_to: null,
      issue_key: key,
      reply_block: null,
      target: null,
      ...messageCorrectionFields(),
    },
    replies: [],
  };
}

/** Every request a read of the four families sends, spied, in the order sent: `summary CORE-1`,
 *  `ask ask-1`, `comment comment-1`, `references <link>`; a document's text, which
 *  a hover over a link to the document warms (`text artifact-4`); and an issue message, which a
 *  link to the message reads (`message m-1`). */
function stubReads(): string[] {
  const sent: string[] = [];
  const spies = [
    spyOn(api, "getIssueSummary").mockImplementation((key) => {
      sent.push(`summary ${key}`);
      return Promise.resolve(summaryOf(key));
    }),
    spyOn(api, "getAsk").mockImplementation((id) => {
      sent.push(`ask ${id}`);
      return Promise.resolve(askReadOf(id));
    }),
    spyOn(api, "getComment").mockImplementation((id) => {
      sent.push(`comment ${id}`);
      return Promise.resolve(commentReadOf(id));
    }),
    spyOn(api, "getReferences").mockImplementation((reference) => {
      sent.push(`references ${reference}`);
      const answer = GRAPH[reference];
      return answer === undefined
        ? Promise.reject(new Error(`no graph read of ${reference} in this page`))
        : Promise.resolve(answer);
    }),
    spyOn(api, "getMessage").mockImplementation((key, id) => {
      sent.push(`message ${id}`);
      return Promise.resolve(messageReadOf(key, id));
    }),
    spyOn(api, "getArtifactText").mockImplementation((id) => {
      sent.push(`text ${id}`);
      return Promise.resolve({ id, markdown: "" } as unknown as ArtifactText);
    }),
  ];
  restore = () => {
    for (const spy of spies) spy.mockRestore();
  };
  return sent;
}

/** The page: one read of each family for CORE-1, for what sits beside it on CORE-1, for another
 *  issue of its project (CORE-2, CORE-9), and for another project (OTHER-1). */
const PAGE = {
  // CORE-1's summary, which two links on the page draw.
  summary: { observers: 2, options: issueSummaryQuery("CORE-1"), request: "summary CORE-1" },
  otherSummary: { options: issueSummaryQuery("CORE-2"), request: "summary CORE-2" },
  otherProjectSummary: { options: issueSummaryQuery("OTHER-1"), request: "summary OTHER-1" },
  ask: { options: askQuery("ask-1"), request: "ask ask-1" },
  otherAsk: { options: askQuery("ask-9"), request: "ask ask-9" },
  otherProjectAsk: { options: askQuery("ask-6"), request: "ask ask-6" },
  citedAsk: { options: askQuery("ask-7"), request: "ask ask-7" },
  // A reply to root-1, and root-1, whose read carries its replies.
  comment: { options: commentQuery("comment-1"), request: "comment comment-1" },
  root: { options: commentQuery("root-1"), request: "comment root-1" },
  otherComment: { options: commentQuery("comment-9"), request: "comment comment-9" },
  issuePanel: {
    options: referencesQuery("dispatch://CORE-1"),
    request: "references dispatch://CORE-1",
  },
  parentPanel: {
    options: referencesQuery("dispatch://CORE-0"),
    request: "references dispatch://CORE-0",
  },
  citedPanel: {
    options: referencesQuery("dispatch://CORE-2"),
    request: "references dispatch://CORE-2",
  },
  unrelatedPanel: {
    options: referencesQuery("dispatch://CORE-9"),
    request: "references dispatch://CORE-9",
  },
  otherProjectPanel: {
    options: referencesQuery("dispatch://OTHER-1"),
    request: "references dispatch://OTHER-1",
  },
  specPanel: {
    options: referencesQuery("dispatch://CORE-1/spec"),
    request: "references dispatch://CORE-1/spec",
  },
  notesPanel: {
    options: referencesQuery("dispatch://CORE-1/artifact/notes-md"),
    request: "references dispatch://CORE-1/artifact/notes-md",
  },
  // The draft's own page's Referenced by, which lists nothing: nothing cites it.
  draftPanel: {
    options: referencesQuery("dispatch://CORE-1/artifact/draft-md"),
    request: "references dispatch://CORE-1/artifact/draft-md",
  },
  // A link to a block of the spec, of the notes and of comment-1.
  specBlock: {
    options: blockQuery("dispatch://CORE-1/spec#b-intro"),
    request: "references dispatch://CORE-1/spec#b-intro",
  },
  notesBlock: {
    options: blockQuery("dispatch://CORE-1/artifact/notes-md#b-lead"),
    request: "references dispatch://CORE-1/artifact/notes-md#b-lead",
  },
  commentBlock: {
    options: blockQuery("dispatch://CORE-1/comment/comment-1#b-b2"),
    request: "references dispatch://CORE-1/comment/comment-1#b-b2",
  },
} satisfies Record<string, PageRead>;

type ReadName = keyof typeof PAGE;

const READ_NAMES = Object.keys(PAGE) as ReadName[];

/** Requests by read, from what was sent. */
function countByRead(sent: readonly string[]): Record<ReadName, number> {
  const counts = {} as Record<ReadName, number>;
  for (const name of READ_NAMES) {
    const read: PageRead = PAGE[name];
    counts[name] = sent.filter((request) => request === read.request).length;
  }
  return counts;
}

/** Every read of the page at `count`, but those `reads` names. */
function expected(reads: Partial<Record<ReadName, number>>): Record<ReadName, number> {
  const counts = {} as Record<ReadName, number>;
  for (const name of READ_NAMES) counts[name] = reads[name] ?? 0;
  return counts;
}

/** Mounts every read of the page with its observers, and answers once each has loaded with the
 *  requests the loads sent and the function that unmounts them. */
async function mountPage(client: QueryClient, sent: readonly string[]): Promise<() => void> {
  const stops = READ_NAMES.flatMap((name) => {
    const read: PageRead = PAGE[name];
    return Array.from({ length: read.observers ?? 1 }, () =>
      new QueryObserver(client, read.options as QueryObserverOptions).subscribe(() => {})
    );
  });
  await waitFor(() =>
    expect(
      READ_NAMES.filter(
        (name) => client.getQueryState(PAGE[name].options.queryKey)?.status !== "success"
      )
    ).toEqual([])
  );
  // The load is the instrument's own control: it sees one request for every read, two observers
  // of one read among them.
  expect(countByRead(sent)).toEqual(
    expected(Object.fromEntries(READ_NAMES.map((name) => [name, 1])))
  );
  return () => {
    for (const stop of stops) stop();
  };
}

/** The requests `incoming` sends from the loaded page, by read. */
async function requestsFor(incoming: DispatchEvent): Promise<Record<ReadName, number>> {
  const sent = stubReads();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const unmount = await mountPage(client, sent);
  try {
    const loaded = sent.length;
    // A second after the loads began, so the scheduler's interval holds no refresh back.
    setSystemTime(new Date(Date.now() + MIN_REFETCH_INTERVAL_MS));
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    return countByRead(sent.slice(loaded));
  } finally {
    unmount();
    client.clear();
  }
}

/** An event of CORE-1 by bob, or of the owner `owner` names. */
function event(
  type: EventType,
  payload: Record<string, unknown>,
  owner: Partial<Pick<DispatchEvent, "artifact_id" | "issue_key" | "project">> = {}
): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-11-30T00:00:00Z",
    id: 7,
    issue_key: "CORE-1",
    notify: true,
    payload,
    project: "CORE",
    seq: 7,
    type,
    ...owner,
  } as unknown as DispatchEvent;
}

/** An `issue.updated` of CORE-1 that moved `changed`, flat as the server writes it. */
function issueWrite(changed: readonly string[], fields: Record<string, unknown> = {}) {
  return event("issue.updated", {
    ancestors: ["CORE-0"],
    assignee: null,
    blocked_by: [],
    changed,
    key: "CORE-1",
    parent: "CORE-0",
    project: "CORE",
    status: "in_progress",
    thread_logins: [],
    title: "CORE-1",
    ...fields,
  });
}

/** CORE-1's notes document, and its draft, as a document event's payload names each. */
const NOTES_ARTIFACT = { id: "artifact-4", kind: "doc", name: "notes.md", slug: "notes-md" };
const DRAFT_ARTIFACT = { id: "artifact-6", kind: "doc", name: "draft.md", slug: "draft-md" };

/** A comment of CORE-1 by bob, as its create's payload carries it. */
function commentWrite(type: EventType, id: string, fields: Record<string, unknown> = {}) {
  return event(type, {
    anchor: null,
    ask_id: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    thread_logins: [],
    ...fields,
  });
}

interface Row {
  readonly event: DispatchEvent;
  readonly reads: Partial<Record<ReadName, number>>;
}

const ROWS: Readonly<Record<string, Row>> = {
  // Issue title and status.
  "issue title: a retitle reads the issue's summary once and the panel of its parent, whose edge shows the title":
    {
      event: issueWrite(["title"], { references_changed: [{ id: "CORE-0", kind: "issue" }] }),
      reads: { parentPanel: 1, summary: 1 },
    },
  "issue status: a status move reads the issue's summary once": {
    event: issueWrite(["status"], { status: "testing" }),
    reads: { summary: 1 },
  },
  "issue write: a priority move reads no reference read": {
    event: issueWrite(["priority"], { priority: 2 }),
    reads: {},
  },
  // Document inventory and version.
  "document inventory: a new document reads the issue's summary and the issue's panel, where it is attached":
    {
      event: event("artifact.created", {
        artifact: { id: "artifact-5", kind: "doc", name: "plan.md", role: "plan", slug: "plan-md" },
      }),
      reads: { issuePanel: 1, summary: 1 },
    },
  "document inventory: a rename reads the issue's summary and the issue's panel, whose edge shows the name":
    {
      event: event("artifact.renamed", { artifact: NOTES_ARTIFACT }),
      reads: { issuePanel: 1, summary: 1 },
    },
  "document inventory: a delete reads the summary, the issue's panel, where it was attached, and the deleted document's own panel":
    {
      event: event("artifact.removed", { artifact: DRAFT_ARTIFACT }),
      reads: { draftPanel: 1, issuePanel: 1, summary: 1 },
    },
  "document inventory: a restore reads the summary and every Referenced by and block read once, since no read can name an edge at the restored document's blocks":
    {
      event: event("artifact.restored", { artifact: DRAFT_ARTIFACT }),
      reads: {
        citedPanel: 1,
        commentBlock: 1,
        draftPanel: 1,
        issuePanel: 1,
        notesBlock: 1,
        notesPanel: 1,
        otherProjectPanel: 1,
        parentPanel: 1,
        specBlock: 1,
        specPanel: 1,
        summary: 1,
        unrelatedPanel: 1,
      },
    },
  "document version: a version reads the summary, and the block it changed with its document's panel":
    {
      event: event("artifact.version", {
        artifact_id: "artifact-3",
        name: "spec.md",
        references_changed: [
          {
            artifact_id: "artifact-3",
            id: "CORE-1/spec#intro",
            kind: "block",
            ref: "dispatch://CORE-1/spec#b-intro",
          },
        ],
      }),
      reads: { specBlock: 1, specPanel: 1, summary: 1 },
    },
  "document version: a version that changed no cited block reads the summary alone": {
    event: event("artifact.version", { artifact_id: "artifact-3", name: "spec.md" }),
    reads: { summary: 1 },
  },
  // The server names the issue whose document a version changed as the owner of that content,
  // `issue_key` equal to its key (`refs.CountedChanges`): the issue's own panel lists no edge into
  // its documents, so the version leaves it alone.
  "document version: a version that changed a cited block, naming its issue as the block's owner, reads the summary and the block with its document's panel, and not the issue's own panel":
    {
      event: event("artifact.version", {
        artifact_id: "artifact-3",
        name: "spec.md",
        references_changed: [
          {
            artifact_id: "artifact-3",
            id: "CORE-1/spec#intro",
            kind: "block",
            ref: "dispatch://CORE-1/spec#b-intro",
          },
          { id: "CORE-1", issue_key: "CORE-1", kind: "issue" },
        ],
      }),
      reads: { specBlock: 1, specPanel: 1, summary: 1 },
    },
  // Ask edit, answer and recipient.
  "ask edit: an edit reads the ask once": {
    event: event("ask.edited", { anchor: null, id: "ask-1", issue_key: "CORE-1" }),
    reads: { ask: 1 },
  },
  "ask answer: an answer reads the ask once": {
    event: event("ask.answered", { anchor: null, id: "ask-1", issue_key: "CORE-1" }),
    reads: { ask: 1 },
  },
  "ask recipient: a hand-on reads the ask once": {
    event: event("ask.asked_of", {
      anchor: null,
      asked_of: "carol@example.com",
      id: "ask-1",
      issue_key: "CORE-1",
    }),
    reads: { ask: 1 },
  },
  // Comment edit, delete and reply.
  "comment edit: an edit of a reply reads the reply, its root and its block": {
    event: commentWrite("comment.edited", "comment-1", { reply_to: "root-1" }),
    reads: { comment: 1, commentBlock: 1, root: 1 },
  },
  "comment delete: a delete of a reply reads the reply, its root and its block": {
    event: commentWrite("comment.deleted", "comment-1", { reply_to: "root-1" }),
    reads: { comment: 1, commentBlock: 1, root: 1 },
  },
  "comment reply: a new reply reads its root, and nothing else": {
    event: commentWrite("comment.created", "comment-2", { reply_to: "root-1" }),
    reads: { root: 1 },
  },
  "comment reply: a reply on an ask reads the ask, whose thread lists it": {
    event: commentWrite("comment.created", "comment-3", { ask_id: "ask-1" }),
    reads: { ask: 1 },
  },
  "comment: a comment on another issue reads nothing the page holds": {
    event: commentWrite("comment.created", "comment-4", { issue_key: "CORE-9" }),
    reads: {},
  },
  // Backlink changes.
  "backlinks: a citation of an issue reads its panel and not its summary": {
    event: commentWrite("comment.created", "comment-5", {
      references_changed: [{ id: "CORE-2", kind: "issue" }],
    }),
    reads: { citedPanel: 1 },
  },
  "backlinks: a citation of an ask reads the ask, which counts it": {
    event: commentWrite("comment.created", "comment-6", {
      references_changed: [{ id: "ask-9", issue_key: "CORE-9", kind: "ask" }],
    }),
    reads: { otherAsk: 1 },
  },
  "backlinks: a citation of a block reads the block and its document's panel": {
    event: commentWrite("comment.created", "comment-7", {
      references_changed: [
        {
          artifact_id: "artifact-3",
          id: "CORE-1/spec#intro",
          kind: "block",
          ref: "dispatch://CORE-1/spec#b-intro",
        },
      ],
    }),
    reads: { specBlock: 1, specPanel: 1 },
  },
  "backlinks: a citation of a block alone, naming its issue as the block's owner, reads the block and its document's panel, and not the issue's own panel":
    {
      event: commentWrite("comment.created", "comment-7", {
        references_changed: [
          {
            artifact_id: "artifact-3",
            id: "CORE-1/spec#intro",
            kind: "block",
            ref: "dispatch://CORE-1/spec#b-intro",
          },
          { id: "CORE-1", issue_key: "CORE-1", kind: "issue" },
        ],
      }),
      reads: { specBlock: 1, specPanel: 1 },
    },
  // A write that cites the issue itself names it with no mark, whatever else of it the write cites.
  "backlinks: a citation of an issue and of a block of its document reads the issue's own panel, the block and the document's panel":
    {
      event: commentWrite("comment.created", "comment-7", {
        references_changed: [
          { id: "CORE-1", kind: "issue" },
          {
            artifact_id: "artifact-3",
            id: "CORE-1/spec#intro",
            kind: "block",
            ref: "dispatch://CORE-1/spec#b-intro",
          },
        ],
      }),
      reads: { issuePanel: 1, specBlock: 1, specPanel: 1 },
    },
  "backlinks: an issue key that is not the issue's own is no owner's mark, and the issue's panel reads":
    {
      event: commentWrite("comment.created", "comment-5", {
        references_changed: [{ id: "CORE-2", issue_key: "CORE-1", kind: "issue" }],
      }),
      reads: { citedPanel: 1 },
    },
  // Access loss and gain. No GET route is scoped by project at this head (`api/project_scope.go`):
  // a summary, an ask, a comment and a reference list answer the same whoever may see the
  // project, and a list's edges and an ask's count leave out only what an author reserves
  // (`refs/visibility.go`). So a change of who may see a project moves none of these reads, and
  // reads none of them; the rule for one waits until a read is scoped by project, and is written
  // against that read's answers.
  "access loss: a person taken off a project reads none of these reads, none of which is scoped by project":
    {
      event: event(
        "project.access_changed",
        { change: "person_removed", project: "CORE" },
        { issue_key: null, project: "CORE" }
      ),
      reads: {},
    },
  "access gain: a person given a project reads none of these reads, none of which is scoped by project":
    {
      event: event(
        "project.access_changed",
        { change: "person_added", project: "CORE" },
        { issue_key: null, project: "CORE" }
      ),
      reads: {},
    },
  "access: a change of a project's Slack channels moves what nobody may see, and reads nothing": {
    event: event(
      "project.access_changed",
      { change: "slack_channels", project: "CORE" },
      { issue_key: null, project: "CORE" }
    ),
    reads: {},
  },
  // Truncated reference lists.
  "truncated: an event that cut issues reads every issue panel, and no summary": {
    event: commentWrite("comment.created", "comment-8", {
      references_changed_truncated: true,
      references_changed_truncated_kinds: ["issue"],
    }),
    reads: {
      citedPanel: 1,
      issuePanel: 1,
      otherProjectPanel: 1,
      parentPanel: 1,
      unrelatedPanel: 1,
    },
  },
  "truncated: an event that cut asks reads every ask, each of which counts its citations": {
    event: commentWrite("comment.created", "comment-8", {
      references_changed_truncated: true,
      references_changed_truncated_kinds: ["ask"],
    }),
    reads: { ask: 1, citedAsk: 1, otherAsk: 1, otherProjectAsk: 1 },
  },
  // A block the server counts is a block of a document: one of a comment, a message or an ask is
  // counted as its item (`refs.CountedChanges`), so a cut of blocks moves no block of a comment.
  "truncated: an event that cut blocks reads every block of a document and every document panel, and no block of a comment":
    {
      event: commentWrite("comment.created", "comment-8", {
        references_changed_truncated: true,
        references_changed_truncated_kinds: ["block"],
      }),
      reads: { draftPanel: 1, notesBlock: 1, notesPanel: 1, specBlock: 1, specPanel: 1 },
    },
  // A server written before `references_changed_truncated_kinds`, which came with the document
  // and block kinds, counted issues and asks alone, so its cut is of those two kinds, and moves no
  // document's panel or block.
  "truncated: an event cut with no kinds (an older server) reads every issue panel and every ask, the two kinds it counted":
    {
      event: commentWrite("comment.created", "comment-8", { references_changed_truncated: true }),
      reads: {
        ask: 1,
        citedAsk: 1,
        citedPanel: 1,
        issuePanel: 1,
        otherAsk: 1,
        otherProjectAsk: 1,
        otherProjectPanel: 1,
        parentPanel: 1,
        unrelatedPanel: 1,
      },
    },
  // A kind this build does not know (a newer server's) may be counted by any read that holds a
  // count or a list: every ask and every reference list, and no summary or comment, neither of
  // which counts anything.
  "truncated: an event that cut a kind this build does not know reads every ask and every reference list":
    {
      event: commentWrite("comment.created", "comment-8", {
        references_changed_truncated: true,
        references_changed_truncated_kinds: ["issue", "page"],
      }),
      reads: {
        ask: 1,
        citedAsk: 1,
        citedPanel: 1,
        commentBlock: 1,
        draftPanel: 1,
        issuePanel: 1,
        notesBlock: 1,
        notesPanel: 1,
        otherAsk: 1,
        otherProjectAsk: 1,
        otherProjectPanel: 1,
        parentPanel: 1,
        specBlock: 1,
        specPanel: 1,
        unrelatedPanel: 1,
      },
    },
};

test.each(Object.entries(ROWS))("%s", async (_name, row) => {
  expect(await requestsFor(row.event)).toEqual(expected(row.reads));
});

/** Renders `useReferenceTarget` for `route` over `client`, as a link on a page draws it. */
function renderLink(client: QueryClient, route: DispatchReferenceRoute) {
  return renderHook(() => useReferenceTarget(route, { text: false }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
}

/** A link of each family events keep fresh: a document of an issue, whose link and hover read
 *  the issue's summary (an issue's own link reads the same summary, and its hover the full
 *  issue), a block of a document, and an ask, a comment and an issue message, whose link and
 *  hover read the post alone (`askReferenceQuery`, `commentReferenceQuery`,
 *  `messageReferenceQuery`). */
const LINKS = [
  ["an issue's summary", "dispatch://CORE-1/artifact/notes-md", "summary CORE-1"],
  ["a block's read", "dispatch://CORE-1/spec#b-intro", "references dispatch://CORE-1/spec#b-intro"],
  ["an ask's read", "dispatch://CORE-1/ask/ask-1", "ask ask-1"],
  ["a comment's read", "dispatch://CORE-1/comment/comment-1", "comment comment-1"],
  ["a message's read", "dispatch://CORE-1/message/m-1", "message m-1"],
] as const;

// A read events keep fresh (an event refresh rule names its key) is never stale by its age: under
// the app's defaults (`APP_QUERY_DEFAULTS`, stale after 30 s, fetched again on focus once stale) a
// link that came back to the screen, a window focus or a hover 31 s after the read answered would
// send it again for nothing.
test.each(LINKS)(
  "31 s after it answered, %s sends no request on a window focus, a remount or a hover",
  async (_family, address, request) => {
    const sent = stubReads();
    const route = parseNodeReference(address);
    if (route === undefined) throw new Error(`${address} is no reference`);
    const client = appQueryClient();
    const start = Date.now();
    const pastStaleness = (times: number) => setSystemTime(new Date(start + times * 31_000));
    let link = renderLink(client, route);
    try {
      await waitFor(() => expect(link.result.current.title).not.toBeUndefined());
      expect(sent.filter((each) => each === request)).toEqual([request]);

      pastStaleness(1);
      await act(() => refocus(client));
      pastStaleness(2);
      link.unmount();
      link = renderLink(client, route);
      pastStaleness(3);
      prefetchReference(client, route);
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(sent.filter((each) => each === request)).toEqual([request]);
    } finally {
      link.unmount();
      client.clear();
    }
  }
);
