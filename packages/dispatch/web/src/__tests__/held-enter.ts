export interface EnterPresses {
  readonly first: boolean;
  readonly held: boolean;
}

export function enterPresses(control: Element): EnterPresses {
  const presses = (repeat: boolean) =>
    control.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", repeat })
    );
  return { first: presses(false), held: presses(true) };
}

export const ONCE: EnterPresses = { first: true, held: false };
