import { expect, type Locator } from "@playwright/test";

/**
 * Help text that no box where a person writes carries of its own (`packages/dispatch/AGENTS.md`):
 * how a browser row reads a box and the area around it for it.
 */

/** Words of help text that name a key or explain one: a key's name or sign, or a reference
 *  trigger and what it opens, as "/ for commands", "@ links", "# an issue" or "[[ anything"
 *  would. */
const KEY_NAMES =
  /\b(?:Enter|Return|Tab|Shift|Alt|Option|Ctrl|Control|Cmd|Command|Esc|Escape)\b|[⌘⇧↵]|(?:^|[\s,(])(?:[/!@#]|\[\[) (?:for|links?|an? issue|anything)\b/u;

/** Words of a help control or a help sentence that names no key: help or the keys offered, what
 *  a part does ("What the message box does"), or how to send or attach ("Paste or drop a picture
 *  to show it inline, or any other file to attach it."). */
const HELP_WORDS =
  /\b(?:help|keys|keyboard|shortcuts?|to send|to attach|paste or drop)\b|\bwhat\b[^.?!\n]*\bdoes\b/iu;

/**
 * Expects `field`, a box where a person writes, to be described by no help text, and `area`, an
 * element that holds it, to hold no help text and no help control. The area's text is read one
 * text node at a time, shown or visually hidden, so words of two elements side by side stay two
 * words; each element's attributes that carry words to a reader or a screen reader are read, and
 * what an attribute points to by id is read whether it is drawn or not; and every element's
 * accessible name and role, as the browser computes them, are read too. `state` names the moment
 * the row reads it in each failure.
 */
export async function expectNoHelpText(field: Locator, area: Locator, state: string) {
  for (const words of [KEY_NAMES, HELP_WORDS]) {
    await expect(
      field,
      `${state}: the box's accessible description`
    ).not.toHaveAccessibleDescription(words);
  }
  const read = await area.evaluate((root) => {
    const owner = root.ownerDocument;
    const texts: string[] = [];
    const walker = owner.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    while (walker.nextNode()) texts.push(walker.currentNode.textContent ?? "");
    for (const element of [root, ...root.querySelectorAll("*")]) {
      for (const name of [
        "alt",
        "aria-description",
        "aria-keyshortcuts",
        "aria-label",
        "aria-placeholder",
        "aria-roledescription",
        "data-placeholder",
        "placeholder",
        "title",
      ]) {
        texts.push(element.getAttribute(name) ?? "");
      }
      for (const name of ["aria-describedby", "aria-details", "aria-labelledby"]) {
        for (const id of (element.getAttribute(name) ?? "").split(/\s+/u)) {
          if (id !== "") texts.push(owner.getElementById(id)?.textContent ?? "");
        }
      }
    }
    return texts;
  });
  read.push(...(await area.ariaSnapshot()).split("\n"));
  expect(
    read.filter((text) => KEY_NAMES.test(text) || HELP_WORDS.test(text)),
    `${state}: help text, or a help control's name, in the box's area`
  ).toEqual([]);
}
