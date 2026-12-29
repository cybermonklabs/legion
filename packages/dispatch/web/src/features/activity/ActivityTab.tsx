import { Button } from "@legion/design/ui";
import { replaceEqualDeep, useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo, useRef } from "react";

import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import { usePageRead } from "../../api/page-error";
import type { UserState } from "../../api/types";
import {
  focusableIn,
  focusedOutOfSight,
  focusNoScroll,
  inSightWhole,
  pressLive,
  pressOfWrite,
  useFocusLossOwner,
  type WritePress,
} from "../../components/focus-place";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { PinButton } from "../../components/PinButton";
import { RefreshFailed } from "../../components/RefreshFailed";
import { nextPageRead, retryPages, useReadButton } from "../../components/read-button";
import { newDividerLine, textMutedOnCanvas } from "../../theme/classes";
import { linkText } from "../../theme/shell-classes";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { AgentName, useAgentText } from "../refs/AgentName";
import { ViewportAnchor } from "../shell/ViewportAnchor";
import { ActivityLine } from "./ActivityLine";
import { buildActivityItems, dateKey } from "./activity-model";

interface ActivityTabProps {
  issueKey: string;
  state: UserState | undefined;
}

export function ActivityTab({ issueKey, state }: ActivityTabProps): ReactNode {
  const queryClient = useQueryClient();
  const log = useInfiniteQuery({
    initialPageParam: null as number | null,
    queryKey: ["events", issueKey],
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        issueKey,
        pageParam === null ? { limit: 200, order: "desc" } : { before: pageParam, limit: 200 }
      ),
    getNextPageParam: (page) => (page.length >= 200 ? page.at(-1)?.seq : undefined),
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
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

  const togglePin = (eventId: number) =>
    writePin(queryClient, issueKey, (dismissed) => ({
      id: eventItemId({ id: eventId }),
      op: isPinnedEvent(dismissed, eventId) ? "unpin" : "pin",
    }));

  const section = useRef<HTMLElement>(null);
  const lastRowAtPress = useRef<Element | null>(null);
  const olderPress = useRef<WritePress>(null);
  const drawnRows = () => [...(section.current?.querySelectorAll("[data-event-seq]") ?? [])];
  const loadOlder = () => {
    lastRowAtPress.current = drawnRows().at(-1) ?? null;
    olderPress.current = pressOfWrite();
    void log.fetchNextPage();
  };
  useFocusLossOwner(section, () => {
    if (lastRowAtPress.current === null || !pressLive(olderPress.current) || focusedOutOfSight()) {
      return false;
    }
    const rows = drawnRows();
    const at = rows.indexOf(lastRowAtPress.current);
    if (at < 0) return false;
    const clips = new Map<Element, boolean>();
    return rows
      .slice(at, at + 2)
      .reverse()
      .some((row) => {
        const pin = focusableIn(row).at(-1);
        return pin !== undefined && inSightWhole(pin, clips) && focusNoScroll(pin);
      });
  });

  const read = usePageRead(["events", issueKey], {
    data: log.data,
    error: log.error,
    fetchStatus: log.fetchStatus,
    refetch: retryPages(log, queryClient, ["events", issueKey]),
  });
  const older = useReadButton({
    reads: [nextPageRead(log)],
    start: loadOlder,
    words: { busy: "Loading…", idle: "Load older" },
  });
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
    <ViewportAnchor
      as="section"
      className="flex min-h-[60dvh] flex-col gap-3 pb-16"
      item="data-event-seq"
      label="Activity"
      rootRef={section}
    >
      <RefreshFailed reads={[read]} what="the activity" />
      <ol aria-label="Issue activity" className="flex flex-col gap-1">
        {items.map((item) => {
          if (item.kind === "day-divider" || item.kind === "unread-divider") {
            const label = item.kind === "day-divider" ? item.label : "New since you last read";
            return (
              <li
                aria-label={label}
                className={`my-2 flex items-center gap-3 text-xs font-semibold ${
                  item.kind === "unread-divider" ? linkText : textMutedOnCanvas
                }`}
                key={item.id}
              >
                <span className={`h-px flex-1 ${newDividerLine}`} />
                {label}
                <span className={`h-px flex-1 ${newDividerLine}`} />
              </li>
            );
          }

          const author = agentText.label(item.author);
          const pinned = isPinnedEvent(issueState.dismissed ?? [], item.event.id);
          return (
            <li
              className={`flex flex-wrap items-baseline gap-x-2 px-2 text-xs ${textMutedOnCanvas}`}
              data-event-seq={item.seq}
              key={item.id}
            >
              {}
              <span className="flex max-w-full min-w-0 shrink-0 items-baseline gap-x-2 whitespace-nowrap">
                <span className="min-w-0 truncate font-medium" title={author}>
                  <AgentName actor={item.author} inline />
                </span>
                <span aria-hidden="true">·</span>
                <Timestamp at={item.at} />
              </span>
              <span
                className="min-w-48 flex-1 break-words"
                {...{ elementtiming: item.id === firstRow ? "issue-panel-content" : undefined }}
              >
                <ActivityLine
                  description={item.description}
                  event={item.event}
                  issueKey={issueKey}
                  oneLine
                />
              </span>
              <PinButton
                label={pinned ? "Unpin" : "Pin"}
                onClick={() => togglePin(item.event.id)}
                pinned={pinned}
                quiet
              />
            </li>
          );
        })}
      </ol>
      {items.length === 0 ? (
        <p className={textMutedOnCanvas} {...{ elementtiming: "issue-panel-empty" }}>
          No activity yet.
        </p>
      ) : null}
      {log.hasNextPage ? (
        <div className="flex items-center justify-center">
          <Button {...older.props} pending={older.out}>
            {older.label}
          </Button>
        </div>
      ) : null}
    </ViewportAnchor>
  );
}
