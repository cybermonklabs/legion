import {
  hashKey,
  type QueryClient,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { createContext, useContext, useMemo, useRef } from "react";

import { roleDocument } from "../../api/issue-cache";
import {
  artifactBlocksQuery,
  issueCoverageQuery,
  issueDecisionsQuery,
  issueMessagesQuery,
  issueResultsQuery,
  ownerAsksQuery,
  ownerCommentsQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import type { StoredReader } from "../decision-card/stored-reading";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH, standsFailed } from "../refs/reference-target";
import type { DocumentBlocks, IssueTreeReads } from "./issue-tree";
import {
  buildOutlineTree,
  extraTreeReferences,
  mergeTreeTargets,
  treeDocumentIds,
  treeReferences,
} from "./outline-core";
import { NO_TARGET_NAMING, targetNaming } from "./target-naming";
import {
  blocksKey,
  blocksUnreadable,
  type FailedRead,
  failedLines,
  NO_FAILED_READS,
  SOURCE_LINES,
} from "./tree-read-state";
import type { IssueTreeView, NamesFailure } from "./useIssueTree";
import { useLineRefusals } from "./useLineRefusals";

/**
 * The shared query boundary: it owns freshness, landing seeds, retained names and refusal state.
 * Its root is the canonical selection, not the mounted model. The mounted hook and outline
 * callers enrich `treeReads` separately, without putting their facts or rendering code in early
 * registration. The optional stored reader comes from the one lazy provider below.
 */
export interface IssueTreeReadView extends IssueTreeView {
  /** The named reads the selection is built from, which a mounted model builds its tree from. */
  readonly treeReads: IssueTreeReads;
}

/**
 * The reader of a stored text the tree reads an ask's question and a decision's stored words by
 * (`IssueTreeReads.read`), which the issue page provides from its own chunk
 * (`slots/providers.tsx`): the parse it reads by is GFM's and front matter's, which the app's
 * entry must not carry. The reads the shell starts before that chunk arrives
 * (`OutlineFrontierReads`) build the tree under no provider, so with no reader.
 */
export const StoredReaderContext = createContext<StoredReader | undefined>(undefined);

/** The set of addresses the batched names read is given until the gate first opens: none, and
 *  the same empty set on every render, so the read's options are made once meanwhile. */
const NO_REFS: readonly string[] = [];

/** The early and mounted outline's names read: block citations included, with every held landing
 *  seed available to the first selection rather than a later cache-only fetch. */
export function issueTreeNamesQuery(client: QueryClient, refs: readonly string[]) {
  return referenceTargetsQuery(refs, { cites: true, initialFrom: client });
}

/**
 * The last value given other than undefined: the one given while there is one, and the last one
 * given before while undefined is. The batched names read keeps by it the set of addresses it
 * was last given while the gate that holds it back is shut (`useIssueTreeReads`'s `askedFor`). It
 * keeps a set of addresses and never a names answer: a correction's marks are written into the
 * answer the cache holds (`markCorrectedPost`), and a ref holding the answer itself would go on
 * drawing it as it was kept, a deleted post's words among them, so the answer is read from the
 * cache under the set it was last answered for (`useLastAnswered`). The ref is written during
 * render only with the value given in that render, so it never stands over a newer one.
 */
function useLastAnswer<T>(value: T | undefined): T | undefined {
  const last = useRef(value);
  if (value !== undefined) last.current = value;
  return last.current;
}

/**
 * The set of addresses a names read answered last: `refs` while its read under them holds an
 * answer (`answered`), and the set it last held one for while its read under a new set is out or
 * has failed. The page draws that set's answer as the cache holds it now, through an observer
 * that never fetches (`enabled: false`): a write into the cached answer, as a correction's marks
 * are (`markCorrectedPost`), draws again, and the observer keeps the query from garbage
 * collection, where a ref holding the answer itself would go on drawing it as it was kept.
 * TanStack's `placeholderData` would hold the last answer only while the read is out: a read
 * under a new key that fails holds no data, where a refetch that fails under the same key keeps
 * its own. The ref is written during render only with the set the read answers in that render,
 * so it never stands over a newer one.
 */
function useLastAnswered(refs: readonly string[], answered: boolean): readonly string[] {
  const last = useRef<readonly string[]>([]);
  if (answered) last.current = refs;
  return last.current;
}

/**
 * The canonical selection and its retained, named inputs. Query state stays here; placement
 * and citation selection come from `outline-core.ts`. Mounted consumers enrich the returned
 * inputs without changing the query recipes or the first selection.
 *
 * The reads are the issue's own (handed in, because the page already has it), the coverage, the
 * decisions, the results, the issue's asks, and the blocks of the spec and of the plan and
 * Verification documents (`treeDocumentIds`) - ids, types and
 * attributes, never text, which is how a `serves` edge is held without reading a document the
 * reader has not opened (R20). Every one of them is a key another surface of this issue already
 * reads, so opening the Conversation or the Decisions panel after the tree finds them answered
 * rather than fetching again. The conversation's comments and messages are nodes of this tree
 * too, its turns, and the comments also say which decisions a person asked to change
 * (`tree-drafts.ts`'s `treeDrafts`, `outline-core.ts`). No document is a node of the tree
 * (R3), so nothing here reads a document's own text. The reader's login says which open
 * questions wait on the reader (`IssueTreeReads.viewer`).
 *
 * The names come last and all at once: the tree is built, every address it holds is read in one
 * batched request (`referenceTargetsQuery`; a tree holding more addresses than the server reads
 * at once costs one request per batch of them, which no ordinary issue reaches), and the tree is
 * built again with the names in it. A typed block that is no statement, check, ask or decision -
 * a plan task, a callout - has no words until that read answers, so what its words cite is in
 * no address the read was given: the read asks with `cites`, and the server answers what those
 * words cite in that same answer, read from each block's whole stored text. One more read names
 * an address those words cite only where that answer holds no member for it: every such
 * address, where the server ignores `cites` and answers one member per address; one past the
 * most cited addresses the server adds to an answer; and one cited past a block's stored
 * excerpt, where the server's block index holds no whole text of that block. The tree is built
 * with both answers. That is the last read of a round: a node's words come from the names of
 * node addresses, every one of which the first read holds, so the second's answer changes no
 * node's words. Until the names answer the tree draws, with a chip naming its target's address
 * and a block of a document carrying no words yet; on every read after the first the names
 * already in hand stand while the new set loads, and after its read fails
 * (`IssueTreeView.namesFailure`).
 */
export function useIssueTreeReads(issue: IssueDetails): IssueTreeReadView {
  const client = useQueryClient();
  const key = issue.key;
  // Every read here takes `EVENT_FRESH`: events refresh it, and a slot mounted again reads
  // nothing.
  // The page's stage mounts the tree's slot again on every press of a view, so under the app's
  // 30 s `staleTime` (`main.tsx`) a press more than 30 s after the load would read each one
  // again, though nothing it holds had changed.
  //
  // Of the feed's rules (`api/event-refresh.ts`), these refresh the reads the tree is built from:
  // `["comments", key]` on a comment event and on a document's upload or new version;
  // `["asks", key]` on an ask event, a reply on an ask, a review of a document and a block
  // repaired or found invalid; `["decisions", key]` on an ask event, a Keep and a document's new
  // version; `["issue-messages", key]` on a message event; `["issue", key, "coverage"]` on a
  // document's upload or new version; `["issue", key, "results"]` on those too, on a result
  // recorded or retracted and on a pull request moved to another issue; `["artifact", id]`, a
  // prefix of the document's blocks read (`["artifact", id, "blocks"]`), on its new version, its
  // rename, removal or review, and an ask or comment in it; and a names read
  // (`["reference-targets", …]`) on an event that changes the words or the name under an address
  // its key holds, or, for the batched read, which asks with `cites`, its answer holds, on the
  // issue or project document that address is of: a comment's or an issue message's edit or
  // delete, an ask's edit, a document's creation, new version, rename or removal, and an issue's
  // write that changes its title (`referenceNameTargets`). A post's edit or delete also reaches a
  // read that names the post by its whole id under another owner (`correctedPostAddresses`), and
  // `markCorrectedPost` writes the post's marks into the answers the cache holds. A names read's
  // key is the set of addresses it names, so a tree that comes to hold another set reads again
  // under a key of its own, and only a change under an address the tree already names needs a
  // rule. No rule names `["whoami"]`, which the tree reads with `EVENT_FRESH` too: the reader's
  // login does not change while a page is open.
  // One observer group owns both the model's answers and their compact read state, so each of
  // the six reads is observed once. `combine` shares each projection separately, so failure
  // changes never replace the model's inputs.
  const own = useQueries({
    combine: (
      answers
    ): {
      data: Pick<IssueTreeReads, keyof typeof SOURCE_LINES>;
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
      resultsPending: boolean;
    } => {
      const [coverage, decisions, results, asks, comments, messages] = answers;
      return {
        data: {
          asks: asks.data,
          comments: comments.data,
          coverage: coverage.data,
          decisions: decisions.data,
          messages: messages.data,
          results: results.data,
        },
        failed: failedLines([
          [coverage, SOURCE_LINES.coverage],
          [decisions, SOURCE_LINES.decisions],
          [results, SOURCE_LINES.results],
          [asks, SOURCE_LINES.asks],
          [comments, SOURCE_LINES.comments],
          [messages, SOURCE_LINES.messages],
        ]),
        held: answers.every((answer) => answer.data !== undefined),
        // Every read but the results', which the names read's gate waits on only where the issue
        // holds a Verification document (`treeRead`, below).
        pending: [coverage, decisions, asks, comments, messages].some((answer) => answer.isPending),
        resultsPending: results.isPending,
      };
    },
    queries: [
      { ...issueCoverageQuery(key), ...EVENT_FRESH },
      { ...issueDecisionsQuery(key), ...EVENT_FRESH },
      { ...issueResultsQuery(key), ...EVENT_FRESH },
      { ...ownerAsksQuery({ issue: key }), ...EVENT_FRESH },
      // Under the keys the margin, the history and the focused row's facts read too, so a reader
      // opening the panel after the tree finds them answered rather than read a second time.
      { ...ownerCommentsQuery({ issue: key }), ...EVENT_FRESH },
      { ...issueMessagesQuery(key), ...EVENT_FRESH },
    ],
  });
  // The reader, whose own turn an open question may be (`IssueTreeReads.viewer`): the shell's
  // one read of who is signed in, so it costs no request of its own.
  const who = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const viewer = who.data?.login;
  const documentIds = treeDocumentIds(issue);
  // `combine` is what keeps one value for every document's blocks: TanStack holds its answer and
  // replaces it only when a document's own read changes, where a map over the results would be a
  // new array every render and build the tree again with it. It answers whether any of them is
  // still waiting too, which is part of what holds the one batched name read back below, whether
  // every one holds blocks the tree draws (`IssueTreeView.blocksHeld`), whether every one
  // has answered with its blocks (`IssueTreeView.blocksRead`), and the line of each that stands
  // failed (`IssueTreeView.failed`).
  const documents = useQueries({
    combine: (
      answers
    ): {
      blocks: DocumentBlocks[];
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
      read: boolean;
    } => ({
      blocks: answers.map((answer, index) => ({
        artifactId: documentIds[index] ?? "",
        blocks: answer.data ?? [],
      })),
      // A document's line is built only for a read that stands failed: its words look the
      // document up in the issue.
      failed: failedLines(
        answers.flatMap((answer, index) => {
          if (!standsFailed(answer)) return [];
          const id = documentIds[index] ?? "";
          const line = {
            bringsQuestions: false,
            key: blocksKey(id),
            message: blocksUnreadable(issue, id),
          };
          return [[answer, line] as const];
        })
      ),
      held: answers.every((answer) => answer.data !== undefined),
      pending: answers.some((answer) => answer.isPending),
      read: answers.every((answer) => answer.isSuccess),
    }),
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), ...EVENT_FRESH })),
  });
  // The reader of a stored text, where the page's chunk has handed it in.
  const read = useContext(StoredReaderContext);
  // One value, so the model is given the reads and nothing else.
  const reads = useMemo<IssueTreeReads>(
    () => ({
      ...own.data,
      documents: documents.blocks,
      issue,
      read,
      viewer,
    }),
    [documents.blocks, issue, own.data, read, viewer]
  );
  const unnamed = useMemo(() => buildOutlineTree(reads), [reads]);
  const refs = useMemo(() => treeReferences(unnamed, own.data.asks), [unnamed, own.data.asks]);
  // One request for every name, not one per read that landed. Each of these reads adds nodes to
  // the tree as it arrives, so asking while any is still out would ask for the addresses known
  // so far and ask again for the rest: measured on this pod, that cost the first load two reads
  // and sometimes three, where the design is "the names come last and all at once" (above) and
  // the first load's budget is 40 requests. The reader's login
  // is one of the reads this gate waits on: it adds no node, but the tree is built again when
  // it answers, since it says which questions wait on the reader. Every one of these reads is
  // always enabled, so each ends in an answer or an error and none of them holds the names for
  // good. Nothing waits on the names: until they land the tree draws with each chip naming its
  // target's address.
  // The results read adds nodes only for the checks of the issue's Verification document
  // (`outline-core.ts`'s `addChecks`), so the gate waits on it only where the issue holds one: for
  // an issue that holds none, its answer adds no address. The issue page's landing answers it
  // too, unless GitHub did not answer within the landing's bound, as it answers every other read
  // here (`api/queries.ts`, `seedIssuePage`), so on a cold load this wait is met at once, and the
  // names read goes out with the page's first reads rather than after one of them has answered.
  const treeRead =
    !own.pending &&
    (roleDocument(issue, "verification") === undefined || !own.resultsPending) &&
    !who.isPending &&
    !documents.pending;
  // Whether every source read, each document's blocks included, has answered with its data or
  // its failure (`IssueTreeView.readsSettled`), the results read among them whether the issue
  // holds a Verification document or not. Neither the reader's login nor the names place rows,
  // so neither holds this back.
  const readsSettled = !own.pending && !own.resultsPending && !documents.pending;
  // The last answer stands while the next one loads and after it fails, because the key is the
  // set of addresses itself: one comment, message, ask or block arriving changes that set, and
  // without this the whole page would fall back to no names at all - every block row drawn with
  // empty text and every chip with its raw address - until the new read lands, and for as long
  // as it keeps failing. The answer that stands is the one the cache holds now for the set the
  // read answered last, read by an observer that never fetches (`useLastAnswered`). Merging the
  // two answers by `ref` would say no more than this does: the new read names every address the
  // tree now holds, so the only names it lacks are the ones the previous answer carries, which is
  // what is kept here. A name that moved is a stale word until a read under the new key
  // succeeds, where a dropped one is the whole page's words at once; while that read stands
  // failed - until its Retry, window focus or an event reads it again (`EVENT_FRESH`) - the view
  // says so (`IssueTreeView.namesFailure`), and goes on saying so while a read under a new set is
  // out, until every names read holds an answer under its set (`useLineRefusals`).
  //
  // The gate shuts again while a read that holds no answer runs again - a failed read's Retry,
  // window focus or an event's refresh of it, which TanStack puts back in `pending` - and the
  // names read keeps the set it was last given until the gate opens, by `useLastAnswer`, which
  // holds the last value given other than undefined: it keeps the set, and the answer is read
  // from the cache, as above. Moved to the set of none, which is no read, the line's Retry would
  // ask the read of that empty set, which names nothing, and the set it failed under would be
  // read again each time the gate opened on it once more. Kept, the line says that read's state
  // while another read runs: whether it runs again, and a Retry that asks it again. Where the
  // read that ran answers with words that cite an address the tree did not hold, the gate opens
  // on a new set, and the line stays while the read under it is out, with the same alert and the
  // focus its Retry holds (`useLineRefusals`). Until the gate first opens the set is none.
  const askedFor = useLastAnswer(treeRead ? refs : undefined) ?? NO_REFS;
  // The batched read asks for what a typed block's words cite too (`cites`), which the server
  // answers in the same answer after the members it was asked for, so the one more read below is
  // asked only for what that answer does not hold. Where the landing carried every address,
  // the first result already holds that answer, so its words name their sessions in the commit
  // that starts the page's reads. Early registration and the mounted page use this same tree.
  const targetsQuery = useMemo(() => issueTreeNamesQuery(client, askedFor), [askedFor, client]);
  const targetsHash = useMemo(() => hashKey(targetsQuery.queryKey), [targetsQuery]);
  const targets = useQuery({ ...targetsQuery, ...EVENT_FRESH });
  const targetsAnswered = targets.data !== undefined;
  const firstAnsweredSet = useLastAnswered(askedFor, targetsAnswered);
  const firstHeld = useQuery({
    ...referenceTargetsQuery(firstAnsweredSet, { cites: true }),
    ...EVENT_FRESH,
    enabled: false,
  });
  const firstAnswer = targets.data ?? firstHeld.data;
  const first = useMemo(
    () => (firstAnswer === undefined ? undefined : (firstAnswer.targets ?? [])),
    [firstAnswer]
  );
  const firstTree = useMemo(
    () => (first === undefined ? unnamed : buildOutlineTree({ ...reads, targets: first })),
    [first, reads, unnamed]
  );
  // What the named tree's words cite that the first read was not given and did not answer: a
  // typed block's words come from that read's answer, so what they cite is known only now
  // (above). The server answers it in that same answer, after the members it was asked for, read
  // from each block's whole stored text (`citedTargets` in
  // `packages/envoy/internal/dispatch/api/reference_targets.go`), so it is asked for here only
  // where that answer holds no member for it: every such address, where the server ignores
  // `cites`; one past the most cited addresses the server adds to an answer; and one cited past a
  // block's stored excerpt, where the server's block index holds no whole text of that block. An
  // empty set is no request; the names already in hand stand while a new non-empty set loads and
  // after its read fails, and the line stays while a read under a new set is out, as above
  // (`useLineRefusals`).
  //
  // An address leaves this set only once the first read is asked for it (`askedFor`) or answers
  // it, not once the tree holds it some other way (`refs`): while the gate is shut, a comment that
  // cites it brings it into the tree's own set and not into the first read's, which keeps the set
  // it was given until the gate opens, and an address measured against the tree's set would leave
  // the one more read with no read asked for it - every read would then hold an answer, and the
  // line would leave the page with the focus its Retry held. An address the tree holds some other
  // way stays in this set only where the set held it already (`kept`): the first read names it
  // once the gate opens, and no second read is asked for it meanwhile. The set this held last is
  // written during render, as `useLastAnswer`'s ref is, with the set of that render.
  const kept = useRef<readonly string[]>([]);
  const extra = useMemo(
    () => extraTreeReferences(firstTree, askedFor, first, refs, kept.current),
    [askedFor, first, firstTree, refs]
  );
  kept.current = extra;
  const moreQuery = useMemo(() => referenceTargetsQuery(extra), [extra]);
  const moreHash = useMemo(() => hashKey(moreQuery.queryKey), [moreQuery]);
  const more = useQuery({ ...moreQuery, ...EVENT_FRESH });
  // Both answers, the second's standing for an address both name that it is asked for now
  // (`extra`), and the first's for every other: an answer the second gave for an older set,
  // kept while its new set loads or after that read fails, may name an address the first read
  // has taken over since, whose name it holds from before. Where nothing is left for the second
  // read to name, the answer it gave before is dropped, as the set it answered last becomes none,
  // which holds no answer: its query is disabled and never answers again, so that answer would
  // have the page publish for good a name for an address no read asks for any more. A link
  // beside the tree draws a published name in place of the one it reads of its own, and the
  // feed refreshes this read, which asks with no `cites`, only for an address its key holds
  // (`referenceNameTargets`), so no event would ever move that name.
  const moreAnswered = extra.length === 0 || more.data !== undefined;
  const moreAnsweredSet = useLastAnswered(extra, moreAnswered);
  const moreHeld = useQuery({
    ...referenceTargetsQuery(moreAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const moreAnswer = more.data ?? moreHeld.data;
  const named = useMemo(
    () => mergeTreeTargets(first, moreAnswer?.targets ?? [], extra),
    [extra, first, moreAnswer]
  );
  // Whether the names the tree is built from are held (`IssueTreeView.namesHeld`): the first
  // read holds an answer. It is always made, since the root's words cite the issue's own key.
  // The one more read is no part of it: it names only what a block's words cite, and gives no
  // node its words.
  const namesHeld = first !== undefined;
  // The names stand failed, the names in hand standing through it (above), from a failure of a
  // names read that holds no answer under its set until every one of them asked for holds one,
  // by one count of their failures (`useLineRefusals`), so the line says a failure again only
  // for a new one: neither a read back on a set it has counted nor one read answering while
  // another does not changes it. The second read holds an answer where nothing is left for it to
  // name (`moreAnswered`): its query is disabled then and would never run again to answer, so
  // a line that waited on it would stay for good. Where a comment cites the address the second
  // read failed on, that read goes on naming it until the first read is asked for it (`extra`),
  // which it is not while the gate is shut, so the line stays on the second read's failure
  // meanwhile; once the first read is asked for the address, the line stays on the first read's
  // read of that set, until that read answers. The Retry asks again each names read that holds
  // no answer under its set, and the line is busy while one of those runs.
  const [{ refusals: failure, speaks, stands }] = useLineRefusals([
    [
      { errorUpdateCount: targets.errorUpdateCount, failing: !targetsAnswered, hash: targetsHash },
      { errorUpdateCount: more.errorUpdateCount, failing: !moreAnswered, hash: moreHash },
    ],
  ]);
  const retrying = (!targetsAnswered && targets.isFetching) || (!moreAnswered && more.isFetching);
  const { refetch: refetchTargets } = targets;
  const { refetch: refetchMore } = more;
  const namesFailure = useMemo(
    (): NamesFailure | undefined =>
      stands
        ? {
            failure,
            retry: () => {
              if (!targetsAnswered) void refetchTargets();
              if (!moreAnswered) void refetchMore();
            },
            retrying,
            speaks,
          }
        : undefined,
    [failure, moreAnswered, refetchMore, refetchTargets, retrying, speaks, stands, targetsAnswered]
  );
  // The same answer every surface of this page would otherwise read one pointer at a time, which
  // a link in a document, in a decision's card or in a comment's preview shows, a row's in-place
  // chip and every one line of a node too (`refs/reference-names.tsx`, R20). The page publishes
  // how each target is named, by the one rule a chip of the tree is named by (`targetNaming`),
  // and the store projects each once, so every one of them draws a target in the same words.
  // Beside the readings go the references the read answered ambiguous and those it answered
  // gone, read by that same rule, each of which a surface draws as its author wrote it rather
  // than reading it itself; those it answered with nothing to name them by, which a surface reads
  // itself, as a link to one does; each named issue's status, which the mark beside a reference
  // to it draws; the references whose post its author edited, which a link marks ` · edited`
  // after it cuts the name to its own length, so no cut takes the mark, and those whose post its
  // author deleted, by the delete, which a row's words draw as the deleted line with its actor
  // named as the page names an author; and every reference the page asks the read for, which a
  // surface waits on the page's answer for rather than reading it itself, from before the first
  // answer on. A chip's reading is read from the issue, the documents' blocks and the names alone
  // (`treeContext`), so it is built from those and nothing else: an answer of any other read - an
  // ask, a comment, the coverage, the reader's login - names nothing new.
  const naming = useMemo(
    () =>
      named === undefined
        ? NO_TARGET_NAMING
        : targetNaming({ documents: documents.blocks, issue, read, targets: named }),
    [documents.blocks, issue, named, read]
  );
  // The tree is read anew whenever any of its reads answers, and so is each set of references
  // published from it; the store hands readers the set it already holds where a new one holds
  // the same references (`refs/reference-names.tsx`'s `merged`), so such a set draws nothing
  // again. Every target the names reads answered is among those the page asks for too, what the
  // batched read answered for its `cites` included: a typed block's words come from that answer,
  // so the commit that first draws them cites addresses the tree's own set does not hold, and the
  // store projects each one's name only in a commit after it (`NameProjection`). Asked, such an
  // address waits for that name rather than being read on its own beside it; one answered with no
  // words to name it by is among `unnamed`, which a surface still reads itself.
  const published = useMemo<PublishedReferences>(
    () => ({
      ...naming,
      asked: new Set([...refs, ...extra, ...(named ?? []).map((target) => target.ref)]),
    }),
    [extra, named, naming, refs]
  );
  usePublishReferenceNames(published);
  const root = useMemo(
    () =>
      named === undefined || named === first
        ? firstTree
        : buildOutlineTree({ ...reads, targets: named }),
    [first, firstTree, named, reads]
  );
  const namedReads = useMemo(
    () => (named === undefined ? reads : { ...reads, targets: named }),
    [named, reads]
  );
  const conversation = useMemo(
    (): IssueTreeView["reads"] => ({
      asks: own.data.asks,
      comments: own.data.comments,
      held: own.held,
      messages: own.data.messages,
    }),
    [own.data.asks, own.data.comments, own.data.messages, own.held]
  );
  const failed = useMemo(
    () =>
      own.failed.length + documents.failed.length === 0
        ? NO_FAILED_READS
        : [...own.failed, ...documents.failed],
    [documents.failed, own.failed]
  );
  return useMemo(
    () => ({
      blocksHeld: documents.held,
      blocksRead: documents.read,
      failed,
      namesFailure,
      namesHeld,
      published,
      reads: conversation,
      readsSettled,
      root,
      treeReads: namedReads,
    }),
    [
      conversation,
      documents.held,
      documents.read,
      failed,
      namedReads,
      namesFailure,
      namesHeld,
      published,
      readsSettled,
      root,
    ]
  );
}
