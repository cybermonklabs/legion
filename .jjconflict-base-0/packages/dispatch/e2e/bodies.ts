import { DISPATCH_BLOCK_UNITS } from "@legion/contracts/dispatch-tools";

function filledTo(length: number, ending: string): string {
  let text = "";
  for (let line = 0; text.length < length; line += 1) {
    text += `${line}: the quick brown fox jumps over the lazy dog${ending}`;
  }
  return text.slice(0, length);
}

export function bodyOf(length: number): string {
  return filledTo(length, "\n");
}

export function paragraphsOf(length: number): string {
  return filledTo(length, ".\n\n");
}

export function blockCapRefusal(units: number): string {
  return (
    `body block 1 (paragraph) is ${units - DISPATCH_BLOCK_UNITS} characters over the ` +
    `${DISPATCH_BLOCK_UNITS}-character block limit (${units}/${DISPATCH_BLOCK_UNITS})`
  );
}
