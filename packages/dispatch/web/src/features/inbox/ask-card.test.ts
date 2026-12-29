import { afterEach, expect, test } from "bun:test";

import { outsideAskCard } from "./ask-card";

const drawn: HTMLElement[] = [];

afterEach(() => {
  for (const box of drawn.splice(0)) box.remove();
});

function focusButtonIn(html: string): void {
  const box = document.createElement("div");
  box.innerHTML = html;
  document.body.append(box);
  drawn.push(box);
  const button = box.querySelector<HTMLButtonElement>("button");
  if (button === null) throw new Error(`the case drew no button: ${html}`);
  button.focus();
  expect(document.activeElement).toBe(button);
}

const ANSWER = '<button type="button">Answer</button>';

function openBody(inner: string): string {
  return `<div data-ask-answering="" data-ask-body="">${inner}</div>`;
}

function settledRecord(inner: string): string {
  return `<article data-testid="ask-ask-1"><div data-ask-body="">${inner}</div></article>`;
}

test("a key inside an ask card is inside an ask", () => {
  focusButtonIn(`<article data-ask-card="ask-1">${ANSWER}</article>`);
  expect(outsideAskCard()).toBe(false);
});

test("a key inside an ask body that draws an ask to answer, with no card around it, is inside an ask", () => {
  focusButtonIn(openBody(ANSWER));
  expect(outsideAskCard()).toBe(false);
});

test("a key on a settled ask's record, outside every ask card, is the page's", () => {
  focusButtonIn(settledRecord('<button type="button">Change answer</button>'));
  expect(outsideAskCard()).toBe(true);
});

test("a key outside every ask card and ask body is the page's", () => {
  focusButtonIn(`${openBody("")}<section>${ANSWER}</section>`);
  expect(outsideAskCard()).toBe(true);
});
