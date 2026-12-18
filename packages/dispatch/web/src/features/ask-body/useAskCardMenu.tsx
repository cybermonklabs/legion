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

/** The parts of an ask's body whose words are not the ask's own, which Define is not offered
 *  over: the anchor's quote and its document link (`AskAnchorHeader`), the words of the document
 *  the ask is anchored in, and, in the thread the body draws among its parts
 *  (`AskBodyProps.thread`), each reply and the reply the reader did not send (`UnsentReply`). */
const NOT_THE_ASKS = "[data-ask-anchor], [data-reply], [data-ask-unsent-reply]";

/** The card's split button and the actions its menu holds, as `useAskCardMenu` answers them. */
export interface AskCardMenu {
  /** What the card's keys press (`useAskCardScope`): null while the body draws no ask the reader
   *  can answer or change. */
  readonly actions: AskCardActions | null;
  /** The split button, under which Hand this question to… opens its picker. */
  readonly actionsRef: RefObject<HTMLDivElement | null>;
  /** Whether the action sends what the box holds as a question back: on an ask that offers
   *  options while none is picked and no answer of it is out. */
  readonly asksBack: boolean;
  /** Returns the runner that opens Define on the words selected now, or undefined when Define
   *  does not take the selection (none selected, or words of `AskAnchorHeader`'s
   *  `data-ask-anchor`, of a reply of the ask's thread or of its unsent reply: `NOT_THE_ASKS`). */
  readonly define: () => (() => void) | undefined;
  /** The hand-on write that Hand this question to… makes. */
  readonly handOn: AskHandOnWrite;
  /** What the menu opens over the card: Decline to answer's dialog, Hand this question to…'s
   *  picker, and Define. */
  readonly overlays: ReactNode;
  /** The open ask's action, Answer, or Ask back while it sends a question back (`asksBack`), and
   *  the menu of the card's other actions, wired to `AskAnswerArea`'s refusal state. */
  readonly splitButton: (state: { onRefusedPress?: () => void; reasonId?: string }) => ReactNode;
}

/**
 * The card's split button (`SplitButton`): its action, and a menu of the card's other actions -
 * Rewrite, Ask back, Hand this question to…, Decline to answer and Define selected words - which
 * the card's keys press too (`inbox/ask-card-keys.ts`). The hook holds what those actions open:
 * the picker of the person to hand the question to and the hand-on it makes, Decline to answer's
 * dialog, and Define.
 *
 * On an ask that offers options - a question with options, and an approval request - an answer is
 * an option, or Other with the reader's own words, so what the box holds while no option is picked
 * is a question back: the action reads Ask back until an option is picked, and Answer after.
 * While an answer of the ask is out - the form's own, or a kept one's Retry, which a card drawn
 * for the ask again holds no pick of - the action is that answer's, and reads "Answering…"; while
 * a question back of the ask is out it reads "Sending…". On an ask that offers no options the
 * box's text is the answer, and the action is Answer.
 *
 * `b` and the menu's Ask back send what the box holds as a question back at once, through that
 * same send, and refuse an empty box as the action does ("Write something first."): neither puts
 * the box into a mode of its own. The menu offers Ask back wherever the action reads Answer, and
 * never where the action already asks back.
 */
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
  /** Says under the box why Ask back refuses what it holds, for `b`, which has no button of its
   *  own to describe it (`AskAnswerArea`'s `refusedPress`). */
  askBackRefused?: () => void;
  /** The assignee of the ask's own issue, whom the picker lists first. */
  assignee: string | null;
  form: AskAnswerForm;
  /** The answer form, which the card's key sends. */
  formRef: RefObject<HTMLFormElement | null>;
  marks?: TextMarks;
  /** Called once the server has recorded the reader's decline. */
  onDeclined?: (id: string) => void;
  /** The palette Decline to answer's dialog draws in. */
  palette: AskPalette;
  rewriting: AskRewrite;
  /** The body's root while it draws an ask to answer: Define reads the words selected in it. */
  root: HTMLElement | null;
  /** Whether a file pasted or dropped into the answer box is still uploading. */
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
  // Define reads the words selected when the menu opened: the menu's own focus may draw the
  // selection as inactive, and a press on an item must still find it.
  const [menuSelection, setMenuSelection] = useState<SelectedWords | null>(null);
  const [handOnOpen, setHandOnOpen] = useState(false);
  const [declineOpen, setDeclineOpen] = useState(false);
  const [definition, setDefinition] = useState<SelectedWords | null>(null);
  // The hand-on write of an open ask, which the menu's Hand this question to… makes. Inside an
  // Inbox it is the Inbox's write of the ask (`AskHandOnWritesContext`), as `AskHandOn`'s is: the
  // optimistic `waiting_on_person` takes the row out of the Inbox's own list as the write starts,
  // so the Inbox keeps the row where the reader saw it while the write is out, and the write and
  // its refusal outlive this card. Outside an Inbox it is the card's own, which holds nothing,
  // since no list there can drop the card. Either way it carries a hand-on of the ask a reload
  // kept, which the card's turn line says while the body draws it, which is while it draws no
  // settled record (`useCardAskHandOn`).
  const handOn = useCardAskHandOn(displayedAsk, completed === null);
  // Every way the menu hands the question on is held while a hand-on of it is out, whichever
  // surface pressed it, and through the commit after its answer (`useHeldThroughAnswer`), as
  // `AskHandOn`'s list is: the item is refused, its key opens no picker and the picker hands it
  // to nobody. So a second pick never goes out under a new key beside one still out.
  const handOnHeld = useHeldThroughAnswer(handOn.pending);
  const isOpen = displayedAsk.state === "open";
  const declinable = isOpen && displayedAsk.kind === "question";
  const offersOptions = isApproval || (displayedAsk.options ?? []).length > 0;
  // While nothing is picked, the form's hold (`pickHeld`) keeps the action at Answer, never an
  // implicit Ask back that sends the box in one press: over words whose pick the card cannot know,
  // until the reader picks or edits, and on an ask whose answer landed, until the card leaves or
  // the Inbox adopts its read after that answer. A question back out - a kept one's Retry, or the
  // Inbox's of a card drawn before this one - reads "Sending…" on the action only where this rule
  // makes the action Ask back, where nothing is picked (`questionBackOut`, below); `b` and the
  // menu's Ask back leave the action as it was, over a pick or on an ask with no options.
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
  // Whether the action sends a question back, read as the form's held values are (`held` in
  // `useAskAnswerForm`): while the form refuses, as the press found it, recorded while rendering
  // in the first render that refuses. A question back that lands turns the action back into
  // Answer where an option is picked, which stays refused rather than `disabled` until the form
  // stops refusing.
  const [heldAskingBack, setHeldAskingBack] = useState<boolean | null>(null);
  const pressAskedBack = refusing ? (heldAskingBack ?? asksBack) : null;
  if (pressAskedBack !== heldAskingBack) setHeldAskingBack(pressAskedBack);
  const sendsQuestionBack = pressAskedBack ?? asksBack;
  /** The words the reader selected in the body, outside any field: the card's `q` applies over
   *  them (`hasSelection`) and quotes them. */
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
  /** Those words where Define takes them, which are the ask's own: none where the selection and
   *  an element of `NOT_THE_ASKS` share text, read from the later of their two starts to the
   *  earlier of their two ends. A selection that crosses the thread's block or its controls alone,
   *  as one from the question into the options crosses an open ask's thread with no replies under
   *  Oldest first, or whose boundary only reaches into a reply, as Chromium's triple-click on the
   *  question ends at offset 0 of the first paragraph of the reply drawn under it, shares none. */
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
    // The answer beside the words is the one thing drawn over them.
    stepAsideFromSelection();
    return true;
  };
  const define = () => openDefine(selectionInCard());
  const changeMenuOpen = (open: boolean) => {
    if (open) setMenuSelection(selectionInCard());
    setMenuOpen(open);
  };
  // While the reader changes a recorded answer the body takes Define, `w` and the save alone.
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
          // An answer sent before a pasted picture lands would go without it, so the card's key
          // waits for the upload, as Answer and the answer box's own modified Enter do.
          send: () => {
            if (!uploading) formRef.current?.requestSubmit();
          },
          toggleOriginal: rewriting.toggleOriginal,
        };
  // The menu in the shortcut help's order: what the reader does with the question, the way out
  // of it, and last Define, which acts on words they select. An approval request is not
  // rewritten and cannot be declined. Ask back is offered wherever the action reads Answer, and
  // never where the action already asks back, which would be the same send twice.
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
  // Answer says "Answering…" only while its write is out, as the body's other sends do
  // (`answerOut`, `useAskAnswerForm`): an Inbox's hold of the answer before its write keeps the
  // label standing.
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
  // The answer's press is the one the browser's timings name (`usePressCapture`); Ask back's is
  // a question back, which they do not time.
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
      {/* The person's way out of a question they will not answer, which the menu and `n` open.
          An approval request has none: it is answered with Approve or Request changes. */}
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
