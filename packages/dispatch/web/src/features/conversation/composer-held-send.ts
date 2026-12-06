import { type KeyboardEvent, type SyntheticEvent, useRef, useState } from "react";

import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useMountedRef } from "../../hooks/useMountedRef";
import { heldFromBrowser, MOVING_KEYS } from "./held-composer";
import type { HeldSend } from "./held-sends";
import type { HoldAfterSave, SentRequest } from "./send-request";
import type { ComposerSend } from "./useComposerSend";

/** Whether Send keeps the form's focus hand-off (`MentionComposerProps.heldSend`): while its
 *  send waits for an answer, until it becomes late, which releases the hand-off but not the
 *  draft. */
export function heldThroughAnswer(
  heldSend: boolean,
  sending: boolean,
  held: HeldSend | undefined
): boolean {
  return heldSend && sending && held?.status !== "late";
}

interface HeldSendInput {
  readonly clearDraft: () => void;
  readonly holdAfterSave: HoldAfterSave | undefined;
  readonly inline: boolean;
  readonly keepNothing: () => void;
  readonly onClose: () => void;
  readonly onSent: (answer: unknown) => void;
  readonly outgoing: ComposerSend;
  readonly outlined: boolean;
}

/** What a send of the composer's does to it: the draft it clears once the send lands, and the
 *  hold on its fields while the send is out and through an edit host's bounded read after it. */
export function useComposerHeldSend({
  clearDraft,
  holdAfterSave,
  inline,
  keepNothing,
  onClose,
  onSent,
  outgoing,
  outlined,
}: HeldSendInput) {
  // Capture Save's press in the send's own task, before the read its landing starts.
  const sendPress = useRef<WritePress>(null);
  const startSend = () => {
    sendPress.current = pressOfWrite();
  };
  // A landed save no longer has a held send. Keep its draft held until the host's read settles
  // or its request bound ends, without running out the send's own deadline.
  const [settling, setSettling] = useState(false);
  const settlingNow = useRef(false);
  const mounted = useMountedRef();
  const sending = outgoing.sending || settling;
  const heldNow = () => outgoing.sendingNow() || settlingNow.current;
  /** A send the server took, while this composer is mounted: the store has refreshed what it
   *  wrote. The draft is the composer's own, so it clears to what the channel it addresses now
   *  seeds. The host receives Dispatch's answer. The issue page's line stays where it is, and
   *  its host moves the focus to what was sent, so it is not closed. */
  const finishLanding = ({ edit: sentEdit }: SentRequest, answer: unknown) => {
    clearDraft();
    onSent(answer);
    if (!inline && sentEdit === undefined && !outlined) onClose();
  };
  const finishLandingNow = useRef(finishLanding);
  finishLandingNow.current = finishLanding;
  const landed = (sent: SentRequest, answer: unknown) => {
    const press = sendPress.current;
    sendPress.current = null;
    if (sent.edit === undefined || holdAfterSave === undefined) {
      finishLanding(sent, answer);
      return;
    }
    settlingNow.current = true;
    setSettling(true);
    const answered = () => {
      settlingNow.current = false;
      if (!mounted.current) return;
      setSettling(false);
      // A host can remove the editor in onSent's task, before an empty field was committed.
      keepNothing();
      finishLandingNow.current(sent, answer);
    };
    void holdAfterSave(sent.edit.id, press).then(answered, answered);
  };
  /** Capture blocks any click, input, change, paste or drop from Send's own task on, before React
   *  draws the held fieldset, and through the host's read after a landed save. The key handler
   *  lets focus and caret movement through. It blocks the browser's action only for keys the
   *  composer acts on or keys that would type. */
  const stopHeldComposerInput = (event: SyntheticEvent) => {
    if (!heldNow()) return;
    event.preventDefault();
    event.stopPropagation();
  };
  const stopHeldComposerKey = (event: KeyboardEvent) => {
    if (MOVING_KEYS[event.key] === true || !heldNow()) return;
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
  return { heldFieldset, heldNow, landed, sending, startSend };
}
