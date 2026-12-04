import type { KeyboardEvent, SubmitEvent, SyntheticEvent } from "react";

import { heldFromBrowser, MOVING_KEYS } from "./held-composer";
import type { HeldSend } from "./held-sends";
import type { SentRequest } from "./send-request";
import type { ComposerSend } from "./useComposerSend";

interface HeldSendInput {
  readonly canSubmit: boolean;
  readonly clearDraft: () => void;
  readonly closePicker: () => void;
  readonly dismissDiscardPrompt: () => void;
  readonly forgetUnsent: () => void;
  readonly inline: boolean;
  readonly onClose: () => void;
  readonly onSent: () => void;
  readonly outgoing: ComposerSend;
  readonly outlined: boolean;
  readonly refusedPress: () => void;
  readonly sentRequest: (refused: HeldSend | undefined) => SentRequest;
}

export function createHeldSend({
  canSubmit,
  clearDraft,
  closePicker,
  dismissDiscardPrompt,
  forgetUnsent,
  inline,
  onClose,
  onSent,
  outgoing,
  outlined,
  refusedPress,
  sentRequest,
}: HeldSendInput) {
  /** A send the server took, while this composer is mounted: the store has refreshed what it
   *  wrote. The draft is the composer's own, so it clears to what the channel it addresses now
   *  seeds. The issue page's line stays where it is, and its host moves the focus to what was
   *  sent, so it is not closed. */
  const landed = ({ edit: sentEdit }: SentRequest) => {
    clearDraft();
    onSent();
    if (!inline && sentEdit === undefined && !outlined) onClose();
  };
  /** Sends the draft as it stands, its whole request frozen here (`sentRequest`), so nothing done
   *  after this call can change where it goes. Until the server answers, one fieldset holds every
   *  control that could change or discard the draft; the held send covers that hold in this task
   *  before React draws the fieldset held. From here on the held send keeps the draft, so the
   *  unsent copy under the send name goes. */
  const send = () =>
    outgoing.send((refused) => {
      dismissDiscardPrompt();
      closePicker();
      forgetUnsent();
      return sentRequest(refused);
    });
  /** Capture blocks any click, input, change, paste or drop from Send's own task on, before React
   *  draws the held fieldset. The key handler lets focus and caret movement through. It blocks the
   *  browser's action only for keys the composer acts on or keys that would type. */
  const stopHeldComposerInput = (event: SyntheticEvent) => {
    if (!outgoing.sendingNow()) return;
    event.preventDefault();
    event.stopPropagation();
  };
  const stopHeldComposerKey = (event: KeyboardEvent) => {
    if (MOVING_KEYS[event.key] === true || !outgoing.sendingNow()) return;
    event.stopPropagation();
    if (heldFromBrowser(event)) event.preventDefault();
  };
  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (canSubmit) send();
    // Enter on the issue page's line is a press of its Send (`sendOnEnter`).
    else refusedPress();
  };

  // The fieldset is held, never disabled: capture refuses input while each field stays read-only.
  // Disabling the fieldset would move focus from its control to the page.
  const heldFieldset = {
    "aria-disabled": outgoing.sending || undefined,
    onChangeCapture: stopHeldComposerInput,
    onClickCapture: stopHeldComposerInput,
    onDropCapture: stopHeldComposerInput,
    onInputCapture: stopHeldComposerInput,
    onKeyDownCapture: stopHeldComposerKey,
    onPasteCapture: stopHeldComposerInput,
  };
  return { heldFieldset, landed, send, submit };
}
