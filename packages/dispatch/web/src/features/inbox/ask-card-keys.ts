import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { type KeyBinding, type KeymapScope, useKeymap } from "../../hooks/keymap";
import { quoteReplyKey, quoteSelection } from "../threads/quote-reply";
import { focusAnswerField } from "./answer-place";
import { sendsFromFocus } from "./ask-card";
import { ASK_OPTION_KEYS, allInOwnCard, askOptionForKey, inOwnCard } from "./option-digits";

export interface AskCardActions {
  rewrite?: () => void;
  rewriteWithInstructions?: () => void;
  answer?: () => void;
  reply?: () => void;
  decline?: () => void;
  handOn?: () => void;
  canDefine: () => boolean;
  define: () => boolean;
  closeDefinition?: () => void;
  hasSelection: () => boolean;
  toggleOriginal?: () => void;
  send: () => void;
}

const cards = new WeakMap<Element, AskCardActions>();

const ANSWERING = "[data-ask-answering]";

function answeringBody(element: Element | null): Element | null {
  if (element === null) return null;
  if (element.matches("[data-ask-card]")) {
    const body = element.querySelector(ANSWERING);
    return body?.closest("[data-ask-card]") === element ? body : null;
  }
  return element.closest(ANSWERING) ?? element.querySelector(ANSWERING);
}

export function registerAskCard(element: Element, actions: AskCardActions): () => void {
  cards.set(element, actions);
  return () => {
    if (cards.get(element) === actions) cards.delete(element);
  };
}

export function askCardActions(element: Element | null): AskCardActions | undefined {
  const body = answeringBody(element);
  return body === null ? undefined : cards.get(body);
}

export function askCardLeadKeys(card: () => Element | null): KeyBinding[] {
  return [
    {
      effect: "moves nothing",
      id: "option",
      keys: ASK_OPTION_KEYS,
      label: "Pick an option",
      suppressRepeat: true,
      run: (event) => askOptionForKey(card(), event.key)?.click(),
      when: () => inOwnCard(card(), "[data-ask-option]") !== null,
    },
    {
      effect: "moves the reader",
      id: "answer",
      keys: "Enter",
      label: "Put the cursor in the answer box",
      suppressRepeat: true,
      run: () => focusAnswerField(inOwnCard(card(), "[data-ask-answer]")),
      when: () => {
        const held = card();
        const focus = document.activeElement;
        return (
          held !== null &&
          (focus === held ||
            (focus?.matches(PANE_SCROLLER_SELECTOR) === true &&
              focus.closest("[data-ask-card]") === held) ||
            (focus?.matches("[data-ask-option], [data-ask-option-key]") === true &&
              held.contains(focus)))
        );
      },
    },
  ];
}

const OPTION_PLACES = [1, 2, 3, 4, 5, 6, 7, 8, 9] as const;

export function useAskCardKeys(
  card: () => Element | null,
  lead: readonly KeyBinding[],
  scope: KeymapScope = "ask"
): void {
  const actions = () => askCardActions(card());
  const realOptions = () => allInOwnCard(card(), "[data-ask-option]");
  useKeymap(scope, [
    ...lead,
    ...OPTION_PLACES.map(
      (place): KeyBinding => ({
        effect: "moves nothing",
        id: `option-${place}`,
        keys: [],
        label: `Pick option ${place}`,
        run: () => realOptions()[place - 1]?.click(),
        when: () => realOptions().length >= place,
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
      effect: "moves the reader",
      id: "rewrite-with-instructions",
      keys: "Shift+R",
      label: "Rewrite with instructions…",
      run: () => actions()?.rewriteWithInstructions?.(),
      when: () => actions()?.rewriteWithInstructions !== undefined,
    },
    {
      effect: "moves nothing",
      id: "ask-reply",
      keys: "b",
      label: "Reply",
      run: () => actions()?.reply?.(),
      when: () => actions()?.reply !== undefined,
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
      effect: "moves nothing",
      id: "send",
      inEditable: true,
      keys: "$mod+Enter",
      label: "Send the words as a reply, save a changed answer, or send a request for changes",
      palette: false,
      run: () => actions()?.send(),
      when: () => actions() !== undefined && sendsFromFocus(card(), document.activeElement),
    },
    {
      effect: "moves nothing",
      id: "send-answer",
      inEditable: true,
      keys: "$mod+Shift+Enter",
      label: "Send the answer",
      palette: false,
      run: () => actions()?.answer?.(),
      when: () => actions()?.answer !== undefined && sendsFromFocus(card(), document.activeElement),
    },
    {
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
