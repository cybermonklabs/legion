import type { Query, QueryClient, QueryKey } from "@tanstack/react-query";

import { issueTreeKey } from "../../../api/queries";
import { type RefreshTarget, refreshQueries } from "../../../api/query-refresh";

/**
 * How the issue page's trees are told of the block index catching up (`artifact.indexed`): once
 * for each burst of such events that reach one issue's trees (`indexedMarksNow`), which reads at
 * its end what the burst's events reached and nothing else: the tree of the event's own issue and
 * every view under its key (`indexedTreeTarget`), with the issue's decisions read where the page
 * watches a tree query of the issue (`indexedDecisionsTarget`) - or, where a write of the issue
 * holds the tree's reads as the burst ends, as that hold ends, beside the tree
 * (`holdIndexedDecisions`) - and each tree or view of another issue whose answer holds what the
 * event moves, each issue above it among them (`api/event-refresh.ts`' `treesHolding`), by its own
 * key alone. So a parent's pass reads its child's view that holds the parent's requirement, and
 * not the child's Conversation read beside it, which holds nothing of the parent. A module of its
 * own beside `tree-read.ts`, which keeps the tree read fresh otherwise (`subscribeTreeFreshness`),
 * since `api/event-refresh.ts` imports this and the app's entry imports that, and the entry loads
 * no file of the new issue page's model (`__tests__/entry-closure.test.ts`), which `tree-read.ts`
 * imports. It imports the tree's key and the refresh scheduler alone: the write store, which tells
 * of the issue's writes, is `tree-read.ts`' to read, and its subscription tells this module of the
 * hold a write puts on the tree's reads (`holdIndexedDecisions`).
 *
 * While an issue's block index catches up it sends one such event for each pass, and each read
 * the whole outline again, with every page it had loaded: on the largest issue's copy, 64 passes in
 * 231 s, a median of 2.6 s apart, and one load read the outline 43 times, 2 MB decoded each. No
 * freshness rule of the page bounds how soon a pass of the index reaches the outline: R6's re-read
 * follows the reader's own writes, whose events are of other types and whose hold reads the tree
 * as it ends (`tree-read.ts`' `subscribeTreeFreshness`), and decision 180 asks only that events,
 * never age, refresh it. A pass moves no document's words, name or version, only the blocks the
 * server reads from the index, and the coverage read, which draws the "still being indexed" line,
 * is told of it at once. So what bounds the wait is what the reader can see of it: until the read,
 * the outline may draw a document's blocks from before a pass, while the coverage read no longer
 * says the document is being indexed.
 */

/**
 * How long after the last `artifact.indexed` event that reaches an issue's trees the trees and
 * views of it that the burst reached are read again, once, for every event of the burst
 * (`indexedMarksNow`), unless the burst reached `INDEX_REFRESH_SPACING_MS` first, and no sooner
 * than that long after the issue's previous index read. So a pass of the index that comes alone,
 * after ten seconds with no pass and no index read, reaches the outline within it: two and a half
 * seconds, root R43's bound on drawing a view's first screen from a cold load, so the outline
 * draws such a pass no later than a reload begun at the event would, its read aside.
 */
export const INDEX_REFRESH_QUIET_MS = 2_500;

/**
 * The longest an `artifact.indexed` event waits for its read (`indexedMarksNow`), however many
 * events follow it, and the shortest time between two index reads of one issue. So a catch-up
 * reads the outline at most once in each ten seconds, not once a second as the scheduler would
 * (`MIN_REFETCH_INTERVAL_MS`), and the outline is never more than ten seconds behind the index
 * while it catches up. Only a pass inside a catch-up waits longer than `INDEX_REFRESH_QUIET_MS`:
 * one that another pass follows within that time, or one that comes less than seven and a half
 * seconds after the issue's previous index read. Replayed through these rules, the copy's 64
 * passes, a median of 2.6 s apart, read the outline 21 times, and the longest wait of any pass is
 * ten seconds; a fixed window of 2.5 s from each burst's first pass reads it 41 times, and the
 * scheduler's one second 56.
 */
export const INDEX_REFRESH_SPACING_MS = 10_000;

/** The open burst of `artifact.indexed` events that reach one issue's trees: when its first event
 *  came, the timer that reads them at its end, and what that read asks for: the issue's tree and
 *  every view under its key, by prefix, once an event of the issue itself reached them
 *  (`reached`: `"every"`), which covers the rest; until then each tree or view of the issue that
 *  an event of another issue reached, by its key exactly (by the query's hash); and the issue's
 *  decisions read, by its key exactly, once a check of `indexedDecisionsTarget` held it for the
 *  burst (`decisions`), and else not, unless a write of the issue holds the tree's reads as the
 *  burst ends, whose hold takes that read to its own end (`holdIndexedDecisions`). */
interface IndexBurst {
  decisions: boolean;
  readonly first: number;
  reached: "every" | Map<string, QueryKey>;
  timer: number | undefined;
}

/** One client's index reads of each issue, by the issue's key: the burst open, from its first
 *  event until its end asks for what it holds, and when the last such read was asked for. */
interface IndexReads {
  readonly bursts: Map<string, IndexBurst>;
  readonly last: Map<string, number>;
}

const indexReads = new WeakMap<QueryClient, IndexReads>();

/** Each client's issues whose tree reads a write of the issue holds (`holdIndexedDecisions`), by
 *  the issue's key: whether the end of a burst owed the issue's decisions read to that hold. */
const decisionHolds = new WeakMap<QueryClient, Map<string, boolean>>();

/**
 * Whether a check of an `artifact.indexed` event marks now the trees and views of issue `key` it
 * reaches: only where it is handed no client, apart from a refresh, as another event's check
 * would. Otherwise it marks none, holds them on `client` for the issue's index read, and answers
 * false. That read asks once, at the end of the burst the event is one of (`refreshQueries`),
 * under the scheduler's rules and the hold of the issue's writes, for what the burst's events
 * reached: the issue's tree and every view under its key, by prefix, where an event of the issue
 * itself reached them (`"every"`, `indexedTreeTarget`, `indexedDecisionsTarget`), which covers
 * the rest; else each tree or view an event of another issue reached (`reached`,
 * `api/event-refresh.ts`' `treesHolding`), by its key exactly, and no other query under the
 * issue's key. It asks for the issue's decisions read, by its key exactly, only where a check held
 * that read for the burst (`decisions`, which `indexedDecisionsTarget` alone passes), so a burst
 * that the answer of an approval request alone opened reads none; and where a write of the issue
 * holds the tree's reads as the burst ends (`holdIndexedDecisions`), it asks for the tree alone,
 * which the hold sends nothing of and owes a read as it ends, and owes the decisions read to that
 * hold, which reads it then, beside the tree. The burst ends `INDEX_REFRESH_QUIET_MS` after its
 * last event, or `INDEX_REFRESH_SPACING_MS` after its first, whichever is sooner, but no sooner
 * than `INDEX_REFRESH_SPACING_MS` after the previous index read of `key`, and the next event
 * starts another burst. No wait is longer than `INDEX_REFRESH_SPACING_MS`, a wall clock stepped
 * backwards included. This is the one rule for every tree such an event reaches, by the key of the
 * issue it is the tree of, so the events of an issue and of each issue under it share that issue's
 * bursts.
 */
export function indexedMarksNow(
  client: QueryClient | undefined,
  key: string,
  reached: "every" | readonly Query[],
  decisions = false
): boolean {
  if (client === undefined) return true;
  const reads = indexReads.get(client) ?? { bursts: new Map(), last: new Map() };
  indexReads.set(client, reads);
  const now = Date.now();
  const burst: IndexBurst = reads.bursts.get(key) ?? {
    decisions: false,
    first: now,
    reached: new Map(),
    timer: undefined,
  };
  reads.bursts.set(key, burst);
  if (reached === "every") {
    burst.reached = "every";
  } else if (burst.reached !== "every") {
    for (const query of reached) burst.reached.set(query.queryHash, query.queryKey);
  }
  burst.decisions ||= decisions;
  window.clearTimeout(burst.timer);
  const ends = Math.min(INDEX_REFRESH_QUIET_MS, burst.first + INDEX_REFRESH_SPACING_MS - now);
  const spaced = (reads.last.get(key) ?? Number.NEGATIVE_INFINITY) + INDEX_REFRESH_SPACING_MS;
  burst.timer = window.setTimeout(
    () => {
      reads.bursts.delete(key);
      reads.last.set(key, Date.now());
      const targets: RefreshTarget[] =
        burst.reached === "every"
          ? [{ queryKey: issueTreeKey(key) }]
          : [...burst.reached.values()].map((queryKey) => ({ exact: true, queryKey }));
      if (burst.decisions) {
        const holds = decisionHolds.get(client);
        if (holds?.has(key) === true) holds.set(key, true);
        else targets.push(decisionsTarget(key));
      }
      refreshQueries(client, targets);
    },
    Math.min(INDEX_REFRESH_SPACING_MS, Math.max(ends, spaced - now))
  );
  return false;
}

/**
 * Holds issue `key`'s decisions read on `client` from the end of an index burst (`indexedMarksNow`)
 * to the end of the hold a write of the issue puts on the tree's reads. `tree-read.ts`'
 * subscription (`subscribeTreeFreshness`), which hears of the issue's writes from the write store,
 * calls it as that hold begins, and the release it answers as the hold ends. A burst that held the
 * decisions read (`indexedDecisionsTarget`) and ends while this holds asks for the tree alone,
 * which the hold sends nothing of and owes a read as it ends, and owes the decisions read to the
 * hold, for the reason a pass during the write holds it (`indexedDecisionsTarget`): read before
 * the tree, the page would draw the held tree's words beside the newer read's. The release
 * answers whether a burst's end owed it the read, so the hold's end reads it beside the tree.
 */
export function holdIndexedDecisions(client: QueryClient, key: string): () => boolean {
  const holds = decisionHolds.get(client) ?? new Map<string, boolean>();
  decisionHolds.set(client, holds);
  holds.set(key, false);
  return () => {
    const owed = holds.get(key) === true;
    holds.delete(key);
    return owed;
  };
}

/**
 * The target an `artifact.indexed` event of issue `key` names its tree by, and so does the answer
 * of an approval request of the issue (`ask.answered` of an ask of kind `approval`), which a pass
 * sends right after its `artifact.indexed` where the approval it carries completes the request:
 * the tree's key, by prefix, as every event of the issue names it but those
 * `api/event-refresh.ts`' `ownerTargets` lists at its guard, with a check that reads nothing now
 * and holds the tree and every view under its key for the issue's index read (`indexedMarksNow`),
 * which reads them all once at the burst's end. So a pass that sends both reads the tree once, and
 * an answer no pass sent, a person's, opens a burst of its own and is read at its end, as a lone
 * pass is. It holds no decisions read, which holds no approval request: the answer names none
 * (`api/event-refresh.ts`' ask branch), and a burst that it alone opened reads none at its end.
 * Any other event of the issue refreshes them as it did. A query whose read is out as the event
 * comes is judged as that read lands (`refreshQueries`), and counts as an event of then. A check
 * handed no client, apart from a refresh, reads the tree as another event's would.
 */
export function indexedTreeTarget(key: string): RefreshTarget {
  return {
    queryKey: issueTreeKey(key),
    when: (_data, _query, client) => indexedMarksNow(client, key, "every"),
  };
}

/**
 * The target an `artifact.indexed` event of issue `key` names the issue's decisions read by
 * (`api/event-refresh.ts`), a read that walks every page of the decisions view: while the cache
 * the check is handed holds a tree query the page watches - a query under the tree's key
 * (`issueTreeKey`) that an observer watches, its reads enabled or not, as the new issue page
 * watches its outline and open view - the check reads nothing now and holds the decisions read
 * for the issue's index read (`indexedMarksNow`), which reads it once beside the tree, at the
 * burst's end, for every pass of the burst, a pass that carries the answer of an approval request
 * among them: that answer names no decisions read (`api/event-refresh.ts`' ask branch). A write
 * of the issue holds the outline's and the view's reads but leaves their observers
 * (`tree-read.ts`' `mayReadNow`), so a pass during the write holds the decisions read too, and a
 * burst that ends while the write still holds them reads it as that hold ends, beside the tree,
 * and not at the burst's end (`holdIndexedDecisions`): read at once or at the burst's end, the
 * page's decision rows would draw the held tree's words with the newer read's author, time, chips
 * and Keep state, and `tree-drafts.ts`' `addDecisions` would draft decisions the tree lacks,
 * until the write settled. A query under the tree's key that nothing watches holds nothing back:
 * the new page's tree queries stay cached, watched by nothing, for minutes after it unmounts, and
 * the same client may draw today's page then (`features/issue/IssuePage.tsx`). Where the cache
 * holds no tree query the page watches - today's issue page, which reads no tree, and the new page
 * while it draws no outline and no view - the event reads it at once, as every other event of
 * the issue that names it does, and so does a check handed no client, apart from a refresh.
 */
export function indexedDecisionsTarget(key: string): RefreshTarget {
  return {
    ...decisionsTarget(key),
    when: (_data, _query, client) =>
      client?.getQueryCache().find({
        exact: false,
        predicate: (query) => query.getObserversCount() > 0,
        queryKey: issueTreeKey(key),
      }) === undefined || indexedMarksNow(client, key, "every", true),
  };
}

/** The issue's decisions read (`features/doc/spec-marks.ts`' `issueDecisionsQuery`), by its key
 *  exactly, as every event that reads it names it. */
function decisionsTarget(key: string): RefreshTarget {
  return { exact: true, queryKey: ["decisions", key] };
}
