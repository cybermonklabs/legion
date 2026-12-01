import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useRef, useState } from "react";

import { apiErrorMessage, type DeclineAskInput, type WriteBounds } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskRead } from "../../api/types";
import { DeclineIcon, dsGhostControl } from "../../components/design-controls";
import { useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  backdrop40,
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  primaryButtonDisabled,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  card,
  dangerText,
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MentionField } from "../conversation/MentionField";
import { type AskPress, useOutstandingAnswerWrite } from "../inbox/outstanding-answers";
import { invalidateOwnerReads } from "../inbox/owner-reads";
import { useQuestionLabel } from "../inbox/question-label";
import { useDialog } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ASK_DECLINE_WORDS } from "./ask-body-words";
import { type AskPalette, authored, type TextMarks } from "./ask-text";

/**
 * The colours of Decline to answer and of its dialog by the palette the ask body's host hands
 * (`AskPalette`), as `issue-page/DecisionActions.tsx` keeps its own: `main`'s are the classes
 * every surface of today's pages draws, and the new issue page's take the role `main`'s colour
 * has. The control itself is the ink in both, a quiet control of the card and no link (CR-6).
 * The dialog follows the page's Request changes dialog (`doc/ApprovalChip.tsx`'s `ON_PAGE`):
 * the paper inside its hairline rule over the icon rail's dark, its heading the ink, its words
 * and the field's label the muted grey, the count the quiet grey, a refusal the failed red,
 * Cancel the header control's rule and muted words, and Decline to answer filled with the ink.
 * The box keeps `main`'s focus rule, the application's one focus indicator.
 */
const TONES = {
  main: {
    backdrop: backdrop40,
    cancel: `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`,
    control: textPrimaryOnSurface,
    count: textMutedOnSurface,
    decline: `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`,
    dialog: card,
    explained: textMutedOnSurface,
    failed: dangerText,
    field: undefined,
    heading: textSecondaryOnSurface,
    label: undefined,
  },
  page: {
    backdrop: "bg-icon-rail/40",
    cancel: `${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
    control: pageInkText,
    count: pageQuietText,
    decline: `${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
    dialog: `${pageHairBorder} ${pagePaperBg}`,
    explained: pageMutedText,
    failed: pageFailedText,
    field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusBorder}`,
    heading: pageInkText,
    label: `block text-sm font-medium ${pageMutedText}`,
  },
} as const;

/**
 * What **Decline to answer** opens: the person's note, which is optional, and the two controls.
 * It follows the document's **Request changes** dialog (`doc/ApprovalChip.tsx`) - the shared
 * field and the picker in it, so a note names a party as every other box does - and adds the
 * count of what they may still write, in the UTF-16 units the server counts
 * (`DISPATCH_EVENT_BODY_MAX`), which the field names as its own description so a reader who
 * cannot see it is told it too. Typing stops at that bound, where the count reaches zero. A
 * pick writes into the box without typing, so a reference taken near the bound can pass it:
 * the count then reads below zero and **Decline to answer** is held until the note is shorter,
 * so the bound is met here rather than as a refusal from the server. A host that hands `marks`
 * (`AskBodyProps.marks`) gets the dialog's own words in the mark of the body's words, the count
 * in the mark of a value, and the shared field and a refusal in the mark of a value too, as the
 * field's words and the server's are not the body's.
 */
function DeclineDialog({
  error,
  issueKey,
  marks,
  onClose,
  onSubmit,
  palette,
  project,
  saving,
}: {
  /** What the server answered the last decline with, or null while none was refused. */
  error: Error | null;
  /** The issue the question was asked on, where it has one: the picker offers that issue's
   *  people. */
  issueKey?: string;
  marks: TextMarks | undefined;
  onClose: () => void;
  onSubmit: (note: string) => void;
  palette: AskPalette;
  /** The project of the document the question hangs from, whose components the picker offers. */
  project?: string;
  saving: boolean;
}): ReactNode {
  const tones = TONES[palette];
  const [note, setNote] = useState("");
  const countId = useId();
  // The dialog moves the focus into the box it opens over, which the field hands back as its
  // own element (`MentionFieldHandle`).
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  // Every way out of the dialog is this one: Cancel, Escape (`useDialog`) and the backdrop. While
  // the decline is out it closes nothing, as the disabled Cancel button already refused to: the
  // close lets the Inbox hold go, and this dialog is the one surface the refusal that may follow
  // is shown on, so a dialog taken away mid-write would lose it.
  const close = () => {
    if (!saving) onClose();
  };
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: textareaRef,
    onClose: close,
    open: true,
  });
  const left = DISPATCH_EVENT_BODY_MAX - note.length;
  // One answer for both ways out of this box, the button and Ctrl/Cmd+Enter: a decline is sent
  // while none is out and the note is within the bound a pick may have carried it past.
  const canSend = !saving && left >= 0;

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${tones.backdrop}`} onClick={close} />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        <div
          aria-label={ASK_DECLINE_WORDS.decline}
          aria-modal="true"
          className={`pointer-events-auto w-full max-w-sm space-y-3 rounded-lg border p-4 shadow-xl ${tones.dialog}`}
          ref={dialog.containerRef}
          role="dialog"
          {...marks?.authorText}
        >
          <h2 className={`text-sm font-semibold ${tones.heading}`} {...marks?.pageChrome}>
            {ASK_DECLINE_WORDS.decline}
          </h2>
          <p className={`text-sm ${tones.explained}`} {...marks?.pageChrome}>
            {ASK_DECLINE_WORDS.explained}
          </p>
          <MentionField
            body={note}
            className="text-sm"
            describedBy={[countId]}
            disabled={saving}
            fieldClassName={tones.field}
            fieldRef={(handle) => {
              textareaRef.current = handle?.textarea() ?? null;
            }}
            issueKey={issueKey}
            label={ASK_DECLINE_WORDS.note}
            labelClassName={tones.label}
            maxLength={DISPATCH_EVENT_BODY_MAX}
            onChange={(change) => setNote(change.body)}
            onKeyDown={(event) =>
              submitOnModifiedEnter(event, {
                onFormlessSubmit: () => {
                  if (canSend) onSubmit(note.trim());
                },
              })
            }
            project={project}
            writing={dispatchWritingBox("ask-decline-note", "ask-decline")}
          />
          <p className={`text-xs ${tones.count}`} id={countId} {...marks?.pageChrome}>
            {authored(marks, left)}{" "}
            {left === 1 ? ASK_DECLINE_WORDS.character : ASK_DECLINE_WORDS.characters}
            {` ${ASK_DECLINE_WORDS.left}`}
          </p>
          {error === null ? null : (
            <p className={`text-sm ${tones.failed}`} role="alert">
              {/* The server's own words where it gave any - the note is too long, the ask is an
                  approval request, it is already closed - since each says what to do next. A
                  decline the reader stopped may have been made, and the button below is a press
                  of its own, under a key of its own. */}
              {error instanceof SendStoppedError
                ? stoppedWriteNote(ASK_DECLINE_WORDS.stopped.what, ASK_DECLINE_WORDS.stopped.done, {
                    anew: ASK_DECLINE_WORDS.again,
                  })
                : apiErrorMessage(error, ASK_DECLINE_WORDS.failed)}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <button
              className={`rounded-lg border px-3 py-1.5 text-sm font-medium ${tones.cancel}`}
              disabled={saving}
              onClick={close}
              type="button"
              {...marks?.pageChrome}
            >
              {ASK_DECLINE_WORDS.cancel}
            </button>
            <button
              className={`rounded-lg px-3 py-1.5 text-sm font-medium ${tones.decline}`}
              disabled={!canSend}
              onClick={() => onSubmit(note.trim())}
              type="button"
              {...marks?.pageChrome}
            >
              {saving ? ASK_DECLINE_WORDS.declining : ASK_DECLINE_WORDS.decline}
            </button>
          </div>
        </div>
      </div>
    </>
  );
}

/** One press of the decline: the ask it is of (`AskPress`), what it sends, and its question as
 *  the label names it (`questionWords`). */
interface DeclinePress extends AskPress {
  readonly input: DeclineAskInput;
  readonly questionWords: string;
}

/**
 * The person's **Decline to answer**: they close an open question with no answer, and Dispatch
 * tells the agent that asked to decide without one. It is drawn on an open question alone -
 * an approval request is answered with Approve or Request changes, and the server refuses a
 * decline of one - and, since every surface that shows an ask shows `AskCard`, which draws this,
 * writing it here reaches all of them: the Inbox row, the reading pane, the Conversation, a
 * document's decision block, the margin and the Answers page.
 *
 * The write takes the row out of the Inbox the moment it goes, as the answer write does, so the
 * ask is held while the server decides it (`useOutstandingAnswerWrite`): the reading column keeps
 * the question where the reader pressed, and the refusal is shown by the card that wrote it.
 * The hold is that shared store rather than a report up to the Inbox, as `SnoozeControl` makes
 * one, for the reason the store exists: this card is drawn on surfaces that take no prop of the
 * Inbox's, a document's own decision block among them. `marks` is the ask body's
 * (`AskBodyProps.marks`), which it draws Decline to answer and its dialog's words in.
 */
export function DeclineControl({
  ask,
  decline,
  marks,
  onDeclined,
  palette = "main",
}: {
  ask: Ask;
  decline: (id: string, input: DeclineAskInput, bounds: WriteBounds) => Promise<Ask>;
  marks?: TextMarks;
  /** Called once the server has recorded the decline, as an answer from this card calls it. */
  onDeclined?: (id: string) => void;
  /** The palette the control and its dialog draw in (`TONES`): `main`'s, unless the ask body's
   *  host hands the page's. */
  palette?: AskPalette;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const [open, setOpen] = useState(false);
  const question = useQuestionLabel(ask);
  // The dialog shows a refused decline itself, over the note it keeps, so the write is inline:
  // the shell's indicator carries it only while it is out. Each press carries the ask it
  // declines (`AskPress`), so its landing reads again the ask it was made on, whichever ask the
  // card is drawn for by then. Its label holds the question's plain-text projection, the words
  // the card draws: the reading list's `write-label` (`DISPATCH_READING_SURFACES`) says why. The
  // press carries that line as it reads at the press, so it names its own ask's question too.
  const write = useOutstandingAnswerWrite({
    label: (press: DeclinePress) => `Decline of “${press.questionWords}”`,
    method: "POST",
    write: (press: DeclinePress, bounds) => decline(press.ask.id, press.input, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: (declined, press) => {
      setOpen(false);
      // The card reads its ask from the thread, so the record it swaps to is this decline, over
      // any read of the thread still out, which was asked before it and would put back the open
      // ask (`replaceQueryData`).
      if (declined !== null) {
        replaceQueryData<AskRead>(queryClient, ["ask-thread", press.ask.id], (current) =>
          current === undefined ? undefined : { ...current, ask: declined }
        );
      }
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
      invalidateOwnerReads(queryClient, press.ask);
      onDeclined?.(press.ask.id);
    },
  });

  const words = write.isPending ? ASK_DECLINE_WORDS.declining : ASK_DECLINE_WORDS.decline;
  // Inside `NoTooltips` (the new issue page, which draws the card on its rows) no control sets
  // a `title`: its `aria-label` names it, and below 768 px, where the control is its mark
  // alone, that label is what a reader hears.
  const tooltips = useTooltips();
  return (
    // It stands in the box's one line of controls, which spaces it (`AskBody`'s
    // `answerControls`): the way out of the question at the left, beside what the answer
    // reaches (CR-8).
    <>
      {question.reads}
      {/* A quiet control at the one control height, in the ink: Decline is no answer, so it
          takes neither Answer's fill nor Ask back's outline, and it is no link either (CR-6;
          the design's Part 5, 21.2 rule 3). Below 768 px it is its mark alone, named by its
          tooltip, so the box's four controls hold one line on a phone (critic v7's fault 2). */}
      <button
        aria-label={words}
        className={`${dsGhostControl} ${TONES[palette].control}`}
        disabled={write.isPending}
        onClick={() => setOpen(true)}
        title={tooltips ? words : undefined}
        type="button"
        {...marks?.pageChrome}
      >
        <DeclineIcon className="hidden max-md:block" />
        <span className="max-md:hidden">{words}</span>
      </button>
      {open ? (
        <DeclineDialog
          error={write.isError ? write.error : null}
          issueKey={ask.issue_key ?? undefined}
          marks={marks}
          onClose={() => {
            write.reset();
            setOpen(false);
          }}
          onSubmit={(note) =>
            submitGuard.guard(() =>
              write.mutate({
                ask,
                input: note === "" ? {} : { note },
                questionWords: question.line(),
              })
            )
          }
          palette={palette}
          project={ask.anchor_artifact?.project}
          saving={write.isPending}
        />
      ) : null}
    </>
  );
}
