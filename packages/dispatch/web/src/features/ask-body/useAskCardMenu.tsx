import { type ReactNode, type RefObject, useRef, useState } from "react";

import { armHeldControl, pressOfWrite, type WritePress } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { PeoplePicker } from "../../components/PeoplePicker";
import { SplitButton, type SplitButtonItem } from "../../components/SplitButton";
import { TIMING_ACTION } from "../../lib/timing-contract";
import type { AskCardActions } from "../inbox/ask-card-keys";
import { DefinePopover, type SelectedWords, selectedWordsIn } from "../inbox/DefinePopover";
import { askWaitingOnPerson } from "../inbox/list-row";
import type { AskAnswerForm } from "../inbox/useAskAnswerForm";
import { type AskHandOnWrite, useCardAskHandOn } from "../inbox/useAskHandOn";
import { stepAsideFromSelection } from "../threads/SelectedWordsBar";
import { ASK_FORM_WORDS, ASK_HAND_ON_WORDS, ASK_MENU_WORDS } from "./ask-body-words";
import type { AskPalette, TextMarks } from "./ask-text";
import { DeclineControl } from "./DeclineControl";
import type { AskRewrite } from "./useAskRewrite";

const NOT_THE_ASKS = "[data-ask-anchor], [data-reply], [data-ask-unsent-reply]";

export interface AskCardMenu {
  readonly actions: AskCardActions | null;
  readonly actionsRef: RefObject<HTMLDivElement | null>;
  readonly asksBack: boolean;
  readonly define: () => (() => void) | undefined;
  readonly handOn: AskHandOnWrite;
  readonly overlays: ReactNode;
  readonly splitButton: (state: { onRefusedPress?: () => void; reasonId?: string }) => ReactNode;
}

export function useAskCardMenu({
  askBackRefused,
  assignee,
  form,
  formRef,
  marks,
  onDeclined,
  palette,
  rewriting,
  root,
  uploading,
}: {
  askBackRefused?: () => void;
  assignee: string | null;
  form: AskAnswerForm;
  formRef: RefObject<HTMLFormElement | null>;
  marks?: TextMarks;
  onDeclined?: (id: string) => void;
  palette: AskPalette;
  rewriting: AskRewrite;
  root: HTMLElement | null;
  uploading: boolean;
}): AskCardMenu {
  const {
    answerOut,
    answerRefusal,
    changing,
    clarificationRefusal,
    completed,
    displayedAsk,
    isApproval,
    otherSelected,
    pickHeld,
    questionBackOut,
    refusing,
    selected,
    sendClarification,
  } = form;
  const actionsRef = useRef<HTMLDivElement>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const [menuSelection, setMenuSelection] = useState<SelectedWords | null>(null);
  const [handOnOpen, setHandOnOpen] = useState(false);
  const [declineOpen, setDeclineOpen] = useState(false);
  const [definition, setDefinition] = useState<SelectedWords | null>(null);
  const handOn = useCardAskHandOn(displayedAsk, completed === null);
  const handOnHeld = useHeldThroughAnswer(handOn.pending);
  const isOpen = displayedAsk.state === "open";
  const declinable = isOpen && displayedAsk.kind === "question";
  const offersOptions = isApproval || (displayedAsk.options ?? []).length > 0;
  const asksBack =
    isOpen &&
    !changing &&
    offersOptions &&
    selected.length === 0 &&
    !otherSelected &&
    !answerOut &&
    !pickHeld;
  // The press `b` armed (`askBackNow`), held while the form refuses after its question back
  // (`refusing`) and through the commit after: inside `NoTooltips` the form refuses, and the
  // offered choice stays on the page, until the thread read after the question back is drawn, so a
  // hold that ended with the write would end the press before the choice leaves.
  const [keyPress, setKeyPress] = useState<WritePress>(null);
  useHeldThroughAnswer(refusing && keyPress !== null, keyPress);
  // `b` and the menu's Ask back: what the box holds goes as a question back now, through the
  // action's own send. An empty box is refused as the action refuses it, and a picture pasted
  // into the box holds it as the card's send key is held (`uploading`): a question back sent
  // before the upload lands goes without the picture; and while the form holds its sends
  // (`refusing`) nothing goes. The menu item names those refusals, so the menu never runs it; `b`
  // answers an empty box through the reason the host draws under the box (`askBackRefused`), and
  // says nothing of an upload, which the line under the box already says.
  // `b` takes the control the key acted from (`keyTarget`); the menu's item takes none:
  // `SplitButton` moves the focus to its chevron before it runs the item, and the chevron stays.
  const askBackNow = (keyTarget: Element | null = null) => {
    if (refusing || uploading) return;
    if (clarificationRefusal !== null) {
      askBackRefused?.();
      return;
    }
    // A key presses no control, so it arms none of the hand-offs a press arms. The question's
    // landing takes an offered choice away with its focused button, so the control `b` acted
    // from is armed here, as Ask back instead's own press arms itself (`heldPress`), and the
    // press is held through the question back's answer (`keyPress`, above): a control already held
    // as `b` acts, as Answer with it anyway is after Dispatch refused a question back, holds no
    // write of this one. The focus then goes on to a control that stays rather than to the page
    // body.
    if (keyTarget !== null && root?.contains(keyTarget) === true) {
      armHeldControl(keyTarget);
      setKeyPress(pressOfWrite());
    } else {
      setKeyPress(null);
    }
    sendClarification();
  };
  const [heldAskingBack, setHeldAskingBack] = useState<boolean | null>(null);
  const pressAskedBack = refusing ? (heldAskingBack ?? asksBack) : null;
  if (pressAskedBack !== heldAskingBack) setHeldAskingBack(pressAskedBack);
  const sendsQuestionBack = pressAskedBack ?? asksBack;
  const wordsInCard = () => {
    const active = document.activeElement;
    if (
      (active instanceof HTMLTextAreaElement || active instanceof HTMLInputElement) &&
      active.type !== "radio" &&
      active.type !== "checkbox"
    ) {
      return null;
    }
    return selectedWordsIn(root);
  };
  const selectionInCard = () => {
    const selected = wordsInCard();
    if (selected === null || root === null) return selected;
    const { range } = selected;
    const takesOthers = Array.from(root.querySelectorAll(NOT_THE_ASKS)).some((element) => {
      const shared = document.createRange();
      shared.selectNodeContents(element);
      if (shared.compareBoundaryPoints(Range.START_TO_START, range) < 0) {
        shared.setStart(range.startContainer, range.startOffset);
      }
      if (shared.compareBoundaryPoints(Range.END_TO_END, range) > 0) {
        shared.setEnd(range.endContainer, range.endOffset);
      }
      return shared.toString().trim() !== "";
    });
    return takesOthers ? null : selected;
  };
  const canDefine = () => selectionInCard() !== null;
  const openDefine = (picked: SelectedWords | null) => {
    if (picked === null) return false;
    setDefinition(picked);
    stepAsideFromSelection();
    return true;
  };
  const define = () => openDefine(selectionInCard());
  const changeMenuOpen = (open: boolean) => {
    if (open) setMenuSelection(selectionInCard());
    setMenuOpen(open);
  };
  const actions: AskCardActions | null =
    root === null || (!isOpen && !changing)
      ? null
      : {
          askBack: isOpen ? () => askBackNow(document.activeElement) : undefined,
          canDefine,
          closeDefinition: definition === null ? undefined : () => setDefinition(null),
          decline: declinable ? () => setDeclineOpen(true) : undefined,
          define,
          handOn: isOpen && !handOnHeld ? () => setHandOnOpen(true) : undefined,
          hasSelection: () => wordsInCard() !== null,
          rewrite: isApproval || !isOpen ? undefined : rewriting.start,
          send: () => {
            if (!uploading) formRef.current?.requestSubmit();
          },
          toggleOriginal: rewriting.toggleOriginal,
        };
  const menuGroups: SplitButtonItem[][] = !isOpen
    ? []
    : [
        [
          ...(isApproval
            ? []
            : [
                {
                  hotkey: "r",
                  id: "rewrite",
                  label: ASK_MENU_WORDS.rewrite,
                  refused: rewriting.running ? ASK_MENU_WORDS.rewrite_refused : undefined,
                  run: rewriting.start,
                },
              ]),
          ...(asksBack
            ? []
            : [
                {
                  hotkey: "b",
                  id: "ask-back",
                  label: ASK_MENU_WORDS.ask_back,
                  refused: refusing
                    ? ASK_MENU_WORDS.ask_back_held
                    : uploading
                      ? ASK_MENU_WORDS.ask_back_uploading
                      : (clarificationRefusal ?? undefined),
                  run: () => askBackNow(),
                },
              ]),
          {
            hotkey: "a",
            id: "hand-on",
            label: ASK_MENU_WORDS.hand_on,
            refused: handOnHeld ? ASK_MENU_WORDS.hand_on_refused : undefined,
            run: () => setHandOnOpen(true),
          },
        ],
        declinable
          ? [
              {
                hotkey: "n",
                id: "decline",
                label: ASK_MENU_WORDS.decline,
                run: () => setDeclineOpen(true),
              },
            ]
          : [],
        [
          {
            hotkey: "d",
            id: "define",
            label: ASK_MENU_WORDS.define,
            refused: menuSelection === null ? ASK_MENU_WORDS.define_refused : undefined,
            run: () => openDefine(menuSelection),
          },
        ],
      ];
  const actionLabel = asksBack ? ASK_FORM_WORDS.ask_back : ASK_FORM_WORDS.answer;
  const actionBusy = asksBack
    ? questionBackOut
      ? ASK_FORM_WORDS.sending
      : uploading
        ? ASK_FORM_WORDS.ask_back
        : undefined
    : refusing && answerOut
      ? ASK_FORM_WORDS.answering
      : uploading
        ? ASK_FORM_WORDS.answer
        : undefined;
  const actionRefusal = sendsQuestionBack ? clarificationRefusal : answerRefusal;
  const actionMark = asksBack
    ? undefined
    : { "data-dd-action-name": TIMING_ACTION.askAnswer, "data-timing-submit": "" };
  const splitButton = ({
    onRefusedPress,
    reasonId,
  }: {
    onRefusedPress?: () => void;
    reasonId?: string;
  }) => (
    <div className="inline-flex" ref={actionsRef}>
      <SplitButton
        action={actionLabel}
        actionBusy={actionBusy}
        actionHeld={refusing}
        actionMark={actionMark}
        actionRefusal={actionRefusal}
        actionRefusalShownBy={reasonId}
        groups={menuGroups}
        menuOpen={menuOpen}
        onActionRefusedPress={onRefusedPress}
        onMenuOpenChange={changeMenuOpen}
        wordsMark={marks?.pageChrome}
      />
    </div>
  );
  const overlays = (
    <>
      {}
      {declinable ? (
        <DeclineControl
          ask={displayedAsk}
          marks={marks}
          onDeclined={onDeclined}
          onOpenChange={setDeclineOpen}
          open={declineOpen}
          palette={palette}
        />
      ) : null}
      {handOnOpen ? (
        <PeoplePicker
          anchorRef={actionsRef}
          assignee={assignee}
          label={ASK_HAND_ON_WORDS.hand_to}
          onClose={() => setHandOnOpen(false)}
          onPick={(login) => {
            if (!handOnHeld) handOn.submit(login);
          }}
          waitingOn={askWaitingOnPerson(displayedAsk) ?? ""}
        />
      ) : null}
      {definition === null ? null : (
        <DefinePopover
          column={definition.column}
          onClose={() => setDefinition(null)}
          place={{ ask_id: displayedAsk.id }}
          range={definition.range}
          rect={definition.rect}
          retryKey="d"
          words={definition.words}
        />
      )}
    </>
  );
  return {
    actions,
    actionsRef,
    asksBack,
    define: () => (canDefine() ? define : undefined),
    handOn,
    overlays,
    splitButton,
  };
}
