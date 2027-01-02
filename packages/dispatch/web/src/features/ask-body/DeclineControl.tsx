import type { Ask, AskRead } from "@legion/contracts";
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button, PaletteScope } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useRef, useState } from "react";
import { apiErrorMessage, type DeclineAskInput, declineAskRequest } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import { AppDialog, AppDialogActions, AppDialogTitle } from "../../components/AppDialog";
import { armHeldClick, refusedFor, useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { overPageBoxLimit, pageFailedText } from "../../theme/classes";
import {
  dangerText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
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
import { doubtedNote, type WriteFailure, writeFailure } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { ReadWaitLine, useReadWait } from "../writes/read-hold";
import { type AskSubmitGuard, useAskSubmitGuard } from "../writes/second-press";
import { ASK_DECLINE_WORDS } from "./ask-body-words";
import { type AskPalette, authored, type TextMarks } from "./ask-text";
import {
  type DeclineOut,
  declineSubject,
  type HeldDecline,
  useDeclineOut,
  useHeldDecline,
} from "./decline-write";

const TONES = {
  main: {
    count: textMutedOnSurface,
    explained: textMutedOnSurface,
    failed: dangerText,
    label: undefined,
  },
  page: {
    count: pageQuietText,
    explained: pageMutedText,
    failed: pageFailedText,
    label: `block text-sm font-medium ${pageMutedText}`,
  },
} as const;

const NOTE_TOO_LONG = `The note is too long. It can hold at most ${DISPATCH_EVENT_BODY_MAX.toLocaleString("en-US")} characters.`;

export function declineFailure(refusal: Error, noteChanged = false): WriteFailure {
  const { done, what } = ASK_DECLINE_WORDS.stopped;
  const doubted = noteChanged
    ? doubtedNote(refusal, what, done, ASK_DECLINE_WORDS.again)
    : undefined;
  if (doubted !== undefined) return { message: doubted, retryable: false };
  const { message, retryable } = writeFailure(
    { error: refusal, method: "POST" },
    what,
    done,
    apiErrorMessage(refusal, ASK_DECLINE_WORDS.failed)
  );
  return { message, retryable: retryable && !noteChanged };
}

function DeclineDialog({
  initialNote,
  issueKey,
  marks,
  onClose,
  onRetry,
  onSubmit,
  out,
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
  out: DeclineOut | undefined;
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
  const left = DISPATCH_EVENT_BODY_MAX - note.length;
  const refusal = left < 0 ? NOTE_TOO_LONG : (readWait ?? undefined);
  const send = () => {
    if (!held && left >= 0) onSubmit(note.trim());
  };
  const failure =
    refused === undefined
      ? undefined
      : declineFailure(refused.refusal, note.trim() !== refused.note);

  return (
    <PaletteScope name={palette === "page" ? "page" : null}>
      <AppDialog
        {...marks?.authorText}
        backdrop={40}
        className="flex flex-col gap-3"
        initialFocusRef={textareaRef}
        label={ASK_DECLINE_WORDS.decline}
        onClose={close}
        placement="top-card"
        width="sm"
      >
        <AppDialogTitle {...marks?.pageChrome}>{ASK_DECLINE_WORDS.decline}</AppDialogTitle>
        <div className="-m-1 min-h-24 scroll-p-1 space-y-3 overflow-y-auto p-1">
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
        {out?.late === undefined ? null : (
          <LateStatus
            marks={marks?.pageChrome}
            onStop={out.stop}
            stopping={out.late.stopping}
            text={ASK_DECLINE_WORDS.stopped.late}
            tone={tones.explained}
          />
        )}
        {failure === undefined ? null : (
          <QueryError
            message={failure.message}
            onRetry={failure.retryable ? onRetry : undefined}
            retrying={saving}
            tone={tones.failed}
          />
        )}
        <AppDialogActions>
          <Button
            {...marks?.pageChrome}
            onClick={(event) => {
              armHeldClick(event);
              close();
            }}
            pending={saving}
          >
            {ASK_DECLINE_WORDS.cancel}
          </Button>
          <Button
            {...marks?.pageChrome}
            {...refusedFor(refusal)}
            onClick={(event) => {
              armHeldClick(event);
              send();
            }}
            onClickCapture={refusal === undefined ? undefined : send}
            pending={held}
            variant="primary"
            wrap
          >
            {held ? ASK_DECLINE_WORDS.declining : ASK_DECLINE_WORDS.decline}
          </Button>
        </AppDialogActions>
        <ReadWaitLine mark={marks?.pageChrome} />
      </AppDialog>
    </PaletteScope>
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
  const readWait = useReadWait();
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
          out={out}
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
