export const ASK_OPTION_KEYS = ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"] as const;

export type AskOptionDigit = (typeof ASK_OPTION_KEYS)[number];

export function inOwnCard(hand: Element | null | undefined, selector: string): HTMLElement | null {
  if (hand == null) return null;
  const card = hand.matches("[data-ask-card]") ? hand : hand.querySelector("[data-ask-card]");
  for (const match of (card ?? hand).querySelectorAll<HTMLElement>(selector)) {
    if (card === null || match.closest("[data-ask-card]") === card) return match;
  }
  return null;
}

export function askOptionForKey(card: Element | null, key: string): HTMLElement | null {
  if (!ASK_OPTION_KEYS.some((digit) => digit === key)) return null;
  return inOwnCard(card, `[data-ask-option-key="${key}"]`);
}
