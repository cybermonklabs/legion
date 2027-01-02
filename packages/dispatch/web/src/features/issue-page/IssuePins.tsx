import type { Actor, DispatchEvent, DisplayTree } from "@legion/contracts";
import { WITHHELD_EVENT_TYPE } from "@legion/contracts/dispatch-api-constants";
import { type InfiniteData, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef } from "react";
import { Link } from "react-router-dom";
import { issueAsksQuery } from "../../api/queries";
import type { PinnedItemV2 } from "../../api/types";
import { LoadingLine } from "../../components/LoadingLine";
import { PinButton } from "../../components/PinButton";
import { ListMoreControl } from "../../components/ShowMore";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { shownEvents } from "../activity/activity-model";
import { EventEditedMark } from "../activity/EventBody";
import { SentenceParts } from "../activity/SentenceParts";
import { eventDescription } from "../issue/event-description";
import { writePin } from "../issue/pin-write";
import {
  type ConversationPinKind,
  conversationItemId,
  eventItemId,
  pinnedConversations,
  pinnedEventIds,
} from "../issue/pins";
import { pinnedEventQueries } from "../margin/useMarginItems";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { EVENT_FRESH } from "../refs/reference-queries";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { useListPages } from "./details-leaves";
import { historyLogKey } from "./history-log";
import { DeletedLine, renderNodeLineName, useNodeLine } from "./node-line";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, NODE_TYPE_NAMES } from "./page-words";
import { ROW_LINK } from "./row-references";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

const PIN_WORDS = "min-w-0 flex-1 [overflow-wrap:anywhere]";

export function IssuePins({
  issueKey,
  pinnedItems,
}: {
  issueKey: string;
  pinnedItems: readonly PinnedItemV2[] | undefined;
}): ReactNode {
  const queryClient = useQueryClient();
  const items = pinnedItems ?? [];
  const eventPins = pinnedEventIds(items);
  const reading = items.length > eventPins.length;
  const asks = useQuery({ ...issueAsksQuery(issueKey), ...EVENT_FRESH, enabled: reading });
  const comments = useQuery({ ...issueCommentsQuery(issueKey), ...EVENT_FRESH, enabled: reading });
  const messages = useQuery({ ...issueMessagesQuery(issueKey), ...EVENT_FRESH, enabled: reading });
  const pins = pinnedConversations(items, messages.data);
  const log = useQuery<InfiniteData<DispatchEvent[]>>({
    enabled: false,
    queryKey: historyLogKey(issueKey),
  });
  const logEvents = eventPins.length === 0 ? [] : (log.data?.pages.flat() ?? []);
  const missingEventPins =
    log.data === undefined
      ? []
      : eventPins.filter((eventId) => !logEvents.some((one) => String(one.id) === eventId));
  const fetchedEventPins = useQueries({
    queries:
      missingEventPins.length > 0
        ? pinnedEventQueries(issueKey, eventPins).map((query) => ({ ...EVENT_FRESH, ...query }))
        : [],
    combine: (reads) => ({
      events: reads.flatMap(({ data }) => data ?? []),
      fetching: reads.some(({ isFetching }) => isFetching),
    }),
  });
  const readEvents = [...logEvents, ...fetchedEventPins.events];
  const events = shownEvents(readEvents);
  const withheld = new Set(
    readEvents
      .filter((one) => (one.type as string) === WITHHELD_EVENT_TYPE)
      .map((one) => String(one.id))
  );
  const eventsReading = log.isFetching || fetchedEventPins.fetching;
  const pinRecord = (kind: ConversationPinKind, id: string): PinnedRecord | undefined => {
    if (kind === "ask") {
      const ask = asks.data?.find((one) => one.id === id);
      return ask === undefined
        ? undefined
        : {
            deleted: null,
            edited: null,
            questionDocument: ask.question_document,
            text: ask.question,
            tree: ask.question_tree,
          };
    }
    const post =
      kind === "comment"
        ? comments.data?.find((one) => one.id === id)
        : kind === "message"
          ? (messages.data ?? [])
              .flatMap((thread) => [thread.message, ...(thread.replies ?? [])])
              .find((one) => one.id === id)
          : undefined;
    return post === undefined
      ? undefined
      : {
          authorKind: post.author.kind,
          deleted: postDeletion(post),
          edited: post.edited_at,
          questionDocument: post.question_document,
          text: post.body,
          tree: post.body_tree,
        };
  };
  const pages = useListPages<HTMLUListElement>();
  const drawnPins = pins.slice(0, pages.drawn);
  const drawnEventPins = eventPins.slice(0, Math.max(0, pages.drawn - pins.length));
  const heading = useRef<HTMLHeadingElement>(null);
  const unpinned = useRef<{ readonly at: number; readonly id: string } | null>(null);
  const unpin = (id: string) => {
    const rows = [...(pages.list.current?.children ?? [])];
    unpinned.current = {
      at: rows.findIndex((row) => row instanceof HTMLElement && row.dataset.pin === id),
      id,
    };
    writePin(queryClient, issueKey, { id, op: "unpin" });
  };
  useLayoutEffect(() => {
    const press = unpinned.current;
    if (press === null) return;
    const rows = [...(pages.list.current?.children ?? [])];
    if (rows.some((row) => row instanceof HTMLElement && row.dataset.pin === press.id)) return;
    unpinned.current = null;
    const active = document.activeElement;
    if (active !== null && active !== document.body) return;
    const neighbour = rows[press.at] ?? (press.at > 0 ? rows[press.at - 1] : undefined);
    const next = [...(neighbour?.children ?? [])].find(
      (child) => child instanceof HTMLAnchorElement
    );
    (next ?? heading.current)?.focus();
  });
  const link = `dispatch-inline-link ${ROW_LINK} ${pageInkText}`;
  return (
    <section aria-label={CONTROL_LABELS.pinned} data-testid="issue-pins">
      <h2
        className={`text-sm font-semibold outline-none ${pageInkText}`}
        ref={heading}
        tabIndex={-1}
        {...pageChrome}
      >
        {CONTROL_LABELS.pinned}
      </h2>
      {pinnedItems === undefined ? null : pins.length + eventPins.length === 0 ? (
        <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
          {CONTROL_LABELS.none}
        </p>
      ) : (
        <>
          <ul className="mt-1 flex min-w-0 flex-col gap-1" ref={pages.list}>
            {drawnPins.map((pin) => {
              const id = conversationItemId(pin.kind, pin.id);
              const record = pinRecord(pin.kind, pin.id);
              const kindUnread =
                pin.kind === "comment" && record === undefined && messages.data === undefined;
              return (
                <li className="flex min-w-0 items-center gap-2 text-sm" data-pin={id} key={id}>
                  <Link
                    className={`min-w-0 flex-1 [overflow-wrap:anywhere] ${link}`}
                    to={
                      pin.kind === "handoff" || kindUnread
                        ? buildIssuePath({ key: issueKey, kind: "activity" })
                        : buildIssuePath({ id: pin.id, key: issueKey, kind: pin.kind })
                    }
                  >
                    {}
                    {record?.deleted != null ? (
                      <DeletedLine deleted={record.deleted} />
                    ) : record === undefined ? (
                      <span {...pageChrome}>
                        {kindUnread ? CONTROL_LABELS.history : NODE_TYPE_NAMES[pin.kind]}
                      </span>
                    ) : (
                      <>
                        <PinLine id={pin.id} issueKey={issueKey} kind={pin.kind} record={record} />
                        <EditedMark at={record.edited} marks={pageChrome} />
                      </>
                    )}
                  </Link>
                  <PinButton label={CONTROL_LABELS.unpin} onClick={() => unpin(id)} pinned quiet />
                </li>
              );
            })}
            {drawnEventPins.map((eventId) => {
              const id = eventItemId({ id: Number(eventId) });
              const event = events.find((one) => String(one.id) === eventId);
              const unread = withheld.has(eventId)
                ? "withheld"
                : eventsReading
                  ? "loading"
                  : undefined;
              return (
                <li className="flex min-w-0 items-center gap-2 text-sm" data-pin={id} key={id}>
                  {event === undefined ? (
                    unread === "withheld" ? (
                      <span className={`${PIN_WORDS} ${pageQuietText}`} {...pageChrome}>
                        {ANSWER_LINES.pin_event_withheld}
                      </span>
                    ) : unread === "loading" ? (
                      <LoadingLine className={PIN_WORDS} tone="quiet" {...pageChrome}>
                        {ANSWER_LINES.pin_event_loading}
                      </LoadingLine>
                    ) : null
                  ) : (
                    <span className={`${PIN_WORDS} ${pageMutedText}`}>
                      <span data-node-words="" {...authorText}>
                        <SentenceParts
                          parts={[{ actor: event.actor }, " ", ...eventDescription(event)]}
                        />
                      </span>
                      {}
                      <span {...pageChrome}>
                        <EventEditedMark event={event} />
                      </span>
                    </span>
                  )}
                  <Link
                    className={`${event === undefined && unread === undefined ? "min-w-0 flex-1" : "shrink-0"} ${link}`}
                    to={buildIssuePath({ key: issueKey, kind: "activity" })}
                    {...pageChrome}
                  >
                    {CONTROL_LABELS.history}
                  </Link>
                  <PinButton label={CONTROL_LABELS.unpin} onClick={() => unpin(id)} pinned quiet />
                </li>
              );
            })}
          </ul>
          <ListMoreControl className="mt-1" more={pages.more(pins.length + eventPins.length)} />
        </>
      )}
    </section>
  );
}

interface PinnedRecord {
  readonly authorKind?: Actor["kind"];
  readonly deleted: PostDeletion | null;
  readonly edited: string | null | undefined;
  readonly questionDocument: string | null | undefined;
  readonly text: string;
  readonly tree: DisplayTree | undefined;
}

function PinLine({
  id,
  issueKey,
  kind,
  record,
}: {
  id: string;
  issueKey: string;
  kind: ConversationPinKind;
  record: PinnedRecord;
}): ReactNode {
  const title = useNodeLine(
    {
      id,
      source: textSourceOf(
        textSourceKind(kind),
        id,
        issueKey,
        record.questionDocument,
        record.authorKind
      ),
      text: record.text,
      tree: record.tree,
      type: kind,
    },
    { surface: "issue-pin" }
  );
  return (
    <>
      {title.reads}
      <span {...(title.line === "" ? pageChrome : authorText)}>
        {renderNodeLineName(title, kind)}
      </span>
    </>
  );
}
