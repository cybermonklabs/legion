import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { type ActionBinding, type KeymapScope, useKeymap } from "../../hooks/keymap";
import { quoteReplyKey, quoteSelection } from "../threads/quote-reply";
import { focusAnswerField } from "./answer-place";
import { sendsFromFocus } from "./ask-card";
import { allInOwnCard, askOptionForKey, inOwnCard } from "./option-digits";

export interface AskCardActions {
  rewrite?: () => void;
  rewriteWithInstructions?: () => void;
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

export function askCardLeadKeys(card: () => Element | null): ActionBinding[] {
  return [
    {
      action: "ask.option",
      effect: "moves nothing",
      run: (event) => askOptionForKey(card(), event.key)?.click(),
      when: () => inOwnCard(card(), "[data-ask-option]") !== null,
    },
    {
      action: "ask.answer",
      effect: "moves the reader",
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
  lead: readonly ActionBinding[],
  scope: KeymapScope = "ask"
): void {
  const actions = () => askCardActions(card());
  const realOptions = () => allInOwnCard(card(), "[data-ask-option]");
  useKeymap(scope, [
    ...lead,
    ...OPTION_PLACES.map(
      (place): ActionBinding => ({
        action: `ask.option-${place}`,
        effect: "moves nothing",
        run: () => realOptions()[place - 1]?.click(),
        when: () => realOptions().length >= place,
      })
    ),
    {
      action: "ask.rewrite",
      effect: "moves nothing",
      run: () => actions()?.rewrite?.(),
      when: () => actions()?.rewrite !== undefined,
    },
    {
      action: "ask.rewrite-with-instructions",
      effect: "moves the reader",
      run: () => actions()?.rewriteWithInstructions?.(),
      when: () => actions()?.rewriteWithInstructions !== undefined,
    },
    {
      action: "ask.ask-back",
      effect: "moves nothing",
      run: () => actions()?.askBack?.(),
      when: () => actions()?.askBack !== undefined,
    },
    {
      action: "ask.hand-on",
      effect: "moves the reader",
      run: () => actions()?.handOn?.(),
      when: () => actions()?.handOn !== undefined,
    },
    {
      action: "ask.decline",
      effect: "moves the reader",
      run: () => actions()?.decline?.(),
      when: () => actions()?.decline !== undefined,
    },
    {
      action: "ask.define",
      effect: "moves nothing",
      run: () => actions()?.define(),
      when: () => actions()?.canDefine() === true,
    },
    quoteReplyKey(
      "Quote selected words in your answer",
      quoteSelection,
      () => actions()?.hasSelection() === true
    ),
    {
      action: "ask.original",
      effect: "moves nothing",
      run: () => actions()?.toggleOriginal?.(),
      when: () => actions()?.toggleOriginal !== undefined,
    },
    {
      action: "ask.send",
      effect: "moves nothing",
      run: () => actions()?.send(),
      when: () => actions() !== undefined && sendsFromFocus(card(), document.activeElement),
    },
    {
      action: "ask.close-definition",
      effect: "moves nothing",
      fallback: true,
      run: () => actions()?.closeDefinition?.(),
      when: () => actions()?.closeDefinition !== undefined,
    },
  ]);
}
