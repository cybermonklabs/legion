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
  /** Whether the composer holds its draft: while its send is out, and for an Inbox reply
   *  through the read after it lands (`ComposerSend.readHeld`). */
  readonly sending: boolean;
}

/** What a send of the composer's does to it: the draft it clears once the send lands, and the
 *  hold on its fields while the send is out. */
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
  /** Capture blocks any click, input, change, paste or drop from Send's own task on, before React
   *  draws the held fieldset, and through an Inbox reply's read. The key handler lets focus and
   *  caret movement through. It blocks the browser's action only for keys the composer acts on or
   *  keys that would type. */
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

  // The fieldset is held, never disabled: capture refuses input while each field stays read-only.
  // Disabling the fieldset would move focus from its control to the page.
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
