import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import { type MouseEvent, type ReactNode, useContext, useEffect, useState } from "react";

import { askThreadQuery } from "../../api/queries";
import type { AskRead, MyAnswerRow } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { LabelPill, Pill } from "../../components/Pill";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { ASK_CHANGE_ANSWER_SELECTOR } from "../ask-body/AskCompletionCard";
import { CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownBody } from "../refs/MarkdownBody";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import type { DocumentOwner } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { AskCard } from "./AskCard";
import { AskOwnerLink } from "./AskOwnerLink";
import { DismissControl } from "./DismissControl";
import {
  DoneActLine,
  type DoneView,
  DoneViewContext,
  TokenAgent,
  throughTokenWords,
} from "./DoneControls";
import { answeredThroughApproveToken, REQUEST_CHANGES } from "./done";
import { DONE_WORDS } from "./done-words";
import { type AnsweredAsk, answeredReferenceRoute } from "./list-row";
import { PaneFrame } from "./PaneDocument";
import { PaneHead } from "./reading-view-slots";
import { ThreadBody } from "./ThreadBody";
import { AskThreadPane } from "./ThreadPane";
import { CardOpenLink, ThreadCardControls } from "./ThreadRowCard";

const WORDS = DONE_WORDS.record;

const PANE_LABEL = "Selected answered ask";

function AnsweredPaneHead({ answered }: { answered: AnsweredAsk }): ReactNode {
  const [newest] = answered.entries;
  const reference = answeredReferenceRoute(answered);
  return (
    <PaneHead>
      <AskOwnerLink className="min-w-0" elementTiming="inbox-content" owner={newest.owner} />
      <WorkspaceLink
        className={`text-sm ${linkText} ${linkHoverText}`}
        data-inbox-owner=""
        to={newest.ref}
      >
        Open page
      </WorkspaceLink>
      {reference === undefined ? null : <CopyRefButton route={reference} />}
      {answered.thread === undefined ? null : <DismissControl shown thread={answered.thread} />}
      <DoneActLine answered={answered} change={false} className="" />
    </PaneHead>
  );
}

function DoneAskCard({ answered }: { answered: AnsweredAsk }): ReactNode {
  const view = useContext(DoneViewContext);
  const thread = useQuery(askThreadQuery(answered.id));
  const changing = view?.changing?.askId === answered.id ? view.changing : undefined;
  if (thread.isPending) return <LoadingSkeleton label={WORDS.loadingAsk} />;
  if (thread.isError) {
    return (
      <p className={`text-sm ${dangerText}`}>
        {WORDS.askFailed} {thread.error.message}
      </p>
    );
  }
  const owner = answered.entries[0].owner.document;
  return (
    <div data-answer-card={answered.id}>
      <PressedCard
        ask={thread.data}
        changing={changing}
        key={`${answered.id}:${changing?.press ?? 0}`}
        owner={owner === undefined ? undefined : { project: owner.project, slug: owner.slug }}
      />
    </div>
  );
}

function PressedCard({
  ask,
  changing,
  owner,
}: {
  ask: AskRead;
  changing: DoneView["changing"];
  owner: DocumentOwner | undefined;
}): ReactNode {
  const view = useContext(DoneViewContext);
  const [opens] = useState(
    () => changing !== undefined && view?.changeOwed(changing.press) === true
  );
  const press = opens ? changing?.press : undefined;
  const changeOpened = view?.changeOpened;
  const changeEnded = view?.changeEnded;
  useEffect(() => {
    if (press === undefined) return;
    changeOpened?.(press);
    return () => changeEnded?.(press);
  }, [changeEnded, changeOpened, press]);
  return (
    <AskCard
      ask={ask.ask}
      initialThread={ask}
      mode={opens ? "change" : "answer"}
      onChangeEnd={press === undefined ? undefined : () => changeEnded?.(press)}
      owner={owner}
      takeInitialChangeFocus={opens ? changing?.takeFocus : undefined}
      variant="full"
    />
  );
}

function answerState(entry: MyAnswerRow, replaced: boolean): string | undefined {
  if (entry.current) return WORDS.current;
  if (replaced || entry.ask_state === "answered") return DONE_WORDS.unchangeable.changed;
  return undefined;
}

function AnswerBy({ entry }: { entry: MyAnswerRow }): ReactNode {
  const token = entry.through_token;
  if (token !== undefined && answeredThroughApproveToken(entry)) {
    return (
      <>
        <TokenAgent token={token} /> {throughTokenWords(entry)}
      </>
    );
  }
  if (entry.ask_kind !== "approval") return WORDS.answered;
  return (entry.answer?.selected ?? []).includes(REQUEST_CHANGES) ? WORDS.changes : WORDS.approved;
}

function RecordEntry({ entry, replaced }: { entry: MyAnswerRow; replaced: boolean }): ReactNode {
  const view = useContext(DoneViewContext);
  const source = textSourceOf("ask", entry.ask_id, entry.owner.issue?.key);
  const meta = `flex flex-wrap items-center gap-x-2 gap-y-1 text-xs ${textMutedOnCanvas}`;
  if (entry.kind === "reply" && entry.reply !== undefined) {
    const reply = entry.reply;
    const deleted = postDeletion(reply);
    return (
      <li
        className={`border-t py-2 ${borderDefault}`}
        data-answer-row={entry.ask_id}
        data-done-entry="reply"
      >
        <div className={`flex items-baseline gap-1 text-sm ${textPrimaryOnCanvas}`}>
          <span className={`shrink-0 font-medium ${textMutedOnCanvas}`}>
            {DONE_WORDS.handled.replied}
            <EditedMark at={reply.edited_at} deleted={deleted} />:
          </span>{" "}
          <PostPreview
            taskComments={WHOLE_TEXT}
            className="min-w-0 flex-1"
            deleted={deleted}
            lines={3}
            markdown={reply.body}
            source={source}
            surface="answers-reply"
            tree={reply.body_tree}
            wholeText
          />
        </div>
        <div className={meta}>
          <span>
            {WORDS.replied} <Timestamp at={entry.at} />
          </span>
        </div>
      </li>
    );
  }
  const answer = entry.answer;
  const state = answerState(entry, replaced);
  const agreed = entry.event_id !== undefined && view?.marks.byEvent.has(entry.event_id) === true;
  return (
    <li
      className={`border-t py-2 ${borderDefault}`}
      data-answer-row={entry.ask_id}
      data-done-entry="answer"
    >
      {answer === undefined ? null : (
        <div className={`text-sm ${textPrimaryOnCanvas}`}>
          {(answer.selected ?? []).length === 0 ? null : (
            <CappedGroup className="flex flex-wrap gap-1.5" label="options" name="options">
              {(answer.selected ?? []).map((label, index) => (
                <Pill className="max-w-full" key={label} tone="selected-label">
                  <span className="min-w-0 whitespace-normal [overflow-wrap:anywhere]">
                    <MarkdownBody
                      taskComments={WHOLE_TEXT}
                      markdown={label}
                      source={source}
                      surface="answers-chosen-options"
                      tree={answer.selected_trees?.[index]}
                      variant="inline"
                      wholeText
                    />
                  </span>
                </Pill>
              ))}
            </CappedGroup>
          )}
          {answer.text === null || answer.text === "" ? null : (
            <div className="mt-1">
              <MarkdownBody
                taskComments={WHOLE_TEXT}
                markdown={answer.text}
                source={source}
                surface="answers-answer"
                tree={answer.text_tree}
                wholeText
              />
            </div>
          )}
        </div>
      )}
      <div className={`mt-1 ${meta}`}>
        <span>
          <AnswerBy entry={entry} /> <Timestamp at={entry.at} />
        </span>
        {state === undefined ? null : state === WORDS.current ? (
          <span data-done-entry-state="current">{state}</span>
        ) : (
          <LabelPill>{state}</LabelPill>
        )}
        {agreed ? (
          <span data-done-entry-agreed="">
            <span aria-hidden="true" className={linkText}>
              ✓
            </span>{" "}
            {WORDS.agreed}
          </span>
        ) : null}
      </div>
    </li>
  );
}

function DoneRecord({ answered }: { answered: AnsweredAsk }): ReactNode {
  return (
    <section aria-label={WORDS.label} className="mt-4" data-done-record={answered.id}>
      <h3 className={`text-xs font-semibold ${textMutedOnCanvas}`}>
        {WORDS.label} · {answered.entries.length}
      </h3>
      <ul className="mt-1">
        {answered.entries.map((entry, index) => (
          <RecordEntry
            entry={entry}
            key={
              entry.kind === "reply"
                ? `reply:${entry.reply?.id}`
                : `answer:${entry.event_id ?? entry.at}`
            }
            replaced={answered.entries.slice(0, index).some((later) => later.kind === "answer")}
          />
        ))}
      </ul>
    </section>
  );
}

function useKeepPlaceOnChange(answered: AnsweredAsk): (event: MouseEvent) => void {
  const view = useContext(DoneViewContext);
  return (event) => {
    const target = event.target;
    if (target instanceof Element && target.closest(ASK_CHANGE_ANSWER_SELECTOR) !== null) {
      view?.keepPlace(answered);
    }
  };
}

/**
 * The reading column of an answered ask: its head, then the ask, then the record under it. The
 * ask is its own card (`DoneAskCard`); while the reader has its thread dismissed it is that
 * thread as the thread column draws an ask's thread (`AskThreadPane`) - the card with its thread
 * and its read mark, or a decision block's ask inside its document - save while a press of
 * Change answer is on for it, when the card stands in its change form there instead. The card's
 * own Change answer is the column's one, and keeps the row's place (`useKeepPlaceOnChange`). The
 * swap that takes the change's card away as the change ends is the Inbox's own hand-off to land
 * (`useInboxHandOff`): on the ask's Change answer in the thread's card, as the control now there.
 */
export function AnsweredPane({ answered }: { answered: AnsweredAsk }): ReactNode {
  const view = useContext(DoneViewContext);
  const keepPlace = useKeepPlaceOnChange(answered);
  const head = <AnsweredPaneHead answered={answered} />;
  const record = <DoneRecord answered={answered} />;
  const thread = answered.thread === undefined ? undefined : inboxThreadRow(answered.thread);
  const changeOn = view?.changing?.askId === answered.id && view.changing.open;
  if (thread?.kind === "ask" && !changeOn) {
    return (
      <div className="contents" onClickCapture={keepPlace}>
        <AskThreadPane frame={{ after: record, head, label: PANE_LABEL }} thread={thread} />
      </div>
    );
  }
  return (
    <div className="contents" onClickCapture={keepPlace}>
      <PaneFrame head={head} label={PANE_LABEL}>
        <div data-inbox-pane-body="answered">
          <DoneAskCard answered={answered} />
          {record}
        </div>
      </PaneFrame>
    </div>
  );
}

export function AnsweredCard({ answered }: { answered: AnsweredAsk }): ReactNode {
  const view = useContext(DoneViewContext);
  const keepPlace = useKeepPlaceOnChange(answered);
  const thread = answered.thread;
  const changeOn = view?.changing?.askId === answered.id && view.changing.open;
  return (
    <div
      className="flex flex-col gap-2"
      data-done-card=""
      data-inbox-pane-body="answered"
      onClickCapture={keepPlace}
    >
      <DoneActLine answered={answered} change={false} className="" />
      {thread === undefined || changeOn ? (
        <DoneAskCard answered={answered} />
      ) : (
        <ThreadBody quote thread={thread} />
      )}
      <DoneRecord answered={answered} />
      {thread === undefined ? (
        <div className="flex flex-wrap items-center gap-4 text-sm">
          <CardOpenLink to={answered.entries[0].ref} />
        </div>
      ) : (
        <ThreadCardControls thread={thread} />
      )}
    </div>
  );
}
