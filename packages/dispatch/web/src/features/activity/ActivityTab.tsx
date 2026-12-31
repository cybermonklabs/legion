import {
  infiniteQueryOptions,
  replaceEqualDeep,
  useInfiniteQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useRef } from "react";

import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import { usePageRead } from "../../api/page-error";
import { failedRead } from "../../api/query-client";
import type { UserState } from "../../api/types";
import {
  armAcceptedPress,
  causedByReader,
  focusableIn,
  focusedOutOfSight,
  focusNoScroll,
  inSightWhole,
  ownStopOf,
  pressLive,
  pressOfWrite,
  pressWriteOut,
  useFocusLossOwner,
  type WritePress,
} from "../../components/focus-place";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { PinButton } from "../../components/PinButton";
import { RefreshFailed } from "../../components/RefreshFailed";
import { RowWindow, useWindowRow } from "../../components/RowWindow";
import { nextPageRead, retryPages, usePressOfRead } from "../../components/read-button";
import { ONE_POPULATION, queryContinuation } from "../../components/row-paging";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { newDividerLine, textMutedOnCanvas } from "../../theme/classes";
import { linkText } from "../../theme/shell-classes";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { AgentName, useAgentText } from "../refs/AgentName";

import { ActivityLine } from "./ActivityLine";
import { type ActivityItem, buildActivityItems, dateKey } from "./activity-model";

const EVENT_ROW_PX = 44;

const OLDER_ACTIVITY = {
  loading: "Loading…",
  more: "Load older",
  refused: "Could not load older activity.",
  retry: "Retry",
};

const DIVIDER_ROW_PX = 32;

interface ActivityTabProps {
  issueKey: string;
  state: UserState | undefined;
}

function ActivityDivider({ children, unread }: { children: string; unread: boolean }): ReactNode {
  return (
    <li
      aria-label={children}
      className={`flex items-center gap-3 py-2 text-xs font-semibold ${
        unread ? linkText : textMutedOnCanvas
      }`}
      {...useWindowRow()}
    >
      <span className={`h-px flex-1 ${newDividerLine}`} />
      {children}
      <span className={`h-px flex-1 ${newDividerLine}`} />
    </li>
  );
}

function ActivityRow({
  author,
  first,
  issueKey,
  item,
  onPin,
  pinned,
}: {
  author: string;
  first: boolean;
  issueKey: string;
  item: Extract<ActivityItem, { kind: "event" }>;
  onPin: () => void;
  pinned: boolean;
}): ReactNode {
  return (
    <li
      className={`flex flex-wrap items-baseline gap-x-2 px-2 text-xs ${textMutedOnCanvas}`}
      data-event-seq={item.seq}
      {...useWindowRow()}
    >
      <span className="flex max-w-full min-w-0 shrink-0 items-baseline gap-x-2 whitespace-nowrap">
        <span className="min-w-0 truncate font-medium" title={author}>
          <AgentName actor={item.author} inline />
        </span>
        <span aria-hidden="true">·</span>
        <Timestamp at={item.at} />
      </span>
      <span
        className="min-w-48 flex-1 break-words"
        {...{ elementtiming: first ? "issue-panel-content" : undefined }}
      >
        <ActivityLine
          description={item.description}
          event={item.event}
          issueKey={issueKey}
          oneLine
        />
      </span>
      <PinButton label={pinned ? "Unpin" : "Pin"} onClick={onPin} pinned={pinned} quiet />
    </li>
  );
}

function activityQuery(issueKey: string) {
  return infiniteQueryOptions({
    initialPageParam: null as number | null,
    queryKey: ["events", issueKey],
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        issueKey,
        pageParam === null ? { limit: 200, order: "desc" } : { before: pageParam, limit: 200 }
      ),
    getNextPageParam: (page): number | null | undefined =>
      page.length >= 200 ? page.at(-1)?.seq : undefined,
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
}

export function ActivityTab({ issueKey, state }: ActivityTabProps): ReactNode {
  const queryClient = useQueryClient();
  const query = activityQuery(issueKey);
  const log = useInfiniteQuery(query);
  const read = usePageRead(query.queryKey, {
    data: log.data,
    error: log.error,
    fetchStatus: log.fetchStatus,
    refetch: retryPages(log, queryClient, query.queryKey),
  });
  const issueState = stateForIssue(state, issueKey);
  const events = useMemo(() => log.data?.pages.flat() ?? [], [log.data]);
  const agentText = useAgentText(events);
  const today = dateKey(new Date().toISOString());
  const items = useMemo(
    () =>
      buildActivityItems({
        events,
        lastReadSeq: issueState.last_read_seq,
        today,
      }),
    [events, issueState.last_read_seq, today]
  );
  const after = queryContinuation(queryClient, query, String, log, ONE_POPULATION);

  const togglePin = (eventId: number) =>
    writePin(queryClient, issueKey, (dismissed) => ({
      id: eventItemId({ id: eventId }),
      op: isPinnedEvent(dismissed, eventId) ? "unpin" : "pin",
    }));

  const section = useRef<HTMLElement>(null);
  const lastRowBeforeRead = useRef<number | undefined>(undefined);
  const olderPress = useRef<WritePress>(null);
  const pressOfOlder = usePressOfRead([nextPageRead(log)]);
  const markOlderPress = (control: HTMLButtonElement) => {
    armAcceptedPress(control);
    const press = pressOfWrite();
    olderPress.current = press;
    pressOfOlder.begin(press, pressWriteOut(press));
  };
  const hasOlder = after.cursor !== undefined;
  useLayoutEffect(() => {
    if (hasOlder) lastRowBeforeRead.current = events.at(-1)?.seq;
  }, [events, hasOlder]);
  const firstOlderPin = () => {
    const rows = [...(section.current?.querySelectorAll("[data-event-seq]") ?? [])];
    const at = rows.findIndex(
      (row) => Number(row.getAttribute("data-event-seq")) === lastRowBeforeRead.current
    );
    if (at < 0) return undefined;
    const clips = new Map<Element, boolean>();
    return rows
      .slice(at, at + 2)
      .reverse()
      .map((row) => focusableIn(row).at(-1))
      .find((pin) => pin !== undefined && inSightWhole(pin, clips));
  };
  useFocusLossOwner(section, () => {
    if (!pressLive(olderPress.current) || focusedOutOfSight()) return false;
    const pin = firstOlderPin();
    return pin !== undefined && focusNoScroll(pin);
  });
  const olderLeft = useFocusHandOff((control) =>
    section.current === null || causedByReader(control)
      ? undefined
      : (firstOlderPin() ?? ownStopOf(section.current))
  );

  if (read.kind === "loading") {
    return <p className={textMutedOnCanvas}>Loading activity…</p>;
  }
  if (read.replaced) {
    return <PageError message="Could not load the activity." reads={[read]} />;
  }

  const firstRow = items.find(
    (item) => item.kind !== "day-divider" && item.kind !== "unread-divider"
  )?.id;

  return (
    <section aria-label="Activity" className="flex min-h-[60dvh] flex-col gap-3 pb-8" ref={section}>
      <RefreshFailed
        drawn={failedRead(queryClient, query.queryKey)?.nextPage !== true}
        reads={[read]}
        what="the activity"
      />
      <RowWindow
        after={after}
        as="ol"
        estimate={(item) => (item.kind === "event" ? EVENT_ROW_PX : DIVIDER_ROW_PX)}
        gap={4}
        label="Issue activity"
        onPagePress={markOlderPress}
        pageControlRef={olderLeft}
        rowKey={(item) => item.id}
        rows={items}
        words={OLDER_ACTIVITY}
      >
        {(item) =>
          item.kind === "event" ? (
            <ActivityRow
              author={agentText.label(item.author)}
              first={item.id === firstRow}
              issueKey={issueKey}
              item={item}
              onPin={() => togglePin(item.event.id)}
              pinned={isPinnedEvent(issueState.dismissed ?? [], item.event.id)}
            />
          ) : (
            <ActivityDivider unread={item.kind === "unread-divider"}>
              {item.kind === "day-divider" ? item.label : "New since you last read"}
            </ActivityDivider>
          )
        }
      </RowWindow>
      {items.length === 0 ? (
        <p className={textMutedOnCanvas} {...{ elementtiming: "issue-panel-empty" }}>
          No activity yet.
        </p>
      ) : null}
    </section>
  );
}
