import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import {
  type KeyBinding,
  type KeymapBinding,
  type KeymapScope,
  useKeymap,
} from "../../hooks/keymap";
import { quoteReplyKey, quoteSelection } from "../threads/quote-reply";
import { focusAnswerField } from "./answer-place";
import { sendsFromFocus } from "./ask-card";
import { allInOwnCard, askOptionForKey, inOwnCard } from "./option-digits";

export interface AskCardActions {
  rewrite?: () => void;
  rewriteWithInstructions?: () => void;
  isApproval?: boolean;
  askBack?: () => void;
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
const ASK_CARD = "[data-ask-card]";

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

function focusInAskCard(element: Element | null): boolean {
  const body = answeringBody(element);
  const root = body?.closest(ASK_CARD) ?? body;
  const focus = document.activeElement;
  return root?.contains(focus) === true && focus?.matches(PANE_SCROLLER_SELECTOR) !== true;
}

export function askCardLeadKeys(card: () => Element | null): KeymapBinding[] {
  return [
    {
      action: "inbox.option",
      effect: "moves nothing",
      label: "Pick an option",
      suppressRepeat: true,
      run: (event) => askOptionForKey(card(), event.key)?.click(),
      when: () => inOwnCard(card(), "[data-ask-option]") !== null,
    },
    {
      action: "inbox.answer",
      effect: "moves the reader",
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
  lead: readonly KeymapBinding[],
  scope: KeymapScope = "ask"
): void {
  const actions = () => askCardActions(card());
  const realOptions = () => allInOwnCard(card(), "[data-ask-option]");
  const bindings: KeymapBinding[] = [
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
      action: "inbox.rewrite",
      effect: "moves nothing",
      run: () => actions()?.rewrite?.(),
      when: () => actions()?.rewrite !== undefined,
    },
    {
      action: "inbox.rewrite-with-instructions",
      effect: "moves the reader",
      run: () => actions()?.rewriteWithInstructions?.(),
      when: () => actions()?.rewriteWithInstructions !== undefined,
    },
    {
      action: "inbox.ask-back",
      effect: "moves nothing",
      run: () => actions()?.askBack?.(),
      when: () => actions()?.askBack !== undefined && focusInAskCard(card()),
    },
    {
      action: "inbox.hand-on",
      effect: "moves the reader",
      label: "Hand this question to…",
      run: () => actions()?.handOn?.(),
      when: () => {
        const current = actions();
        return current?.handOn !== undefined && (!current.isApproval || focusInAskCard(card()));
      },
    },
    {
      action: "inbox.decline",
      effect: "moves the reader",
      label: "Decline to answer",
      run: () => actions()?.decline?.(),
      when: () => actions()?.decline !== undefined,
    },
    {
      action: "global.define",
      effect: "moves nothing",
      id: "define",
      palette: true,
      run: () => actions()?.define(),
      when: () => actions()?.canDefine() === true,
    },
    quoteReplyKey(
      "Quote selected words in your answer",
      quoteSelection,
      () => actions()?.hasSelection() === true
    ),
    {
      action: "inbox.original",
      effect: "moves nothing",
      run: () => actions()?.toggleOriginal?.(),
      when: () => actions()?.toggleOriginal !== undefined,
    },
    {
      action: "inbox.send",
      effect: "moves nothing",
      palette: false,
      run: () => actions()?.send(),
      when: () => actions() !== undefined && sendsFromFocus(card(), document.activeElement),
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
  ];
  useKeymap(
    scope,
    bindings.map((binding) => ({ ...binding, suppressRepeat: true }))
  );
}
