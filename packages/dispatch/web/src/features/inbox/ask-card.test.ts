import { afterEach, expect, test } from "bun:test";

import { nearestAskCard, outsideAskCard, registerAskCardPart, sendsFromFocus } from "./ask-card";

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

test("a key on the row mark in an ask card's head is the page's, so x and Shift+x reach the list", () => {
  const box = document.createElement("div");
  box.innerHTML =
    '<article data-ask-card="ask-1"><header data-ask-card-head=""><input data-inbox-mark="" type="checkbox"></header>' +
    `${openBody(ANSWER)}</article>`;
  document.body.append(box);
  drawn.push(box);
  const mark = box.querySelector<HTMLInputElement>("[data-inbox-mark]");
  mark?.focus();
  expect(document.activeElement).toBe(mark);
  expect(outsideAskCard()).toBe(true);
});

test("a key in the box of a card's held foot, under the card's scroller and outside its ask body, is inside an ask", () => {
  focusButtonIn(
    `<article data-ask-card="ask-1"><section data-inbox-pane-scroller="">${openBody("")}</section>` +
      `<div data-held-foot-slot=""><div data-held-foot="">${ANSWER}</div></div></article>`
  );
  expect(outsideAskCard()).toBe(false);
});

test("a key on the scroller of a card in the reading column is the page's, so h and e reach the list", () => {
  const box = document.createElement("div");
  box.innerHTML =
    '<article data-ask-card="ask-1"><section data-inbox-pane-scroller="" tabindex="0">' +
    `${openBody(ANSWER)}</section><div data-held-foot-slot=""></div></article>`;
  document.body.append(box);
  drawn.push(box);
  const scroller = box.querySelector<HTMLElement>("[data-inbox-pane-scroller]");
  scroller?.focus();
  expect(document.activeElement).toBe(scroller);
  expect(outsideAskCard()).toBe(true);
});

test.each([
  ["the card's head", '<div data-ask-card-head=""><button type="button">More</button></div>'],
  ["Done's act line", '<div data-done-act-line=""><button type="button">Agree</button></div>'],
  [
    "Done's record",
    '<section data-done-record="ask-1"><button type="button">Alice</button></section>',
  ],
])("a key on a control in %s is the page's, so the list's keys reach it", (_place, controls) => {
  focusButtonIn(`<article data-ask-card="ask-1">${controls}${openBody("")}</article>`);
  expect(outsideAskCard()).toBe(true);
});

function treeRow(): { readonly card: HTMLElement; readonly reply: HTMLButtonElement } {
  const box = document.createElement("div");
  box.innerHTML =
    `<article data-ask-card="ask-1">${openBody("")}</article>` +
    '<span data-tree-answer-actions=""><button type="button">Reply</button></span>';
  document.body.append(box);
  drawn.push(box);
  const card = box.querySelector<HTMLElement>("[data-ask-card]");
  const reply = box.querySelector<HTMLButtonElement>("button");
  if (card === null || reply === null) throw new Error("the row drew no card or no Reply");
  reply.focus();
  return { card, reply };
}

test("a key on a card's control drawn outside it, in a place the card keeps, is inside that card, and once the card lets the place go it is the page's", () => {
  const { card, reply } = treeRow();
  expect(outsideAskCard(), "before the card keeps the place").toBe(true);
  expect(sendsFromFocus(card, reply)).toBe(false);
  const slot = reply.parentElement;
  if (slot === null) throw new Error("Reply has no place");
  const letGo = registerAskCardPart(card, slot);
  expect(outsideAskCard()).toBe(false);
  expect(sendsFromFocus(card, reply)).toBe(true);
  expect(nearestAskCard(reply)).toBe(card);
  letGo();
  expect(outsideAskCard()).toBe(true);
  expect(sendsFromFocus(card, reply)).toBe(false);
  expect(nearestAskCard(reply)).toBeNull();
});
