import type {
  Artifact,
  ArtifactVersionBlob,
  ArtifactVersionContent,
  AskThread,
  AskThreadPage,
  CommentRead,
  CommentThreadPage,
  DispatchEvent,
  GraphReferences,
  IssueDetails,
  IssueReferencesAnswer,
  MessageRead,
  MessageThreadPage,
  MyAnswersResponse,
  MyRepliesResponse,
} from "@legion/contracts";
import type {
  PageOfPersonNode,
  PageOfVersion,
  ReferencedByRowsV2,
  SearchResultsV2,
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

import { postDeletion } from "../features/refs/post-marks";

import { ApiError, ambiguousItems } from "./client";
import {
  type CorrectedPost,
  type FamilyWrite,
  isPages,
  isThreadPage,
  markEach,
  markedAnswerPage,
  markedAskRows,
  markedAskThread,
  markedAskThreadPage,
  markedCommentRead,
  markedComments,
  markedCommentThreadPage,
  markedEvent,
  markedGraphRead,
  markedIssueReferences,
  markedMessageRead,
  markedMessageReads,
  markedMessageThreadPage,
  markedNamesRead,
  markedPages,
  markedPersonPage,
  markedReferencedByPage,
  markedRefusal,
  markedSearch,
  markedThreadPage,
  ofKind,
  type PostMark,
  renamedVersionInIssue,
  renamedVersionInPages,
  renamedVersionRead,
  withRenamedVersion,
} from "./corrected-post-marks";
import { correctedPostAddresses, rowsOf } from "./event-refresh";
import type { ReferenceTargetsAnswer } from "./queries";
import { keepingUnanswered, replaceQueryData } from "./query-client";
import { byViewer } from "./write-events";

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
      case "versions":
        return renamedVersionInPages(answer as InfiniteData<PageOfVersion>, post, queryKey);
      default:
        return renamedVersionRead(
          answer as ArtifactVersionContent | ArtifactVersionBlob,
          post,
          queryKey
        );
    }
  }),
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
    return queryKey[2] === "references"
      ? markedIssueReferences(answer as IssueReferencesAnswer, post)
      : undefined;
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
  "artifact-ref":
    "a project's document by its address: its name, owner and approval, and of its versions only the newest one's number, time and size",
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
  const cancel = () =>
    keepingUnanswered(query, () => void queryClient.cancelQueries({ exact: true, queryKey }));
  if (emptied) {
    cancel();
  }
  const refusal = correctedRefusal(query.state.error, write, [post]);
  const askAgain = emptied || (answer !== undefined && fetchStatus !== "idle");
  if (askAgain && query.state.fetchStatus !== "idle") {
    cancel();
  }
  if (refusal !== undefined || answer !== undefined) {
    keepingUnanswered(query, () =>
      query.setState({
        ...(answer === undefined ? {} : { data: answer, dataUpdatedAt: Date.now() }),
        error: refusal ?? query.state.error,
      })
    );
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
