import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useContext,
  useRef,
  useState,
} from "react";

import { armAcceptedPress, pressOfWrite, type WritePress } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { PeoplePicker } from "../../components/PeoplePicker";
import { SplitButton, type SplitButtonItem } from "../../components/SplitButton";
import { keyText } from "../../hooks/key-text";
import { useActionKeys } from "../../hooks/keymap";
import { TIMING_ACTION } from "../../lib/timing-contract";
import type { AskCardActions } from "../inbox/ask-card-keys";
import { DefinePopover, type SelectedWords, selectedWordsIn } from "../inbox/DefinePopover";
import { askWaitingOnPerson } from "../inbox/list-row";
import type { AskAnswerForm } from "../inbox/useAskAnswerForm";
import { type AskHandOnWrite, useCardAskHandOn } from "../inbox/useAskHandOn";
import { stepAsideFromSelection } from "../threads/SelectedWordsBar";
import { useCardReadHold, useReadWait } from "../writes/read-hold";
import { QuestionWordsPlace } from "./answer-actions-slot";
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
  readonly openDecline: (() => void) | undefined;
  readonly overlays: {
    readonly decline: ComponentProps<typeof DeclineControl> | undefined;
    readonly definition: ComponentProps<typeof DefinePopover> | undefined;
    readonly handOn: ComponentProps<typeof PeoplePicker> | undefined;
  };
  readonly split: Omit<
    SplitButtonProps,
    "actionForm" | "actionRefusalShownBy" | "look" | "onActionRefusedPress" | "size"
  >;
}

type SplitButtonProps = ComponentProps<typeof SplitButton>;

export function AskMenuButton({
  form,
  look,
  menu,
  menuOnly = false,
  onRefusedPress,
  reasonId,
  size,
}: Pick<SplitButtonProps, "look" | "size"> & {
  form?: string;
  menu: Pick<AskCardMenu, "actionsRef" | "split">;
  menuOnly?: boolean;
  onRefusedPress?: () => void;
  reasonId?: string;
}): ReactNode {
  return (
    <div className="inline-flex" ref={menu.actionsRef}>
      <SplitButton
        {...menu.split}
        action={menuOnly ? undefined : menu.split.action}
        actionForm={form}
        actionRefusalShownBy={reasonId}
        look={look}
        onActionRefusedPress={onRefusedPress}
        size={size}
      />
    </div>
  );
}

export function AskMenuOverlays({
  decline,
  definition,
  handOn,
}: AskCardMenu["overlays"]): ReactNode {
  return (
    <>
      {decline === undefined ? null : <DeclineControl {...decline} />}
      {handOn === undefined ? null : <PeoplePicker {...handOn} />}
      {definition === undefined ? null : <DefinePopover {...definition} />}
    </>
  );
}

export function useAskCardMenu({
  askBackRefused,
  assignee,
  footPick,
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
  footPick: boolean | undefined;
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
  const readHeld = useCardReadHold();
  const readWait = useReadWait() ?? undefined;
  const questionWords = useContext(QuestionWordsPlace);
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
  const picked = footPick ?? (selected.length > 0 || otherSelected);
  const asksBack = isOpen && !changing && offersOptions && !picked && !answerOut && !pickHeld;
  const [keyPress, setKeyPress] = useState<WritePress>(null);
  useHeldThroughAnswer(refusing && keyPress !== null, keyPress);
  const askBackNow = (keyTarget: Element | null = null) => {
    if (refusing || uploading) return;
    if (clarificationRefusal !== null) {
      askBackRefused?.();
      return;
    }
    if (
      keyTarget !== null &&
      (root?.closest("[data-ask-card]") ?? root)?.contains(keyTarget) === true
    ) {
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
    return selectedWordsIn(root, questionWords);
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
    if (readHeld()) return true;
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
                  refused: rewriting.running ? ASK_MENU_WORDS.rewrite_refused : readWait,
                  run: rewriting.start,
                  shortcuts: rewriteKeys,
                },
                {
                  id: "rewrite-with-instructions",
                  label: ASK_MENU_WORDS.rewrite_with_instructions,
                  refused: rewriting.running ? ASK_MENU_WORDS.rewrite_refused : readWait,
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
            refused: handOnHeld ? ASK_MENU_WORDS.hand_on_refused : readWait,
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
            refused: menuSelection === null ? ASK_MENU_WORDS.define_refused : readWait,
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
  return {
    actions,
    actionsRef,
    asksBack,
    define: () => (canDefine() ? define : undefined),
    handOn,
    openDecline: declinable ? () => setDeclineOpen(true) : undefined,
    overlays: {
      decline: declinable
        ? {
            ask: displayedAsk,
            marks,
            onDeclined,
            onOpenChange: setDeclineOpen,
            open: declineOpen,
            palette,
          }
        : undefined,
      definition:
        definition === null
          ? undefined
          : {
              column: definition.column,
              onClose: () => setDefinition(null),
              place: { ask_id: displayedAsk.id },
              range: definition.range,
              rect: definition.rect,
              retryKey: keyText(defineKeys[0] ?? ""),
              words: definition.words,
            },
      handOn: handOnOpen
        ? {
            ...handOnPeople(displayedAsk, assignee),
            anchorRef: actionsRef,
            onOpenChange: setHandOnOpen,
            onPick: (login: string) => {
              if (!handOnHeld && login !== askWaitingOnPerson(displayedAsk)) handOn.submit(login);
            },
            open: true,
          }
        : undefined,
    },
    split: {
      action: actionLabel,
      actionBusy,
      actionHeld: refusing,
      actionMark,
      actionRefusal,
      groups: menuGroups,
      menuOpen,
      onMenuOpenChange: changeMenuOpen,
      wordsMark: marks?.pageChrome,
    },
  };
}
