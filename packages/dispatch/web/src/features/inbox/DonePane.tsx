/**
 * An answered ask opened from Done (dispatch://INFRA-8121/spec, R1 and R4): the reading column's
 * frame and head, the Inbox's own ask card read from the ask itself - or, while the reader has
 * the ask's thread dismissed, that thread as the thread column draws it (`AskThreadPane`) - and
 * the record of the reader's answers and replies on it, every field the Answered by you page
 * drew of them. The drawer's card draws the same, with the controls a thread's card offers.
 */
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { askThreadQuery } from "../../api/queries";
import type { AskRead, MyAnswerRow } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import {
  focusLost,
  focusNoScroll,
  keepFocusThroughRedraw,
  pressOfWrite,
} from "../../components/focus-place";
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
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { PaneHead } from "./reading-view-slots";
import { ThreadBody } from "./ThreadBody";
import { AskThreadPane } from "./ThreadPane";
import { CardOpenLink, ThreadCardControls } from "./ThreadRowCard";

const WORDS = DONE_WORDS.record;

/** What the reading column of an answered ask is of. */
const PANE_LABEL = "Selected answered ask";

/** The reading column's head for an answered ask: the issue or document it belongs to, whose
 *  link opens that issue or document itself, as the Answered by you page's did; **Open page** -
 *  the ask's own page, which `o` follows; **Copy ref**; Move to Inbox while its thread is
 *  dismissed; and the row's own act line without Change answer - Agree, and why the answer
 *  cannot change where it cannot - since the ask's card under the head draws its own Change
 *  answer. On a phone the head stands in the reading view's More (`PaneHead`). */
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

/**
 * The ask's own card, as the Inbox draws an ask (`AskCard`), read from the ask itself
 * (`askThreadQuery`, the key the card's own thread read shares). Change answer opens it in its
 * change form, seeded with the current answer (`mode="change"`), a fresh form for each press,
 * which takes the focus once unless the reader has moved it elsewhere meanwhile; the Answered by
 * you page opened the same form under its row. A save closes the form, and the answers read puts
 * the new answer first.
 */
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

/** The card for one press of Change answer, or for none: the press opens the change form once,
 *  when the card is first drawn for it. A card drawn again for the same press - the reader went
 *  to another row and came back after saving or cancelling - opens no form, since the press it
 *  stands for is spent (`DoneView.changeOwed`). The change it opened is on until its form closes
 *  or the card goes (`DoneView.changeEnded`). */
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
  // Read once, as the card is first drawn: whether its press still owes a form.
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

/** What an answer of the record is now: the ask's current one, or "Changed since" for one
 *  replaced since - a later answer of the reader's on the ask stands above it in the record
 *  (`replaced`), whatever became of the ask after it, or the ask is answered and holds another
 *  answer. The reader's newest answer of an ask closed or open again is neither: the row's
 *  reason says what became of it. */
function answerState(entry: MyAnswerRow, replaced: boolean): string | undefined {
  if (entry.current) return WORDS.current;
  if (replaced || entry.ask_state === "answered") return DONE_WORDS.unchangeable.changed;
  return undefined;
}

/** Who made an answer of the record, in its line: the reader, or the agent that made it through
 *  an approve-scoped token of theirs (`TokenAgent`). */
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

/**
 * One answer or reply of the record, in the fields the Answered by you page's row drew: an
 * answer's picked options in the answer's own labels and the text written with it, or a reply
 * with its edited or deleted mark; then who made it and when, what the answer is now ("current",
 * or "Changed since" for one replaced since, `answerState`), and "Agreed" on the answer the
 * reader's mark endorses.
 */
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

/** **Your answers and replies**: every entry of the answers read for this ask, newest first,
 *  whatever the ask's state now. An answer under a later answer of the reader's is one they
 *  replaced. */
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

/** What a click inside Done's column or card of `answered` does on its way to the ask's card: a
 *  press of the card's own Change answer keeps the row at its place (`DoneView.keepPlace`), as
 *  the row's Change answer does, so the list keeps its place after a save (R4). The card is the
 *  Inbox's own and knows nothing of Done, so the press is heard as it passes. */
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
 * Where an ask's thread is dismissed, the column draws the ask's card while a change of its
 * answer is on and the thread in its place once the change ends (`AnsweredPane`). The reader's
 * Cancel or Save closes the form a commit before the change ends, and the card's own walk then
 * puts the focus on the card's Change answer, which the swap takes away. So in the commit that
 * draws the thread, while a press of the reader's is live and the focus is lost, the focus lands
 * on this ask's Change answer in the thread's card, else on the column's scroller, with no
 * scroll: the control now at the place of the one the swap took away.
 */
function useChangeEndHandOff(
  root: RefObject<HTMLDivElement | null>,
  askId: string,
  changeOn: boolean,
  threadDrawn: boolean
): void {
  const changeWasOn = useRef<string | null>(null);
  useLayoutEffect(() => {
    const ended = changeWasOn.current === askId && !changeOn;
    changeWasOn.current = changeOn ? askId : null;
    if (!ended || !threadDrawn || !focusLost()) return;
    const press = pressOfWrite();
    const frame = root.current;
    if (press === null || frame === null) return;
    const id = CSS.escape(askId);
    const target =
      frame.querySelector<HTMLElement>(
        `[data-ask-card="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}, [data-ask-record="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}`
      ) ?? frame.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    if (target !== null && focusNoScroll(target)) keepFocusThroughRedraw(press, target);
  });
}

/**
 * The reading column of an answered ask: its head, then the ask, then the record under it. The
 * ask is its own card (`DoneAskCard`); while the reader has its thread dismissed it is that
 * thread as the thread column draws an ask's thread (`AskThreadPane`) - the card with its thread
 * and its read mark, or a decision block's ask inside its document - save while a press of
 * Change answer is on for it, when the card stands in its change form there instead. The card's
 * own Change answer is the column's one, and keeps the row's place (`useKeepPlaceOnChange`).
 */
export function AnsweredPane({ answered }: { answered: AnsweredAsk }): ReactNode {
  const view = useContext(DoneViewContext);
  const keepPlace = useKeepPlaceOnChange(answered);
  const root = useRef<HTMLDivElement>(null);
  const head = <AnsweredPaneHead answered={answered} />;
  const record = <DoneRecord answered={answered} />;
  const thread = answered.thread === undefined ? undefined : inboxThreadRow(answered.thread);
  const changeOn = view?.changing?.askId === answered.id && view.changing.open;
  useChangeEndHandOff(root, answered.id, changeOn, thread?.kind === "ask" && !changeOn);
  // `contents`: the column's frame lays out as if the element that hears the press were not here.
  if (thread?.kind === "ask" && !changeOn) {
    return (
      <div className="contents" onClickCapture={keepPlace} ref={root}>
        <AskThreadPane frame={{ after: record, head, label: PANE_LABEL }} thread={thread} />
      </div>
    );
  }
  return (
    <div className="contents" onClickCapture={keepPlace} ref={root}>
      <PaneFrame head={head} label={PANE_LABEL}>
        <div data-inbox-pane-body="answered">
          <DoneAskCard answered={answered} />
          {record}
        </div>
      </PaneFrame>
    </div>
  );
}

/**
 * The drawer's card of an answered ask, which reads no column: the act line, Agree or why the
 * answer cannot change; the ask's card in place, with its own Change answer, the card's one,
 * which `r` presses and which keeps the row's place (`useKeepPlaceOnChange`) - or, while the
 * reader has its thread dismissed and no press of Change answer is on for it, that thread as a
 * thread's card draws it (`ThreadBody`), the ask's card in it; the record; and the card's
 * controls: **Open**, the ask's own page, and with a dismissed thread the thread card's own
 * three, Open, Mark read and Move to Inbox (`ThreadCardControls`).
 */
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
