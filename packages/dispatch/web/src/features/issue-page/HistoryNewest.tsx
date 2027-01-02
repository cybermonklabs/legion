import { PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo, useRef } from "react";

import { api } from "../../api/client";
import { EVENT_FRESH } from "../../api/query-client";
import type { IssueDetails, UserState } from "../../api/types";
import { useRetryHandOff } from "../../hooks/useFocusHandOff";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { dateKey } from "../activity/activity-model";
import { useFailedReadLine } from "../conversation/failed-read-line";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { standsFailed } from "../refs/reference-target";
import { DetailsErrorLine, retryRead } from "./details-error";
import type { HandoffFold } from "./HistoryHandoff";
import { useHandoffBodies } from "./handoff-band";
import { Entry } from "./history-entries";
import { buildHistory, HISTORY_EXCLUDED_TYPES } from "./history-model";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

export const HISTORY_NEWEST = 3;

const NO_CONVERSATIONS: ReadonlySet<string> = new Set();

export function historyNewestKey(issueKey: string): readonly unknown[] {
  return ["events", issueKey, "history-newest"];
}

export function HistoryNewest({
  fold,
  issue,
  onShowAll,
  state,
}: {
  fold: HandoffFold;
  issue: IssueDetails;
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
  const bodies = useHandoffBodies(issueKey, false);
  const heading = useRef<HTMLHeadingElement>(null);
  const retry = useRetryHandOff(() => heading.current);
  const refreshFailed = useFailedReadLine("activity", historyNewestKey(issueKey), log);
  const issueState = stateForIssue(state, issueKey);
  const dismissed = issueState.dismissed ?? [];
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
      })
        .flatMap((day) => day.entries)
        .filter(
          (_entry, index, all) =>
            all.slice(0, index + 1).filter((each) => each.kind !== "unread").length <=
            HISTORY_NEWEST
        ),
    [events, issue.artifacts, issue.created_at, issueState.last_read_seq, today]
  );
  const togglePin = (eventId: number) =>
    writePin(queryClient, issueKey, (pins) => ({
      id: eventItemId({ id: eventId }),
      op: isPinnedEvent(pins, eventId) ? "unpin" : "pin",
    }));
  return (
    <section
      aria-label={CONTROL_LABELS.history}
      className="flex min-w-0 flex-col gap-1"
      data-testid="issue-history-newest"
    >
      <h2
        className={`text-sm font-semibold outline-none ${pageInkText}`}
        ref={heading}
        tabIndex={-1}
        {...pageChrome}
      >
        {CONTROL_LABELS.history}
      </h2>
      {standsFailed(log) ? (
        <DetailsErrorLine
          error={log.error}
          failure={log.errorUpdateCount}
          message={ANSWER_LINES.history_unreadable}
          onRetry={retryRead(log)}
          read
          {...retry}
          retrying={log.isFetching}
        />
      ) : events === undefined ? (
        <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
          {ANSWER_LINES.loading_history}
        </p>
      ) : (
        <>
          {refreshFailed}
          <ol
            aria-label={CONTROL_LABELS.history_list}
            className="flex min-w-0 flex-col"
            {...authorText}
          >
            {entries.map((entry) => (
              <Entry
                addressed={undefined}
                bodies={bodies.value}
                drawnId={entry.id}
                entry={entry}
                fold={fold}
                issueKey={issueKey}
                item={undefined}
                key={entry.id}
                onPin={togglePin}
                pinned={(eventId) => isPinnedEvent(dismissed, eventId)}
                readableConversations={NO_CONVERSATIONS}
              />
            ))}
          </ol>
        </>
      )}
      <PaletteScope name="page">
        <TextButton onClick={onShowAll} tone="muted" {...pageChrome}>
          {CONTROL_LABELS.show_history}
        </TextButton>
      </PaletteScope>
    </section>
  );
}
