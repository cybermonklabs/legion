export const ASK_OPTION_KEYS = ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"] as const;

export type AskOptionDigit = (typeof ASK_OPTION_KEYS)[number];

export function ownCard(hand: Element | null | undefined): Element | null {
  if (hand == null) return null;
  return hand.matches("[data-ask-card]") ? hand : hand.querySelector("[data-ask-card]");
}

export function allInOwnCard(hand: Element | null | undefined, selector: string): HTMLElement[] {
  if (hand == null) return [];
  const card = ownCard(hand);
  return [...(card ?? hand).querySelectorAll<HTMLElement>(selector)].filter(
    (match) => card === null || match.closest("[data-ask-card]") === card
  );
}

export function inOwnCard(hand: Element | null | undefined, selector: string): HTMLElement | null {
  return allInOwnCard(hand, selector)[0] ?? null;
}

export function askOptionForKey(card: Element | null, key: string): HTMLElement | null {
  if (!ASK_OPTION_KEYS.some((digit) => digit === key)) return null;
  return inOwnCard(card, `[data-ask-option-key="${key}"]`);
}
