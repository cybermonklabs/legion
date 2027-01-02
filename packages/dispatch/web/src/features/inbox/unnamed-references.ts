import { REFERENCE_TEXT_CLASS, REFERENCE_TITLE_CLASS } from "@legion/proof-editor/reference-titles";

import { keyMayNameIssue } from "../refs/project-keys";
import { readTextReferences } from "../refs/text-references";

const DRAWN_AS_IT_STAYS = `.${REFERENCE_TEXT_CLASS}, .${REFERENCE_TITLE_CLASS}, code, pre`;

export function holdsUnnamedReference(
  from: HTMLElement,
  to: HTMLElement,
  projects: ReadonlySet<string> | undefined
): boolean {
  const range = document.createRange();
  range.setStartBefore(from);
  range.setEndAfter(to);
  const words = document.createTreeWalker(range.commonAncestorContainer, NodeFilter.SHOW_TEXT);
  for (let node = words.nextNode(); node !== null; node = words.nextNode()) {
    if (!range.intersectsNode(node) || node.parentElement?.closest(DRAWN_AS_IT_STAYS)) continue;
    const { needs, references } = readTextReferences(node.textContent ?? "");
    if (
      references.some(({ form, reference }) => form === "address" && reference !== undefined) ||
      needs.keys.some((key) => keyMayNameIssue(key, projects))
    ) {
      return true;
    }
  }
  return false;
}
