import type { Guess, Line } from "./tree-lines";

export function typedOver(guess: Guess, change: Partial<Line>): Guess {
  const fields = {
    ...(change.negative === undefined ? {} : { negative: true as const }),
    ...(change.text === undefined ? {} : { text: true as const }),
  };
  return { ...guess, typedOver: { ...guess.typedOver, ...fields } };
}

export function withTextUntyped(guess: Guess): Guess {
  const { typedOver, ...words } = guess;
  return typedOver?.negative === true ? { ...words, typedOver: { negative: true } } : words;
}
