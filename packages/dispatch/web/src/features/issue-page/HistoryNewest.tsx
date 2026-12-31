import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { api } from "../../api/client";
import type { IssueDetails, UserState } from "../../api/types";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { dateKey } from "../activity/activity-model";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { EVENT_FRESH } from "../refs/reference-target";
import { DetailsErrorLine, retryRead } from "./details-error";
import type { HandoffFold } from "./HistoryHandoff";
import { useHandoffBodies } from "./handoff-band";
import { Entry } from "./history-entries";
import { buildHistory, HISTORY_EXCLUDED_TYPES } from "./history-model";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

/** How many events the sidebar's History group shows without a press (the design's Part 2,
 *  11.2: "The three newest events, then 'Show the history', which opens the whole list in
 *  place"). */
export const HISTORY_NEWEST = 3;

/** The key of the group's own read of the newest events, beneath the prefix every event's
 *  refresh invalidates (`api/event-refresh.ts`'s `["events", key]`), so a write on the issue
 *  draws the group again. */
export function historyNewestKey(issueKey: string): readonly unknown[] {
  return ["events", issueKey, "history-newest"];
}

/**
 * The sidebar's History group without a press: the three newest events of the issue's log, then
 * "Show the history", which draws the whole list in its place (the design's Part 2, 11.2).
 *
 * It makes one read of its own - three events of the log, the post-write types left out as the
 * whole list leaves them out - and no other: the threads, the runs, the handoffs' bodies and the
 * reader's unread boundary are the whole list's, read when the press draws it. So a page that
 * draws the sidebar costs one read more than a page that drew no history at all.
 *
 * Its entries are the list's own (`Entry`), so an event reads here as it reads there, with its
 * Pin; a thread is no entry of it, since the reads a thread is built from are the list's.
 */
export function HistoryNewest({
  fold,
  issue,
  onShowAll,
  state,
}: {
  /** The handoffs the reader folded on the issue's page, held by `DetailsHistory` so a fold
   *  outlives the press that draws the whole list. */
  fold: HandoffFold;
  issue: IssueDetails;
  /** Draws the whole list in this group's place. */
  onShowAll: () => void;
  state: UserState | undefined;
}): ReactNode {
  const queryClient = useQueryClient();
  const issueKey = issue.key;
  const log = useQuery({
    ...EVENT_FRESH,
    queryKey: historyNewestKey(issueKey),
    queryFn: () =>
      api.getIssueEvents(issueKey, {
        exclude_types: HISTORY_EXCLUDED_TYPES,
        limit: HISTORY_NEWEST,
        order: "desc",
      }),
  });
  // No body of a handoff is read while the group is the three events alone: the reads of the
  // bodies are the whole list's (`useHandoffBodies` reads none while it is not drawn).
  const bodies = useHandoffBodies(issueKey, false);
  const issueState = stateForIssue(state, issueKey);
  const dismissed = issueState.dismissed ?? [];
  // The day the reader is in, read every render so a midnight rollover moves the `Today` label.
  const today = dateKey(new Date().toISOString());
  const events = log.data;
  const entries = useMemo(
    () =>
      buildHistory({
        artifacts: issue.artifacts ?? [],
        asks: [],
        blocks: undefined,
        comments: undefined,
        events: events ?? [],
        handoffs: undefined,
        issueCreatedAt: issue.created_at,
        lastReadSeq: issueState.last_read_seq,
        messages: undefined,
        runs: undefined,
        today,
      }).flatMap((day) => day.entries),
    [events, issue.artifacts, issue.created_at, issueState.last_read_seq, today]
  );
  const heading = (
    // The group's own 12 px heading (the design's Part 2, 11.2), which the whole list draws
    // itself once "Show the history" has opened it (`IssueHistory`): the group holds one
    // heading in either state, not two of the same words (`SidebarGroup`'s `ownHeading`).
    <h2 className={`text-xs leading-4 font-semibold ${pageInkText}`} {...pageChrome}>
      {CONTROL_LABELS.history}
    </h2>
  );
  if (events === undefined) {
    return (
      <>
        {heading}
        {log.isError ? (
          <DetailsErrorLine
            message={ANSWER_LINES.history_unreadable}
            onRetry={retryRead(log)}
            retrying={log.isFetching}
          />
        ) : (
          <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
            {ANSWER_LINES.loading_history}
          </p>
        )}
      </>
    );
  }
  return (
    <div className="flex min-w-0 flex-col gap-2">
      {heading}
      <ol
        aria-label={CONTROL_LABELS.history_list}
        className="flex min-w-0 flex-col"
        {...authorText}
      >
        {entries.slice(0, HISTORY_NEWEST).map((entry) => (
          <Entry
            addressed={undefined}
            bodies={bodies.value}
            drawnId={entry.id}
            entry={entry}
            fold={fold}
            issueKey={issueKey}
            item={undefined}
            key={entry.id}
            onPin={(eventId) =>
              writePin(queryClient, issueKey, (current) => ({
                id: eventItemId({ id: eventId }),
                op: isPinnedEvent(current, eventId) ? "unpin" : "pin",
              }))
            }
            pinned={(eventId) => isPinnedEvent(dismissed, eventId)}
          />
        ))}
      </ol>
      {/* The design language's one control height - 28 px, 36 px below 768 px, with a finger's
          44 px target from `ds-control` (Part 3, 15.2) - which the audits read of every control
          of the page (`e2e/header-ask-card.e2e.ts`). */}
      <button
        className={`ds-control inline-flex h-7 shrink-0 items-center self-start rounded-md text-xs font-medium underline outline-none focus-visible:ring-2 max-md:h-9 ${pageMutedText} ${focusVisibleRing}`}
        onClick={onShowAll}
        type="button"
      >
        <span {...pageChrome}>Show the history</span>
      </button>
    </div>
  );
}
