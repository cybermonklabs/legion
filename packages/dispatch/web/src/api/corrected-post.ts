import type {
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  MessageThreadPage,
} from "@legion/contracts";
import type {
  ReferenceDirectionV2,
  ReferencedByRowsV2,
  ReferenceSummaryRowV2,
  ReferenceSummaryV2,
} from "@legion/contracts/dispatch-api-v2";
import {
  type InfiniteData,
  type Mutation,
  partialMatchKey,
  type Query,
  type QueryClient,
  type QueryKey,
  replaceEqualDeep,
} from "@tanstack/react-query";

import { type PostDeletion, postDeletion } from "../features/refs/post-marks";
import { compareTimestamps, isTimestamp } from "../lib/timestamps";
import { ApiError, ambiguousItems } from "./client";
import { correctedPostAddresses, rowsOf } from "./event-refresh";
import type { ReferenceTargetsAnswer } from "./queries";
import { replaceQueryData } from "./query-client";
import type { MentionsPage } from "./reference-reads";
import type {
  Actor,
  Artifact,
  ArtifactVersionContent,
  AskThread,
  CommentEventPayload,
  CommentRead,
  CommentWithTrees,
  DispatchEvent,
  DisplayTree,
  GraphEdge,
  GraphReferences,
  IDCandidate,
  IssueDetails,
  MessageEventPayload,
  MessageRead,
  MessageWithTrees,
  MyAnswerRow,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
  PageOfPersonNode,
  PersonNode,
  ReferenceTarget,
  ReplyBlockWithTrees,
  SearchResult,
  SearchResultsV2,
  Version,
} from "./types";
import { byViewer } from "./write-events";

type PostMark =
  | { readonly kind: "edited"; readonly at: string }
  | { readonly kind: "deleted"; readonly deletion: PostDeletion; readonly quoteCleared: boolean };

type RenamedVersion = NonNullable<CommentEventPayload["renamed_version"]>;

interface CorrectedPost {
  readonly kind: "comment" | "message";
  readonly id: string;
  readonly blockNodes: string;
  readonly mark: PostMark;
  readonly names: ((address: string) => boolean) | undefined;
  readonly renamedVersion: RenamedVersion | undefined;
}

type FamilyWrite = (answer: unknown, post: CorrectedPost, queryKey: QueryKey) => unknown;

type RefusalWrite = (refusal: ApiError, post: CorrectedPost) => ApiError | undefined;

const askThreadWrite = ofKind("comment", (answer, post) =>
  markedAskThread(answer as AskThread, post)
);

const CORRECTED_POST_FAMILIES: Readonly<Record<string, FamilyWrite>> = {
  ask: askThreadWrite,
  "ask-thread": askThreadWrite,
  asks: ofKind("comment", markedAskRows),
  agents: ofKind("message", (answer, post, queryKey) =>
    queryKey[2] === "messages" ? markedMessageReads(answer, post) : undefined
  ),
  artifact: ofKind("comment", (answer, post, queryKey) => {
    if (queryKey.length === 2) {
      return withRenamedVersion(answer as Artifact, post);
    }
    switch (queryKey[2]) {
      case "comments":
        return markedComments(answer, post);
      case "asks":
        return markedAskRows(answer, post);
      default:
        return renamedVersionRead(answer as ArtifactVersionContent, post, queryKey);
    }
  }),
  "artifact-ref": ofKind("comment", (answer, post) => withRenamedVersion(answer as Artifact, post)),
  comment: ofKind("comment", (answer, post) => markedCommentRead(answer as CommentRead, post)),
  comments: ofKind("comment", markedComments),
  events: (answer, post) => {
    const marked = (event: DispatchEvent) => markedEvent(event, post);
    return isPages<DispatchEvent[]>(answer)
      ? markedPages(answer, (page) => markEach(page, marked))
      : markEach(rowsOf<DispatchEvent>(answer), marked);
  },
  inbox: ofKind("comment", markedAskRows),
  issue: (answer, post, queryKey) => {
    if (queryKey.length === 2) {
      return post.renamedVersion === undefined
        ? undefined
        : renamedVersionInIssue(answer as IssueDetails, post);
    }
    if (queryKey[2] !== "references") {
      return undefined;
    }
    return isPages<MentionsPage>(answer)
      ? markedPages(answer, (page) => markedMentions(page, post))
      : markedReferenceSummary(answer as ReferenceSummaryV2, post);
  },
  "issue-message": ofKind("message", (answer, post) =>
    markedMessageRead(answer as MessageRead, post)
  ),
  "issue-messages": ofKind("message", markedMessageReads),
  "me answers": ofKind("comment", (answer, post) =>
    isPages<MyAnswersResponse>(answer)
      ? markedPages(answer, (page) => markedAnswerPage(page, post))
      : undefined
  ),
  "me replies": (answer, post) =>
    isPages<MyRepliesResponse>(answer)
      ? markedPages(answer, (page) => markedThreadPage(page, post))
      : isThreadPage(answer)
        ? markedThreadPage(answer, post)
        : undefined,
  people: (answer, post) =>
    isPages<PageOfPersonNode>(answer)
      ? markedPages(answer, (page) => markedPersonPage(page, post))
      : undefined,
  "reference-targets": (answer, post) =>
    post.names === undefined
      ? undefined
      : markedNamesRead(answer as ReferenceTargetsAnswer | undefined, post.names, post.mark),
  "referenced-by": (answer, post) =>
    isPages<ReferencedByRowsV2>(answer)
      ? markedPages(answer, (page) => markedReferencedByPage(page, post))
      : undefined,
  "references to": (answer, post) => markedGraphRead(answer as GraphReferences, post),
  search: (answer, post) => markedSearch(answer as SearchResultsV2, post),
};

const THREADS_PAGE_FAMILIES: Readonly<Record<string, FamilyWrite>> = {
  asks: ofKind("comment", (answer, post, queryKey) =>
    isPages<AskThreadPage>(answer)
      ? markedPages(answer, (page) => markedAskThreadPage(page, post))
      : CORRECTED_POST_FAMILIES.asks(answer, post, queryKey)
  ),
  comments: ofKind("comment", (answer, post, queryKey) =>
    isPages<CommentThreadPage>(answer)
      ? markedPages(answer, (page) => markedCommentThreadPage(page, post))
      : CORRECTED_POST_FAMILIES.comments(answer, post, queryKey)
  ),
  "issue-messages": ofKind("message", (answer, post, queryKey) =>
    isPages<MessageThreadPage>(answer)
      ? markedPages(answer, (page) => markedMessageThreadPage(page, post))
      : CORRECTED_POST_FAMILIES["issue-messages"](answer, post, queryKey)
  ),
};

const REFUSAL_FAMILIES: Readonly<Record<string, RefusalWrite>> = {
  "references to": markedRefusal,
};

const NO_POST_FAMILIES: Readonly<Record<string, string>> = {
  "agent-artifacts": "a session's files and their names",
  "agent-pods": "the pods sessions run in: states, use against limits, last model calls and spend",
  "agent-states":
    "the state rows of the sessions and roles a page draws: titles, places, roles and capabilities",
  "agent-tokens": "the reader's agent tokens: names, scopes and times",
  "agents issue-picker": "the issues the Agents page's picker offers: keys and titles",
  architecture: "a project's architecture components",
  "architecture-sources": "the repositories a project's architecture is read from",
  "artifact-reviews": "a document's review steps and who approved them",
  artifacts: "an issue's documents by name, which prints no version name (census C.15); no comment",
  broadcast:
    "a broadcast's copies, messages on no issue, which Dispatch edits and deletes none of (`NOT_AN_ISSUE_MESSAGE`, census C.13)",
  "broadcast list": "the reader's broadcasts, the same copies on no issue (census C.13)",
  components: "a refresh target alone: no query of this build reads it",
  "credential-capabilities": "what the secrets broker can grant",
  "credential-grants": "the credentials the reader granted",
  "credential-pending": "the credential requests waiting on the reader",
  decisions: "the issue's decisions, read from its decisions document (census 1.16)",
  "define-citation":
    "the text of the document a definition cites, read to name the block it cites: the document's own words, an accepted suggestion's among them since the accept, and each block's count of comments and asks, never a comment's body",
  definition:
    "one of the reader's own definitions: the words they selected in an ask or a document, what the record says they mean, and the asking session's answer to its side question, which Dispatch keeps with the definition and writes as no message (`answerDefinitionFrame`)",
  "delivery-settings": "the delivery timeline's configuration",
  "doc-summary": "a document's name and owner for a link's card (census C.15)",
  "document-read": "the version of a document the reader last read",
  github: "GitHub's own answer for an unfurl",
  "github-account":
    "the reader's linked GitHub account status: its state, numeric id, login and connection generation",
  "github-link": "a linked pull request as GitHub answers it",
  "github-link-checks": "a linked pull request's checks as GitHub answers them",
  handoff: "one phase handoff with its body: a handoff is no comment or message",
  "handoff-body":
    "one handoff's body, kept for the page's life: a handoff is no comment or message",
  handoffs: "an issue's phase handoffs, without their bodies",
  "issue-ancestors": "the parents of the issues a listing holds: keys and titles",
  "issue-map": "one issue tree's map: cards, their arrows and the outside issues they wait on",
  "issue-summary": "an issue's title and status for a link's card (census C.15)",
  issues: "issue lists: keys, titles, statuses and labels",
  "issues advances": "the issues advancing a priority",
  "issues pinned": "the reader's pinned issues",
  "issues project": "a project's issue list",
  "kept-edits":
    "the prefix every query of the edits this browser keeps and cannot send sits under, which a Discard reads again",
  "kept-edits answer":
    "what the reader's read of a kept edit's document answered: live with its count of deletes, removed, deleted, or nothing",
  "kept-edits documents":
    "the documents this browser keeps edits of for the reader, each with its id, rows and name",
  "kept-edits name": "the name Dispatch gives a document a kept edit belongs to",
  "kept-edits rows":
    "the rows of edits this browser keeps of one document: Yjs updates the reader typed, never stored in Dispatch",
  "kept-edits transport": "the editor's transport module, which reads a kept row's text",
  "known-session": "whether Dispatch holds any record of a session, and its title: no post",
  "legion-daemon": "a project's Legion daemon setting",
  "legion-issue":
    "an issue's Legion state: its phase, its roles' claims and the daemon's last read",
  "machine-logins": "the reader's machine logins",
  me: "the signed-in person's identity, member kind and scopes",
  members: "the administrator's list of people and their member kinds",
  "me agreements": "the reader's Agree marks: ask ids, answer event ids and times",
  "me asks":
    "the reader's counts of asks: numbers, session ids and issue keys, no ask row and no text",
  "project-access": "a project's owner, visibility and access list",
  "me-inbox":
    "the counts of the reader's one Inbox read (GET /api/v2/me/inbox?shape=counts): numbers alone, no row and no text",
  "new-issue-settings": "the label and session a new issue from the bar takes",
  priorities: "the priorities and the work under them",
  "priorities full": "the priorities and the work under them",
  "priorities history": "one priority's history of its own fields",
  "priorities summary": "the two counts of work under no priority and parked under one",
  project: "a project's documents by name, as `artifacts` lists an issue's",
  "project-default-assignees": "each project's default assignee",
  projects: "the projects",
  "referenced-by-count":
    "how many rows an issue's Referenced by list holds (`referencedByCountQuery`): a number",
  "references questions": "which asks a source cites, by id (census C.15)",
  related: "issues related by their words, printed by owner label alone (census C.15)",
  signins: "the reader's sign-ins",
  subscribers: "who follows an issue, a document or an ask",
  "user-agent-state": "the reader's read mark, pin and Clear per session",
  "user-state": "the reader's read, pin and dismiss marks per issue",
  users: "everyone who has signed in",
  whoami: "the signed-in principal",
};

export function markCorrectedPost(
  queryClient: QueryClient,
  event: DispatchEvent,
  viewer?: string
): void {
  const post = correctedPost(event);
  if (post === undefined) {
    return;
  }
  const ownReads =
    event.type === "comment.edited" && byViewer(event, viewer)
      ? [...(ownEditReads.get(queryClient) ?? [])].filter((read) => read.commentId === post.id)
      : [];
  const out = new Set<string>();
  for (const query of queryClient.getQueryCache().getAll()) {
    const family = queryFamily(query.queryKey);
    const write = familyWrite(family);
    if (write === undefined) {
      continue;
    }
    const marked = corrected(query, write, [post]);
    const refusal = refusalWrite(family);
    const refused = refusal !== undefined && ambiguousItems(query.state.error) !== undefined;
    if (marked !== undefined && !refused) {
      if (
        query.state.fetchStatus === "fetching" &&
        ownReads.some((read) => partialMatchKey(query.queryKey, read.queryKey))
      ) {
        queryClient.setQueryData(query.queryKey, marked);
        out.add(query.queryHash);
      } else {
        replaceQueryData(queryClient, query.queryKey, marked);
      }
      continue;
    }
    const askedAgain =
      refusal !== undefined && correctRefusal(queryClient, query, refusal, post, marked);
    if (!askedAgain && query.state.fetchStatus === "fetching") {
      out.add(query.queryHash);
    }
  }
  const rollbacks = new Set(
    queryClient.getMutationCache().findAll({
      predicate: (mutation) => mutation.state.context !== undefined,
      status: "pending",
    })
  );
  keepCorrection(queryClient, { out, post, rollbacks });
}

interface OwnEditRead {
  readonly commentId: string;
  readonly queryKey: QueryKey;
}

const ownEditReads = new WeakMap<QueryClient, Set<OwnEditRead>>();

export function readAfterOwnEdit(
  queryClient: QueryClient,
  queryKey: QueryKey,
  commentId: string
): Promise<void> {
  const reads = ownEditReads.get(queryClient) ?? new Set<OwnEditRead>();
  ownEditReads.set(queryClient, reads);
  const read = { commentId, queryKey };
  reads.add(read);
  return queryClient.invalidateQueries({ queryKey }).finally(() => reads.delete(read));
}

function queryFamily(queryKey: QueryKey): string | undefined {
  const [first, second] = queryKey;
  if (typeof first !== "string") {
    return undefined;
  }
  const pair = typeof second === "string" ? `${first} ${second}` : undefined;
  return pair !== undefined &&
    (Object.hasOwn(CORRECTED_POST_FAMILIES, pair) || Object.hasOwn(NO_POST_FAMILIES, pair))
    ? pair
    : first;
}

function familyWrite(family: string | undefined): FamilyWrite | undefined {
  if (family !== undefined && Object.hasOwn(THREADS_PAGE_FAMILIES, family)) {
    return THREADS_PAGE_FAMILIES[family];
  }
  return family !== undefined && Object.hasOwn(CORRECTED_POST_FAMILIES, family)
    ? CORRECTED_POST_FAMILIES[family]
    : undefined;
}

function refusalWrite(family: string | undefined): RefusalWrite | undefined {
  return family !== undefined && Object.hasOwn(REFUSAL_FAMILIES, family)
    ? REFUSAL_FAMILIES[family]
    : undefined;
}

function corrected(query: Query, write: FamilyWrite, posts: readonly CorrectedPost[]): unknown {
  const answer = query.state.data;
  if (answer === undefined) {
    return undefined;
  }
  let marked: unknown = answer;
  for (const post of posts) {
    marked = write(marked, post, query.queryKey) ?? marked;
  }
  const shared = replaceEqualDeep(answer, marked);
  return shared === answer ? undefined : shared;
}

function correctRefusal(
  queryClient: QueryClient,
  query: Query,
  write: RefusalWrite,
  post: CorrectedPost,
  answer: unknown
): boolean {
  const { queryKey } = query;
  const { data, errorUpdateCount, fetchStatus } = query.state;
  const emptied = fetchStatus === "fetching" && data === undefined && errorUpdateCount > 0;
  if (emptied) {
    void queryClient.cancelQueries({ exact: true, queryKey });
  }
  const refusal = correctedRefusal(query.state.error, write, [post]);
  const askAgain = emptied || (answer !== undefined && fetchStatus !== "idle");
  if (askAgain && query.state.fetchStatus !== "idle") {
    void queryClient.cancelQueries({ exact: true, queryKey });
  }
  if (refusal !== undefined || answer !== undefined) {
    query.setState({
      ...(answer === undefined ? {} : { data: answer, dataUpdatedAt: Date.now() }),
      error: refusal ?? query.state.error,
    });
  }
  if (!askAgain) {
    return false;
  }
  void queryClient.invalidateQueries({ exact: true, queryKey, refetchType: "active" });
  if (refusal !== undefined && query.state.error !== refusal) {
    query.setState({ error: refusal });
  }
  return true;
}

function correctedRefusal(
  error: unknown,
  write: RefusalWrite,
  posts: readonly CorrectedPost[]
): ApiError | undefined {
  if (!(error instanceof ApiError)) {
    return undefined;
  }
  let refusal = error;
  for (const post of posts) {
    refusal = write(refusal, post) ?? refusal;
  }
  return refusal === error ? undefined : refusal;
}

const KEPT_CORRECTIONS_MAX = 100;

interface KeptCorrection {
  readonly post: CorrectedPost;
  readonly out: Set<string>;
  readonly rollbacks: Set<Mutation>;
}

const keptCorrections = new WeakMap<QueryClient, KeptCorrection[]>();

function keepCorrection(queryClient: QueryClient, correction: KeptCorrection): void {
  if (correction.out.size === 0 && correction.rollbacks.size === 0) {
    return;
  }
  const kept = keptCorrectionsOf(queryClient);
  kept.push(correction);
  kept.splice(0, Math.max(0, kept.length - KEPT_CORRECTIONS_MAX));
}

function keptCorrectionsOf(queryClient: QueryClient): KeptCorrection[] {
  const existing = keptCorrections.get(queryClient);
  if (existing !== undefined) {
    return existing;
  }
  const kept: KeptCorrection[] = [];
  keptCorrections.set(queryClient, kept);
  const letGo = () => {
    const left = kept.filter(
      (correction) => correction.out.size > 0 || correction.rollbacks.size > 0
    );
    if (left.length !== kept.length) {
      kept.splice(0, kept.length, ...left);
    }
  };
  let rewriting: Query | undefined;
  queryClient.getQueryCache().subscribe((change) => {
    if (kept.length === 0 || (change.type !== "updated" && change.type !== "removed")) {
      return;
    }
    const { query } = change;
    if (change.type === "updated" && change.action.type === "success" && query !== rewriting) {
      const write = familyWrite(queryFamily(query.queryKey));
      const byHand = change.action.manual === true;
      const posts =
        write === undefined
          ? []
          : kept
              .filter(
                (correction) =>
                  correction.out.has(query.queryHash) || (byHand && correction.rollbacks.size > 0)
              )
              .map((correction) => correction.post);
      const marked =
        write === undefined || posts.length === 0 ? undefined : corrected(query, write, posts);
      if (marked !== undefined) {
        const outer = rewriting;
        rewriting = query;
        try {
          queryClient.setQueryData(query.queryKey, marked);
        } finally {
          rewriting = outer;
        }
      }
    }
    if (change.type === "updated" && change.action.type === "error") {
      const write = refusalWrite(queryFamily(query.queryKey));
      if (write !== undefined) {
        const posts = kept
          .filter((correction) => correction.out.has(query.queryHash))
          .map((correction) => correction.post);
        const refusal =
          posts.length === 0 ? undefined : correctedRefusal(query.state.error, write, posts);
        if (refusal !== undefined) {
          query.setState({ error: refusal });
        }
      }
    }
    if (change.type === "removed" || query.state.fetchStatus !== "fetching") {
      let shrank = false;
      for (const correction of kept) {
        if (correction.out.delete(query.queryHash)) {
          shrank = true;
        }
      }
      if (shrank) {
        letGo();
      }
    }
  });
  queryClient.getMutationCache().subscribe((change) => {
    const { mutation } = change;
    if (
      kept.length === 0 ||
      mutation === undefined ||
      (change.type !== "removed" && mutation.state.status === "pending")
    ) {
      return;
    }
    let shrank = false;
    for (const correction of kept) {
      if (correction.rollbacks.delete(mutation)) {
        shrank = true;
      }
    }
    if (shrank) {
      letGo();
    }
  });
  return kept;
}

function correctedPost(event: DispatchEvent): CorrectedPost | undefined {
  let kind: CorrectedPost["kind"];
  let mark: PostMark;
  switch (event.type) {
    case "comment.deleted":
    case "message.deleted": {
      const deletion = postDeletion(event.payload);
      if (deletion === null) {
        return undefined;
      }
      kind = event.type === "comment.deleted" ? "comment" : "message";
      const anchor = event.type === "comment.deleted" ? event.payload.anchor : undefined;
      mark = { deletion, kind: "deleted", quoteCleared: anchor?.quote === "" };
      break;
    }
    case "comment.edited":
    case "message.edited": {
      const at = event.payload.edited_at;
      if (at === undefined || at === null) {
        return undefined;
      }
      kind = event.type === "comment.edited" ? "comment" : "message";
      mark = { at, kind: "edited" };
      break;
    }
    default:
      return undefined;
  }
  const { id } = event.payload;
  const renamedVersion =
    event.type === "comment.deleted" ? event.payload.renamed_version : undefined;
  return {
    blockNodes: `${kind}/${id}#`,
    id,
    kind,
    mark,
    names: correctedPostAddresses(event),
    renamedVersion,
  };
}

function ofKind(kind: CorrectedPost["kind"], write: FamilyWrite): FamilyWrite {
  return (answer, post, queryKey) =>
    post.kind === kind ? write(answer, post, queryKey) : undefined;
}

function markEach<T>(
  items: readonly T[] | null | undefined,
  mark: (item: T) => T | undefined
): T[] | undefined {
  if (items === null || items === undefined) {
    return undefined;
  }
  const marked = items.map((item) => mark(item));
  return marked.some((item) => item !== undefined)
    ? items.map((item, at) => marked[at] ?? item)
    : undefined;
}

function withRenamedVersion<D extends Pick<Artifact, "id" | "versions">>(
  document: D,
  post: CorrectedPost
): D | undefined {
  const renamed = post.renamedVersion;
  if (renamed === undefined || document.id !== renamed.artifact_id) {
    return undefined;
  }
  const versions = markEach<Version>(document.versions, (version) =>
    version.number === renamed.number && version.summary !== renamed.summary
      ? { ...version, summary: renamed.summary }
      : undefined
  );
  return versions === undefined ? undefined : { ...document, versions };
}

function renamedVersionInIssue(issue: IssueDetails, post: CorrectedPost): IssueDetails | undefined {
  const artifacts = markEach(issue.artifacts, (artifact) => withRenamedVersion(artifact, post));
  return artifacts === undefined ? undefined : { ...issue, artifacts };
}

function renamedVersionRead(
  read: ArtifactVersionContent,
  post: CorrectedPost,
  queryKey: QueryKey
): ArtifactVersionContent | undefined {
  const renamed = post.renamedVersion;
  const number = queryKey[2] === "version" ? queryKey[3] : queryKey[2];
  if (renamed === undefined || queryKey[1] !== renamed.artifact_id || number !== renamed.number) {
    return undefined;
  }
  return "summary" in read && read.summary !== renamed.summary
    ? { ...read, summary: renamed.summary }
    : undefined;
}

export function isPages<P>(answer: unknown): answer is InfiniteData<P> {
  return (
    typeof answer === "object" &&
    answer !== null &&
    "pages" in answer &&
    Array.isArray(answer.pages)
  );
}

function markedPages<P>(
  answer: InfiniteData<P>,
  mark: (page: P) => P | undefined
): InfiniteData<P> | undefined {
  const pages = markEach(answer.pages, mark);
  return pages === undefined ? undefined : { ...answer, pages };
}

function deletionMarks(deletion: PostDeletion): { deleted_at: string; deleted_by?: Actor } {
  return deletion.by === null
    ? { deleted_at: deletion.at }
    : { deleted_at: deletion.at, deleted_by: deletion.by };
}

function editedAfter(current: string | null | undefined, at: string): string {
  return typeof current === "string" &&
    isTimestamp(current) &&
    isTimestamp(at) &&
    compareTimestamps(current, at) > 0
    ? current
    : at;
}

function deletedAnchor<A extends { readonly quote?: string }>(anchor: A, quoteCleared: boolean): A {
  return quoteCleared ? { ...anchor, quote: "" } : anchor;
}

function markedReplyBlock(
  block: ReplyBlockWithTrees | null,
  post: CorrectedPost
): ReplyBlockWithTrees | undefined {
  if (block === null || !block.node.startsWith(post.blockNodes)) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...block, edited_at: editedAfter(block.edited_at, post.mark.at) };
  }
  const { deleted_by: _by, text_tree: _tree, ...kept } = block;
  return { ...kept, ...deletionMarks(post.mark.deletion), removed: true, text: "" };
}

function markedComment(
  comment: CommentWithTrees,
  post: CorrectedPost
): CommentWithTrees | undefined {
  const block = markedReplyBlock(comment.reply_block, post);
  if (comment.id !== post.id) {
    return block === undefined ? undefined : { ...comment, reply_block: block };
  }
  if (post.mark.kind === "edited") {
    return { ...comment, edited_at: editedAfter(comment.edited_at, post.mark.at) };
  }
  const { deletion, quoteCleared } = post.mark;
  const { body_tree: _tree, ...kept } = comment;
  return {
    ...kept,
    anchor: kept.anchor === null ? null : deletedAnchor(kept.anchor, quoteCleared),
    body: "",
    deleted_at: deletion.at,
    deleted_by: deletion.by,
    suggestion: null,
  };
}

function markedComments(answer: unknown, post: CorrectedPost): CommentWithTrees[] | undefined {
  return markEach(rowsOf<CommentWithTrees>(answer), (comment) => markedComment(comment, post));
}

function markedCommentRead(read: CommentRead, post: CorrectedPost): CommentRead | undefined {
  const root = markedComment(read.comment, post);
  const replies = markEach(read.replies, (reply) => markedComment(reply, post));
  return root === undefined && replies === undefined
    ? undefined
    : { ...read, comment: root ?? read.comment, replies: replies ?? read.replies };
}

function markedCommentThreadPage(
  page: CommentThreadPage,
  post: CorrectedPost
): CommentThreadPage | undefined {
  const threads = markEach(page.threads, (thread) => {
    const read = markedCommentRead(thread, post);
    return read === undefined ? undefined : { ...thread, ...read };
  });
  return threads === undefined ? undefined : { ...page, threads };
}

function markedAskThread<T extends Pick<AskThread, "replies">>(
  thread: T,
  post: CorrectedPost
): T | undefined {
  const replies = markEach(thread.replies, (reply) => markedComment(reply, post));
  return replies === undefined ? undefined : { ...thread, replies };
}

function markedAskRows(answer: unknown, post: CorrectedPost): unknown[] | undefined {
  return markEach(rowsOf<{ readonly thread?: AskThread | null }>(answer), (row) => {
    const thread =
      row.thread === undefined || row.thread === null
        ? undefined
        : markedAskThread(row.thread, post);
    return thread === undefined ? undefined : { ...row, thread };
  });
}

function markedAskThreadPage(page: AskThreadPage, post: CorrectedPost): AskThreadPage | undefined {
  const threads = markedAskRows(page.threads, post) as AskThreadRow[] | undefined;
  return threads === undefined ? undefined : { ...page, threads };
}

function markedAnswerPage(
  page: MyAnswersResponse,
  post: CorrectedPost
): MyAnswersResponse | undefined {
  const rows = markEach(page.rows, (row) => markedAnswerRow(row, post));
  return rows === undefined ? undefined : { ...page, rows };
}

function markedAnswerRow(row: MyAnswerRow, post: CorrectedPost): MyAnswerRow | undefined {
  const { reply } = row;
  if (reply === undefined || reply.id !== post.id) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...row, reply: { ...reply, edited_at: editedAfter(reply.edited_at, post.mark.at) } };
  }
  const { body_tree: _tree, deleted_by: _by, ...kept } = reply;
  return { ...row, reply: { ...kept, ...deletionMarks(post.mark.deletion), body: "" } };
}

function markedMessage(
  message: MessageWithTrees,
  post: CorrectedPost
): MessageWithTrees | undefined {
  const block = markedReplyBlock(message.reply_block, post);
  if (message.id !== post.id) {
    return block === undefined ? undefined : { ...message, reply_block: block };
  }
  if (post.mark.kind === "edited") {
    return { ...message, edited_at: editedAfter(message.edited_at, post.mark.at) };
  }
  const { body_tree: _tree, ...kept } = message;
  return {
    ...kept,
    body: "",
    deleted_at: post.mark.deletion.at,
    deleted_by: post.mark.deletion.by,
  };
}

function markedMessageRead(read: MessageRead, post: CorrectedPost): MessageRead | undefined {
  const root = markedMessage(read.message, post);
  const replies = markEach(read.replies, (reply) => markedMessage(reply, post));
  return root === undefined && replies === undefined
    ? undefined
    : { ...read, message: root ?? read.message, replies: replies ?? read.replies };
}

function markedMessageReads(answer: unknown, post: CorrectedPost): MessageRead[] | undefined {
  return markEach(rowsOf<MessageRead>(answer), (read) => markedMessageRead(read, post));
}

function markedMessageThreadPage(
  page: MessageThreadPage,
  post: CorrectedPost
): MessageThreadPage | undefined {
  const threads = markEach(page.threads, (thread) => {
    const read = markedMessageRead(thread, post);
    return read === undefined ? undefined : { ...thread, ...read };
  });
  return threads === undefined ? undefined : { ...page, threads };
}

const POST_BODY_EVENTS: Record<
  CorrectedPost["kind"],
  Partial<Record<DispatchEvent["type"], true>>
> = {
  comment: {
    "comment.anchor_refreshed": true,
    "comment.answered": true,
    "comment.created": true,
    "comment.edited": true,
    "comment.reopened": true,
    "comment.resolved": true,
    "suggestion.accepted": true,
    "suggestion.rejected": true,
  },
  message: { "message.answered": true, "message.created": true, "message.edited": true },
};

type PostEvent = Extract<
  DispatchEvent,
  { readonly payload: CommentEventPayload | MessageEventPayload }
>;

function carriesPostBody(event: DispatchEvent, kind: CorrectedPost["kind"]): event is PostEvent {
  return POST_BODY_EVENTS[kind][event.type] === true;
}

const POST_WORD_TREES: readonly string[] = ["payload.body", "payload.suggestion.replace_with"];

function markedEvent(event: DispatchEvent, post: CorrectedPost): DispatchEvent | undefined {
  if (!carriesPostBody(event, post.kind) || event.payload.id !== post.id) {
    return undefined;
  }
  const { mark } = post;
  if (mark.kind === "edited") {
    const editedAt = editedAfter(event.payload.edited_at, mark.at);
    return { ...event, payload: { ...event.payload, edited_at: editedAt } } as DispatchEvent;
  }
  const deleted = { deleted_at: mark.deletion.at, deleted_by: mark.deletion.by };
  const trees = withoutPostTrees(event.trees);
  if ("suggestion" in event.payload) {
    const { body: _body, body_truncated: _cut, suggestion: _suggestion, ...kept } = event.payload;
    const anchor =
      kept.anchor === null || kept.anchor === undefined
        ? kept.anchor
        : deletedAnchor(kept.anchor, mark.quoteCleared);
    return { ...event, payload: { ...kept, anchor, ...deleted }, trees } as DispatchEvent;
  }
  const { body: _text, body_truncated: _truncated, ...kept } = event.payload;
  return { ...event, payload: { ...kept, ...deleted }, trees } as DispatchEvent;
}

function withoutPostTrees(
  trees: Readonly<Record<string, DisplayTree>> | undefined
): Readonly<Record<string, DisplayTree>> | undefined {
  if (trees === undefined) return undefined;
  return Object.fromEntries(
    Object.entries(trees).filter(([path]) => !POST_WORD_TREES.includes(path))
  );
}

function isThreadPage(answer: unknown): answer is MyRepliesResponse {
  return (
    typeof answer === "object" && answer !== null && "rows" in answer && Array.isArray(answer.rows)
  );
}

function markedThreadPage(
  page: MyRepliesResponse,
  post: CorrectedPost
): MyRepliesResponse | undefined {
  const rows = markEach(page.rows, (row) => markedThreadRow(row, post));
  return rows === undefined ? undefined : { ...page, rows };
}

function markedThreadRow(row: MyReplyRow, post: CorrectedPost): MyReplyRow | undefined {
  const replyKind = row.kind === "message" || row.kind === "agent" ? "message" : "comment";
  const root = row.kind === post.kind && row.thread_id === post.id;
  const reply = replyKind === post.kind && row.reply.id === post.id;
  if (post.mark.kind === "edited") {
    return root ? { ...row, edited_at: editedAfter(row.edited_at, post.mark.at) } : undefined;
  }
  if (!root && !reply) {
    return undefined;
  }
  const { deletion, quoteCleared } = post.mark;
  const marks = deletionMarks(deletion);
  let marked = row;
  if (root) {
    const { anchor, deleted_by: _by, ...rootKept } = row;
    marked = {
      ...rootKept,
      ...(anchor === undefined ? {} : { anchor: deletedAnchor(anchor, quoteCleared) }),
      ...marks,
      subject: "",
    };
  }
  if (reply) {
    const { deleted_by: _by, ...replyKept } = row.reply;
    marked = { ...marked, reply: { ...replyKept, ...marks, first_line: "" } };
  }
  return marked;
}

function markedPersonPage(
  page: PageOfPersonNode,
  post: CorrectedPost
): PageOfPersonNode | undefined {
  const items = markEach(page.items, (row) =>
    row.kind === post.kind && row.id === post.id ? markedPersonNode(row, post.mark) : undefined
  );
  return items === undefined ? undefined : { ...page, items };
}

function markedPersonNode(row: PersonNode, mark: PostMark): PersonNode {
  if (mark.kind === "edited") {
    return { ...row, edited_at: editedAfter(row.edited_at, mark.at) };
  }
  const { deleted_by: _by, title_piece: _piece, title_tree: _tree, ...kept } = row;
  return { ...kept, ...deletionMarks(mark.deletion), title: "" };
}

function markedSearch(answer: SearchResultsV2, post: CorrectedPost): SearchResultsV2 | undefined {
  const items = markEach(answer.items, (hit) =>
    hit.kind === post.kind && hit.id === post.id ? markedHit(hit, post.mark) : undefined
  );
  return items === undefined ? undefined : { ...answer, items };
}

function markedHit(hit: SearchResult, mark: PostMark): SearchResult {
  if (mark.kind === "edited") {
    return { ...hit, edited_at: editedAfter(hit.edited_at, mark.at) };
  }
  const { deleted_by: _by, snippet_tree: _tree, ...kept } = hit;
  return { ...kept, ...deletionMarks(mark.deletion), snippet: "" };
}

function markedRefusal(refusal: ApiError, post: CorrectedPost): ApiError | undefined {
  const candidates = markEach(ambiguousItems(refusal), (item) => {
    const marked = markedItem(item, post);
    return marked === undefined || replaceEqualDeep(item, marked) === item ? undefined : marked;
  });
  return candidates === undefined
    ? undefined
    : new ApiError(
        refusal.status,
        { candidates, code: refusal.code, error: refusal.message, state: refusal.state },
        refusal.retryAfterMs
      );
}

function markedItem(item: IDCandidate, post: CorrectedPost): IDCandidate | undefined {
  return item.kind === post.kind && item.id === post.id
    ? markedCandidate(item, post.mark)
    : undefined;
}

function markedCandidate(item: IDCandidate, mark: PostMark): IDCandidate {
  if (mark.kind === "edited") {
    return { ...item, edited_at: editedAfter(item.edited_at, mark.at) };
  }
  const { deleted_by: _by, first_line: _words, ...kept } = item;
  return { ...kept, ...deletionMarks(mark.deletion) };
}

function markedGraphRead(read: GraphReferences, post: CorrectedPost): GraphReferences | undefined {
  const node = markedGraphNode(read.node, post);
  const edges = markEach(read.edges, (edge) => markedEdge(edge, post));
  return node === undefined && edges === undefined
    ? undefined
    : { ...read, edges: edges ?? read.edges, node: node ?? read.node };
}

function markedReferencedByPage(
  page: ReferencedByRowsV2,
  post: CorrectedPost
): ReferencedByRowsV2 | undefined {
  const items = markEach(page.items, (edge) => markedEdge(edge, post));
  return items === undefined ? undefined : { ...page, items };
}

function markedEdge(edge: GraphEdge, post: CorrectedPost): GraphEdge | undefined {
  const node = markedGraphNode(edge.node as GraphReferences["node"], post);
  if (node === undefined) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...edge, node };
  }
  const { excerpt: _excerpt, ...kept } = edge;
  return { ...kept, node };
}

function markedReferenceSummary(
  summary: ReferenceSummaryV2,
  post: CorrectedPost
): ReferenceSummaryV2 | undefined {
  const links = markedReferenceDirection(summary.links, post);
  const linkedFrom = markedReferenceDirection(summary.linked_from, post);
  return links === undefined && linkedFrom === undefined
    ? undefined
    : { links: links ?? summary.links, linked_from: linkedFrom ?? summary.linked_from };
}

function markedReferenceDirection(
  direction: ReferenceDirectionV2,
  post: CorrectedPost
): ReferenceDirectionV2 | undefined {
  const deliberate = markEach(direction.deliberate, (row) => markedReferenceRow(row, post));
  const mentions = markedMentions(direction.mentions, post);
  return deliberate === undefined && mentions === undefined
    ? undefined
    : {
        deliberate: deliberate ?? direction.deliberate,
        mentions: mentions ?? direction.mentions,
      };
}

function markedMentions(page: MentionsPage, post: CorrectedPost): MentionsPage | undefined {
  const items = markEach(page.items, (row) => markedReferenceRow(row, post));
  return items === undefined ? undefined : { ...page, items };
}

function markedReferenceRow(
  row: ReferenceSummaryRowV2,
  post: CorrectedPost
): ReferenceSummaryRowV2 | undefined {
  const node = markedGraphNode(row.node as GraphReferences["node"], post);
  if (node === undefined) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...row, node };
  }
  const { name_tree: _tree, ...kept } = row;
  return { ...kept, name: "", node };
}

function markedGraphNode(
  node: GraphReferences["node"],
  post: CorrectedPost
): GraphReferences["node"] | undefined {
  const ofPost =
    node.kind === "block"
      ? node.id.startsWith(post.blockNodes)
      : node.kind === post.kind && node.id === post.id;
  if (!ofPost) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...node, edited_at: editedAfter(node.edited_at, post.mark.at) };
  }
  const { deleted_by: _by, pin, text, text_tree: _tree, ...kept } = node;
  const marked = {
    ...kept,
    ...deletionMarks(post.mark.deletion),
    ...(text === undefined ? {} : { text: "" }),
  };
  if (pin === undefined) {
    return marked;
  }
  const { text_tree: _pinTree, ...pinKept } = pin;
  return { ...marked, pin: { ...pinKept, text: "" } };
}

function markedNamesRead(
  answer: ReferenceTargetsAnswer | undefined,
  names: (address: string) => boolean,
  mark: PostMark
): ReferenceTargetsAnswer | undefined {
  const targets = markEach(answer?.targets, (target) =>
    target.ambiguous === true || target.gone || !names(target.ref)
      ? undefined
      : mark.kind === "edited"
        ? { ...target, edited_at: editedAfter(target.edited_at, mark.at) }
        : deletedTarget(target, mark.deletion)
  );
  return answer === undefined || targets === undefined ? undefined : { ...answer, targets };
}

function deletedTarget(target: ReferenceTarget, deleted: PostDeletion): ReferenceTarget {
  const { deleted_by: _by, name_tree: _name, text_tree: _tree, ...kept } = target;
  return {
    ...kept,
    ...deletionMarks(deleted),
    gone: target.kind === "block",
    name: "",
  };
}
