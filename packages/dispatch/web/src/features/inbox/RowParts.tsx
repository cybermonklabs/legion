import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { InboxRow, MyReplyRow, OpenAskOwner } from "../../api/types";
import { TruncatedText } from "../../components/TruncatedText";
import { linkHoverText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import { AgentName, useAgentText } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { referenceTriggerProps } from "../refs/reference-trigger";
import type { DispatchReferenceRoute } from "../refs/routes";
import { textSourceOf } from "../refs/text-references";
import type { AnsweredAsk } from "./list-row";
import { threadWordsTone } from "./ThreadTitle";

/** Makes the element the Inbox's first-screen timing target (`FIRST_SCREEN_TARGETS.inbox` in
 *  `lib/browser-timings.ts`). */
export const INBOX_CONTENT_TIMING = { elementtiming: "inbox-content" } as const;

/** Where a row's item is, as the row's key names it: an issue's key, or a project document's
 *  name in its place (spec R9, R15); the owner its hover card reads; and where the key links. */
export interface RowPlace {
  readonly name: string;
  readonly reference: DispatchReferenceRoute;
  readonly to: string;
}

/** Where a row says its item is, from the item's owner and where its key links: the key of its
 *  issue or the name of its project document; null for an item on neither, as an Agent row is. */
export function ownerPlace(owner: OpenAskOwner | null, to: string | undefined): RowPlace | null {
  if (owner === null || to === undefined) return null;
  if (owner.issue !== undefined) {
    const { key } = owner.issue;
    return { name: key, reference: { key, kind: "issue" }, to };
  }
  if (owner.document !== undefined) {
    const { name, project, slug } = owner.document;
    return { name, reference: { kind: "document", project, slug }, to };
  }
  return null;
}

/** How a row's key takes its line (spec R9, R15): an issue's key whole and never cut; a project
 *  document's name drawn whole where the line holds it and, only where it does not, shortening
 *  as `main`'s owner link draws it (`AskOwnerLink`), ending in an ellipsis, in a box never
 *  narrower than 64 px, so the columns after it stay inside the row. The cut name stays whole in
 *  the link's words, so in the row's accessible name, and as its tooltip (the design's Part 5,
 *  21.2 rule 4). `fit` sizes the key's element; `words` are what it holds. */
export function placeWords(place: RowPlace): { fit: string; words: ReactNode } {
  return place.reference.kind === "document"
    ? {
        fit: "min-w-16 truncate",
        words: <TruncatedText title={place.name}>{place.name}</TruncatedText>,
      }
    : { fit: "shrink-0 whitespace-nowrap", words: place.name };
}

/**
 * The key of the compact row beside the reading pane, in muted text (the panels design, 18.2):
 * the issue's key, never cut, or the project document's name in its place, which shortens
 * (`placeWords`). On an ask's row it is the link `o` follows (`data-inbox-owner`), to the ask
 * inside its issue or document, with the owner's hover card; on a thread's row the subject is
 * that link (`ThreadTitle`), so the key is words alone. The muted text is the stronger shade
 * whether or not the row is selected: the selected row's background is the muted surface
 * (`InboxRowShell`), on which the plain muted shade falls under 4.5:1.
 */
export function RowKey({ owner, place }: { owner: boolean; place: RowPlace | null }): ReactNode {
  if (place === null) return null;
  const { fit, words } = placeWords(place);
  const className = `${fit} text-sm ${textMutedOnSurfaceMuted}`;
  return owner ? (
    <Link
      className={`${className} ${linkHoverText}`}
      data-inbox-key=""
      data-inbox-owner=""
      to={place.to}
      {...referenceTriggerProps(place.reference)}
    >
      {words}
    </Link>
  ) : (
    <span className={className} data-inbox-key="">
      {words}
    </span>
  );
}

/**
 * A part of a compact row's line that shortens, the title on line one or the text on line two,
 * under the panels design's 40 px rule (18.3): it ends in an ellipsis, and where less than 40 px
 * is left for it, it is left out, its whole text still its own title and still in the row's
 * accessibility tree. `children` is one element that takes the line's room (`min-w-0 grow
 * basis-10`) and cuts itself (`truncate`). The box wraps it below an empty first item of no width
 * whenever its 40 px basis no longer fits, and shows only its first line (`overflow-hidden` at the
 * line's height), so a part left with less than 40 px is drawn on the hidden line rather than as
 * a letter and an ellipsis.
 */
export function ShortensAway({
  children,
  line,
}: {
  children: ReactNode;
  line: "one" | "two";
}): ReactNode {
  return (
    <span
      className={`flex min-w-0 flex-1 flex-wrap overflow-hidden before:w-0 before:content-[''] ${
        line === "one" ? "h-5 before:h-5" : "h-4 before:h-4"
      }`}
      data-inbox-shortens={line}
    >
      {children}
    </span>
  );
}

/** An ask row's question on both layouts: its first line, drawn by the one renderer as the
 *  line's inline text, so the line's own cut puts the ellipsis at its end, with the whole
 *  question as its title (`fullTitle`). */
export function renderAskQuestion(ask: InboxRow): ReactNode {
  return (
    <MarkdownPreview
      className="inline"
      fullTitle
      lines={1}
      pictures="line"
      markdown={ask.question}
      source={textSourceOf("ask", ask.id, ask.issue_key)}
      surface="inbox-ask-row"
      tree={ask.question_tree}
      wholeText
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

/** A thread row's text: the first line of the newest reply, or its deleted line where its author
 *  deleted it, in the unread look while the thread is unread (`threadWordsTone`), on one line that
 *  ends in an ellipsis with its whole text as its title. */
export function ThreadReplyLine({
  className,
  thread,
}: {
  className: string;
  thread: MyReplyRow;
}): ReactNode {
  const agentText = useAgentText(thread.reply.deleted_at, thread.reply.deleted_by);
  const deleted = postDeletion(thread.reply);
  const tone = `${className} ${threadWordsTone(thread.unread)}`;
  if (deleted !== null) {
    const words = deletedLineText(deleted, agentText);
    return (
      <span className={`${tone} italic`} title={words}>
        {words}
      </span>
    );
  }
  return (
    // The line is drawn from the tree the replies read sends beside it (`reply.first_line_tree`),
    // against the record the reply is. The preview is the span's inline text, so the span's own
    // cut puts the ellipsis at the line's end, as the ask row's question does.
    <span className={tone}>
      <MarkdownPreview
        className="inline"
        fullTitle
        lines={1}
        pictures="line"
        markdown={thread.reply.first_line}
        source={textSourceOf(replyRecord(thread), thread.reply.id, thread.issue?.key)}
        surface="inbox-phone-reply"
        tree={thread.reply.first_line_tree}
        wholeText
      />
    </span>
  );
}

/** The compact row's line two for a thread beside the reading pane (the panels design, 18.2):
 *  "writer: first line" - who wrote the newest reply, cut inside its own run with its whole name
 *  as its title, then the reply's first line, which takes the rest. The writer is named as every
 *  surface names a session, by the title the registry holds for it (`AgentName`); an Agent row's
 *  session the registry names by nothing but its id is named by the name the row carries for
 *  it, as its owner line named it (`ThreadOwnerLine`), and never by its id. */
export function ThreadWriterLine({ thread }: { thread: MyReplyRow }): ReactNode {
  const row = inboxThreadRow(thread);
  return (
    <span className="flex min-w-0 grow basis-10 items-center" data-inbox-row-text="">
      <span className="flex min-w-0 max-w-[50%] shrink-0">
        <AgentName
          actor={thread.reply.author}
          className="min-w-0 truncate"
          kind="static"
          omitKeyWhenTight
          oneLine
          oneLineTitle
          unnamedAs={
            row.kind === "agent" && row.session.name !== thread.reply.author.id
              ? row.session.name
              : ASK_CARD_WORDS.unnamed_agent
          }
        />
      </span>
      <span className="shrink-0 whitespace-pre">: </span>
      <ThreadReplyLine className="min-w-0 flex-1 truncate" thread={thread} />
    </span>
  );
}

/** An answered ask's row text in Done on both layouts (the panels design, 6.4): its question's
 *  first line, drawn by the one renderer as the line's inline text, so the line's own cut puts
 *  the ellipsis at its end, with the whole question as its title (`fullTitle`). */
export function AnsweredQuestion({ answered }: { answered: AnsweredAsk }): ReactNode {
  const newest = answered.entries[0];
  return (
    <MarkdownPreview
      className="inline"
      fullTitle
      lines={1}
      pictures="line"
      markdown={newest.question}
      source={textSourceOf("ask", answered.id, newest.owner.issue?.key)}
      surface="answers-subject"
      tree={newest.question_tree}
      wholeText
    />
  );
}
