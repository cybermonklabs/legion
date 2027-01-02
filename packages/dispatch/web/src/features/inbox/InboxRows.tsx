import { memo, type ReactNode, useContext, useEffect } from "react";
import { inboxRowSnapshotAt } from "../../api/queries";
import type { InboxRow, MyReplyRow } from "../../api/types";
import { InboxRowShell, ShortRowFrame } from "../../components/list/InboxRowFrame";
import { useNearScreen } from "../../hooks/useQueriesOnScreen";
import { textMutedOnCanvas } from "../../theme/classes";
import type { AskAnswered } from "../ask-body/ask-writes";
import { useAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import type { InboxShow } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { requestAwaitsDecision, useRequestDocuments } from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import { AskOwnerLink } from "./AskOwnerLink";
import { AskShortRow } from "./AskShortRow";
import { InAskRowContext } from "./ask-writes";
import { DismissControl } from "./DismissControl";
import { DoneActLine, DoneActWords } from "./DoneControls";
import { AnsweredCard } from "./DonePane";
import { DONE_WORDS } from "./done-words";
import {
  type AnsweredAsk,
  answeredReferenceRoute,
  askPagePath,
  rowApprovalGate,
  rowId,
} from "./list-row";
import { ThreadMarkCheckbox } from "./MarkCheckbox";
import { ApprovalLines, waitingRequestLead } from "./ReadingPaneHead";
import { RowsLeftContext } from "./rows-left";
import { isUnassigned } from "./sections";
import { ThreadRowCard } from "./ThreadRowCard";
import {
  type InboxRowProps,
  type ShortRowProps,
  shortRowMark,
  shortRowMarks,
  ThreadShortRow,
} from "./ThreadShortRow";

/** The line a row the reader was reading says once it leaves the view they are in, in that view's
 *  words: a dismissed thread leaves Done when it goes back into the Inbox, a reply of someone
 *  else's on it, not when it leaves the Inbox. */
export const ROW_LEFT_WORDS: Record<InboxShow, string> = {
  done: DONE_WORDS.left,
  inbox: "This item left your Inbox.",
};

/** Show departure inside the held card so the notice does not move the rest of the drawer. */
function DrawerRowLeftNotice({ id, show }: { id: string; show: InboxShow }): ReactNode {
  const rowsLeft = useContext(RowsLeftContext);
  return (
    <p className={`text-sm empty:sr-only ${textMutedOnCanvas}`} role="status">
      {rowsLeft.has(id) ? ROW_LEFT_WORDS[show] : null}
    </p>
  );
}

export function RowLeftEnds({
  columns,
  rowLeft,
  setRowLeft,
}: {
  columns: boolean;
  rowLeft: boolean;
  setRowLeft: (left: boolean) => void;
}): null {
  // The line speaks for the moment the reader is brought back to the list: their next key or
  // press anywhere on the page ends it, and so does the window reaching the column's width,
  // where the list it spoke of is no longer the one they see.
  useEffect(() => {
    if (!rowLeft) return;
    if (columns) {
      setRowLeft(false);
      return;
    }
    const clear = () => setRowLeft(false);
    document.addEventListener("keydown", clear, true);
    document.addEventListener("pointerdown", clear, true);
    return () => {
      document.removeEventListener("keydown", clear, true);
      document.removeEventListener("pointerdown", clear, true);
    };
  }, [columns, rowLeft, setRowLeft]);
  return null;
}

/**
 * An ask the reader answered or replied to, as a row of Done: the Inbox's short row
 * (`ShortRowFrame`), its Title the question and its Marks how the reader handled it - their
 * handled word, or the agent that answered through their approve-scoped token (`DoneActWords`) -
 * before the issue or document it belongs to, whose link opens that issue or document itself, as
 * the Answered by you page's did: the ask's own page is its column's **Open page**, and what `o`
 * opens from the row. On a phone, line one says who answered and the question is the row's text,
 * as a question's phone row names who asked. Under them stands the act line (`DoneActLine`):
 * Agree, then Change answer or why it cannot change. While its thread is dismissed the row is
 * that thread's too: its mark checkbox, and Move to Inbox among its Actions, beside Copy
 * reference.
 */
function AnsweredShortRow({
  answered,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  onSelect,
  phone,
  row,
  section,
  selected,
}: InboxRowProps & ShortRowProps & { answered: AnsweredAsk }): ReactNode {
  const [newest] = answered.entries;
  const reference = answeredReferenceRoute(answered);
  const question = (
    <MarkdownPreview
      taskComments={WHOLE_TEXT}
      className={phone ? "" : "inline"}
      fullTitle
      lines={phone ? 2 : 1}
      markdown={newest.question}
      source={textSourceOf("ask", answered.id, newest.owner.issue?.key, newest.question_document)}
      surface="answers-subject"
      tree={newest.question_tree}
      wholeText
    />
  );
  return (
    <ShortRowFrame
      age="relative"
      {...shortRowMarks(row)}
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      section={section}
      selected={selected}
    >
      {(part) => {
        switch (part) {
          case "after":
            return <DoneActLine answered={answered} />;
          case "check":
            return answered.thread === undefined ? (
              <span aria-hidden="true" className="size-4 shrink-0" />
            ) : (
              <ThreadMarkCheckbox
                marked={marked}
                onMark={onMark}
                pressLabel
                row={row}
                thread={answered.thread}
              />
            );
          case "handled":
            return phone ? null : <DoneActWords answered={answered} />;
          case "owner":
            return (
              <>
                <AskOwnerLink className="grow" owner={newest.owner} />
                <div className="ml-auto flex shrink-0 items-center gap-2" data-inbox-row-actions="">
                  {reference === undefined ? null : <CopyRefButton route={reference} />}
                  {answered.thread === undefined ? null : (
                    <DismissControl shown={selected} thread={answered.thread} />
                  )}
                </div>
              </>
            );
          case "text":
            return phone ? question : null;
          case "title":
            return phone ? (
              <span className="flex min-w-0 grow font-semibold">
                <DoneActWords answered={answered} />
              </span>
            ) : (
              <span className="min-w-0 grow truncate text-sm">{question}</span>
            );
          case "approval":
          case "end":
          case "kind":
            return shortRowMark(row, part);
        }
      }}
    </ShortRowFrame>
  );
}

export const InboxShortRow = memo(function InboxShortRow({
  age,
  ordinalIndex,
  ordinalTotal,
  row,
  titleOpensRow,
  viewer,
  ...props
}: Omit<InboxRowProps, "ordinal"> &
  ShortRowProps & {
    age: string | undefined;
    ordinalIndex: number | undefined;
    ordinalTotal: number | undefined;
    titleOpensRow: boolean;
    viewer: string;
  }): ReactNode {
  if (row.kind === "ask") {
    const ordinal =
      ordinalIndex === undefined || ordinalTotal === undefined
        ? undefined
        : { index: ordinalIndex, total: ordinalTotal };
    return (
      <InAskRowContext value>
        <AskShortRow
          {...props}
          age={age}
          ask={row.ask}
          ordinal={ordinal}
          row={row}
          viewer={viewer}
        />
      </InAskRowContext>
    );
  }
  if (row.kind === "answered") {
    return <AnsweredShortRow {...props} answered={row.answered} ordinal={undefined} row={row} />;
  }
  return (
    <ThreadShortRow
      {...props}
      ordinal={undefined}
      row={row}
      thread={row.thread}
      titleOpensRow={titleOpensRow}
    />
  );
});

export const InboxCardRow = memo(function InboxCardRow({
  ask,
  drawerShow,
  group: groupKey,
  marked,
  onAnswered,
  onMark,
  onRelease,
  ordinalIndex,
  ordinalTotal,
  row,
  section,
  viewer,
}: Omit<InboxRowProps, "ordinal"> & {
  ask: InboxRow;
  drawerShow: InboxShow;
  onAnswered: AskAnswered;
  ordinalIndex: number | undefined;
  ordinalTotal: number | undefined;
  viewer: string;
}): ReactNode {
  const gate = rowApprovalGate(row);
  const [near, nearRef] = useNearScreen();
  const requestDocuments = useRequestDocuments(ask, near && ask.state === "open");
  const author = ask.last_reply?.author;
  const agentText = useAgentText(author, ask.waiting_on);
  return (
    <InboxRowShell
      group={groupKey}
      id={rowId(row)}
      onRelease={onRelease}
      onSelect={undefined}
      section={section}
      selected={false}
    >
      <div ref={ask.approval !== undefined && ask.state === "open" ? nearRef : undefined}>
        <AskCard
          approvalAwaits={ask.approval === undefined || requestAwaitsDecision(requestDocuments)}
          approvalState={
            gate === undefined || gate.length === 0 ? undefined : (
              <ApprovalLines gate={gate} waitingLead={waitingRequestLead(ask, requestDocuments)} />
            )
          }
          ask={ask}
          headFrame={AskCardHeadFrame}
          head={{
            actions: {
              assigns: true,
              openPage: askPagePath(ask),
              snoozes: true,
              unassigned: isUnassigned(row),
              viewer,
            },
            issue: { to: askPagePath(ask) },
            mark: { marked, onMark },
            ordinal:
              ordinalIndex === undefined || ordinalTotal === undefined
                ? undefined
                : { index: ordinalIndex, total: ordinalTotal },
            replied:
              ask.waiting_on === "human" && author?.kind === "session"
                ? { agentName: agentText.label(author) }
                : undefined,
          }}
          initialThread={{ ask, ...ask.thread }}
          initialThreadUpdatedAt={inboxRowSnapshotAt(ask)}
          onAnswered={onAnswered}
        >
          {drawerShow === undefined ? null : (
            <DrawerRowLeftNotice id={rowId(row)} show={drawerShow} />
          )}
        </AskCard>
      </div>
    </InboxRowShell>
  );
});

/** A Reply or an Agent row where the question rows are cards: the row's mark, which the card
 *  draws in its head band, over the card's shell, whose thread body - and whose **Dismiss** - is written elsewhere. */
export function ThreadCardRow({
  drawerShow,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  row,
  section,
  thread,
}: InboxRowProps & { drawerShow: InboxShow; thread: MyReplyRow }): ReactNode {
  return (
    <InboxRowShell
      group={groupKey}
      id={rowId(row)}
      onRelease={onRelease}
      onSelect={undefined}
      section={section}
      selected={false}
    >
      <ThreadRowCard mark={{ marked, onMark, row, thread }} thread={thread}>
        {drawerShow === undefined ? null : (
          <DrawerRowLeftNotice id={rowId(row)} show={drawerShow} />
        )}
      </ThreadRowCard>
    </InboxRowShell>
  );
}

export function AnsweredCardRow({
  answered,
  drawerShow,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  row,
  section,
}: InboxRowProps & { answered: AnsweredAsk; drawerShow: InboxShow }): ReactNode {
  const thread = answered.thread;
  return (
    <InboxRowShell
      group={groupKey}
      id={rowId(row)}
      onRelease={onRelease}
      onSelect={undefined}
      section={section}
      selected={false}
    >
      <AnsweredCard
        answered={answered}
        mark={thread === undefined ? undefined : { marked, onMark, row, thread }}
      >
        {drawerShow === undefined ? null : (
          <DrawerRowLeftNotice id={rowId(row)} show={drawerShow} />
        )}
      </AnsweredCard>
    </InboxRowShell>
  );
}
