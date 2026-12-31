import { createContext } from "react";

export const ASK_OPTION_KEYS = ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"] as const;

export type AskOptionDigit = (typeof ASK_OPTION_KEYS)[number];

export const OptionDigitsContext = createContext<
  { readonly kind: "drawn"; readonly askId: string | undefined } | { readonly kind: "row" } | null
>(null);

export function askOptionForKey(card: Element | null, key: string): HTMLElement | null {
  if (!ASK_OPTION_KEYS.some((digit) => digit === key)) return null;
  return card?.querySelector<HTMLElement>(`[data-ask-option-key="${key}"]`) ?? null;
}
