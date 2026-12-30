import { type ReactNode, type RefObject, useRef, useState } from "react";

import { armAcceptedPress, pressOfWrite, type WritePress } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { PeoplePicker } from "../../components/PeoplePicker";
import { SplitButton, type SplitButtonItem } from "../../components/SplitButton";
import { TIMING_ACTION } from "../../lib/timing-contract";
import type { AskCardActions } from "../inbox/ask-card-keys";
import { DefinePopover, type SelectedWords, selectedWordsIn } from "../inbox/DefinePopover";
import { askWaitingOnPerson } from "../inbox/list-row";
import type { AskAnswerForm } from "../inbox/useAskAnswerForm";
import { type AskHandOnWrite, useCardAskHandOn } from "../inbox/useAskHandOn";
import { keyText } from "../shell/key-text";
import { useActionKeys } from "../shell/keymap";
import { stepAsideFromSelection } from "../threads/SelectedWordsBar";
import { ASK_FORM_WORDS, ASK_MENU_WORDS } from "./ask-body-words";
import type { AskPalette, TextMarks } from "./ask-text";
import { DeclineControl } from "./DeclineControl";
import { handOnPeople } from "./hand-on-people";
import type { AskRewrite } from "./useAskRewrite";

const NOT_THE_ASKS = "[data-ask-anchor], [data-reply], [data-ask-unsent-reply]";

export interface AskCardMenu {
  readonly actions: AskCardActions | null;
  readonly actionsRef: RefObject<HTMLDivElement | null>;
  readonly asksBack: boolean;
  readonly define: () => (() => void) | undefined;
  readonly handOn: AskHandOnWrite;
  // biome-ignore lint/plugin: a free element prop; the shared design's migration replaces it
  readonly overlays: ReactNode;
  // biome-ignore lint/plugin: a free element prop; the shared design's migration replaces it
  readonly splitButton: (state: {
    onRefusedPress?: () => void;
    reasonId?: string;
    size?: "regular" | "small";
  }) => ReactNode;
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
  const askBackKeys = useActionKeys("inbox.ask-back");
  const rewriteKeys = useActionKeys("inbox.rewrite");
  const rewriteWithInstructionsKeys = useActionKeys("inbox.rewrite-with-instructions");
  const handOnKeys = useActionKeys("inbox.hand-on");
  const declineKeys = useActionKeys("inbox.decline");
  const defineKeys = useActionKeys("global.define");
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
  const [keyPress, setKeyPress] = useState<WritePress>(null);
  useHeldThroughAnswer(refusing && keyPress !== null, keyPress);
  const askBackNow = (keyTarget: Element | null = null) => {
    if (refusing || uploading) return;
    if (clarificationRefusal !== null) {
      askBackRefused?.();
      return;
    }
    if (keyTarget !== null && root?.contains(keyTarget) === true) {
      armAcceptedPress(keyTarget);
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
          isApproval,
          rewrite:
            isApproval || !isOpen ? undefined : () => rewriting.start(document.activeElement),
          rewriteWithInstructions:
            isApproval || !isOpen
              ? undefined
              : () => rewriting.startWithInstructions(document.activeElement),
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
                  id: "rewrite",
                  label: ASK_MENU_WORDS.rewrite,
                  refused: rewriting.running ? ASK_MENU_WORDS.rewrite_refused : undefined,
                  run: rewriting.start,
                  shortcuts: rewriteKeys,
                },
                {
                  id: "rewrite-with-instructions",
                  label: ASK_MENU_WORDS.rewrite_with_instructions,
                  refused: rewriting.running ? ASK_MENU_WORDS.rewrite_refused : undefined,
                  run: rewriting.startWithInstructions,
                  shortcuts: rewriteWithInstructionsKeys,
                },
              ]),
          ...(asksBack
            ? []
            : [
                {
                  id: "ask-back",
                  label: ASK_MENU_WORDS.ask_back,
                  refused: refusing
                    ? ASK_MENU_WORDS.ask_back_held
                    : uploading
                      ? ASK_MENU_WORDS.ask_back_uploading
                      : (clarificationRefusal ?? undefined),
                  run: () => askBackNow(),
                  shortcuts: askBackKeys,
                },
              ]),
          {
            id: "hand-on",
            label: ASK_MENU_WORDS.hand_on,
            refused: handOnHeld ? ASK_MENU_WORDS.hand_on_refused : undefined,
            run: () => setHandOnOpen(true),
            shortcuts: handOnKeys,
          },
        ],
        declinable
          ? [
              {
                id: "decline",
                label: ASK_MENU_WORDS.decline,
                run: () => setDeclineOpen(true),
                shortcuts: declineKeys,
              },
            ]
          : [],
        [
          {
            id: "define",
            label: ASK_MENU_WORDS.define,
            refused: menuSelection === null ? ASK_MENU_WORDS.define_refused : undefined,
            run: () => openDefine(menuSelection),
            shortcuts: defineKeys,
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
    size,
  }: {
    onRefusedPress?: () => void;
    reasonId?: string;
    size?: "regular" | "small";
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
        size={size}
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
          {...handOnPeople(displayedAsk, assignee)}
          anchorRef={actionsRef}
          onOpenChange={setHandOnOpen}
          onPick={(login: string) => {
            if (!handOnHeld && login !== askWaitingOnPerson(displayedAsk)) handOn.submit(login);
          }}
          open
        />
      ) : null}
      {definition === null ? null : (
        <DefinePopover
          column={definition.column}
          onClose={() => setDefinition(null)}
          place={{ ask_id: displayedAsk.id }}
          range={definition.range}
          rect={definition.rect}
          retryKey={keyText(defineKeys[0] ?? "")}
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
