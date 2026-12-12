import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { InboxRow, MyReplyRow } from "../../api/types";
import { linkHoverText, linkText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import { AgentName } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { isPlainClick } from "../refs/picture-lightbox";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { textSourceOf } from "../refs/text-references";
import { askOwnerPath, inboxAskOwner } from "./AskOwnerLink";
import { formatAskAge } from "./ask-age";
import { type InboxRowProps, InboxRowShell, type ShortRowProps } from "./InboxRowShell";
import {
  type AnsweredAsk,
  rowApprovalGate,
  rowAuthor,
  rowId,
  rowLastActivityAt,
  rowPriority,
  rowUrgency,
  threadOwner,
} from "./list-row";
import { AnsweredMarkCheckbox, AskMarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
import { RowApprovalMark, RowPriorityTag, RowStatusMark, RowUrgencyColumn } from "./RowMarks";
import {
  AnsweredQuestion,
  INBOX_CONTENT_TIMING,
  ownerPlace,
  placeWords,
  type RowPlace,
  ThreadReplyLine,
} from "./RowParts";
import { UnreadMark } from "./ThreadTitle";

/**
 * A row of the phone layout, below the split width (spec R9; the panels design, 18.2): one
 * compact row of 56 px, with no gap to the row above, in two named lines in this order:
 *
 * - Line one, **Head**: the mark checkbox, as `main` draws it; who wrote; the issue's status mark
 *   with no word and its key, never cut, or the project document's name in the key's place and no
 *   status mark (an Agent row has neither); the priority in a 36 px column; and the urgency's
 *   word, for every urgency, in a 64 px column. Who wrote and a project document's name are the
 *   parts that shorten, each ending in an ellipsis, the name to no less than 64 px
 *   (`placeWords`). Who wrote keeps its whole name in the row's accessibility tree, since a
 *   finger has no hover to show a tooltip, and a pointer still gets it as the name's tooltip;
 *   the document's name keeps it in the key's words. The columns after the name keep their width
 *   whether or not the row wears their mark, so every key, priority and urgency stands at one x
 *   down the list.
 * - Line two, under the name (`pl-6`): the approval mark as words where the item's read carries
 *   one, one line of the item's text ending in an ellipsis, and the age at the line's end - the
 *   one part line one has no room for at 390 px with every other part whole (18.2).
 *
 * The row holds no control but its checkbox and its key, and no chip, pill or badge: the opened
 * item holds the rest. Line one keeps its words' height (`[data-inbox-row-head]` in styles.css):
 * the row is its key's target.
 */
function PhoneRowFrame({
  check,
  group: groupKey,
  groupedBy,
  handled,
  onRelease,
  onSelect,
  place,
  row,
  section,
  selected,
  status,
  text,
  writeNotes,
}: Pick<InboxRowProps, "group" | "groupedBy" | "onRelease" | "row" | "section"> &
  ShortRowProps & {
    check: ReactNode;
    /** How the row got to Done, where it stands in Done: it stands in the approval mark's
     *  place (the panels design, 6.4). */
    handled?: string | undefined;
    /** Where the item is, or null for an item that is nowhere, as an Agent row is. */
    place: RowPlace | null;
    /** The status of the row's issue, as the list's own read carries it. */
    status: string | undefined;
    /** What the row's writer wrote, on one line that ends in an ellipsis. */
    text: ReactNode;
    /** The Inbox's notes and controls of this row's writes, below its unchanged two lines. */
    writeNotes?: ReactNode;
  }): ReactNode {
  // Who wrote what the row shows; null where the reader wrote it, who reads as "You": an
  // answered ask's row in Done.
  const author = rowAuthor(row);
  return (
    <InboxRowShell
      group={groupKey}
      groupedBy={groupedBy}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
    >
      <div className="flex h-14 flex-col justify-center gap-1" data-inbox-phone-row="">
        <div className="flex h-5 min-w-0 items-center gap-2" data-inbox-row-head="">
          {check}
          {/* Who wrote, the one part of the line that shortens: a session's name and a person's
              login alike stand in this one box (`data-inbox-author`), which takes the line's room. */}
          <span className="flex min-w-0 grow" data-inbox-author="">
            {author === null ? (
              <span className="min-w-0 truncate text-sm font-semibold" title="You">
                You
              </span>
            ) : (
              // The name cuts inside its own run (`oneLine`), and gives the whole name back as
              // its tooltip (`oneLineTitle`; rule 4).
              <AgentName
                actor={author}
                className="min-w-0 truncate text-sm font-semibold"
                kind="static"
                omitKeyWhenTight
                oneLine
                oneLineTitle
                unnamedAs={ASK_CARD_WORDS.unnamed_agent}
              />
            )}
          </span>
          <RowStatusMark status={status} />
          {place === null ? null : (
            <PhoneRowKey onOpen={() => onSelect(rowId(row))} place={place} />
          )}
          <RowPriorityTag compact priority={rowPriority(row)} />
          <RowUrgencyColumn urgency={rowUrgency(row)} />
        </div>
        <div className="flex h-4 min-w-0 items-center gap-2 pl-6 text-xs" data-inbox-row-line="two">
          {handled === undefined ? (
            <RowApprovalMark gate={rowApprovalGate(row)} />
          ) : (
            <span className="shrink-0 whitespace-nowrap" data-inbox-row-handled="">
              {handled}
            </span>
          )}
          <span className="min-w-0 flex-1 truncate" data-inbox-row-text="">
            {text}
          </span>
          {/* When the row was last written in, in the list's one short form ("1h"). */}
          <time
            className={`shrink-0 whitespace-nowrap ${textMutedOnSurfaceMuted}`}
            data-inbox-row-age=""
            dateTime={rowLastActivityAt(row)}
            {...INBOX_CONTENT_TIMING}
          >
            {formatAskAge(rowLastActivityAt(row))}
          </time>
        </div>
      </div>
      {writeNotes}
    </InboxRowShell>
  );
}

/** Where a phone row's item is, as the link `o` follows: the issue's key, whole, or the project
 *  document's name, which shortens to no less than 64 px with its whole name in the link's words
 *  and as their tooltip (`placeWords`), and nothing else of the owner. The link opens the owner's
 *  hover card (`referenceTriggerProps`), which shows the whole key and title or project and name.
 *  A plain click on the key opens the row in place (`onOpen`), as a press anywhere else on the
 *  row does, whatever the row holds, so the row itself is the key's target (WCAG 2.2's 2.5.8); a
 *  modified or middle click, and `o`, follow the link: a question to the ask in its issue or
 *  document, a thread to its own page. */
function PhoneRowKey({ onOpen, place }: { onOpen: () => void; place: RowPlace }): ReactNode {
  const { fit, words } = placeWords(place);
  return (
    <Link
      className={`${fit} text-sm font-semibold ${linkText} ${linkHoverText}`}
      data-inbox-key=""
      data-inbox-owner=""
      onClick={(event) => {
        if (!isPlainClick(event.nativeEvent)) return;
        event.preventDefault();
        onOpen();
      }}
      to={place.to}
      {...referenceTriggerProps(place.reference)}
    >
      {words}
    </Link>
  );
}

/** An open question on the phone layout: who asked, the issue's status and key or the document's
 *  name, the priority and the urgency, then the issue's approval, the question's first line and
 *  how long it has waited. The Inbox hands it the same write notes the desktop row draws. */
export function PhoneAskRow({
  ask,
  group: groupKey,
  groupedBy,
  marked,
  onMark,
  onRelease,
  onSelect,
  ordinal,
  row,
  section,
  selected,
  writeNotes,
}: InboxRowProps & ShortRowProps & { ask: InboxRow; writeNotes: ReactNode }): ReactNode {
  const owner = inboxAskOwner(ask);
  return (
    <PhoneRowFrame
      check={<AskMarkCheckbox ask={ask} marked={marked} onMark={onMark} ordinal={ordinal} />}
      group={groupKey}
      groupedBy={groupedBy}
      onRelease={onRelease}
      onSelect={onSelect}
      place={ownerPlace(owner, owner === null ? undefined : askOwnerPath(owner, ask.id))}
      row={row}
      section={section}
      selected={selected}
      status={ask.issue?.status}
      text={
        // The question's first line, drawn by the one renderer as the line's inline text, so the
        // line's own cut puts the ellipsis at its end; `fullTitle` gives the line its whole text
        // as a title.
        <MarkdownPreview
          className="inline"
          fullTitle
          lines={1}
          pictures="line"
          markdown={ask.question}
          source={textSourceOf("ask", ask.id, ask.issue_key)}
          surface="inbox-ask-row"
          tree={ask.question_tree}
        />
      }
      writeNotes={writeNotes}
    />
  );
}

/** A Reply or an Agent row on the phone layout: who replied, the issue's status and key or the
 *  document's name (an Agent row has neither), then the first line of what they wrote, in bold
 *  while the thread is unread, and when. While it is unread, the unread mark (`UnreadMark`)
 *  follows the checkbox for assistive technology alone, visually hidden, so a screen reader is
 *  told what the bold line shows. In Done its text starts with how it got there (`handled`), in
 *  the quiet colour (the panels design, 6.4). The Inbox hands it any write note. */
export function PhoneThreadRow({
  group: groupKey,
  groupedBy,
  handled,
  marked,
  onMark,
  onRelease,
  onSelect,
  row,
  section,
  selected,
  thread,
  writeNotes,
}: InboxRowProps &
  ShortRowProps & { handled?: string; thread: MyReplyRow; writeNotes: ReactNode }): ReactNode {
  return (
    <PhoneRowFrame
      check={
        <>
          <ThreadMarkCheckbox
            marked={marked}
            onMark={onMark}
            pressSquare
            row={row}
            thread={thread}
          />
          {thread.unread ? (
            // `sr-only` clips the mark to nothing and takes it out of line one's flow, so the row
            // keeps the design's look while the image stays in the accessibility tree. `flex`
            // lays the dot out as the 8 px box the desktop row's slot gives it, where an inline
            // span alone would have no size.
            <span className="sr-only flex">
              <UnreadMark />
            </span>
          ) : null}
        </>
      }
      group={groupKey}
      groupedBy={groupedBy}
      handled={handled}
      onRelease={onRelease}
      onSelect={onSelect}
      place={ownerPlace(threadOwner(thread), thread.ref)}
      row={row}
      section={section}
      selected={selected}
      status={thread.issue?.status}
      text={<ThreadReplyLine className="" thread={thread} />}
      writeNotes={writeNotes}
    />
  );
}

/** An ask the reader answered or replied to, on the phone layout in Done (the panels design,
 *  6.4): the reader, the issue's key or the document's name, the priority and the urgency, then
 *  how it got there and the question, and the time they last handled it. Its record and its "In
 *  Inbox" are in the opened item. */
export function PhoneAnsweredRow({
  answered,
  group: groupKey,
  groupedBy,
  handled,
  marked,
  onMark,
  onRelease,
  onSelect,
  row,
  section,
  selected,
}: InboxRowProps & ShortRowProps & { answered: AnsweredAsk; handled?: string }): ReactNode {
  const [newest] = answered.entries;
  return (
    <PhoneRowFrame
      check={<AnsweredMarkCheckbox answered={answered} marked={marked} onMark={onMark} />}
      group={groupKey}
      groupedBy={groupedBy}
      handled={handled}
      onRelease={onRelease}
      onSelect={onSelect}
      place={ownerPlace(newest.owner, askOwnerPath(newest.owner, answered.id))}
      row={row}
      section={section}
      selected={selected}
      status={newest.owner.issue?.status}
      text={<AnsweredQuestion answered={answered} />}
    />
  );
}
