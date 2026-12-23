import type { KeyboardEvent, RefObject, SyntheticEvent } from "react";

import {
  armHeldControl,
  focusOnHeldControlLanding,
  holdHandOff,
  type WritePress,
} from "../../components/focus-place";

import { heldFromBrowser, MOVING_KEYS } from "./held-composer";
import type { HeldSend } from "./held-sends";
import type { SentRequest } from "./send-request";
import type { ComposerSend } from "./useComposerSend";

/** Whether Send keeps the form's focus hand-off held (`MentionComposerProps.heldSend`): while its
 *  send waits for an answer, until it becomes late, which releases this hold but neither the
 *  draft nor the press: the send's write keeps its press live while it is out
 *  (`pressFollowsWrite`). */
export function heldThroughAnswer(
  heldSend: boolean,
  sending: boolean,
  held: HeldSend | undefined
): boolean {
  return heldSend && sending && held?.status !== "late";
}

interface HeldSendInput {
  readonly clearDraft: () => void;
  /** The press of Retry on a finishing composer, while its send is out: the landing follows
   *  only it. Reset at every landing. */
  readonly finishingRetry: RefObject<WritePress | null>;
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly inline: boolean;
  readonly onClose: (byReader: boolean) => void;
  readonly onSent: (answer: unknown) => unknown;
  readonly outgoing: ComposerSend;
  readonly outlined: boolean;
  readonly sending: boolean;
}

export function createHeldSend({
  clearDraft,
  finishingRetry,
  formRef,
  inline,
  onClose,
  onSent,
  outgoing,
  outlined,
  sending,
}: HeldSendInput) {
  /** A send the server took, while this composer is mounted: the store has refreshed what it
   *  wrote. The draft is the composer's own, so it clears to what the channel it addresses now
   *  seeds. The host receives Dispatch's answer, and the send's `press` stays the reader's through
   *  the read the host answers, which draws what the send changed. The issue page's line stays
   *  where it is, and its host moves the focus to what was sent, so it is not closed. */
  const landed = ({ edit: sentEdit }: SentRequest, answer: unknown, press: WritePress) => {
    // Retry disappears as the write starts and can hand the focus to Send. On a decided
    // suggestion that Send disappears too. Follow only the automatic landing, not a
    // control the reader has since focused.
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
    clearDraft();
    holdThrough(onSent(answer), press);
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

/** Keeps `press` live until `read`, where it is a read, settles, failed or not, within the
 *  press's bound (`holdHandOff`). */
function holdThrough(read: unknown, press: WritePress): void {
  if (!(read instanceof Promise)) return;
  const release = holdHandOff(press);
  read.then(release, release);
}
