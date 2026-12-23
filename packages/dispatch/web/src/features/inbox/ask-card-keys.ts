import { type KeyBinding, type KeymapScope, useKeymap } from "../shell/keymap";
import { quoteReplyKey, quoteSelection } from "../threads/quote-reply";

/**
 * What an open ask's card does on its keys. Each mounted ask body (`ask-body/AskBody.tsx`) that
 * draws an ask to answer registers its own against its root, the one element that carries
 * `data-ask-answering` (`registerAskCard`), so whichever host decides which card is in hand - the
 * Inbox's selected row, or the card holding the focus on any other page, Dashboard's bodies with
 * no card around them among them - reaches the card's own state through the element alone.
 */
export interface AskCardActions {
  /** Absent on an approval request, which is not rewritten, and while the reader changes a
   *  recorded answer. */
  rewrite?: () => void;
  /** Sends what the answer box holds as a question back, at once, as the menu's Ask back does.
   *  Absent while the reader changes a recorded answer, where the card offers Save answer alone. */
  askBack?: () => void;
  /** Absent on an approval request, which cannot be declined, and while the reader changes a
   *  recorded answer. */
  decline?: () => void;
  /** Absent while the reader changes a recorded answer. */
  handOn?: () => void;
  /** Whether Define takes the words selected now: words of the body outside any field, none of
   *  them in the anchor (`AskAnchorHeader`'s `data-ask-anchor`), a reply of the ask's thread or its
   *  unsent reply (`useAskCardMenu`'s `NOT_THE_ASKS`). */
  canDefine: () => boolean;
  /** Opens Define on the words selected in the card; false when none are. */
  define: () => boolean;
  /** Present while the card shows a definition, which it closes. */
  closeDefinition?: () => void;
  /** Whether any words of the body are selected outside any field (what Quote reply takes). */
  hasSelection: () => boolean;
  /** Present while the card shows a rewrite, whose original wording `w` shows in place. */
  toggleOriginal?: () => void;
  /** Sends what the answer box holds: the answer, or a question back where the action asks one. */
  send: () => void;
}

const cards = new WeakMap<Element, AskCardActions>();

/** The root of an ask body that draws an ask to answer: what a card's actions are kept by. */
const ANSWERING = "[data-ask-answering]";

function answeringBody(element: Element | null): Element | null {
  if (element === null) return null;
  if (element.matches("[data-ask-card]")) {
    const body = element.querySelector(ANSWERING);
    return body?.closest("[data-ask-card]") === element ? body : null;
  }
  return element.closest(ANSWERING) ?? element.querySelector(ANSWERING);
}

/** Finds a control of this question, never one in a decision card nested in its document. */
export function askAnswerControl(
  element: Element | null,
  selector: string,
  index = 0
): HTMLElement | null {
  const body = answeringBody(element);
  if (body === null) return null;
  for (const control of body.querySelectorAll<HTMLElement>(selector)) {
    if (control.closest(ANSWERING) === body && index-- === 0) return control;
  }
  return null;
}

/** Records `actions` as the ask body `element`'s own; the returned function lets them go. */
export function registerAskCard(element: Element, actions: AskCardActions): () => void {
  cards.set(element, actions);
  return () => {
    if (cards.get(element) === actions) cards.delete(element);
  };
}

/** The card's actions, for the ask body `element` is, the nearest one holding it, or else the
 *  one it holds: an `AskCard`'s article, and an Inbox row below 1280 px, which draws its
 *  question's card inside itself. */
export function askCardActions(element: Element | null): AskCardActions | undefined {
  const body = answeringBody(element);
  return body === null ? undefined : cards.get(body);
}

/** The card's own `1`–`9` and Enter, acting on `card`: an option by its place, and the answer
 *  box. A host that decides more about them (the Inbox, whose Enter carries the reader from a
 *  row into the reading pane) passes its own under the same ids. */
export function askCardLeadKeys(card: () => Element | null): KeyBinding[] {
  return [
    {
      effect: "moves nothing",
      id: "option",
      keys: ["1", "2", "3", "4", "5", "6", "7", "8", "9"],
      label: "Pick an option",
      run: (event) => askAnswerControl(card(), "[data-ask-option]", Number(event.key) - 1)?.click(),
      when: () => askAnswerControl(card(), "[data-ask-option]") !== null,
    },
    {
      // Off the Inbox, Enter belongs to the control holding the focus inside the card (an
      // option submits the form, a button presses), so the card's own Enter acts only with
      // the card itself in focus.
      effect: "moves the reader",
      id: "answer",
      keys: "Enter",
      label: "Put the cursor in the answer box",
      run: () => askAnswerControl(card(), "[data-ask-answer]")?.focus(),
      when: () => {
        const held = card();
        return held !== null && document.activeElement === held;
      },
    },
  ];
}

/** The places of the options a card can have keys for, `1` to `9`. */
const OPTION_PLACES = [1, 2, 3, 4, 5, 6, 7, 8, 9] as const;

/**
 * The card's keys, under the `ask` scope the shortcut help lists as **Ask card**, in the order
 * and with the labels of the card's menu: `lead` first (`1`–`9` and Enter, `askCardLeadKeys`),
 * then `r` Rewrite, `b` Ask back, `a` Hand this question to, `n` Decline to answer, `d` Define
 * selected words, `q` Quote reply, `w` the original wording, from the answer box the modified
 * Enter that sends, and last Escape, which closes a definition. `card` names the card in hand, or
 * null for none. The ask body pushes the `ask` scope itself while the focus is inside its card
 * (`AskBody`, `appKeymap.pushScope`), and the Inbox pushes it above its own (`useKeymapScope`),
 * so these act before the host's keys. A host drawn in a dialog (the Inbox's drawer) registers
 * them in `scope`, the dialog's, which is the one scope a dialog consults.
 *
 * The command bar lists the card's keys that act with no text field in focus. A row presses
 * only its binding's first key, so `1`–`9` are one key binding and nine rows of their own, one
 * for each option the card has, which press no key (`keys: []`) and which `?` leaves out.
 */
export function useAskCardKeys(
  card: () => Element | null,
  lead: readonly KeyBinding[],
  scope: KeymapScope = "ask"
): void {
  const actions = () => askCardActions(card());
  useKeymap(scope, [
    ...lead,
    ...OPTION_PLACES.map(
      (place): KeyBinding => ({
        effect: "moves nothing",
        id: `option-${place}`,
        keys: [],
        label: `Pick option ${place}`,
        run: () => askAnswerControl(card(), "[data-ask-option]", place - 1)?.click(),
        when: () => askAnswerControl(card(), "[data-ask-option]", place - 1) !== null,
      })
    ),
    {
      effect: "moves nothing",
      id: "rewrite",
      keys: "r",
      label: "Rewrite",
      run: () => actions()?.rewrite?.(),
      when: () => actions()?.rewrite !== undefined,
    },
    {
      // A write that sends the box as a question back: it moves neither the focus nor the place.
      effect: "moves nothing",
      id: "ask-back",
      keys: "b",
      label: "Ask back",
      run: () => actions()?.askBack?.(),
      when: () => actions()?.askBack !== undefined,
    },
    {
      effect: "moves the reader",
      id: "hand-on",
      keys: "a",
      label: "Hand this question to…",
      run: () => actions()?.handOn?.(),
      when: () => actions()?.handOn !== undefined,
    },
    {
      effect: "moves the reader",
      id: "decline",
      keys: "n",
      label: "Decline to answer",
      run: () => actions()?.decline?.(),
      when: () => actions()?.decline !== undefined,
    },
    {
      effect: "moves nothing",
      id: "define",
      keys: "d",
      label: "Define selected words",
      run: () => actions()?.define(),
      when: () => actions()?.canDefine() === true,
    },
    // The selected words' bar's other action (`threads/SelectedWordsBar.tsx`): the selected
    // words, quoted in the answer box.
    quoteReplyKey(
      "Quote selected words in your answer",
      quoteSelection,
      () => actions()?.hasSelection() === true
    ),
    {
      effect: "moves nothing",
      id: "original",
      keys: "w",
      label: "Show or hide the original wording",
      run: () => actions()?.toggleOriginal?.(),
      when: () => actions()?.toggleOriginal !== undefined,
    },
    {
      // The answer box sends on this itself (`submitOnModifiedEnter`); it is listed here so the
      // help says it, and it sends from anywhere else in the card too, but not from a box that
      // sends on this itself, such as the reply box of the card's thread: that box keeps the
      // press even while it sends nothing, so a reply waiting on its picture sends no answer.
      effect: "moves nothing",
      id: "send",
      inEditable: true,
      keys: "$mod+Enter",
      label: "Send the answer, or the question back",
      palette: false,
      run: () => actions()?.send(),
      when: () => actions() !== undefined && card()?.contains(document.activeElement) === true,
    },
    {
      // The popover takes Escape before this registry hears it (`DefinePopover`), so this line
      // is the help's for that key. `fallback` keeps it out of `conflicts()` in the Inbox's drawer,
      // whose dialog scope also holds the drawer's Escape back to the row.
      effect: "moves nothing",
      fallback: true,
      id: "close-definition",
      inEditable: true,
      keys: "Escape",
      label: "Close a definition",
      run: () => actions()?.closeDefinition?.(),
      when: () => actions()?.closeDefinition !== undefined,
    },
  ]);
}
