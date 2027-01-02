import type { InboxRow } from "@legion/contracts";
import type { ReactNode } from "react";
import { ShortRowFrame } from "../../components/list/InboxRowFrame";
import { UrgencyBadge } from "../../components/list/urgency";
import { AskHandOn } from "../ask-body/AskHandOn";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { declineFailure } from "../ask-body/DeclineControl";
import { useDeclineOut, useHeldDecline } from "../ask-body/decline-write";
import { keptOfVersions } from "../doc/form-refusals";
import { AgentName } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { keptNote } from "../writes/useKeyedWrite";
import {
  APPROVAL_SCOPE,
  approvalFailure,
  approvalSubject,
  keptApprovalNote,
} from "./ApprovalRequestReview";
import { InboxOwnerLink } from "./AskOwnerLink";
import { AssignToMe, useAskAssign } from "./AssignToMe";
import { answerFailure, clarificationFailure, keptAnswerNote } from "./answer-failure";
import { useHeldRefusalOf, useInboxWrites } from "./ask-writes";
import { clarificationSubject } from "./clarification-write";
import { MarkCheckbox } from "./MarkCheckbox";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  AskDeclineWritesContext,
} from "./outstanding-answers";
import { SnoozeControl } from "./SnoozeControl";
import { isSnoozed } from "./snooze";
import {
  type InboxRowProps,
  RowWriteNote,
  type ShortRowProps,
  shortRowMark,
  shortRowMarks,
} from "./ThreadShortRow";
import { UnreadDot } from "./ThreadTitle";
import { answerSubject, formRefusalVersionsOf } from "./useAskAnswerForm";
import { AskHandOnWritesContext, handOnSubject } from "./useAskHandOn";
import { AskSnoozeContext, snoozeSubject, useAskSnooze } from "./useAskSnooze";
import { useControlName } from "./useControlName";

const { stopped } = ASK_FORM_WORDS;

export function AskShortRow({
  age,
  ask,
  group: groupKey,
  marked = false,
  onMark,
  onRelease,
  onSelect,
  ordinal,
  phone,
  row,
  section,
  selected,
  unread = false,
  viewer,
  withinIssue,
}: Omit<InboxRowProps, "marked" | "onMark"> &
  Partial<Pick<InboxRowProps, "marked" | "onMark">> &
  ShortRowProps & {
    age: string | undefined;
    ask: InboxRow;
    unread?: boolean;
    viewer: string;
    withinIssue?: string;
  }): ReactNode {
  const inIssue = withinIssue !== undefined && ask.issue_key === withinIssue;
  const { name, reads, questionTitle } = useControlName(ask, ordinal);
  const snoozes = useInboxWrites(AskSnoozeContext);
  const snooze = useAskSnooze(ask.id);
  const assign = useAskAssign(ask.id);
  const handOns = useInboxWrites(AskHandOnWritesContext);
  const handOn = handOns.of(ask);
  const answers = useInboxWrites(AskAnswerWritesContext);
  const answer = answers.of(ask.id);
  const decline = useInboxWrites(AskDeclineWritesContext).of(ask.id);
  const declineHeld = useHeldDecline(ask.id);
  const declineOut = useDeclineOut(ask.id);
  const clarifications = useInboxWrites(AskClarificationWritesContext);
  const clarification = clarifications.of(ask.id);
  const snoozeRefused = useHeldRefusalOf(snoozes, snoozeSubject(ask.id));
  const handOnRefused = useHeldRefusalOf(handOns, handOnSubject(ask.id));
  const versions = formRefusalVersionsOf(ask);
  const answerRefused = keptOfVersions(
    useHeldRefusalOf(answers, answerSubject(ask.id), approvalSubject(ask.id)),
    versions
  );
  const answerFailed =
    answer.error === null
      ? undefined
      : keptOfVersions({ about: answer.about, alert: false, refusal: answer.error }, versions);
  const clarificationRefused = useHeldRefusalOf(clarifications, clarificationSubject(ask.id));
  const keptNoteOf =
    answerRefused?.subject === approvalSubject(ask.id) ? keptApprovalNote : keptAnswerNote;
  const failureOf = answer.scope === APPROVAL_SCOPE ? approvalFailure : answerFailure;
  const question = (
    <MarkdownPreview
      taskComments={WHOLE_TEXT}
      className={phone ? "" : "inline"}
      fullTitle={questionTitle ?? false}
      lines={phone ? 2 : 1}
      markdown={ask.question}
      source={textSourceOf("ask", ask.id, ask.issue_key, ask.question_document)}
      surface="inbox-ask-row"
      tree={ask.question_tree}
      wholeText
    />
  );
  const after = (
    <>
      {selected || !(snooze.pending || snooze.failed || snoozeRefused !== undefined) ? null : (
        <div className="flex max-w-full flex-wrap items-center gap-1 pl-6">
          <SnoozeControl
            askId={ask.id}
            label={name}
            snoozedUntil={isSnoozed(ask) ? ask.snoozed_until : null}
          />
        </div>
      )}
      {selected || ask.issue_key === null || !(assign.pending || assign.failed) ? null : (
        <div className="flex max-w-full flex-wrap items-center gap-1 pl-6">
          <AssignToMe askId={ask.id} issueKey={ask.issue_key} viewer={viewer} />
        </div>
      )}
      {selected || !(handOn.pending || handOn.failed || handOnRefused !== undefined) ? null : (
        <div className="pl-6">
          <AskHandOn ask={ask} assignee={ask.issue?.assignee ?? null} />
        </div>
      )}
      {selected ? null : (
        <>
          <RowWriteNote
            held={answerRefused && { alert: answerRefused.alert, note: keptNoteOf(answerRefused) }}
            out={answer.isPending ? "Answering…" : undefined}
            refusal={
              answerFailed &&
              failureOf({ error: answerFailed.refusal, method: answer.method }).message
            }
          />
          <RowWriteNote
            out={decline.isPending || declineOut !== undefined ? "Declining…" : undefined}
            refusal={
              declineHeld === undefined ? undefined : declineFailure(declineHeld.refusal).message
            }
          />
          <RowWriteNote
            held={
              clarificationRefused && {
                alert: clarificationRefused.alert,
                note: keptNote(
                  clarificationRefused,
                  stopped.clarification,
                  stopped.clarification_done
                ),
              }
            }
            out={clarification.isPending ? "Asking back…" : undefined}
            refusal={clarification.error === null ? undefined : clarificationFailure(clarification)}
          />
        </>
      )}
    </>
  );
  return (
    <ShortRowFrame
      age="compact"
      ageWords={age}
      {...shortRowMarks(row)}
      context={!inIssue}
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      section={section}
      selected={selected}
    >
      {(part) => {
        switch (part) {
          case "after":
            return after;
          case "check":
            return (
              <>
                {reads}
                {onMark === undefined ? null : (
                  <MarkCheckbox
                    id={ask.id}
                    marked={marked}
                    name={name}
                    onMark={onMark}
                    pressLabel
                  />
                )}
              </>
            );
          case "end":
            return inIssue ? (
              <>
                {shortRowMark(row, "approval", withinIssue)}
                <UrgencyBadge urgency={shortRowMarks(row).urgency} />
              </>
            ) : null;
          case "owner":
            return <InboxOwnerLink ask={ask} rowOwner sizedByKey />;
          case "text":
            return phone ? question : null;
          case "title":
            return (
              <>
                {phone ? (
                  <AgentName
                    actor={ask.author}
                    className="min-w-0 grow truncate text-sm font-semibold"
                    kind="static"
                  />
                ) : (
                  <span className="min-w-0 grow truncate text-sm">{question}</span>
                )}
                {unread ? <UnreadDot /> : null}
              </>
            );
          case "actions":
          case "approval":
          case "handled":
          case "kind":
            return shortRowMark(row, part, withinIssue);
        }
      }}
    </ShortRowFrame>
  );
}
