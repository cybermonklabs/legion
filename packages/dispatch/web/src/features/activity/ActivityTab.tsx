import { Button, Row, RowActions, RowGrid, RowMetadata, RowWords, Tooltip } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import { ViewportAnchor } from "@legion/design/shell/ViewportAnchor";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import { dangerText, linkText } from "@legion/design/theme/shell-classes";
import { replaceEqualDeep, useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo, useRef } from "react";
import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import type { UserState } from "../../api/types";
import { PinIcon } from "../../components/PinButton";
import { newDividerLine } from "../../theme/classes";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { AgentName, useAgentText } from "../refs/AgentName";
import { isSessionActor, sessionIdTooltip } from "../refs/SessionName";
import { Timestamp } from "../refs/Timestamp";
import { ActivityLine } from "./ActivityLine";
import { buildActivityItems, dateKey } from "./activity-model";

interface ActivityTabProps {
  issueKey: string;
  state: UserState | undefined;
}

/**
 * The issue's whole event history: every event one line, newest first, broken by day and by the
 * reader's unread watermark. It writes no read mark - the Conversation is `last_read_seq`'s only
 * writer, so the watermark this draws has exactly one author - and it offers no composer and no
 * filters: this is the record, not a place to write.
 */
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
    // A page can hold more than the server's 200 once streamed events sit above a full response
    // (mergeEventPages, prependEventToLog); it is still a full page with older events beneath it.
    getNextPageParam: (page) => (page.length >= 200 ? page.at(-1)?.seq : undefined),
    // The feed (api/event-feed.ts) prepends events as they are published; a refetch whose read
    // predates one of them must not take it back.
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
  const issueState = stateForIssue(state, issueKey);
  const events = useMemo(() => log.data?.pages.flat() ?? [], [log.data]);
  // Each row's author is an `AgentName`, which reads the agent registry itself; the text form
  // here names the author in the row's `title` from what that read has cached.
  const agentText = useAgentText();
  const tooltips = useTooltips();
  const authorOwners = useRef(new Map<string, { current: HTMLElement | null }>());
  const authorOwner = (id: string) => {
    let owner = authorOwners.current.get(id);
    if (owner === undefined) {
      owner = { current: null };
      authorOwners.current.set(id, owner);
    }
    return owner;
  };
  // The day the reader is in, recomputed every render so a midnight rollover moves the `Today`
  // label; the model itself is rebuilt only when one of its inputs changes, since building it
  // copies, sorts, describes and re-walks the whole history.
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

  if (log.isPending) {
    return <p className={textMutedOnCanvas}>Loading activity…</p>;
  }
  if (log.isError) {
    return <p className={dangerText}>Could not load the activity.</p>;
  }

  // The stream prepends each published event to the front of page 0 (`prependEventToLog`) and
  // this list is newest first, so an arrival pushes every row below it down. The anchor holds
  // the row the reader is on - each row carries its own `data-event-seq` - where it was.
  return (
    <ViewportAnchor
      as="section"
      className="flex min-h-[60dvh] flex-col gap-3 pb-8"
      item="data-event-seq"
      label="Activity"
    >
      <ol aria-label="Issue activity" className="flex flex-col gap-1">
        {items.map((item) => {
          if (item.kind === "day-divider" || item.kind === "unread-divider") {
            const label = item.kind === "day-divider" ? item.label : "New since you last read";
            return (
              // A labelled list item, not a `role="separator"`: the role took the item out of
              // the list while it stayed a child of the `<ol>`, which is a list element with a
              // child that is no list item (axe's `list`, serious). The label is what a reader
              // hears, and `e2e/activity.e2e.ts` finds the dividers by it.
              <li
                aria-label={label}
                className={`my-2 flex items-center gap-3 type-meta font-semibold tracking-wide uppercase ${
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
          const pinLabel = pinned ? "Unpin" : "Pin";
          // An untitled session's link has its own full-id tooltip; it cannot own this one too.
          const authorStop =
            tooltips &&
            author.trim() !== "" &&
            (!isSessionActor(item.author) ||
              sessionIdTooltip(
                agentText.sessionText(item.author.id, item.author.origin?.session_title),
                item.author.id
              ) !== undefined);
          return (
            <li
              className={`px-2 type-meta ${textMutedOnCanvas}`}
              data-event-seq={item.seq}
              key={item.id}
            >
              <Row>
                <RowGrid>
                  {/* Who and when are one group that never breaks, so the time never wraps
                      alone when the author takes most of the line. The author truncates inside
                      it, with the full label on hover - a live session title can be a whole
                      sentence. */}
                  <RowMetadata>
                    <span className="flex max-w-full min-w-0 items-baseline gap-x-2 whitespace-nowrap">
                      <Tooltip content={author} keepTrigger keyboardOwner={authorOwner(item.id)}>
                        {/* biome-ignore lint/a11y/noNoninteractiveTabindex: plain authors have no control, and an untitled session's link already owns its full-id tooltip. */}
                        <span
                          className="min-w-0 truncate font-medium"
                          ref={(node) => {
                            authorOwner(item.id).current = authorStop
                              ? node
                              : (node?.querySelector<HTMLElement>(
                                  "[data-agent-name]:not([data-agent-fallback]) a[href]"
                                ) ?? null);
                          }}
                          tabIndex={authorStop ? 0 : undefined}
                        >
                          <AgentName actor={item.author} inline />
                        </span>
                      </Tooltip>
                      <span aria-hidden="true">·</span>
                      <Timestamp at={item.at} ownStop />
                    </span>
                  </RowMetadata>
                  <RowWords className="break-words">
                    <ActivityLine
                      description={item.description}
                      event={item.event}
                      issueKey={issueKey}
                      oneLine
                    />
                  </RowWords>
                  <RowActions>
                    <Tooltip content={pinLabel}>
                      <Button
                        aria-label={pinLabel}
                        aria-pressed={pinned}
                        className="flex min-h-[var(--size-touch-target)] min-w-[var(--size-touch-target)] shrink-0 items-center justify-center rounded-control"
                        iconOnly
                        onPress={() => togglePin(item.event.id)}
                        variant={pinned ? "primary" : "ghost"}
                      >
                        <PinIcon pinned={pinned} />
                      </Button>
                    </Tooltip>
                  </RowActions>
                </RowGrid>
              </Row>
            </li>
          );
        })}
      </ol>
      {items.length === 0 ? <p className={textMutedOnCanvas}>No activity yet.</p> : null}
      {log.hasNextPage ? (
        <div className="flex items-center justify-center">
          <Button pending={log.isFetchingNextPage} onPress={() => void log.fetchNextPage()}>
            {log.isFetchingNextPage ? "Loading…" : "Load older"}
          </Button>
        </div>
      ) : null}
    </ViewportAnchor>
  );
}
