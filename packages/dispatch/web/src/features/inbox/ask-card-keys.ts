import { movePageFocus } from "../../components/focus-place";
import { type KeyBinding, type KeymapScope, useKeymap } from "../shell/keymap";
import { quoteReplyKey, quoteSelection } from "../threads/quote-reply";

export interface AskCardActions {
  rewrite?: (keyTarget: Element | null) => void;
  rewriteWithInstructions?: (keyTarget: Element | null) => void;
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

export function registerAskCard(element: Element, actions: AskCardActions): () => void {
  cards.set(element, actions);
  return () => {
    if (cards.get(element) === actions) cards.delete(element);
  };
}

export function askCardActions(element: Element | null): AskCardActions | undefined {
  const body = element?.closest(ANSWERING) ?? element?.querySelector(ANSWERING);
  return body === null || body === undefined ? undefined : cards.get(body);
}

export function askCardLeadKeys(card: () => Element | null): KeyBinding[] {
  return [
    {
      effect: "moves nothing",
      id: "option",
      keys: ["1", "2", "3", "4", "5", "6", "7", "8", "9"],
      label: "Pick an option",
      run: (event) => {
        const options = card()?.querySelectorAll<HTMLElement>("[data-ask-option]");
        options?.[Number(event.key) - 1]?.click();
      },
      when: () => card()?.querySelector("[data-ask-option]") != null,
    },
    {
      effect: "moves the reader",
      id: "answer",
      keys: "Enter",
      label: "Put the cursor in the answer box",
      run: () => {
        const box = card()?.querySelector<HTMLElement>("[data-ask-answer]");
        if (box !== null && box !== undefined) movePageFocus(box);
      },
      when: () => {
        const held = card();
        return held !== null && document.activeElement === held;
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
  const options = () => card()?.querySelectorAll<HTMLElement>("[data-ask-option]");
  useKeymap(scope, [
    ...lead,
    ...OPTION_PLACES.map(
      (place): KeyBinding => ({
        effect: "moves nothing",
        id: `option-${place}`,
        keys: [],
        label: `Pick option ${place}`,
        run: () => options()?.[place - 1]?.click(),
        when: () => (options()?.length ?? 0) >= place,
      })
    ),
    {
      effect: "moves nothing",
      id: "rewrite",
      keys: "r",
      label: "Rewrite",
      run: () => actions()?.rewrite?.(document.activeElement),
      when: () => actions()?.rewrite !== undefined,
    },
    {
      effect: "moves the reader",
      id: "rewrite-with-instructions",
      keys: "Shift+R",
      label: "Rewrite with instructions…",
      run: () => actions()?.rewriteWithInstructions?.(document.activeElement),
      when: () => actions()?.rewriteWithInstructions !== undefined,
    },
    {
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
      label: "Send the answer, or the question back",
      palette: false,
      run: () => actions()?.send(),
      when: () => actions() !== undefined && card()?.contains(document.activeElement) === true,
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
