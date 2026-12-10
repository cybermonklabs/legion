import {
  type QueryClient,
  type QueryKey,
  queryOptions,
  type UnusedSkipTokenOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef } from "react";

import { api } from "../../api/client";
import { primarySpec } from "../../api/issue-cache";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueAsksWithoutWordsQuery,
  issueCheckResultsQuery,
  issueCoverageQuery,
  issueCoverageWithoutWordsQuery,
  issueHeadMarkQuery,
  issueResultsQuery,
  issueResultsViewQuery,
  myRepliesOwnerQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { MessageRead } from "../../api/types";
import { afterComponents } from "../../components/after-components";
import { isHuman } from "../../hooks/useIsHuman";
import { decisionChangesQuery } from "../dashboard/useWaitingItems";
import { issueDecisionsOutlineQuery } from "../doc/spec-marks";
import type { IssueRoute } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-target";
import { useActReads } from "./act-reads";
import { outlineItemRoute } from "./address-target";
import { changeDocumentIds } from "./decision-review";
import type { AddressTarget, IssueAddress } from "./issue-address";
import type { IssueTreeReads, ViewAsk } from "./issue-tree";
import { useFocusBranch, useOutlineRequest } from "./outline-request";
import { threadMarks } from "./outline-thread-read";
import type { Preset } from "./page-words";
import type { PageIssue } from "./slot-props";
import { ZOOMED_TREE_QUERY } from "./tree-fold";
import {
  drawnNodes,
  initialDrawing,
  issueCommentsQuery,
  issueMessagesOutlineQuery,
  NO_ADDRESSED_ANSWERS,
  readsWhole,
  sends,
  type TreeAnswers,
  treeDocumentIds,
  treeNamesQuery,
  unnamedTree,
} from "./useIssueTree";

/**
 * What each view of the new issue page reads on its first load: for each
 * view of `PRESET_ORDER`, the query options of each read the issue's tree is built from
 * (`VIEW_READS`), from which every observer of those reads takes its key, so the tree, the view
 * row's counts, the read mark and the box share one request for each and no observer sends a
 * read its view does not. A read takes the shape the view's first draw needs and no more: the
 * results whole for the drawn result alone (`results=drawn`, Verification), with their standing
 * fields alone (`results=standing`, Conversation), or without the checks' words too (the other
 * five); the asks and the coverage without their words (`words=none`) where the view draws no
 * ask's or statement's words; the whole comments and the messages an outline draws
 * (`messages?outline=true`) on Conversation alone, and on every other view the comments of each
 * document a decision's block stands in, which hold the Changes the view row's review flag
 * counts, under the key the header's list reads them by; and the names (`names`) only for the
 * addresses the view's drawn rows need, none on Dashboard and Threads.
 *
 * An address changes a view's reads where it asks for what a cut leaves out (`viewReads`): a
 * words filter (`?q=`) matches on each node's words, so it reads the results, the asks and the
 * coverage whole and names every node of the tree, as the page did before the cuts; an address
 * that names an ask the view reads without its words reads that ask whole (`GET /api/v1/asks/{id}`),
 * one that names a comment the view does not read reads that comment's thread
 * (`GET /api/v1/comments/{id}`), and one that names a message reads its thread whole
 * (`GET /api/v1/messages/{id}`), which the outline's messages leave out where the history holds
 * it. The tree takes each of those into its reads (`useIssueTree`).
 */

/** What of an address decides the reads of its view (`viewReads`): the view, its words filter
 *  (`IssueAddress.filter`), the node it names (`IssueAddress.target`), which the view draws
 *  whatever its filter, and the ask, comment or message it names as a node of the outline
 *  (`outlineItemRoute`). */
export interface ReadsAddress {
  readonly filter: string;
  readonly item: { readonly id: string; readonly kind: "ask" | "comment" | "message" } | undefined;
  readonly preset: Preset;
  readonly target: AddressTarget | undefined;
}

/** What `address`, the address `route` and `search` open, says of its view's reads. */
export function readsAddress(
  address: IssueAddress,
  route: IssueRoute,
  search: string
): ReadsAddress {
  const item = outlineItemRoute(route, search, address);
  return {
    filter: address.filter,
    item: item === undefined ? undefined : { id: item.id, kind: item.kind },
    preset: address.preset,
    target: address.target,
  };
}

/** The tree's results read, whole or narrowed (`IssueTreeReads.results`). */
type ViewResults = NonNullable<IssueTreeReads["results"]>;

/** The tree's coverage read, whole or without the statements' words. */
type ViewCoverage = NonNullable<IssueTreeReads["coverage"]>;

/** The tree's comments read: the issue's whole list, or one document's comments. */
type ViewComments = NonNullable<IssueTreeReads["comments"]>;

/** One read of a view as an answer of `T`, the union of the shapes the read comes in, so one
 *  observer reads it in whichever shape its view takes, and which the observer spreads into its
 *  query. */
export type ViewRead<T> = UnusedSkipTokenOptions<T>;

/** `read`'s key, sent by `send`, as one read of a view (`ViewRead`): the key is the one that
 *  shape's own definition gives it, so no read has a second key, and `send` is that
 *  definition's request. */
function readAs<T>(read: { readonly queryKey: QueryKey }, send: () => Promise<T>): ViewRead<T> {
  return queryOptions<T>({ queryFn: send, queryKey: read.queryKey });
}

/** `read` observed and never sent: a read the view does not make, so the observer that every
 *  render makes holds no request, and nothing that waits on the view's reads waits on it
 *  (`sends`). */
function notSent<T>(read: ViewRead<T>): ViewRead<T> {
  return { ...read, enabled: false };
}

const wholeAsks = (key: string) =>
  readAs<readonly ViewAsk[]>(issueAsksQuery(key), () => api.listIssueAsks(key, "all"));

const wholeCoverage = (key: string) =>
  readAs<ViewCoverage>(issueCoverageQuery(key), () => api.getIssueCoverage(key));

/** The results as a view's first draw reads them. */
const narrowedResults = (
  key: string,
  view: { readonly checkWords?: "none"; readonly results: "drawn" | "standing" }
) =>
  readAs<ViewResults>(issueResultsViewQuery(key, view), () =>
    api.getNarrowedIssueResults(key, { check_words: view.checkWords, results: view.results })
  );

const wholeComments = (key: string) =>
  readAs<ViewComments>(issueCommentsQuery(key), () => api.listComments(key));

/** The comments of each document a Change of one of the issue's decisions can be anchored in
 *  (`changeDocumentIds`), which hold the Changes a person asked of a decision
 *  (`decision-review.ts`): each document's own comments, never the issue's whole list, under the
 *  key the header's list reads that document's by (`decisionChangesQuery`), so the two share one
 *  request; none where the decisions read names no such document, and none until it answers, as
 *  the header's list reads them (`useWaitingItems`), since the decisions read is what names those
 *  documents. Where the decisions stand in more than one document, the view's one read holds the
 *  comments of each, each read through the client under that document's own key, so the view
 *  and the header's list read no document's comments twice. That one read follows the documents'
 *  own (`followDocumentReads`), and a refresh of it reads each document again, joining a read of
 *  it that is out: a refresh reaches the documents' reads too, but the cache orders the reads it
 *  refreshes by when each was made, so this one can start while theirs still hold the answers
 *  from before. */
function changesComments({ changeDocuments, key }: ViewIssue): ViewRead<ViewComments> {
  const [only, ...more] = changeDocuments;
  if (only === undefined) return notSent(wholeComments(key));
  if (more.length === 0) {
    return readAs<ViewComments>(decisionChangesQuery(key, only), () => api.listComments(key, only));
  }
  return queryOptions<ViewComments>({
    queryFn: async ({ client, queryKey }) => {
      followDocumentReads(client);
      const refreshed = client.getQueryState(queryKey)?.isInvalidated === true;
      return (
        await Promise.all(
          changeDocuments.map((artifact) =>
            client.fetchQuery({
              ...decisionChangesQuery(key, artifact),
              staleTime: refreshed ? 0 : EVENT_FRESH.staleTime,
            })
          )
        )
      ).flat();
    },
    queryKey: ["comments", key, { artifacts: changeDocuments }],
  });
}

/** The documents a read of `changesComments` over several documents holds, by its key, or none
 *  for any other key. */
function combinedDocuments(queryKey: QueryKey): readonly string[] | undefined {
  const [, , scope] = queryKey;
  if (typeof scope !== "object" || scope === null || !("artifacts" in scope)) return undefined;
  const { artifacts } = scope;
  return Array.isArray(artifacts) && artifacts.every((one) => typeof one === "string")
    ? artifacts
    : undefined;
}

/** The clients whose cache `followDocumentReads` already listens to. */
const followingClients = new WeakSet<QueryClient>();

/**
 * Keeps each read of `changesComments` over several documents in step with those documents' own
 * reads, which the header's list observes and a write invalidates alone (`DecisionActions.tsx`
 * invalidates the issue's comments and the document's, exactly): a document's read that answers
 * or is set writes the documents' answers into the combined read, which then sends no request of
 * its own, and one marked stale marks it stale too, so it reads that document again when it is
 * next read. One listener per client, never removed, as `recordFailures` installs its own
 * (`refs/agent-registry.ts`).
 */
function followDocumentReads(client: QueryClient): void {
  if (followingClients.has(client)) return;
  followingClients.add(client);
  const cache = client.getQueryCache();
  cache.subscribe((event) => {
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type !== "success" && action.type !== "invalidate") return;
    const [list, key, scope] = query.queryKey;
    if (list !== "comments" || typeof key !== "string") return;
    if (typeof scope !== "object" || scope === null || !("artifact" in scope)) return;
    const { artifact } = scope;
    if (typeof artifact !== "string") return;
    for (const combined of cache.findAll({ queryKey: ["comments", key] })) {
      const documents = combinedDocuments(combined.queryKey);
      if (documents === undefined || !documents.includes(artifact)) continue;
      if (action.type === "invalidate") {
        combined.invalidate();
        continue;
      }
      if (combined.state.data === undefined) continue;
      const answers = documents.map((document) =>
        client.getQueryData<ViewComments>(decisionChangesQuery(key, document).queryKey)
      );
      if (answers.every((answer) => answer !== undefined)) {
        client.setQueryData(combined.queryKey, answers.flat());
      }
    }
  });
}

const outlineMessages = (key: string) =>
  readAs<readonly MessageRead[]>(issueMessagesOutlineQuery(key), () =>
    api.listIssueMessages(key, undefined, { outline: "true" })
  );

/** Which of the tree's nodes the names read is asked for: the ones the
 *  view draws on its first draw (`drawn`), every node, as under a words filter (`every`), or
 *  none, as on a view that draws no row of the tree (`none`). */
export type NamesRead = "drawn" | "every" | "none";

/** The reads of one view's tree, each as the view reads it, a read it does not send standing in
 *  observed and unsent (`sends`). */
export interface ViewQueries {
  readonly asks: ViewRead<readonly ViewAsk[]>;
  readonly comments: ViewRead<ViewComments>;
  readonly coverage: ViewRead<ViewCoverage>;
  readonly messages: ViewRead<readonly MessageRead[]>;
  readonly names: NamesRead;
  readonly results: ViewRead<ViewResults>;
}

/** What of the issue a view's reads are read by: its key, and the documents a Change of one of
 *  its decisions can be anchored in as the decisions read names them (`changeDocumentIds`), whose
 *  comments hold the Changes. */
export interface ViewIssue {
  readonly changeDocuments: readonly string[];
  readonly key: string;
}

/** The reads of every view but Conversation that draws none of an ask's or a statement's words,
 *  and no check's: the counts alone, and the comments of the documents the decisions stand in. */
function countsReads(issue: ViewIssue): Omit<ViewQueries, "names"> {
  const key = issue.key;
  return {
    asks: readAs<readonly ViewAsk[]>(issueAsksWithoutWordsQuery(key), () =>
      api.listIssueAsksWithoutWords(key, "all")
    ),
    comments: changesComments(issue),
    coverage: readAs<ViewCoverage>(issueCoverageWithoutWordsQuery(key), () =>
      api.getIssueCoverageWithoutWords(key)
    ),
    messages: notSent(outlineMessages(key)),
    results: narrowedResults(key, { checkWords: "none", results: "standing" }),
  };
}

/**
 * Each view's reads on its first load, which keep its first draw exactly what it was before the cuts:
 *
 * - **Dashboard** and **Threads** read the counts alone, for the view row, and no names.
 * - **Conversation** reads the results with their standing fields alone and each check's words,
 *   which its rows draw; the asks, the coverage and the comments whole; the messages its outline
 *   draws; and the names of its drawn rows.
 * - **Spec** reads the asks whole (a statement's decided-by cell draws a person's answer) and the
 *   coverage without words; its statements' words come from the names read.
 * - **Verification** reads each check's drawn result whole (`results=drawn`) and the coverage
 *   without words; the requirements it draws as context take their words from the names read.
 * - **Plan** reads the counts alone and the names of its tasks and of what they serve.
 * - **Decisions** reads the asks whole (each answer word for word).
 */
export const VIEW_READS: Readonly<Record<Preset, (issue: ViewIssue) => ViewQueries>> = {
  conversation: (issue) => ({
    asks: wholeAsks(issue.key),
    comments: wholeComments(issue.key),
    coverage: wholeCoverage(issue.key),
    messages: outlineMessages(issue.key),
    names: "drawn",
    results: narrowedResults(issue.key, { results: "standing" }),
  }),
  dashboard: (issue) => ({ ...countsReads(issue), names: "none" }),
  decisions: (issue) => ({ ...countsReads(issue), asks: wholeAsks(issue.key), names: "drawn" }),
  plan: (issue) => ({ ...countsReads(issue), names: "drawn" }),
  spec: (issue) => ({
    ...countsReads(issue),
    asks: wholeAsks(issue.key),
    names: "drawn",
  }),
  threads: (issue) => ({ ...countsReads(issue), names: "none" }),
  verification: (issue) => ({
    ...countsReads(issue),
    names: "drawn",
    results: narrowedResults(issue.key, { results: "drawn" }),
  }),
};

/** The items an address names that its view's own reads may not hold whole, each by its id:
 *  an ask the view reads without its words, a comment of a view that reads no whole comments,
 *  and a message, whose thread the outline's messages leave out where the history holds it. */
export interface AddressedItems {
  readonly ask: string | undefined;
  readonly comment: string | undefined;
  readonly message: string | undefined;
}

/** The reads the tree of `address`'s view is built from (`useIssueTree`): the view's own
 *  (`VIEW_READS`), each read whose words a words filter matches whole under one, and what the
 *  address names beside them (`AddressedItems`), with the view and the node the address names,
 *  which the names read follows (`NamesRead`). */
export interface ViewReads extends ViewQueries {
  readonly items: AddressedItems;
  readonly preset: Preset;
  readonly target: AddressTarget | undefined;
}

/** The reads of `address`'s view of `issue` (`ViewReads`). */
export function viewReads(issue: ViewIssue, address: ReadsAddress): ViewReads {
  const key = issue.key;
  const own = VIEW_READS[address.preset](issue);
  // A words filter matches on each node's words (`presets.ts`), so none of the reads whose words
  // a match reads is narrowed under one, and every node is named.
  const reads: ViewQueries =
    address.filter.trim() === ""
      ? own
      : {
          ...own,
          asks: wholeAsks(key),
          coverage: wholeCoverage(key),
          names: "every",
          results: readAs<ViewResults>(issueResultsQuery(key), () => api.getIssueResults(key)),
        };
  const item = address.item;
  return {
    ...reads,
    items: {
      ask:
        item?.kind === "ask" && !readsWhole(reads.asks, issueAsksQuery(key)) ? item.id : undefined,
      comment:
        item?.kind === "comment" && !readsWhole(reads.comments, issueCommentsQuery(key))
          ? item.id
          : undefined,
      message: item?.kind === "message" ? item.id : undefined,
    },
    preset: address.preset,
    target: address.target,
  };
}

/** The documents a Change of one of the issue's decisions can be anchored in
 *  (`changeDocumentIds`), as the decisions read names them, read under the key and with the
 *  freshness the tree reads it by, so it costs no request of its own; none until that read
 *  answers, as the header's list reads none. One value for as long as the decisions read names
 *  the same documents (an artifact id holds no space), so the reads built from it keep their
 *  options from one render to the next. */
function useChangeDocuments(
  issue: Pick<PageIssue, "artifacts" | "key" | "primary_artifact_id">
): readonly string[] {
  const decisions = useQuery({
    ...issueDecisionsOutlineQuery(issue.key, true),
    ...EVENT_FRESH,
  }).data;
  const named = [...changeDocumentIds(issue, decisions)].join(" ");
  return useMemo(() => (named === "" ? [] : named.split(" ")), [named]);
}

/** `address` as one value for as long as it says the same: its words filter, its view, the item
 *  it names by kind and id, and the node it names by kind, id and document. So the reads built
 *  from it keep their options from one render to the next, and a part that draws the tree of the
 *  address it drew before until the new one's is built can defer it (`useDeferredValue`, in
 *  `slots/view-row.tsx`, `slots/foot.tsx` and `slots/contents.tsx`): an address made anew on
 *  every render would be a new value to defer on every render. */
export function useStableReadsAddress(address: ReadsAddress): ReadsAddress {
  const { filter, preset } = address;
  const itemKind = address.item?.kind;
  const itemId = address.item?.id;
  const targetKind = address.target?.kind;
  const targetId = address.target?.id;
  const targetDocument = address.target?.kind === "block" ? address.target.document : undefined;
  return useMemo(() => {
    const target: AddressTarget | undefined =
      targetId === undefined
        ? undefined
        : targetKind === "block"
          ? { document: targetDocument, id: targetId, kind: "block" }
          : targetKind === "children"
            ? { id: targetId, kind: "children" }
            : { id: targetId, kind: "item" };
    return {
      filter,
      item:
        itemKind === undefined || itemId === undefined ? undefined : { id: itemId, kind: itemKind },
      preset,
      target,
    };
  }, [filter, itemId, itemKind, preset, targetDocument, targetId, targetKind]);
}

/** The reads of `address`'s view of `issue` (`viewReads`), one value for as long as the address
 *  (`useStableReadsAddress`) and the decisions read say the same of them, so the tree's reads keep
 *  their options from one render to the next. The documents whose comments the view reads are
 *  the ones the decisions read names (`useChangeDocuments`); until that read answers the view
 *  sends no comments read, as the header's list sends none. */
export function useViewReads(
  issue: Pick<PageIssue, "artifacts" | "key" | "primary_artifact_id">,
  address: ReadsAddress
): ViewReads {
  const key = issue.key;
  const changeDocuments = useChangeDocuments(issue);
  const kept = useStableReadsAddress(address);
  return useMemo(() => viewReads({ changeDocuments, key }, kept), [changeDocuments, key, kept]);
}

/**
 * The press that turns a view on, as it sends that view's reads: each read the view's first load sends
 * (`VIEW_READS`, at the view's own address, which a press goes to: no words filter and no item),
 * sent from the press handler itself, before the view is drawn, under the key and with the
 * freshness the view's tree reads it by (`EVENT_FRESH`), so a read the cache holds is sent no
 * second time and the tree that mounts finds each read out or answered, never sends it again. A
 * read the view does not send is not sent here either. The documents whose comments the view
 * reads are the ones the decisions read names, as `useViewReads` reads them.
 *
 * The reads that need those answers go out from the press too, chained on the answers and not
 * on a render of them: once the cache holds an answer or a failure of every read the view's tree
 * waits on before it asks for its names (`answeredView`), the press builds that tree from the
 * cache by the function the tree builds it by (`unnamedTree`) and asks its names read under the
 * key the tree then asks it under, so the tree that mounts sends none. A press that finds every
 * one of those reads answered already builds no tree in its own task, which would hold back the
 * paint of its acknowledgment: it builds once the components have had their turn with the press
 * (`afterComponents`), registered in the handler before the press moves the address, so ahead of
 * the wait the destination's mount registers in that commit's effects. A press a newer one
 * replaced, or one made before the issue changed, sends nothing more. On Conversation and
 * Decisions the same tree says whether a thread mark is drawn, which reads the owner's replies.
 */
export function useViewPress(issue: PageIssue): (to: Preset) => void {
  const queryClient = useQueryClient();
  const key = issue.key;
  const changeDocuments = useChangeDocuments(issue);
  const actChecks = useActReads().checks;
  const [focusBranch] = useFocusBranch();
  const request = useOutlineRequest();
  const branch = focusBranch ? request?.id : undefined;
  const press = useRef(0);
  // What cancels the wait of a press that found its reads answered (`afterComponents`).
  const later = useRef<(() => void) | undefined>(undefined);
  useEffect(
    () => () => {
      press.current += 1;
      later.current?.();
    },
    [key]
  );
  return useCallback(
    (to: Preset) => {
      const pressed = ++press.current;
      const current = () => pressed === press.current;
      later.current?.();
      later.current = undefined;
      const address: ReadsAddress = { filter: "", item: undefined, preset: to, target: undefined };
      const reads = viewReads({ changeDocuments, key }, address);
      void sendRead(queryClient, reads.results);
      void sendRead(queryClient, reads.coverage);
      void sendRead(queryClient, reads.asks);
      void sendRead(queryClient, reads.comments);
      void sendRead(queryClient, reads.messages);
      if (to === "conversation") {
        void queryClient.prefetchQuery({ ...issueHeadMarkQuery(key), ...EVENT_FRESH });
      }
      // A view that draws no row of the tree asks for no name and draws no thread mark.
      if (reads.names === "none") return;
      const build = (view: ViewReads | undefined): void => {
        if (view === undefined || !current()) return;
        const { refs, root } = unnamedTree(
          issue,
          view,
          cachedAnswers(queryClient, issue, view, actChecks)
        );
        // The tree's own names read, cited=include and all (`treeNamesQuery`), under its key.
        if (refs.length > 0) {
          void queryClient.prefetchQuery({ ...treeNamesQuery(refs), ...EVENT_FRESH });
        }
        if (to !== "conversation" && to !== "decisions") return;
        // Only a drawn thread mark reads the owner's replies, with the same initial fold that
        // mounts those marks.
        if (!isHuman(queryClient.getQueryData(whoAmIQuery().queryKey))) return;
        const marks = threadMarks(root);
        const specSlug = primarySpec(issue)?.slug ?? "";
        const drawing =
          to === "conversation"
            ? initialDrawing(root, to, undefined, specSlug, {
                branch,
                narrow: window.matchMedia(ZOOMED_TREE_QUERY).matches,
              })
            : undefined;
        const mountsMark =
          drawing === undefined
            ? drawnNodes(root, to, undefined, specSlug).some((node) => marks.has(node.id))
            : drawing.rows.some(
                (row) =>
                  row.kind === "node" &&
                  marks.has(row.node.id) &&
                  (row.expanded !== false || row.node.id === drawing.opening)
              );
        if (mountsMark) {
          void queryClient.prefetchQuery({
            ...myRepliesOwnerQuery({ issue: key }),
            ...EVENT_FRESH,
          });
        }
      };
      const answered = () => answeredView(queryClient, issue, address, current).then(build);
      const { out } = pressWaits(queryClient, issue, address);
      if (out.length === 0) {
        // Every read the tree waits on is answered: the build waits for the acknowledgment's
        // paint rather than run in the press's own task.
        later.current = afterComponents(() => void answered());
      } else {
        // The build follows the last answer as it lands, before React draws it.
        void Promise.race(out).then(answered);
      }
    },
    [actChecks, branch, changeDocuments, issue, key, queryClient]
  );
}

/** Sends `read` into `client` where its view sends it (`sends`) and the cache holds no answer
 *  for it, with the freshness its tree reads it by (`EVENT_FRESH`). */
function sendRead<T>(client: QueryClient, read: ViewRead<T>): Promise<void> | undefined {
  if (sends(read)) return client.prefetchQuery({ ...read, ...EVENT_FRESH });
  return undefined;
}

/** Whether `client` holds neither an answer nor a failure under `queryKey`: a read the tree's
 *  gate waits on while it is so (`useIssueTree`'s `treeRead`, which waits while a read is
 *  pending). */
function unanswered(client: QueryClient, queryKey: QueryKey): boolean {
  const status = client.getQueryState(queryKey)?.status;
  return status === undefined || status === "pending";
}

/** What a press waits on of `read`, where its view sends it and `client` holds neither its
 *  answer nor its failure: its request out, joined, or sent now where none is, with the
 *  freshness its tree reads it by (`EVENT_FRESH`). Nothing where the cache holds either. */
function awaitedRead<T>(client: QueryClient, read: ViewRead<T>): Promise<void> | undefined {
  if (!sends(read) || !unanswered(client, read.queryKey)) return undefined;
  return client.prefetchQuery({ ...read, ...EVENT_FRESH });
}

/**
 * What a press of the view at `address` waits on before its tree may be built from `client`, as
 * that tree waits before it asks for its names (`useIssueTree`'s `treeRead`): each of the view's
 * own reads that it sends, the decisions, the reader and each document's blocks that the cache
 * holds neither an answer nor a failure of. A read that is out is joined, and one the cache holds
 * nothing of is sent, as the tree's own observer would send it. A press's address names no item,
 * so no item's read is among them. The view's reads are made from the cache's decisions
 * (`changeDocumentIds`), as the tree makes them (`useViewReads`), so once the decisions answer,
 * the comments of a document they name are among them. `out` is empty where nothing is waited on.
 */
function pressWaits(
  client: QueryClient,
  issue: PageIssue,
  address: ReadsAddress
): { readonly out: readonly Promise<void>[]; readonly view: ViewReads } {
  const key = issue.key;
  const decisions = issueDecisionsOutlineQuery(key, true);
  const reader = whoAmIQuery();
  const decided = client.getQueryData<IssueTreeReads["decisions"]>(decisions.queryKey);
  const changeDocuments = [...changeDocumentIds(issue, decided)];
  const view = viewReads({ changeDocuments, key }, address);
  const out = [
    awaitedRead(client, view.asks),
    awaitedRead(client, view.comments),
    awaitedRead(client, view.coverage),
    awaitedRead(client, view.messages),
    awaitedRead(client, view.results),
    unanswered(client, decisions.queryKey)
      ? client.prefetchQuery({ ...decisions, ...EVENT_FRESH })
      : undefined,
    unanswered(client, reader.queryKey)
      ? client.prefetchQuery({ ...reader, ...EVENT_FRESH })
      : undefined,
    ...treeDocumentIds(issue).map((id) => {
      const blocks = artifactBlocksQuery(id);
      return unanswered(client, blocks.queryKey)
        ? client.prefetchQuery({ ...blocks, ...EVENT_FRESH })
        : undefined;
    }),
  ].filter((answer) => answer !== undefined);
  return { out, view };
}

/** The reads of the view at `address` once `client` holds an answer or a failure of every read
 *  its press waits on (`pressWaits`), the view's reads made again after each answer. Undefined
 *  where `current` turns false meanwhile: a newer press replaced this one. */
function answeredView(
  client: QueryClient,
  issue: PageIssue,
  address: ReadsAddress,
  current: () => boolean
): Promise<ViewReads | undefined> {
  if (!current()) return Promise.resolve(undefined);
  const { out, view } = pressWaits(client, issue, address);
  if (out.length === 0) return Promise.resolve(view);
  return Promise.race(out).then(() => answeredView(client, issue, address, current));
}

/** Each answer the tree of `view` of `issue` is built from, as `client` holds it now
 *  (`TreeAnswers`), the whole results of each check of `checks` an act drew among them: what a
 *  press builds that tree from (`unnamedTree`). A press's address names no item. */
function cachedAnswers(
  client: QueryClient,
  issue: PageIssue,
  view: ViewReads,
  checks: readonly string[]
): TreeAnswers {
  const key = issue.key;
  return {
    asks: client.getQueryData<IssueTreeReads["asks"]>(view.asks.queryKey),
    checks: checks.map((check) =>
      client.getQueryData(issueCheckResultsQuery(key, { check }).queryKey)
    ),
    comments: client.getQueryData<IssueTreeReads["comments"]>(view.comments.queryKey),
    coverage: client.getQueryData<IssueTreeReads["coverage"]>(view.coverage.queryKey),
    decisions: client.getQueryData<IssueTreeReads["decisions"]>(
      issueDecisionsOutlineQuery(key, true).queryKey
    ),
    documents: treeDocumentIds(issue).map((artifactId) => ({
      artifactId,
      blocks: client.getQueryData(artifactBlocksQuery(artifactId).queryKey) ?? [],
    })),
    items: NO_ADDRESSED_ANSWERS,
    messages: client.getQueryData<IssueTreeReads["messages"]>(view.messages.queryKey),
    results: client.getQueryData<IssueTreeReads["results"]>(view.results.queryKey),
    viewer: client.getQueryData(whoAmIQuery().queryKey)?.login,
  };
}
