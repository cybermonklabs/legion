import type { QueryClient } from "@tanstack/react-query";
import type { KeyboardEvent, RefObject, SyntheticEvent } from "react";

import { pressThroughReads } from "../../api/read-bound";
import {
  armHeldControl,
  focusOnHeldControlLanding,
  type WritePress,
} from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { useInboxComposerHold } from "../inbox/send-form-landing";
import { heldFromBrowser, MOVING_KEYS } from "./held-composer";
import type { SentRequest } from "./send-request";
import type { ComposerSend } from "./useComposerSend";

export function useComposerHold(outgoing: ComposerSend, heldSend: boolean): boolean {
  const { held, inboxThreadId, preparingFocus, readHeld, sending } = outgoing;
  const inInbox = inboxThreadId !== undefined;
  const holds = sending || (inInbox && readHeld);
  const listHold = useInboxComposerHold(inboxThreadId);
  useHeldThroughAnswer(
    (inInbox && (holds || listHold !== undefined)) ||
      (heldSend && sending && held?.status !== "late"),
    inInbox ? (preparingFocus ?? (held === undefined ? listHold : held.focus) ?? null) : undefined
  );
  return holds;
}

interface HeldSendInput {
  readonly client: QueryClient;
  readonly clearDraft: () => void;
  readonly finishingRetry: RefObject<WritePress | null>;
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly inline: boolean;
  readonly keepNothing?: () => void;
  readonly onClose: (byReader: boolean) => void;
  readonly onSent: (answer: unknown, byReader: boolean) => unknown;
  readonly outgoing: ComposerSend;
  readonly sending: boolean;
}

export function createHeldSend({
  client,
  clearDraft,
  finishingRetry,
  formRef,
  inline,
  keepNothing,
  onClose,
  onSent,
  outgoing,
  sending,
}: HeldSendInput) {
  const landed = ({ edit: sentEdit }: SentRequest, answer: unknown, press: WritePress) => {
    const form = formRef.current;
    const active = document.activeElement;
    if (
      form !== null &&
      active !== null &&
      form.contains(active) &&
      focusOnHeldControlLanding(finishingRetry.current, form)
    ) {
      armHeldControl(active);
    }
    finishingRetry.current = null;
    keepNothing?.();
    clearDraft();
    pressThroughReads(client, press, () => onSent(answer, press !== null));
    if (!inline && sentEdit === undefined) onClose(false);
  };
  const stopHeldComposerInput = (event: SyntheticEvent) => {
    if (!sending && !outgoing.sendingNow()) return;
    event.preventDefault();
    event.stopPropagation();
  };
  const stopHeldComposerKey = (event: KeyboardEvent) => {
    if (MOVING_KEYS[event.key] === true || (!sending && !outgoing.sendingNow())) return;
    event.stopPropagation();
    if (heldFromBrowser(event)) event.preventDefault();
  };

  const heldFieldset = {
    "aria-disabled": sending || undefined,
    onChangeCapture: stopHeldComposerInput,
    onClickCapture: stopHeldComposerInput,
    onDropCapture: stopHeldComposerInput,
    onInputCapture: stopHeldComposerInput,
    onKeyDownCapture: stopHeldComposerKey,
    onPasteCapture: stopHeldComposerInput,
  };
  return { heldFieldset, landed };
}
