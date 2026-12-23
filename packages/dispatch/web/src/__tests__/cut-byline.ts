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

function textAfter(element: Element, child: Element): string {
  const nodes = [...element.childNodes];
  return nodes
    .slice(nodes.indexOf(child) + 1)
    .map((node) => node.textContent ?? "")
    .join("");
}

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
