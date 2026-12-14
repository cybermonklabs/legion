import {
  type FetchQueryOptions,
  hashKey,
  type InfiniteData,
  type QueryKey,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useRef } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import type { DispatchEvent, DisplayTree } from "../../api/types";
import { PinButton } from "../../components/PinButton";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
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
import { fetchPinnedEvents } from "../margin/useMarginItems";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { EVENT_FRESH } from "../refs/reference-target";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { DETAILS_PART_ATTRIBUTE, useListPages } from "./details-leaves";
import { historyLogKey } from "./history-log";
import { useDetailsDrawn, useDetailsReadEffect, useMarginDrawerControls } from "./margin-slot";
import { DeletedLine, lineOrKindWord, useNodeLine } from "./node-line";
import { AdoptedRead, prepareQuery } from "./opening-reads";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS, NODE_TYPE_NAMES } from "./page-words";
import { ROW_LINK } from "./row-references";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

/**
 * The reader's pins, as links to what they pinned: each pinned ask, comment and message by its
 * first line, a link to its own address, which focuses its row in the outline, with its Unpin
 * beside it. A pin of what the outline draws no row for - a thread the history holds - links to
 * its address too, which opens the history at it, and an old pin of a handoff opens the history.
 * Each line of the history the reader pinned (`history-entries.tsx`'s Pin, an `event:<id>` pin)
 * is listed under them: who did it and what the line says, with a link that opens the history
 * and its Unpin. The pins are one list, drawn 20 at a time with Show more under them. The pin of
 * a row itself is the focused row's, in its facts (`FocusedNodeFacts.tsx`).
 *
 * The words come from the reads the outline and the history are drawn from, so the list costs
 * no request of its own for a pin they hold: each read here is the outline's, by its definition
 * (the asks' in `api/queries.ts`, the comments' and the messages' in `useIssueTree.ts`) and
 * with its options (`EVENT_FRESH`: kept fresh by events, never read again
 * by its age, and by a window focus only while its last read failed), so it shares the outline's
 * answer and is read again only when the outline's is. A pinned line of the history that the
 * history's own pages do not hold - an event that writes a post, which the history's read leaves
 * out, or one older than the pages read so far - is read by its id (`fetchPinnedEvents`), as the
 * margin's Pinned tab reads it. A cold opening starts that read beside the log rather than
 * waiting for its answer. A record's line is its
 * one line, as the outline draws a node's (`PinLine`), drawn whole, wrapping rather than cut.
 * Where a read has not answered, has failed, or holds no words for a pin - a handoff - the pin is
 * drawn by the page's word for its kind and never by its id. Until the reader's own state has
 * answered, which pins there are is not known: the section draws its heading alone, and says
 * None only once that state holds no pin.
 *
 * A comment or a message its author corrected carries its mark here as its row in the outline
 * does (INFRA-1523, R2 and R3), read from the same answer as its words: one its author deleted
 * is drawn as the deleted line (`node-line.tsx`'s `DeletedLine`), from the delete and never from
 * its words, its actor named as the page names an author, and stays a link to the post; one its
 * author edited says ` · edited` after its line (`EditedMark`), as a parent line in the outline
 * says it (`ParentLink`). A line of the history whose post its author edited since says
 * ` · edited` after the line (`EventEditedMark`), as the margin's Pinned tab says it; the line
 * of a deleted post's event already says who deleted it (`eventDescription`). Both marks are the
 * page's own words (`CONTROL_LABELS.post_deleted_by`, `CONTROL_LABELS.post_edited`), marked as
 * its chrome.
 */
export function IssuePins({
  dismissed,
  issueKey,
  openingReads,
}: {
  /** The reader's pins and dismissals of this issue (`UserIssueState.dismissed`), or
   *  `undefined` while the reader's state has not answered. */
  dismissed: readonly string[] | undefined;
  issueKey: string;
  /** The opening requests shared with History's conversation subscribers. */
  openingReads: Set<string>;
}): ReactNode {
  const queryClient = useQueryClient();
  const history = useDetailsDrawn("history");
  const active = useMarginDrawerControls() === undefined || history;
  const pins = useMemo(() => pinnedConversations([...(dismissed ?? [])]), [dismissed]);
  const eventPins = useMemo(() => pinnedEventIds([...(dismissed ?? [])]), [dismissed]);
  const queries = useMemo(
    () => ({
      asks: { ...issueAsksQuery(issueKey), ...EVENT_FRESH },
      comments: { ...issueCommentsQuery(issueKey), ...EVENT_FRESH },
      messages: { ...issueMessagesQuery(issueKey), ...EVENT_FRESH },
    }),
    [issueKey]
  );
  // Read-only observers draw the opening's answers. Keyed active readers below adopt those
  // requests or failures when History commits, without a second mount read.
  const asks = useQuery({ ...queries.asks, enabled: false });
  const comments = useQuery({ ...queries.comments, enabled: false });
  const messages = useQuery({ ...queries.messages, enabled: false });
  // The history's own filtered log, under its key (`IssueHistory.tsx`), which the history under
  // this list reads: watched here and never asked for, so a pinned line it holds is drawn from
  // its pages with no extra read.
  const log = useQuery<InfiniteData<DispatchEvent[]>>({
    enabled: false,
    queryKey: historyLogKey(issueKey),
  });
  const logEvents = useMemo(
    () => (eventPins.length === 0 ? [] : (log.data?.pages.flat() ?? [])),
    [eventPins.length, log.data]
  );
  const missingEventPins = eventPins.some(
    (eventId) => !logEvents.some((one) => String(one.id) === eventId)
  );
  const eventsQuery = useMemo(
    () => ({
      ...EVENT_FRESH,
      queryFn: () => fetchPinnedEvents(api.getIssueEvents.bind(api), issueKey, eventPins),
      queryKey: ["events", issueKey, "margin-pinned", eventPins],
    }),
    [eventPins, issueKey]
  );
  const fetchedEventPins = useQuery({ ...eventsQuery, enabled: false });
  useLayoutEffect(() => {
    // Preparing only builds queries. A press starts requests in its existing read-start task.
    if (pins.length > 0) {
      prepareQuery(queryClient, queries.asks);
      prepareQuery(queryClient, queries.comments);
      prepareQuery(queryClient, queries.messages);
    }
    if (missingEventPins) prepareQuery(queryClient, eventsQuery);
  }, [eventsQuery, missingEventPins, pins.length, queries, queryClient]);
  useDetailsReadEffect((drawer, drawn) => {
    if (drawer?.open !== true) openingReads.clear();
    if (drawer?.pressed !== true || !drawer.open || !drawer.readsReady || drawn !== 0) return;
    const start = <TData, TQueryKey extends QueryKey>(
      query: FetchQueryOptions<TData, Error, TData, TQueryKey>
    ) => {
      const hash = hashKey(query.queryKey);
      if (openingReads.has(hash)) return;
      openingReads.add(hash);
      drawer.holdRead?.("history", queryClient.prefetchQuery(query));
    };
    if (pins.length > 0) {
      start(queries.asks);
      start(queries.comments);
      start(queries.messages);
    }
    if (missingEventPins) start(eventsQuery);
  });
  const events =
    fetchedEventPins.data === undefined ? logEvents : [...logEvents, ...fetchedEventPins.data];
  /** The record a pin names, as the read that holds it answered it: its text as stored, the
   *  server's reading of it, and for a comment or a message its author's corrections of it
   *  (`edited_at`, `deleted_at`, `deleted_by`), which its line is marked by. None where that read
   *  has not answered or holds no such record, and for a handoff, whose words no read here
   *  holds. */
  const pinRecord = (kind: ConversationPinKind, id: string): PinnedRecord | undefined => {
    if (kind === "ask") {
      const ask = asks.data?.find((one) => one.id === id);
      return ask === undefined
        ? undefined
        : { deleted: null, edited: null, text: ask.question, tree: ask.question_tree };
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
          deleted: postDeletion(post),
          edited: post.edited_at,
          text: post.body,
          tree: post.body_tree,
        };
  };
  // The pins are one list, 20 at a time with Show more under them (`useListPages`): the pins of
  // asks, comments and messages first, and the history's lines after them.
  const pages = useListPages<HTMLUListElement>();
  const drawnPins = pins.slice(0, pages.drawn);
  const drawnEventPins = eventPins.slice(0, Math.max(0, pages.drawn - pins.length));
  const heading = useRef<HTMLHeadingElement>(null);
  // An Unpin takes its pin's row away, and the focus with it: once the list is drawn without
  // that row, the focus goes to the pin drawn in its place - the next pin, or the first of the
  // next page where the row was the last one drawn - else the one before, else the section's
  // heading, rather than falling to the page. A reader who has put the focus elsewhere by then
  // keeps it there. Every row holds its pin's link as a child of its own; an event pin's actor is
  // a link further in, inside its line.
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
    <section
      aria-label={CONTROL_LABELS.pinned}
      data-testid="issue-pins"
      {...{ [DETAILS_PART_ATTRIBUTE]: "pins" }}
    >
      {active && pins.length > 0 ? (
        <>
          <AdoptedRead key={`asks:${issueKey}`} openingReads={openingReads} query={queries.asks} />
          <AdoptedRead
            key={`comments:${issueKey}`}
            openingReads={openingReads}
            query={queries.comments}
          />
          <AdoptedRead
            key={`messages:${issueKey}`}
            openingReads={openingReads}
            query={queries.messages}
          />
        </>
      ) : null}
      {active && missingEventPins ? (
        <AdoptedRead
          key={hashKey(eventsQuery.queryKey)}
          openingReads={openingReads}
          query={eventsQuery}
        />
      ) : null}
      <h2
        className={`text-sm font-semibold outline-none ${pageInkText}`}
        ref={heading}
        tabIndex={-1}
        {...pageChrome}
      >
        {CONTROL_LABELS.pinned}
      </h2>
      {dismissed === undefined ? null : pins.length + eventPins.length === 0 ? (
        <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
          {CONTROL_LABELS.none}
        </p>
      ) : (
        <>
          <ul className="mt-1 flex min-w-0 flex-col gap-0.5" ref={pages.list}>
            {drawnPins.map((pin) => {
              const id = conversationItemId(pin.kind, pin.id);
              const record = pinRecord(pin.kind, pin.id);
              return (
                <li className="flex min-w-0 items-center gap-2 text-sm" data-pin={id} key={id}>
                  <Link
                    className={`min-w-0 flex-1 [overflow-wrap:anywhere] ${link}`}
                    to={
                      pin.kind === "handoff"
                        ? buildIssuePath({ key: issueKey, kind: "activity" })
                        : buildIssuePath({ id: pin.id, key: issueKey, kind: pin.kind })
                    }
                  >
                    {/* Where no read holds the record - its read has not answered or has failed,
                        or it is a handoff, whose words no read here holds - there are no words to
                        wait on, so the pin is drawn by the page's word for its kind at once. */}
                    {record?.deleted != null ? (
                      <DeletedLine deleted={record.deleted} />
                    ) : record === undefined ? (
                      <span {...pageChrome}>{NODE_TYPE_NAMES[pin.kind]}</span>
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
              // A press draws the words in the history's commit, not in one of their own before
              // it, whichever of the reads that hold them answers first.
              const event = active ? events.find((one) => String(one.id) === eventId) : undefined;
              return (
                <li className="flex min-w-0 items-center gap-2 text-sm" data-pin={id} key={id}>
                  {event === undefined ? null : (
                    <span className={`min-w-0 flex-1 [overflow-wrap:anywhere] ${pageMutedText}`}>
                      <span data-node-words="" {...authorText}>
                        <SentenceParts
                          parts={[{ actor: event.actor }, " ", ...eventDescription(event)]}
                        />
                      </span>
                      {/* ` · edited` is the page's own word, as a row's edited mark is. */}
                      <span {...pageChrome}>
                        <EventEditedMark event={event} />
                      </span>
                    </span>
                  )}
                  <Link
                    className={`${event === undefined ? "min-w-0 flex-1" : "shrink-0"} ${link}`}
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
          {pages.more(pins.length + eventPins.length, undefined, "mt-1")}
        </>
      )}
    </section>
  );
}

/** A pinned record's text as stored, the server's reading of it where the read sent one, and a
 *  comment's or a message's corrections: its delete and when it was last edited, none for an
 *  ask. */
interface PinnedRecord {
  readonly deleted: PostDeletion | null;
  readonly edited: string | null | undefined;
  readonly text: string;
  readonly tree: DisplayTree | undefined;
}

/** A pin's line: its record's one line, as the outline draws a node's (`node-line.tsx`'s
 *  `useNodeLine`) - its first line, projected from the server's reading of its text where the
 *  read sent one and from its text as stored otherwise, each reference in it read as its
 *  target's name, and cut by R1's first-line rule - with the record as the source its references
 *  are read against. Nothing of it until the projection has answered, and the page's word for
 *  the pin's kind where the line holds no words. A pin no read holds the record of is drawn by
 *  `IssuePins` itself, so the projection runs only for a record there is. */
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
  const { line, reads } = useNodeLine(
    {
      id,
      source: textSourceOf(textSourceKind(kind), id, issueKey),
      text: record.text,
      tree: record.tree,
      type: kind,
    },
    { surface: "issue-pin" }
  );
  return (
    <>
      {reads}
      <span {...(line === "" ? pageChrome : authorText)}>{lineOrKindWord(line, kind)}</span>
    </>
  );
}
