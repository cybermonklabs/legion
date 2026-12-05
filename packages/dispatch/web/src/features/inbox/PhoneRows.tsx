import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Actor, InboxRow, MyReplyRow, OpenAskOwner } from "../../api/types";
import { TruncatedText } from "../../components/TruncatedText";
import { linkHoverText, linkText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import { AgentName, useAgentText } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { isPlainClick } from "../refs/picture-lightbox";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { referenceTriggerProps } from "../refs/reference-trigger";
import type { DispatchReferenceRoute } from "../refs/routes";
import { textSourceOf } from "../refs/text-references";
import { askOwnerPath, inboxAskOwner } from "./AskOwnerLink";
import { formatAskAge } from "./ask-age";
import { isUrgent } from "./ask-urgency";
import { type InboxRowProps, InboxRowShell, type ShortRowProps } from "./InboxRowShell";
import { type AnsweredAsk, rowId, rowLastActivityAt, rowUrgency, threadOwner } from "./list-row";
import { AnsweredMarkCheckbox, AskMarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
import { RowUrgencyMark } from "./RowMarks";
import { threadWordsTone } from "./ThreadTitle";

/** Where a phone row's item is, as the row's key names it: an issue's key, which is never cut,
 *  or a project document's name, which shortens; the owner its hover card reads; and where the
 *  key links. */
interface PhonePlace {
  readonly name: string;
  readonly reference: DispatchReferenceRoute;
  readonly to: string;
  readonly whole: boolean;
}

/**
 * A row of the phone layout, below the split width, in two named groups in this order:
 *
 * - Line one, **Head**: the mark checkbox, who wrote, where (the issue's key, or the project
 *   document's name; an Agent row has neither), when, and an urgent ask's urgency mark. It never
 *   wraps: who wrote and a document's name are the parts that shorten, each ending in an
 *   ellipsis, and an issue's key is never cut.
 * - **Text**: what the row's writer wrote, on at most two lines that end in an ellipsis.
 *
 * The row holds no control but its checkbox and its key, and no other mark: the opened item
 * holds the rest, and the row says what it holds unopened. Line one keeps its words' height
 * (`[data-inbox-row-head]` in styles.css): the row is its key's target, so the first row's words
 * start right under the page's one bar.
 */
function PhoneRowFrame({
  age,
  author,
  check,
  group: groupKey,
  onRelease,
  onSelect,
  place,
  row,
  section,
  selected,
  text,
}: Pick<InboxRowProps, "group" | "onRelease" | "row" | "section"> &
  ShortRowProps & {
    /** When the row was last written in, in the list's one short form ("1h"): reply rows said
     *  "2 hours ago" beside the asks' "1h" (the Inbox list's item 5). */
    age: string;
    /** Who wrote what the row shows; null where the reader wrote it, who reads as "You": an
     *  answered ask's row in Done. */
    author: Actor | null;
    check: ReactNode;
    /** Where the item is, or null for an item that is nowhere, as an Agent row is. */
    place: PhonePlace | null;
    /** What the row's writer wrote. */
    text: ReactNode;
  }): ReactNode {
  const urgency = rowUrgency(row);
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
    >
      <div className="flex flex-col gap-1 py-1">
        {/* Line one: the mark, who wrote, the item's key, the age and the urgency. The name is
            the one part that gives way (`grow`, `truncate`), so what follows it stands at the
            row's right end rather than after the name's own words, and the age and the mark
            after the key keep a column of their own whether or not the row wears them: the key
            then starts at one x down the list and every age stands at one x (the design's
            Part 2, 10.1 row 2; Part 5, 21.2 rule 6). Without that the key moved with the
            name's length - "INFRA-6366" at x 368 on one row and 376 on the next - and "1h" and
            "2 hours ago" ended in different places (`inbox-list-390x844-whole-6.png`). The age
            comes before the mark, the order the row's own rule reads
            (`e2e/inbox-layout-widths.e2e.ts`'s `phoneRowBreak`, and `Inbox.layout.test.tsx`). */}
        <div className="flex min-w-0 items-center gap-2" data-inbox-row-head="">
          {check}
          {author === null ? (
            <span className="min-w-0 grow truncate text-sm font-semibold">You</span>
          ) : (
            // The name cuts inside its own run, so the state mark before it stays whole: cut
            // as one run with the mark, the name and the mark drew 12 px past the box at
            // 390 px (the audit of boxes, the design's Part 5, 22.3). The cut run gives the
            // whole name back as its tooltip (rule 4).
            <AgentName
              actor={author}
              className="min-w-0 grow truncate text-sm font-semibold"
              kind="static"
              oneLine
              oneLineTitle
              unnamedAs={ASK_CARD_WORDS.unnamed_agent}
            />
          )}
          {place === null ? null : (
            <PhoneRowKey onOpen={() => onSelect(rowId(row))} place={place} />
          )}
          <time
            className={`w-20 shrink-0 text-right text-xs ${textMutedOnSurfaceMuted}`}
            data-inbox-row-age=""
            dateTime={rowLastActivityAt(row)}
          >
            {age}
          </time>
          {/* The urgency's column is as wide as its widest entry, "Blocking", as the list's own
              row draws it (`Inbox.tsx`'s `ShortRowFrame`; the design's Part 2, 10.1 row 2): a
              16 px column drew the "High" pill 14 px past its own box at 390 px, which the
              audit of boxes reads. The name beside it is what gives way. */}
          <span className="flex w-20 shrink-0 justify-center" data-inbox-row-urgency="">
            <RowUrgencyMark urgency={urgency !== null && isUrgent(urgency) ? urgency : null} />
          </span>
        </div>
        <div className="min-w-0 pl-6 text-sm" data-inbox-row-text="">
          {text}
        </div>
      </div>
    </InboxRowShell>
  );
}

/** Where a phone row's item is, as the link `o` follows: the issue's key or the project
 *  document's name, and nothing else of the owner. A document's name shortens, to at most half
 *  the line, so who wrote stays readable beside it. The link opens the owner's hover card
 *  (`referenceTriggerProps`), which shows the whole key and title or project and name, so it
 *  carries no native title, which would draw a second tooltip over that card. A plain click on
 *  the key opens the row in place (`onOpen`), as a press anywhere else on the row does, whatever
 *  the row holds, so the row itself is the key's target (WCAG 2.2's 2.5.8; INFRA-6758's
 *  architect's ruling, dispatch://INFRA-6758/comment/92d3f6f2-b86a-47c6-83c5-bc392de6ee58); a
 *  modified or middle click, and `o`, follow the link: a question to the ask in its issue or
 *  document, a thread to its own page. */
function PhoneRowKey({ onOpen, place }: { onOpen: () => void; place: PhonePlace }): ReactNode {
  return (
    <Link
      className={`text-sm font-semibold ${linkText} ${linkHoverText} ${
        place.whole ? "shrink-0" : "min-w-0 max-w-[50%]"
      }`}
      data-inbox-owner=""
      onClick={(event) => {
        if (!isPlainClick(event.nativeEvent)) return;
        event.preventDefault();
        onOpen();
      }}
      to={place.to}
      {...referenceTriggerProps(place.reference)}
    >
      {place.whole ? place.name : <TruncatedText>{place.name}</TruncatedText>}
    </Link>
  );
}

/** Where a phone row says its item is, from the item's owner and where its key links: the key
 *  of its issue or the name of its project document; null for an item on neither. */
function ownerPlace(owner: OpenAskOwner | null, to: string | undefined): PhonePlace | null {
  if (owner === null || to === undefined) return null;
  if (owner.issue !== undefined) {
    const { key } = owner.issue;
    return { name: key, reference: { key, kind: "issue" }, to, whole: true };
  }
  if (owner.document !== undefined) {
    const { name, project, slug } = owner.document;
    return { name, reference: { kind: "document", project, slug }, to, whole: false };
  }
  return null;
}

/** An open question on the phone layout: who asked, the issue's key or the document's name, how
 *  long it has waited, an urgent question's mark, and the question's first two lines. */
export function PhoneAskRow({
  ask,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  onSelect,
  ordinal,
  row,
  section,
  selected,
}: InboxRowProps & ShortRowProps & { ask: InboxRow }): ReactNode {
  const owner = inboxAskOwner(ask);
  return (
    <PhoneRowFrame
      age={formatAskAge(rowLastActivityAt(row))}
      author={ask.author}
      check={<AskMarkCheckbox ask={ask} marked={marked} onMark={onMark} ordinal={ordinal} />}
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      place={ownerPlace(owner, owner === null ? undefined : askOwnerPath(owner, ask.id))}
      row={row}
      section={section}
      selected={selected}
      text={
        // The question's first two lines, drawn by the one renderer; `fullTitle` gives the
        // lines it cuts their whole text as a title.
        <MarkdownPreview
          className=""
          fullTitle
          lines={2}
          pictures="line"
          markdown={ask.question}
          source={textSourceOf("ask", ask.id, ask.issue_key)}
          surface="inbox-ask-row"
          tree={ask.question_tree}
        />
      }
    />
  );
}

/** A Reply or an Agent row on the phone layout: who replied, the issue's key or the document's
 *  name (an Agent row has neither), when, and the first line of what they wrote, in bold while
 *  the thread is unread. In Done its text starts with how it got there (`handled`), in the
 *  quiet colour (the panels design, 6.4). */
export function PhoneThreadRow({
  group: groupKey,
  handled,
  marked,
  onMark,
  onRelease,
  onSelect,
  row,
  section,
  selected,
  thread,
}: InboxRowProps & ShortRowProps & { handled?: string; thread: MyReplyRow }): ReactNode {
  const place = ownerPlace(threadOwner(thread), thread.ref);
  return (
    <PhoneRowFrame
      age={formatAskAge(rowLastActivityAt(row))}
      author={thread.reply.author}
      check={
        <ThreadMarkCheckbox marked={marked} onMark={onMark} pressSquare row={row} thread={thread} />
      }
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      place={place}
      row={row}
      section={section}
      selected={selected}
      text={
        handled === undefined ? (
          <PhoneThreadText thread={thread} />
        ) : (
          <div className="flex min-w-0 gap-1">
            <span className={`shrink-0 ${textMutedOnSurfaceMuted}`}>{`${handled} ·`}</span>
            <div className="min-w-0">
              <PhoneThreadText thread={thread} />
            </div>
          </div>
        )
      }
    />
  );
}

/** An ask the reader answered or replied to, on the phone layout in Done (the panels design,
 *  6.4): the reader, the issue's key or the document's name, the time they last handled it, an
 *  urgent ask's mark, and two lines that start with how it got there, then the question. Its
 *  record and its "In Inbox" are in the opened item. */
export function PhoneAnsweredRow({
  answered,
  group: groupKey,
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
  const to = askOwnerPath(newest.owner, answered.id);
  return (
    <PhoneRowFrame
      age={formatAskAge(rowLastActivityAt(row))}
      author={null}
      check={<AnsweredMarkCheckbox answered={answered} marked={marked} onMark={onMark} />}
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      place={ownerPlace(newest.owner, to)}
      row={row}
      section={section}
      selected={selected}
      text={
        <p className="line-clamp-2 [overflow-wrap:anywhere]">
          {handled === undefined ? null : (
            <span className={textMutedOnSurfaceMuted}>{`${handled} · `}</span>
          )}
          <MarkdownPreview
            className="inline"
            fullTitle
            lines={2}
            pictures="line"
            markdown={newest.question}
            source={textSourceOf("ask", answered.id, newest.owner.issue?.key)}
            surface="answers-subject"
            tree={newest.question_tree}
          />
        </p>
      }
    />
  );
}

/** The record a thread row's newest reply is, as the server reads it by the thread's kind
 *  (`api/replies.go`): a message on a message thread and on an Agent row, the ask itself where
 *  the newest write on an ask is its answer, and a comment everywhere else. */
function replyRecord(thread: MyReplyRow): "ask" | "comment" | "message" {
  if (thread.kind === "agent" || thread.kind === "message") return "message";
  return thread.reply.kind === "answer" ? "ask" : "comment";
}

/** A phone row's text for a thread: the first line of the newest reply, or its deleted line where
 *  its author deleted it, in the unread look while the thread is unread (`threadWordsTone`). */
function PhoneThreadText({ thread }: { thread: MyReplyRow }): ReactNode {
  const agentText = useAgentText();
  const deleted = postDeletion(thread.reply);
  const tone = `[overflow-wrap:anywhere] ${threadWordsTone(thread.unread)}`;
  if (deleted !== null) {
    return <p className={`line-clamp-2 italic ${tone}`}>{deletedLineText(deleted, agentText)}</p>;
  }
  return (
    // The line reaches the page with no tree: the replies read sends none, so the preview parses
    // it (`UNTREED_ROWS` in `refs/surface-lists.test.ts`), against the record the reply is.
    <MarkdownPreview
      className={tone}
      fullTitle
      lines={2}
      pictures="line"
      markdown={thread.reply.first_line}
      source={textSourceOf(replyRecord(thread), thread.reply.id, thread.issue?.key)}
      surface="inbox-phone-reply"
    />
  );
}
