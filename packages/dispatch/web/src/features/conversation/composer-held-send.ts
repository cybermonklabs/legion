import type { QueryClient } from "@tanstack/react-query";
import type { KeyboardEvent, RefObject, SyntheticEvent } from "react";

import { pressThroughReads } from "../../api/read-bound";
import {
  armHeldControl,
  focusOnHeldControlLanding,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";

import { heldFromBrowser, MOVING_KEYS } from "./held-composer";
import type { HeldSend } from "./held-sends";
import type { SentRequest } from "./send-request";
import type { ComposerSend } from "./useComposerSend";

export function heldThroughAnswer(
  heldSend: boolean,
  sending: boolean,
  held: HeldSend | undefined
): boolean {
  return heldSend && sending && held?.status !== "late";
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
  readonly outlined: boolean;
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
  outlined,
  sending,
}: HeldSendInput) {
  const landed = ({ edit: sentEdit }: SentRequest, answer: unknown, sentUnder: WritePress) => {
    let press = sentUnder;
    const form = formRef.current;
    const active = document.activeElement;
    if (
      form !== null &&
      active !== null &&
      form.contains(active) &&
      focusOnHeldControlLanding(finishingRetry.current, form)
    ) {
      armHeldControl(active);
      press = pressOfWrite();
    }
    finishingRetry.current = null;
    keepNothing?.();
    clearDraft();
    pressThroughReads(client, press, () => onSent(answer, press !== null));
    if (!inline && sentEdit === undefined && !outlined) onClose(false);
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
