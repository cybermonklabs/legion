import {
  CompactRow,
  type CompactRowProps,
  type RowApproval,
  type RowKind,
} from "@legion/design/compositions/compact-row";
import type { PersonValue } from "@legion/design/forms";
import { type ReactNode, useRef } from "react";
import type { DisplayTree, InboxThreadType, MyReplyRow } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import { gateStepLabel } from "../issue/gated-steps";
import { AgentName, useAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { isPlainClick } from "../refs/picture-lightbox";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { relativeTimeLabel } from "../refs/relative-time";
import { inboxFilterType } from "../refs/routes";
import { timeTitle, useRelativeTimeTick } from "../refs/Timestamp";
import { EMPTY_CUT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { DismissControl } from "./DismissControl";
import { DoneActLine, DoneActWords } from "./DoneControls";
import { TYPE_LABELS } from "./grouping";
import { InboxRowShell } from "./InboxRowShell";
import {
  answeredReferenceRoute,
  type InboxListRow,
  rowApprovalGate,
  rowId,
  rowLastActivityAt,
  rowPriority,
  rowType,
  rowUrgency,
  threadReferenceRoute,
} from "./list-row";
import { gateLineState, gateLineWords } from "./RowMarks";
import type { InboxSection } from "./sections";
import { ThreadLine, ThreadTitle } from "./ThreadTitle";

const MARK_SLOT = '[data-row-part="selection"]';
const MARK_BUTTON = 'button[role="checkbox"]';
export const INBOX_ROW_MARK_SELECTOR = `${MARK_SLOT} ${MARK_BUTTON}, input[type="checkbox"]:not([aria-hidden="true"])`;

interface RowPlacement {
  group: string;
  onRelease: (() => void) | undefined;
  row: InboxListRow;
  section: InboxSection;
  selected: boolean;
}

function rowKind(type: InboxThreadType): RowKind {
  return {
    kind: type,
    word: TYPE_LABELS[inboxFilterType(type)],
    dataAttributes: { "data-inbox-kind": type },
  };
}

function approvalOf(row: InboxListRow): RowApproval | undefined {
  const gate = rowApprovalGate(row);
  if (gate === undefined) return undefined;
  const line = gate.find((item) => item.approval?.state !== "approved") ?? gate.at(-1);
  if (line === undefined) return undefined;
  const state = line.approval?.state ?? "draft";
  const step = gate.length > 1 ? gateStepLabel(line.step) : undefined;
  const words = gateLineWords(line.approval, false);
  return {
    dataAttributes: { "data-inbox-approval": gateLineState(state) },
    tone: state === "approved" ? "success" : state === "draft" ? "muted" : "attention",
    words: step === undefined ? words : `${step} · ${words}`,
  };
}

function replyPreview(thread: MyReplyRow, deletedReply: string | undefined): ReactNode {
  if (deletedReply !== undefined) {
    return (
      <span className="italic" data-post-deleted="">
        {deletedReply}
      </span>
    );
  }
  const reply: MyReplyRow["reply"] & { first_line_tree?: DisplayTree } = thread.reply;
  const kind =
    reply.kind === "answer"
      ? "ask"
      : thread.kind === "agent" || thread.kind === "message"
        ? "message"
        : "comment";
  return (
    <MarkdownPreview
      className="inline"
      fullTitle
      lines={1}
      markdown={reply.first_line}
      source={textSourceOf(kind, reply.id, thread.issue?.key)}
      surface="inbox-reply-row"
      taskComments={EMPTY_CUT}
      tree={reply.first_line_tree}
    />
  );
}

interface CompactInboxRowProps extends RowPlacement {
  age?: string | undefined;
  children?: ReactNode;
  marked: boolean;
  onMark: (id: string, range: boolean) => void;
  onSelect: (id: string, event?: Event) => void;
  phone: boolean;
  question?: ReactNode;
  selectionName?: string | undefined;
  titleOpensRow?: boolean;
}

const LINE_ONE = { "data-inbox-row-head": "" } as const;
const LINE_TWO = { "data-inbox-row-context": "" } as const;

export function CompactInboxRow(props: CompactInboxRowProps): ReactNode {
  const { row } = props;
  const markThread =
    row.kind === "thread" ? row.thread : row.kind === "answered" ? row.answered.thread : undefined;
  return markThread === undefined ? (
    <CompactInboxRowBody {...props} />
  ) : (
    <ThreadLine thread={markThread}>
      {(line) => <CompactInboxRowBody {...props} selectionName={line ?? ""} />}
    </ThreadLine>
  );
}

function CompactInboxRowBody({
  age,
  children,
  group,
  marked,
  onMark,
  onRelease,
  onSelect,
  phone,
  question,
  row,
  section,
  selected,
  selectionName,
  titleOpensRow,
}: CompactInboxRowProps): ReactNode {
  const id = rowId(row);
  const pointer = useRef("");
  const thread = row.kind === "thread" ? row.thread : undefined;
  const actor =
    row.kind === "ask" ? (row.ask.last_reply?.author ?? row.ask.author) : thread?.reply.author;
  const session = thread?.kind === "agent" ? thread.session : undefined;
  const names = useAgentText(
    actor,
    thread?.reply.deleted_at,
    thread?.reply.deleted_by,
    session?.id
  );
  const writer: PersonValue =
    session !== undefined
      ? { kind: "agent", name: names.sessionShown(session.id, session.name) }
      : actor?.id
        ? { kind: actor.kind === "session" ? "agent" : "person", name: names.label(actor) }
        : row.kind === "answered"
          ? { kind: "person", name: "You" }
          : { kind: "unknown", name: "Unknown writer" };
  const at = rowLastActivityAt(row);
  useRelativeTimeTick(age === undefined);
  const date = new Date(at);
  const relative = age ?? relativeTimeLabel(date, Date.now(), "short") ?? at;
  const timing = { "data-inbox-row-age": "", elementtiming: "inbox-content" };
  const priority = rowPriority(row);
  const urgency = rowUrgency(row);
  const unread = thread?.unread === true;
  let reference: CompactRowProps["reference"];
  let referenceContent: ReactNode;
  let contextContent: ReactNode;
  let title: string | undefined;
  let titleContent: ReactNode;
  let previewText: string;
  let preview: ReactNode;
  let actions: ReactNode;
  let details: ReactNode;

  if (row.kind === "ask") {
    const { ask } = row;
    const key = ask.issue?.key ?? ask.issue_key;
    reference =
      ask.document !== undefined
        ? {
            kind: "document",
            name: ask.document.name,
            label: `${ask.document.project} · ${ask.document.name}`,
          }
        : key === null
          ? undefined
          : { key };
    const owner = <InboxOwnerLink ask={ask} rowOwner sizedByKey={reference?.kind !== "document"} />;
    if (reference === undefined) contextContent = owner;
    else referenceContent = owner;
    title = ask.issue?.title;
    previewText = ask.question;
    preview = question;
  } else if (row.kind === "answered") {
    const { answered } = row;
    const [newest] = answered.entries;
    const route = answeredReferenceRoute(answered);
    contextContent = (
      <>
        <span className="min-w-0 max-w-28 shrink truncate">
          <DoneActWords answered={answered} />
        </span>
        <span className="min-w-0 max-w-1/3" data-inbox-row-reference="">
          <AskOwnerLink owner={newest.owner} sizedByKey={newest.owner.issue !== undefined} />
        </span>
      </>
    );
    title = newest.question;
    titleContent = phone ? undefined : question;
    previewText = newest.question;
    preview = phone ? question : false;
    actions = (
      <div className="flex shrink-0 items-center gap-2" data-inbox-row-actions="">
        {route === undefined ? null : <CopyRefButton route={route} />}
        {answered.thread === undefined ? null : (
          <DismissControl shown={selected} thread={answered.thread} />
        )}
      </div>
    );
    details = <DoneActLine answered={answered} />;
  } else {
    const { thread } = row;
    const route = threadReferenceRoute(thread);
    reference =
      thread.kind === "agent"
        ? undefined
        : thread.issue !== undefined
          ? { key: thread.issue.key }
          : thread.document === undefined
            ? undefined
            : {
                kind: "document",
                name: thread.document.name,
                label: `${thread.document.project} · ${thread.document.name}`,
              };
    const owner = (
      <ThreadOwnerLine
        className={`min-w-0 truncate ${textMutedOnCanvas}`}
        sizedByKey={reference?.kind !== "document"}
        thread={thread}
      />
    );
    if (thread.kind === "agent") contextContent = owner;
    else referenceContent = owner;
    const subject = (
      <span
        className="inline-flex max-w-full min-w-0 items-center gap-1 align-middle"
        data-inbox-row-head={phone ? "" : undefined}
      >
        <ThreadTitle
          className={`min-w-0 truncate ${unread ? "font-semibold" : ""}`}
          href={thread.ref}
          onOpen={titleOpensRow ? (event) => onSelect(id, event) : undefined}
          thread={unread ? { ...thread, unread: false } : thread}
        />
      </span>
    );
    const deleted = postDeletion(thread.reply);
    const deletedReply = deleted === null ? undefined : deletedLineText(deleted, names);
    title = thread.subject;
    titleContent = phone ? undefined : subject;
    previewText = phone ? thread.subject : (deletedReply ?? thread.reply.first_line);
    preview = phone ? (
      <>
        {}
        {thread.kind !== "agent" && thread.deleted_at == null ? (
          <span className="font-semibold">
            <AgentName actor={thread.reply.author} inline kind="static" />:{" "}
          </span>
        ) : null}
        {subject}
      </>
    ) : (
      replyPreview(thread, deletedReply)
    );
    actions = (
      <div className="flex shrink-0 items-center gap-2" data-inbox-row-actions="">
        {route === undefined ? null : <CopyRefButton route={route} />}
        <DismissControl shown={selected} thread={thread} />
      </div>
    );
  }

  return (
    <InboxRowShell
      group={group}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
    >
      <CompactRow
        actions={actions}
        approval={approvalOf(row)}
        contextContent={contextContent}
        kind={rowKind(rowType(row))}
        layout="compact"
        onClickCapture={(event) => {
          const touch = pointer.current === "touch";
          pointer.current = "";
          if (
            (!phone && !touch) ||
            event.detail === 0 ||
            !isPlainClick(event.nativeEvent) ||
            !(event.target instanceof Element)
          ) {
            return;
          }
          const anchor = event.target.closest("a[href]");
          if (anchor === null) return;
          const key = anchor.closest('[data-row-part="key"], [data-inbox-row-reference]') !== null;
          if (!key && !(touch && !phone && anchor.hasAttribute("data-inbox-owner"))) return;
          event.preventDefault();
          event.stopPropagation();
          onSelect(id, event.nativeEvent);
        }}
        lineOneDataAttributes={LINE_ONE}
        lineTwoDataAttributes={LINE_TWO}
        onMouseDownCapture={(event) => {
          if (event.button !== 0 || !(event.target instanceof Element)) return;
          if (event.target.closest("[data-inbox-row-age]") === null) return;
          event.preventDefault();
          event.currentTarget
            .closest<HTMLElement>("[data-inbox-row]")
            ?.focus({ preventScroll: true });
        }}
        onPointerDownCapture={(event) => {
          pointer.current = event.pointerType;
          if (!event.shiftKey || !(event.target instanceof Element)) return;
          event.target
            .closest(MARK_SLOT)
            ?.querySelector<HTMLElement>(MARK_BUTTON)
            ?.focus({ preventScroll: true });
        }}
        prefixWriter={thread !== undefined}
        previewText={previewText}
        priority={{
          inheritedFrom: priority.from ?? undefined,
          level: priority.level,
          urgency: urgency === "med" ? "medium" : (urgency ?? undefined),
          urgencyDataAttributes: urgency === null ? undefined : { "data-inbox-urgency": urgency },
        }}
        priorityDataAttributes={
          priority.level === null ? undefined : { "data-inbox-priority": `P${priority.level}` }
        }
        reference={reference}
        referenceContent={referenceContent}
        selection={
          selectionName === undefined
            ? undefined
            : {
                checked: marked,
                label: `Select ${selectionName}`,
                onCheckedChange: (_checked, { event }) =>
                  onMark(id, event instanceof MouseEvent && event.shiftKey),
              }
        }
        time={{
          compact: relative,
          dateTime: at,
          full: timeTitle(date),
          relative,
          dataAttributes: timing,
        }}
        timeTabIndex={-1}
        title={title}
        titleContent={titleContent}
        unread={unread}
        writer={writer}
      >
        {preview === false ? false : <span data-inbox-row-text="">{preview}</span>}
      </CompactRow>
      {details}
      {children}
    </InboxRowShell>
  );
}
