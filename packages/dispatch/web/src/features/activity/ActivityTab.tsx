import { replaceEqualDeep, useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import type { UserState } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { useKept, whileShown } from "../../components/kept";
import { PinButton } from "../../components/PinButton";
import { newDividerLine, textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  linkText,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../theme/shell-classes";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { AgentName, useAgentText } from "../refs/AgentName";
import { Timestamp } from "../refs/Timestamp";
import { ViewportAnchor } from "../shell/ViewportAnchor";
import { ActivityLine } from "./ActivityLine";
import { buildActivityItems, dateKey, dividesEvents } from "./activity-model";

interface ActivityTabProps {
  issueKey: string;
  state: UserState | undefined;
}

/**
 * The issue's whole event history: every event one line, newest first, broken by day and by the
 * reader's unread watermark. It writes no read mark - the Conversation is `last_read_seq`'s only
 * writer, so the watermark this draws has exactly one author - and it offers no composer and no
 * filters: this is the record, not a place to write.
 *
 * The issue page keeps this tab mounted, hidden, beside the Conversation once the reader has
 * opened it, and the Conversation's read mark moves the watermark while the reader may be typing
 * in one of its boxes. So the unread divider, once drawn, stays where the watermark last put it,
 * hidden while the watermark divides no events (`components/kept.tsx`).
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
  // The day the reader is in, recomputed every render so a midnight rollover moves the `Today`
  // label; the model itself is rebuilt only when one of its inputs changes, since building it
  // copies, sorts, describes and re-walks the whole history.
  const today = dateKey(new Date().toISOString());
  const lastReadSeq = issueState.last_read_seq;
  const divides = useMemo(() => dividesEvents(events, lastReadSeq), [events, lastReadSeq]);
  // The watermark the divider is placed by: the reader's own while it divides the events, else
  // the last one that did, under which the divider is drawn hidden.
  const divided = useKept(divides ? lastReadSeq : undefined);
  const dividedAt = divided?.value ?? lastReadSeq;
  const items = useMemo(
    () => buildActivityItems({ events, lastReadSeq: dividedAt, today }),
    [dividedAt, events, today]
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
      className="flex min-h-[60dvh] flex-col gap-3 pb-16"
      item="data-event-seq"
      label="Activity"
    >
      <ol aria-label="Issue activity" className="flex flex-col gap-1">
        {items.map((item) => {
          if (item.kind === "day-divider") {
            return (
              <li
                aria-label={item.label}
                className={`${DIVIDER} ${textMutedOnCanvas}`}
                key={item.id}
              >
                <DividerWords label={item.label} />
              </li>
            );
          }
          if (item.kind === "unread-divider") {
            // Only a watermark `divided` keeps places this divider, so it is there.
            return divided === undefined ? null : (
              <li
                className={`${DIVIDER} ${linkText}`}
                hidden={divided.hidden}
                key={item.id}
                {...whileShown(divided, { "aria-label": UNREAD_DIVIDER })}
              >
                <DividerWords label={UNREAD_DIVIDER} />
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
              {/* Who and when are one group that never breaks, so the time never wraps alone to
                  the start of the next row when the author takes most of the line. The author
                  truncates inside it, with the full label on hover - a live session title can
                  be a whole sentence - and only the description wraps, with a floor so it
                  wraps as prose rather than one word per line. */}
              <span className="flex max-w-full min-w-0 shrink-0 items-baseline gap-x-2 whitespace-nowrap">
                <span className="min-w-0 truncate font-medium" title={author}>
                  <AgentName actor={item.author} inline />
                </span>
                <span aria-hidden="true">·</span>
                <Timestamp at={item.at} />
              </span>
              <span className="min-w-48 flex-1 break-words">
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
      {items.length === 0 ? <p className={textMutedOnCanvas}>No activity yet.</p> : null}
      {log.hasNextPage ? (
        <div className="flex items-center justify-center">
          <button
            className={`min-h-11 rounded-lg px-3 text-sm font-medium refused:cursor-not-allowed ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`}
            {...heldPress(log.isFetchingNextPage, () => void log.fetchNextPage())}
            type="button"
          >
            {log.isFetchingNextPage ? "Loading…" : "Load older"}
          </button>
        </div>
      ) : null}
    </ViewportAnchor>
  );
}

/** A divider's look. A divider is a labelled list item, not a `role="separator"`: the role took the
 *  item out of the list while it stayed a child of the `<ol>`, which is a list element with a child
 *  that is no list item (axe's `list`, serious). The label is what a reader hears, and
 *  `e2e/activity.e2e.ts` finds the dividers by it. */
const DIVIDER = "my-2 flex items-center gap-3 text-xs font-semibold tracking-wide uppercase";

/** What the unread divider says. */
const UNREAD_DIVIDER = "New since you last read";

/** A divider's words between its two rules. */
function DividerWords({ label }: { label: string }): ReactNode {
  return (
    <>
      <span className={`h-px flex-1 ${newDividerLine}`} />
      {label}
      <span className={`h-px flex-1 ${newDividerLine}`} />
    </>
  );
}
