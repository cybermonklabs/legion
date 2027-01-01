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
import { useReadWait } from "../inbox/ask-read-copy";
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
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ASK_DECLINE_WORDS } from "./ask-body-words";
import { type AskPalette, authored, type TextMarks } from "./ask-text";
import { declineSubject, useDeclineOut, useHeldDecline } from "./decline-write";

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

export function declineRefusal(error: Error): string {
  return error instanceof SendStoppedError
    ? stoppedWriteNote(ASK_DECLINE_WORDS.stopped.what, ASK_DECLINE_WORDS.stopped.done, {
        anew: ASK_DECLINE_WORDS.again,
      })
    : apiErrorMessage(error, ASK_DECLINE_WORDS.failed);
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
  error,
  initialNote,
  issueKey,
  marks,
  onClose,
  onSubmit,
  palette,
  project,
  readWait,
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
  const refused = left < 0 ? NOTE_TOO_LONG : (readWait ?? undefined);
  const [waitPressed, setWaitPressed] = useState(false);
  const send = () => {
    if (held) return;
    if (refused === undefined) onSubmit(note.trim());
    else if (refused === readWait) setWaitPressed(true);
  };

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
          {error === null ? null : (
            <p className={`text-sm ${tones.failed}`} role="alert">
              {declineRefusal(error)}
            </p>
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
              refused={refused}
            >
              {held ? ASK_DECLINE_WORDS.declining : ASK_DECLINE_WORDS.decline}
            </DeclineAct>
          </div>
          {waitPressed && readWait !== null ? (
            <p aria-hidden="true" className={`text-xs ${tones.count}`} {...marks?.pageChrome}>
              {readWait}
            </p>
          ) : null}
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
      void invalidateOwnerReads(queryClient, press.ask);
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
            submitGuard.cancelled();
          }}
          onSubmit={(note) =>
            submitGuard.guard("decline", () => {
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
          saving={write.isPending || out !== undefined}
        />
      ) : null}
    </>
  );
}
