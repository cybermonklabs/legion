import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { Actor, AskUrgency, InboxThreadType, MyReplyRow, OpenAskOwner } from "../../api/types";
import { PriorityBars } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { UrgencyWord } from "../../components/list/urgency";
import { TruncatedText } from "../../components/TruncatedText";
import { badgeMed, surfaceMutedStrongBg } from "../../theme/classes";
import { linkHoverText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { inheritedPriorityWords } from "../issue/issue-priority";
import { AgentName, useAgentText } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { referenceTriggerProps } from "../refs/reference-trigger";
import type { DispatchReferenceRoute } from "../refs/routes";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { TYPE_LABELS } from "./grouping";
import { type InboxListRow, rowPriority, rowType } from "./list-row";

export function rowWriter(row: InboxListRow): Actor | null {
  const actor = row.kind === "ask" ? row.ask.last_reply?.author ?? row.ask.author : row.kind === "thread" ? row.thread.reply.author : null;
  return actor?.id ? actor : null;
}

const GLYPHS: Record<InboxThreadType, string> = {
  agent: "✦", approval: "✓", comment: "❝", decision: "◆", message: "✉\uFE0E", question: "?",
};

export function RowAvatar({ actor, row }: { actor: Actor | null; row: InboxListRow }): ReactNode {
  const text = useAgentText(actor);
  const kind = rowType(row);
  const badge = <span aria-label={TYPE_LABELS[kind]} className={`grid size-4 place-items-center rounded text-xs leading-none ${badgeMed.bg} ${badgeMed.text}`} data-inbox-kind={kind} role="img"><span aria-hidden="true">{GLYPHS[kind]}</span></span>;
  if (actor === null) return badge;
  return <span className="relative flex size-9 shrink-0" data-inbox-avatar="">
    <span aria-hidden="true" className={`grid size-8 place-items-center text-xs font-semibold ${surfaceMutedStrongBg} ${actor.kind === "session" ? "rounded-lg" : "rounded-full"}`}>{text.initials(actor)}</span>
    <span className="absolute right-0 bottom-0">{badge}</span>
  </span>;
}

export function RowWriter({ actor, row }: { actor: Actor | null; row: InboxListRow }): ReactNode {
  const sessionName = row.kind === "thread" && row.thread.kind === "agent" ? row.thread.session?.name : undefined;
  return <span className="flex min-w-0 grow text-sm font-semibold" data-inbox-author="">
    {actor === null ? <span className="truncate">{row.kind === "answered" ? "You" : "Unknown writer"}</span> : sessionName === undefined ? <AgentName actor={actor} className="min-w-0 truncate" kind="static" /> : <TruncatedText title={sessionName}>{sessionName}</TruncatedText>}
  </span>;
}

export function RowKey({ owner, to }: { owner: OpenAskOwner | null; to?: string | undefined }): ReactNode {
  const issue = owner?.issue;
  const doc = owner?.document;
  if (!issue && !doc) return to ? <a aria-label="Open thread" className="sr-only" data-inbox-owner="" href={to}>Open thread</a> : null;
  const name = issue?.key ?? doc?.name ?? "";
  const words = issue ? name : <TruncatedText title={name}>{name}</TruncatedText>;
  const classes = `text-sm ${textMutedOnSurfaceMuted} ${issue ? "shrink-0 whitespace-nowrap" : "min-w-16 truncate"}`;
  const reference: DispatchReferenceRoute | null = issue ? { key: issue.key, kind: "issue" } : doc ? { kind: "document", project: doc.project, slug: doc.slug } : null;
  return <>
    {issue?.status ? <span className="flex size-4 shrink-0" data-inbox-status={issue.status}><StatusGlyph status={issue.status} /></span> : null}
    {to && reference ? <Link className={`${classes} ${linkHoverText}`} data-inbox-key="" data-inbox-owner="" to={to} {...referenceTriggerProps(reference)}>{words}</Link> : <span className={classes} data-inbox-key="">{words}</span>}
  </>;
}

export function PriorityAndUrgency({ row, urgency }: { row: InboxListRow; urgency: AskUrgency | null }): ReactNode {
  const { from, level } = rowPriority(row);
  const provenance = from === null || level === null ? undefined : inheritedPriorityWords(level, from);
  return <>
    <span className="flex w-9 shrink-0" data-inbox-priority-column="">
      {level === null ? null : <span className="inline-flex items-center gap-1 text-xs font-semibold whitespace-nowrap" data-inbox-priority={`P${level}`} title={provenance}><PriorityBars priority={level} /><span>{`P${level}`}</span></span>}
    </span>
    <span className={`flex w-16 shrink-0 text-xs whitespace-nowrap ${urgency === "blocking" ? "text-dot-danger" : textMutedOnSurfaceMuted}`} data-inbox-urgency-column="">
      {urgency === null ? null : <UrgencyWord data-inbox-urgency={urgency} urgency={urgency} />}
    </span>
  </>;
}

export function RowText({ row }: { row: InboxListRow }): ReactNode {
  if (row.kind === "thread") return <ThreadReplyLine thread={row.thread} />;
  const answered = row.kind === "answered";
  const question = answered ? row.answered.entries[0] : row.ask;
  return <MarkdownPreview className="inline" fullTitle lines={1} markdown={question.question} source={textSourceOf("ask", answered ? row.answered.id : row.ask.id, answered ? row.answered.entries[0].owner.issue?.key : row.ask.issue_key, question.question_document)} surface={answered ? "answers-subject" : "inbox-ask-row"} taskComments={WHOLE_TEXT} tree={question.question_tree} wholeText />;
}

function ThreadReplyLine({ thread }: { thread: MyReplyRow }): ReactNode {
  const { reply } = thread;
  const actor = useAgentText(reply.deleted_at, reply.deleted_by);
  const deleted = postDeletion(reply);
  if (deleted !== null) return <span className="italic">{deletedLineText(deleted, actor)}</span>;
  const kind = reply.kind === "answer" ? "ask" : thread.kind === "agent" || thread.kind === "message" ? "message" : "comment";
  return <MarkdownPreview className="inline" fullTitle lines={1} markdown={reply.first_line} source={textSourceOf(kind, reply.id, thread.issue?.key, reply.question_document)} surface="inbox-phone-reply" taskComments={EMPTY_CUT} tree={reply.first_line_tree} />;
}
