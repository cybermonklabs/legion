import { FOCUSABLE } from "../RowText";

export function statementWordsAt(target: EventTarget): HTMLElement | null {
  if (!(target instanceof Element)) return null;
  const words = target.closest<HTMLElement>("[data-spec-statement] [data-node-words]");
  const control = target.closest(`${FOCUSABLE}, [role="button"], [role="link"], [data-node-trail]`);
  return words !== null && !words.contains(control) ? words : null;
}
