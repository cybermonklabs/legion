import { expect } from "bun:test";

import {
  BYLINE_LINK_GROUP,
  BYLINE_TAIL_ATTRIBUTE,
  CUT_LINE_HOST,
  CUT_LINE_WORDS,
  LINK_WORDS_CLASS,
  NAME_BOX_CLASS,
} from "../features/refs/byline-classes";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE } from "../lib/inbox-open-end";

/** The text of `element`'s child nodes after `child`, as a run of words. */
function textAfter(element: Element, child: Element): string {
  const nodes = [...element.childNodes];
  return nodes
    .slice(nodes.indexOf(child) + 1)
    .map((node) => node.textContent ?? "")
    .join("");
}

/**
 * Holds that `link`, a session's inline link in a host that cuts its line inside an Inbox result,
 * stands in the cut row (`CUT_LINE_HOST`) with every part `baseLink`, the same byline drawn
 * outside an Inbox result, has: the host's classes and title with the row's and the host's `ink`,
 * its own `words` before the name in a part that keeps their width, the session's root and state
 * mark as they are, the link as it is with its hover group, the name's box holding the whole name
 * in the link's colour with its underline, and what follows the name - its attribution and the
 * host's words after it - each in a part the row gives up first. Gives the name's box.
 */
export function expectCutByline({
  baseLink,
  ink,
  link,
  words,
}: {
  readonly baseLink: HTMLElement;
  readonly ink: string;
  readonly link: HTMLElement;
  readonly words: string;
}): HTMLElement {
  const baseRoot = baseLink.closest<HTMLElement>("[data-agent-name]");
  const root = link.closest<HTMLElement>("[data-agent-name]");
  const baseHost = baseRoot?.parentElement;
  const host = root?.parentElement;
  if (baseRoot == null || root == null || baseHost == null || host == null) {
    throw new Error("the byline stands in no host");
  }
  expect(host.className).toBe(`${baseHost.className} ${CUT_LINE_HOST} ${ink}`);
  expect(host.title).toBe(baseHost.title);
  const ownWords = host.firstElementChild;
  expect(ownWords?.className).toBe(CUT_LINE_WORDS);
  expect(ownWords?.textContent).toBe(words);
  expect(baseHost.firstChild?.textContent).toBe(words);

  expect(root.className).toBe(baseRoot.className);
  const mark = root.firstElementChild;
  expect(mark?.getAttribute("role")).toBe("img");
  expect(mark?.className).toBe(baseRoot.firstElementChild?.className ?? "");
  expect(link.className).toBe(`${baseLink.className} ${BYLINE_LINK_GROUP}`);

  const box = link.firstElementChild;
  if (!(box instanceof HTMLElement)) throw new Error("the link holds no box");
  expect(box.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE)).toBe(true);
  expect(box.className).toBe(NAME_BOX_CLASS);
  expect(box.textContent).toBe(baseLink.textContent);
  expect(baseLink.classList.contains("underline")).toBe(true);
  expect(box.firstElementChild?.className).toBe(`${LINK_WORDS_CLASS} underline`);
  expect(box.firstElementChild?.textContent).toBe(baseLink.textContent);

  const attribution = textAfter(baseRoot, baseLink);
  const tail = root.querySelector(`:scope > [${BYLINE_TAIL_ATTRIBUTE}]`);
  if (attribution === "") expect(tail).toBeNull();
  else expect(tail?.textContent).toBe(attribution);
  const after = textAfter(baseHost, baseRoot);
  const hostTail = host.querySelector(`:scope > [${BYLINE_TAIL_ATTRIBUTE}]`);
  expect(`${hostTail?.textContent ?? ""}${textAfter(host, hostTail ?? root)}`).toBe(after);
  return box;
}
