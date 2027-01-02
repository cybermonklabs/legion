import { focusManager, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useSyncExternalStore } from "react";

import { issueStepsQuery } from "../../api/queries";
import { ownQuery, type QueryOwner } from "../../api/query-refresh";
import { backgroundRead, readingAs } from "../../api/read-purpose";

/** When a shown reader of the steps reads again after a catch-up starts, in ms from the start; it
 *  also reads at once. A step record leaves the daemon on an outbox lane of its own, which
 *  neither waits for the issue's events nor sends one, so the event that starts a catch-up can
 *  reach the page before its record. A write that lane fails waits at most 64 s before it is tried
 *  again, so the list covers a record that needed one or two retries. A record later than the last
 *  read shows at the next start. */
const CATCH_UP_READS_MS = [2_000, 5_000, 15_000, 45_000, 120_000, 300_000] as const;

/**
 * What a reader of the steps does as it starts - shown, or the page shown again:
 * - `catch-up`, the Steps tab's and Details' history: the catch-up, a read at once and at each of
 *   `CATCH_UP_READS_MS`.
 * - `once-if-unread`, the Plan view's: one read with no timer, and only where no other shown
 *   reader holds the issue's catch-up, which already reads and follows events, and the cache holds
 *   no answer of the read or an event has marked it stale (`isInvalidated`, which the event
 *   refresh's `owe` sets), so the view's reads follow events and never the age of an answer.
 */
export type StepsCatchUpStart = "catch-up" | "once-if-unread";

/** One issue's catch-up, which every shown reader of that issue's steps in one cache shares. */
interface SharedCatchUp {
  /** A read at once and at each of `CATCH_UP_READS_MS`, replacing the timers held. */
  readonly catchUp: () => void;
  readonly owner: QueryOwner;
  /** How many shown readers hold it. */
  readers: number;
  /** Clears the timers held. */
  readonly stop: () => void;
}

/** The catch-ups held, by cache and by issue key. */
const shared = new WeakMap<QueryClient, Map<string, SharedCatchUp>>();

/** The catch-up of `issueKey` in `queryClient`, made with its one `ownQuery` reader where no
 *  shown reader holds it yet, with this reader counted. */
function joinCatchUp(queryClient: QueryClient, issueKey: string): SharedCatchUp {
  let byIssue = shared.get(queryClient);
  if (byIssue === undefined) {
    byIssue = new Map();
    shared.set(queryClient, byIssue);
  }
  const held = byIssue.get(issueKey);
  if (held !== undefined) {
    held.readers += 1;
    return held;
  }
  let timers: number[] = [];
  const stop = () => {
    for (const timer of timers) {
      window.clearTimeout(timer);
    }
    timers = [];
  };
  const readAgain = () => readingAs(backgroundRead(), owner.read);
  const catchUp = () => {
    stop();
    owner.read();
    timers = CATCH_UP_READS_MS.map((ms) => window.setTimeout(readAgain, ms));
  };
  const owner = ownQuery(queryClient, issueStepsQuery(issueKey).queryKey, catchUp);
  const made: SharedCatchUp = { catchUp, owner, readers: 1, stop };
  byIssue.set(issueKey, made);
  return made;
}

/** This reader lets go of `held`; the last one stops its reader and its timers. */
function leaveCatchUp(queryClient: QueryClient, issueKey: string, held: SharedCatchUp): void {
  held.readers -= 1;
  if (held.readers > 0) {
    return;
  }
  held.owner.stop();
  held.stop();
  shared.get(queryClient)?.delete(issueKey);
}

/**
 * Reads the issue's step records (`issueStepsQuery`) through the event refresh's scheduler, as
 * their reader holds them (`ownQuery` in `api/query-refresh.ts`): on each start, as `onStart`
 * says, and on each refresh that reaches this read - an event of the issue that comes with a phase
 * moving (`changesSteps` in `api/event-refresh.ts`), a refresh of every `["issue"]` read, which
 * the feed asks where an event may have moved any issue (a parent, components or repository move,
 * an event it cannot read), or a refresh of the whole cache - the catch-up, whatever `onStart`
 * says. A catch-up replaces the one running, and every shown reader of one issue in one cache
 * shares one reader and one catch-up (`joinCatchUp`), so the history in Details and the Plan view
 * shown together read no more than either alone; a reader not shown, or a hidden page, reads
 * nothing and holds no timer. Each read is asked of the scheduler, which holds the read while the
 * reader is shown: a read never cancels one already out, and the reader reads at most once a
 * second, however its starts and the feed's batches fall. The Steps tab (`StepsTab.tsx`), the
 * history in Details (`issue-page/IssueHistory.tsx`) and the Plan view
 * (`issue-page/slots/view-plan.tsx`) read the steps through it.
 */
export function useStepsCatchUp(
  issueKey: string,
  shown: boolean,
  onStart: StepsCatchUpStart
): void {
  const queryClient = useQueryClient();
  const visible = useSyncExternalStore(focusManager.subscribe, () => focusManager.isFocused());
  const opened = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!shown) opened.current = undefined;
    if (!shown || !visible) {
      return;
    }
    const held = joinCatchUp(queryClient, issueKey);
    const start = () => {
      if (onStart === "catch-up") {
        held.catchUp();
      } else if (held.readers === 1) {
        const answered = queryClient.getQueryState(issueStepsQuery(issueKey).queryKey);
        if (answered?.data === undefined || answered.isInvalidated) held.owner.read();
      }
    };
    if (opened.current === issueKey) readingAs(backgroundRead(), start);
    else start();
    opened.current = issueKey;
    return () => leaveCatchUp(queryClient, issueKey, held);
  }, [issueKey, onStart, queryClient, shown, visible]);
}
