import { expect, type Locator } from "@playwright/test";

const KEY_NAMES =
  /\b(?:Enter|Return|Tab|Shift|Alt|Option|Ctrl|Control|Cmd|Command|Esc|Escape)\b|[⌘⇧↵]|(?:^|[\s,(])(?:[/!@#]|\[\[) (?:for|links?|an? issue|anything)\b/u;

const HELP_WORDS =
  /\b(?:help|keys|keyboard|shortcuts?|to send|to attach|paste or drop)\b|\bwhat\b[^.?!\n]*\bdoes\b/iu;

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
