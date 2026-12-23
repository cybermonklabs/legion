import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useRef, useState } from "react";

import { apiErrorMessage, type DeclineAskInput, declineAskRequest } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskRead } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { type SubmitGuard, useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  backdrop40,
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  primaryButtonDisabled,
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
import type { AskPress } from "../inbox/ask-writes";
import {
  AskDeclineWritesContext,
  type OutstandingAnswerWrite,
  type OutstandingAnswerWriteOptions,
  useInboxAnswerWrite,
  useOwnAnswerWrite,
} from "../inbox/outstanding-answers";
import { invalidateOwnerReads } from "../inbox/owner-reads";
import { useQuestionLabel } from "../inbox/question-label";
import { useDialog } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ASK_DECLINE_WORDS } from "./ask-body-words";
import { type AskPalette, authored, type TextMarks } from "./ask-text";
import { declineSubject, useDeclineOut, useHeldDecline } from "./decline-write";

const TONES = {
  main: {
    backdrop: backdrop40,
    cancel: `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`,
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

export function declineRefusal(error: Error): string {
  return error instanceof SendStoppedError
    ? stoppedWriteNote(ASK_DECLINE_WORDS.stopped.what, ASK_DECLINE_WORDS.stopped.done, {
        anew: ASK_DECLINE_WORDS.again,
      })
    : apiErrorMessage(error, ASK_DECLINE_WORDS.failed);
}

function DeclineDialog({
  error,
  initialNote,
  issueKey,
  marks,
  onClose,
  onSubmit,
  palette,
  project,
  saving,
}: {
  error: Error | null;
  initialNote: string;
  issueKey?: string;
  marks: TextMarks | undefined;
  onClose: () => void;
  onSubmit: (note: string) => void;
  palette: AskPalette;
  project?: string;
  saving: boolean;
}): ReactNode {
  const tones = TONES[palette];
  const [note, setNote] = useState(initialNote);
  const countId = useId();
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const close = () => {
    if (!saving) onClose();
  };
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: textareaRef,
    onClose: close,
    open: true,
  });
  const left = DISPATCH_EVENT_BODY_MAX - note.length;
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
            fieldClassName={tones.field}
            fieldRef={(handle) => {
              textareaRef.current = handle?.textarea() ?? null;
            }}
            held={saving}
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
              {declineRefusal(error)}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <button
              className={`rounded-lg border px-3 py-1.5 text-sm font-medium ${tones.cancel}`}
              {...heldPress(saving, close)}
              type="button"
              {...marks?.pageChrome}
            >
              {ASK_DECLINE_WORDS.cancel}
            </button>
            <button
              className={`rounded-lg px-3 py-1.5 text-sm font-medium ${tones.decline}`}
              {...heldPress(saving, () => onSubmit(note.trim()))}
              disabled={left < 0}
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

interface DeclinePress extends AskPress {
  readonly input: DeclineAskInput;
  readonly questionWords: string;
}

export function DeclineControl({
  ask,
  marks,
  onDeclined,
  onOpenChange,
  open,
  palette = "main",
}: {
  ask: Ask;
  marks?: TextMarks;
  onDeclined?: (id: string) => void;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  palette?: AskPalette;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const setOpen = onOpenChange;
  const options: OutstandingAnswerWriteOptions<Ask, DeclinePress> = {
    label: (press) => `Decline of “${press.questionWords}”`,
    keepsRefusal: true,
    request: (press) => declineAskRequest(press.ask.id, press.input),
    subject: (press) => declineSubject(press.ask.id),
    onSettled: () => submitGuard.release(),
    onSuccess: (declined, press) => {
      setOpen(false);
      if (declined !== null) {
        replaceQueryData<AskRead>(queryClient, ["ask-thread", press.ask.id], (current) =>
          current === undefined ? undefined : { ...current, ask: declined }
        );
      }
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
      invalidateOwnerReads(queryClient, press.ask);
      onDeclined?.(press.ask.id);
    },
  };
  const inbox = useInboxAnswerWrite(useContext(AskDeclineWritesContext), ask.id, options);
  const drawn = { ask, marks, open, palette, setOpen, submitGuard };
  return inbox === undefined ? (
    <OwnDeclineControl {...drawn} options={options} />
  ) : (
    <DeclineView {...drawn} write={inbox} />
  );
}

interface DeclineDrawn {
  readonly ask: Ask;
  readonly marks: TextMarks | undefined;
  readonly open: boolean;
  readonly palette: AskPalette;
  readonly setOpen: (open: boolean) => void;
  readonly submitGuard: SubmitGuard;
}

function OwnDeclineControl({
  options,
  ...drawn
}: DeclineDrawn & { options: OutstandingAnswerWriteOptions<Ask, DeclinePress> }): ReactNode {
  return <DeclineView {...drawn} write={useOwnAnswerWrite(options)} />;
}

function DeclineView({
  ask,
  marks,
  open,
  palette,
  setOpen,
  submitGuard,
  write,
}: DeclineDrawn & { write: OutstandingAnswerWrite<DeclinePress> }): ReactNode {
  const question = useQuestionLabel(ask);
  const held = useHeldDecline(ask.id);
  const out = useDeclineOut(ask.id);
  return (
    <>
      {question.reads}
      {}
      {open || held === undefined ? null : (
        <div className="mt-2" {...marks?.authorText}>
          <QueryError message={declineRefusal(held.refusal)} />
        </div>
      )}
      {open ? (
        <DeclineDialog
          error={held?.refusal ?? null}
          initialNote={held?.note ?? out?.note ?? ""}
          issueKey={ask.issue_key ?? undefined}
          marks={marks}
          onClose={() => {
            held?.discard();
            write.reset();
            setOpen(false);
          }}
          onSubmit={(note) =>
            submitGuard.guard(() => {
              held?.supersede();
              write.mutate({
                ask,
                input: note === "" ? {} : { note },
                questionWords: question.line(),
              });
            })
          }
          palette={palette}
          project={ask.anchor_artifact?.project}
          saving={write.isPending || out !== undefined}
        />
      ) : null}
    </>
  );
}
