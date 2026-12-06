import { focusManager, useQueryClient } from "@tanstack/react-query";
import { useEffect, useSyncExternalStore } from "react";

import { issueStepsQuery } from "../../api/queries";
import { ownQuery } from "../../api/query-refresh";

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
 * - `once-if-unread`, the Plan view's (dispatch://INFRA-5519 R6): one read with no timer, and only
 *   where the cache holds no answer of the read or an event has marked it stale (`isInvalidated`,
 *   which the event refresh's `owe` sets), so the view's reads follow events and never the age of
 *   an answer.
 */
export type StepsCatchUpStart = "catch-up" | "once-if-unread";

/**
 * Reads the issue's step records (`issueStepsQuery`) through the event refresh's scheduler, as
 * their reader holds them (`ownQuery` in `api/query-refresh.ts`): on each start, as `onStart`
 * says, and on each refresh that reaches this read - an event of the issue that comes with a phase
 * moving (`changesSteps` in `api/event-refresh.ts`), a refresh of every `["issue"]` read, which
 * the feed asks where an event may have moved any issue (a parent, components or repository move,
 * an event it cannot read), or a refresh of the whole cache - the catch-up, whatever `onStart`
 * says. A catch-up replaces the one running, so a reader holds one list of timers at most; a
 * reader not shown, or a hidden page, reads nothing and holds no timer. Each read is asked of the
 * scheduler, which holds the read while the reader is shown: a read never cancels one already
 * out, and the reader reads at most once a second, however its starts and the feed's batches
 * fall. The Steps tab (`StepsTab.tsx`), the history in Details (`issue-page/IssueHistory.tsx`)
 * and the Plan view (`issue-page/slots/view-plan.tsx`) read the steps through it.
 */
export function useStepsCatchUp(
  issueKey: string,
  shown: boolean,
  onStart: StepsCatchUpStart
): void {
  const queryClient = useQueryClient();
  // Whether the page is shown, as TanStack reads `visibilitychange` for its own refetch on focus.
  const visible = useSyncExternalStore(focusManager.subscribe, () => focusManager.isFocused());
  useEffect(() => {
    if (!shown || !visible) {
      return;
    }
    const { queryKey } = issueStepsQuery(issueKey);
    let timers: number[] = [];
    const stop = () => {
      for (const timer of timers) {
        window.clearTimeout(timer);
      }
    };
    const catchUp = () => {
      stop();
      owner.read();
      timers = CATCH_UP_READS_MS.map((ms) => window.setTimeout(owner.read, ms));
    };
    const owner = ownQuery(queryClient, queryKey, catchUp);
    if (onStart === "catch-up") {
      catchUp();
    } else {
      const held = queryClient.getQueryState(queryKey);
      if (held?.data === undefined || held.isInvalidated) owner.read();
    }
    return () => {
      owner.stop();
      stop();
    };
  }, [issueKey, onStart, queryClient, shown, visible]);
}
