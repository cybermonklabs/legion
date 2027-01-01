import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useRef, useState } from "react";

import { apiErrorMessage, type DeclineAskInput, declineAskRequest } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskRead } from "../../api/types";
import {
  armHeldClick,
  heldOrDisabled,
  refusedFor,
  useHeldThroughAnswer,
} from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import {
  backdrop40,
  overPageBoxLimit,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
} from "../../theme/classes";
import {
  card,
  dangerText,
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MentionField } from "../conversation/MentionField";
import { ReadWaitLine, useCardReadHold, useReadWait } from "../inbox/ask-read-copy";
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
import { type AskSubmitGuard, useAskSubmitGuard } from "../inbox/second-press";
import { useDialog } from "../shell/useDialog";
import {
  endedWithoutVerdict,
  stoppedWriteNote,
  type WriteFailure,
  writeFailure,
} from "../writes/keyed-write";
import { ASK_DECLINE_WORDS } from "./ask-body-words";
import { type AskPalette, authored, type TextMarks } from "./ask-text";
import { declineSubject, type HeldDecline, useDeclineOut, useHeldDecline } from "./decline-write";

const TONES = {
  main: {
    backdrop: backdrop40,
    count: textMutedOnSurface,
    dialog: card,
    explained: textMutedOnSurface,
    failed: dangerText,
    heading: textSecondaryOnSurface,
    label: undefined,
  },
  page: {
    backdrop: "bg-icon-rail/40",
    count: pageQuietText,
    dialog: `${pageHairBorder} ${pagePaperBg}`,
    explained: pageMutedText,
    failed: pageFailedText,
    heading: pageInkText,
    label: `block text-sm font-medium ${pageMutedText}`,
  },
} as const;

const PAGE_ACTS = {
  primary: `rounded-lg px-3 py-1.5 text-sm font-medium ${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  secondary: `rounded-lg border px-3 py-1.5 text-sm font-medium ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
} as const;

const NOTE_TOO_LONG = `The note is too long. It can hold at most ${DISPATCH_EVENT_BODY_MAX.toLocaleString("en-US")} characters.`;

export function declineFailure(refusal: Error, noteChanged = false): WriteFailure {
  const { done, what } = ASK_DECLINE_WORDS.stopped;
  if (noteChanged && endedWithoutVerdict(refusal)) {
    return {
      message: stoppedWriteNote(what, done, { anew: ASK_DECLINE_WORDS.again, stopped: refusal }),
      retryable: false,
    };
  }
  const { message, retryable } = writeFailure(
    { error: refusal, method: "POST" },
    what,
    done,
    apiErrorMessage(refusal, ASK_DECLINE_WORDS.failed)
  );
  return { message, retryable: retryable && !noteChanged };
}

function DeclineAct({
  children,
  look,
  marks,
  onPress,
  onRefusedPress,
  palette,
  pending,
  refused,
}: {
  children: string;
  look: keyof typeof PAGE_ACTS;
  marks: TextMarks | undefined;
  onPress: () => void;
  onRefusedPress?: () => void;
  palette: AskPalette;
  pending: boolean;
  refused?: string;
}): ReactNode {
  if (palette === "main") {
    return (
      <Button
        onClick={(event) => {
          armHeldClick(event);
          onPress();
        }}
        onClickCapture={refused === undefined ? undefined : onRefusedPress}
        pending={pending}
        {...refusedFor(refused)}
        variant={look}
        {...marks?.pageChrome}
      >
        {children}
      </Button>
    );
  }
  return (
    // biome-ignore lint/plugin/native-control: these two buttons move to the shared Button in a later change
    <button
      className={PAGE_ACTS[look]}
      {...heldOrDisabled(pending, refused !== undefined)}
      onClick={onPress}
      type="button"
      {...marks?.pageChrome}
    >
      {children}
    </button>
  );
}

function DeclineDialog({
  initialNote,
  issueKey,
  marks,
  onClose,
  onRetry,
  onSubmit,
  palette,
  project,
  readWait,
  refused,
  saving,
}: {
  refused: Pick<HeldDecline, "note" | "refusal"> | undefined;
  initialNote: string;
  issueKey?: string;
  marks: TextMarks | undefined;
  onClose: () => void;
  onRetry: () => void;
  onSubmit: (note: string) => void;
  palette: AskPalette;
  project?: string;
  readWait: string | null;
  saving: boolean;
}): ReactNode {
  const tones = TONES[palette];
  const [note, setNote] = useState(initialNote);
  const countId = useId();
  const held = useHeldThroughAnswer(saving);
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
  const stop = left < 0 ? NOTE_TOO_LONG : (readWait ?? undefined);
  const readHeld = useCardReadHold();
  const send = () => {
    if (!held && left >= 0 && !readHeld()) onSubmit(note.trim());
  };
  const failure =
    refused === undefined
      ? undefined
      : declineFailure(refused.refusal, note.trim() !== refused.note);

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${tones.backdrop}`} onClick={close} />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        <div
          aria-label={ASK_DECLINE_WORDS.decline}
          aria-modal="true"
          className={`pointer-events-auto relative flex max-h-full w-full max-w-sm flex-col gap-3 rounded-lg border p-4 shadow-xl short:-top-16 short:max-h-[calc(100%+4rem)] ${tones.dialog}`}
          ref={dialog.containerRef}
          role="dialog"
          {...marks?.authorText}
        >
          <h2 className={`text-sm font-semibold ${tones.heading}`} {...marks?.pageChrome}>
            {ASK_DECLINE_WORDS.decline}
          </h2>
          <div className="-m-1 min-h-0 scroll-p-1 space-y-3 overflow-y-auto p-1">
            <p className={`text-sm ${tones.explained}`} {...marks?.pageChrome}>
              {ASK_DECLINE_WORDS.explained}
            </p>
            <MentionField
              body={note}
              className={overPageBoxLimit}
              describedBy={[countId]}
              fieldRef={(handle) => {
                textareaRef.current = handle?.textarea() ?? null;
              }}
              held={held}
              issueKey={issueKey}
              label={ASK_DECLINE_WORDS.note}
              labelClassName={tones.label}
              maxLength={DISPATCH_EVENT_BODY_MAX}
              onChange={(change) => setNote(change.body)}
              onKeyDown={(event) => submitOnModifiedEnter(event, { onFormlessSubmit: send })}
              project={project}
              writing={dispatchWritingBox("ask-decline-note", "ask-decline")}
            />
            <p className={`text-xs ${tones.count}`} id={countId} {...marks?.pageChrome}>
              {authored(marks, left)}{" "}
              {left === 1 ? ASK_DECLINE_WORDS.character : ASK_DECLINE_WORDS.characters}
              {` ${ASK_DECLINE_WORDS.left}`}
            </p>
          </div>
          {failure === undefined ? null : (
            <QueryError
              message={failure.message}
              onRetry={failure.retryable ? onRetry : undefined}
              retrying={saving}
              tone={tones.failed}
            />
          )}
          <div className="flex items-center justify-end gap-2">
            <DeclineAct
              look="secondary"
              marks={marks}
              onPress={close}
              palette={palette}
              pending={saving}
            >
              {ASK_DECLINE_WORDS.cancel}
            </DeclineAct>
            <DeclineAct
              look="primary"
              marks={marks}
              onPress={send}
              onRefusedPress={send}
              palette={palette}
              pending={held}
              refused={stop}
            >
              {held ? ASK_DECLINE_WORDS.declining : ASK_DECLINE_WORDS.decline}
            </DeclineAct>
          </div>
          <ReadWaitLine mark={marks?.pageChrome} />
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
  const submitGuard = useAskSubmitGuard(ask.id);
  const setOpen = onOpenChange;
  const landed = (declined: Ask | null, declinedAsk: Ask) => {
    setOpen(false);
    if (declined !== null) {
      replaceQueryData<AskRead>(queryClient, ["ask-thread", declinedAsk.id], (current) =>
        current === undefined ? undefined : { ...current, ask: declined }
      );
    }
    void queryClient.invalidateQueries({ queryKey: ["ask-thread", declinedAsk.id] });
    void invalidateOwnerReads(queryClient, declinedAsk);
    onDeclined?.(declinedAsk.id);
  };
  const options: OutstandingAnswerWriteOptions<Ask, DeclinePress> = {
    drawnFor: declineSubject(ask.id),
    label: (press) => `Decline of “${press.questionWords}”`,
    keepsRefusal: true,
    onKeptSuccess: (declined) => landed(declined, ask),
    request: (press) => declineAskRequest(press.ask.id, press.input),
    subject: (press) => declineSubject(press.ask.id),
    onSettled: () => submitGuard.release(),
    onSuccess: (declined, press) => landed(declined, press.ask),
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
  readonly submitGuard: AskSubmitGuard;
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
  const readWait = useReadWait(ask.id);
  const held = useHeldDecline(ask.id);
  const out = useDeclineOut(ask.id);
  const [retried, setRetried] = useState<HeldDecline | undefined>(undefined);
  if (retried !== undefined && held !== undefined && held.refusal !== retried.refusal) {
    setRetried(undefined);
  }
  const saving = write.isPending || out !== undefined;
  const refused = held ?? (saving ? retried : undefined);
  const failure = refused === undefined ? undefined : declineFailure(refused.refusal);
  const retry = () => {
    if (held === undefined) return;
    setRetried(held);
    if (write.error === null) held.retry();
    else submitGuard.retryLast("decline", write);
  };
  return (
    <>
      {question.reads}
      {}
      {open || failure === undefined ? null : (
        <div className="mt-2" {...marks?.authorText}>
          <QueryError
            message={failure.message}
            onRetry={failure.retryable ? retry : undefined}
            retrying={saving}
          />
        </div>
      )}
      {open ? (
        <DeclineDialog
          initialNote={held?.note ?? out?.note ?? ""}
          issueKey={ask.issue_key ?? undefined}
          marks={marks}
          onClose={() => {
            held?.discard();
            write.reset();
            setOpen(false);
            submitGuard.cancelled();
          }}
          onRetry={retry}
          onSubmit={(note) =>
            submitGuard.guard("decline", () => {
              setRetried(undefined);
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
          readWait={readWait}
          refused={refused}
          saving={saving}
        />
      ) : null}
    </>
  );
}
