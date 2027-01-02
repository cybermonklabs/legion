import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import type {
  ArtifactText,
  AskRead,
  CommentRead,
  DispatchEvent,
  EventType,
  GraphReferences,
} from "@legion/contracts";
import {
  type QueryClient,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
  type QueryObserverOptions,
  QueryClient as TanStackQueryClient,
} from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { appQueryClient } from "../../__tests__/app-query-client";
import { graphNode } from "../../__tests__/graph-fixture";
import { type IssueWithDocuments, linkedIssues } from "../../__tests__/linked-issues";
import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import { issueProject } from "../../lib/issue-key";
import { refocus, restoreWindowFocus } from "../issue-page/window-focus-fixture";
import { anchoredAsk, comment as commentFixture } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  blockQuery,
  issueDocumentQuery,
  issueSummaryQuery,
  referencesQuery,
} from "./reference-queries";
import { askQuery, commentQuery, prefetchReference, useReferenceTarget } from "./reference-target";
import { type DispatchReferenceRoute, parseNodeReference } from "./routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};

afterEach(() => {
  restore();
  restore = () => {};
  restoreWindowFocus();
});

interface PageRead {
  readonly options: { readonly queryKey: QueryKey };
  readonly request: string;
  readonly observers?: number;
}

function issueNode(key: string) {
  return graphNode({ id: key, issue_key: key, kind: "issue", project: issueProject(key) });
}

type GraphEdge = NonNullable<GraphReferences["edges"]>[number];

function edgeFrom(kind: string, node: GraphReferences["node"]): GraphEdge {
  return {
    created_at: "2026-11-29T00:00:00Z",
    direction: "in",
    kind,
    node,
    source_seq: kind === "mentions" ? 1 : null,
  } as GraphEdge;
}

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

const GRAPH: Readonly<Record<string, GraphReferences>> = {
  "dispatch://CORE-1": { edges: [], node: issueNode("CORE-1") },
  "dispatch://CORE-0": {
    edges: [edgeFrom("child_of", issueNode("CORE-1"))],
    node: issueNode("CORE-0"),
  },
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

const ASKS: Readonly<Record<string, string>> = {
  "ask-1": "CORE-1",
  "ask-6": "OTHER-1",
  "ask-7": "OTHER-1",
  "ask-9": "CORE-9",
};

const CITED_ASKS: Readonly<Record<string, number>> = { "ask-7": 2 };

const COMMENTS: Readonly<
  Record<string, { readonly issue: string; readonly reply_to: string | null }>
> = {
  "comment-1": { issue: "CORE-1", reply_to: "root-1" },
  "comment-9": { issue: "CORE-9", reply_to: null },
  "root-1": { issue: "CORE-1", reply_to: null },
};

const CORE_1_DOCUMENTS: IssueWithDocuments["documents"] = [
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

function summaryOf(key: string): IssueWithDocuments {
  const documents = key === "CORE-1" ? CORE_1_DOCUMENTS : [];
  return { documents, key, status: "in_progress", title: `${key}` };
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

const readLinkedIssues = api.getLinkedIssues;
const readLinkedDocument = api.getLinkedDocument;
const readTogether = api.getReferenceReads;

function stubReads(): string[] {
  const sent: string[] = [];
  const spies = [
    spyOn(linkedIssues, "read").mockImplementation((key) => Promise.resolve(summaryOf(key))),
    spyOn(api, "getLinkedIssues").mockImplementation((keys) => {
      for (const key of keys) sent.push(`summary ${key}`);
      return readLinkedIssues(keys);
    }),
    spyOn(api, "getLinkedDocument").mockImplementation((key, slug) => {
      sent.push(`document ${key} ${slug}`);
      return readLinkedDocument(key, slug);
    }),
    spyOn(api, "getReferenceReads").mockImplementation((reads) => {
      for (const read of reads) {
        const url = new URL(read, location.origin);
        const [, key] = /^\/api\/v2\/issues\/([^/]+)\/artifacts$/.exec(url.pathname) ?? [];
        if (key !== undefined) sent.push(`document ${key} ${url.searchParams.get("slug")}`);
      }
      return readTogether(reads);
    }),
    spyOn(api, "getIssue").mockResolvedValue({ artifacts: [], key: "CORE-1" } as never),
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

const PAGE = {
  summary: { observers: 2, options: issueSummaryQuery("CORE-1"), request: "summary CORE-1" },
  otherSummary: { options: issueSummaryQuery("CORE-2"), request: "summary CORE-2" },
  otherProjectSummary: { options: issueSummaryQuery("OTHER-1"), request: "summary OTHER-1" },
  specLink: { options: issueDocumentQuery("CORE-1", "spec"), request: "document CORE-1 spec" },
  notesLink: {
    options: issueDocumentQuery("CORE-1", "notes-md"),
    request: "document CORE-1 notes-md",
  },
  draftLink: {
    options: issueDocumentQuery("CORE-1", "draft-md"),
    request: "document CORE-1 draft-md",
  },
  absentLink: {
    options: issueDocumentQuery("CORE-1", "plan-md"),
    request: "document CORE-1 plan-md",
  },
  otherLink: { options: issueDocumentQuery("CORE-2", "spec"), request: "document CORE-2 spec" },
  ask: { options: askQuery("ask-1"), request: "ask ask-1" },
  otherAsk: { options: askQuery("ask-9"), request: "ask ask-9" },
  otherProjectAsk: { options: askQuery("ask-6"), request: "ask ask-6" },
  citedAsk: { options: askQuery("ask-7"), request: "ask ask-7" },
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
  draftPanel: {
    options: referencesQuery("dispatch://CORE-1/artifact/draft-md"),
    request: "references dispatch://CORE-1/artifact/draft-md",
  },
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

const EVERY_PANEL: Partial<Record<ReadName, number>> = Object.fromEntries(
  READ_NAMES.filter((name) => name.endsWith("Panel")).map((name) => [name, 1])
);

function countByRead(sent: readonly string[]): Record<ReadName, number> {
  const counts = {} as Record<ReadName, number>;
  for (const name of READ_NAMES) {
    const read: PageRead = PAGE[name];
    counts[name] = sent.filter((request) => request === read.request).length;
  }
  return counts;
}

function expected(reads: Partial<Record<ReadName, number>>): Record<ReadName, number> {
  const counts = {} as Record<ReadName, number>;
  for (const name of READ_NAMES) counts[name] = reads[name] ?? 0;
  return counts;
}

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
  expect(countByRead(sent)).toEqual(
    expected(Object.fromEntries(READ_NAMES.map((name) => [name, 1])))
  );
  return () => {
    for (const stop of stops) stop();
  };
}

async function requestsFor(incoming: DispatchEvent): Promise<Record<ReadName, number>> {
  const sent = stubReads();
  const client = new TanStackQueryClient({ defaultOptions: { queries: { retry: false } } });
  const unmount = await mountPage(client, sent);
  try {
    const loaded = sent.length;
    setSystemTime(new Date(Date.now() + MIN_REFETCH_INTERVAL_MS));
    refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    return countByRead(sent.slice(loaded));
  } finally {
    unmount();
    client.clear();
  }
}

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

const NOTES_ARTIFACT = { id: "artifact-4", kind: "doc", name: "notes.md", slug: "notes-md" };
const DRAFT_ARTIFACT = { id: "artifact-6", kind: "doc", name: "draft.md", slug: "draft-md" };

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

const EVERY_LINK = { absentLink: 1, draftLink: 1, notesLink: 1, specLink: 1 } as const;

interface Row {
  readonly event: DispatchEvent;
  readonly reads: Partial<Record<ReadName, number>>;
}

const ROWS: Readonly<Record<string, Row>> = {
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
  "document inventory: a new document reads the links to the issue's documents and the issue's panel, where it is attached":
    {
      event: event("artifact.created", {
        artifact: { id: "artifact-5", kind: "doc", name: "plan.md", role: "plan", slug: "plan-md" },
      }),
      reads: { ...EVERY_LINK, issuePanel: 1 },
    },
  "document inventory: a rename reads the links to the issue's documents and the issue's panel, whose edge shows the name":
    {
      event: event("artifact.renamed", { artifact: NOTES_ARTIFACT }),
      reads: { ...EVERY_LINK, issuePanel: 1 },
    },
  "document inventory: a delete reads the links to the issue's documents, the issue's panel, where it was attached, and the deleted document's own panel":
    {
      event: event("artifact.removed", { artifact: DRAFT_ARTIFACT }),
      reads: { ...EVERY_LINK, draftPanel: 1, issuePanel: 1 },
    },
  "document inventory: a restore reads the links to the issue's documents and every Referenced by and block read once, since no read can name an edge at the restored document's blocks":
    {
      event: event("artifact.restored", { artifact: DRAFT_ARTIFACT }),
      reads: {
        ...EVERY_LINK,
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
        unrelatedPanel: 1,
      },
    },
  "document version: a version reads the links to its document and to none, and the block it changed with its document's panel":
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
      reads: { absentLink: 1, specBlock: 1, specLink: 1, specPanel: 1 },
    },
  "document version: a version that changed no cited block reads the links to its document and to none":
    {
      event: event("artifact.version", { artifact_id: "artifact-3", name: "spec.md" }),
      reads: { absentLink: 1, specLink: 1 },
    },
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
  "access loss: a person taken off a project reads every reference list, each of which may name what they lost":
    {
      event: event(
        "project.access_changed",
        { change: "person_removed", project: "CORE" },
        { issue_key: null, project: "CORE" }
      ),
      reads: EVERY_PANEL,
    },
  "access gain: a person given a project reads every reference list, each of which may leave out what they gained":
    {
      event: event(
        "project.access_changed",
        { change: "person_added", project: "CORE" },
        { issue_key: null, project: "CORE" }
      ),
      reads: EVERY_PANEL,
    },
  "access: a change of a project's Slack channels reads every reference list, as each other access change does":
    {
      event: event(
        "project.access_changed",
        { change: "slack_channels", project: "CORE" },
        { issue_key: null, project: "CORE" }
      ),
      reads: EVERY_PANEL,
    },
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
  "truncated: an event that cut blocks reads every block of a document and every document panel, and no block of a comment":
    {
      event: commentWrite("comment.created", "comment-8", {
        references_changed_truncated: true,
        references_changed_truncated_kinds: ["block"],
      }),
      reads: { draftPanel: 1, notesBlock: 1, notesPanel: 1, specBlock: 1, specPanel: 1 },
    },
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

function renderLink(client: QueryClient, route: DispatchReferenceRoute) {
  return renderHook(() => useReferenceTarget(route, { text: false }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
}

const LINKS = [
  ["an issue's summary", "dispatch://CORE-1", "summary CORE-1"],
  ["a document's read", "dispatch://CORE-1/artifact/notes-md", "document CORE-1 notes-md"],
  ["a block's read", "dispatch://CORE-1/spec#b-intro", "references dispatch://CORE-1/spec#b-intro"],
  ["an ask's read", "dispatch://CORE-1/ask/ask-1", "ask ask-1"],
  ["a comment's read", "dispatch://CORE-1/comment/comment-1", "comment comment-1"],
  ["a message's read", "dispatch://CORE-1/message/m-1", "comment m-1"],
] as const;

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
