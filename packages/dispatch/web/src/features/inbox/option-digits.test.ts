import { afterEach, expect, test } from "bun:test";

import { askOptionForKey, inOwnCard } from "./option-digits";

const drawn: HTMLElement[] = [];

afterEach(() => {
  for (const box of drawn.splice(0)) box.remove();
});

function draw(html: string): HTMLElement {
  const box = document.createElement("div");
  box.innerHTML = html;
  document.body.append(box);
  drawn.push(box);
  return box;
}

const CARD = [
  '<div data-inbox-row="ask-1">',
  '<article data-ask-card="ask-1">',
  '<section data-inbox-pane-scroller="">',
  '<button data-ask-option="" data-ask-option-key="1" type="button">Keep retrying</button>',
  '<div data-ask-documents="">',
  '<article data-ask-card="ask-2">',
  '<button data-ask-option="" data-ask-option-key="1" type="button">Block option</button>',
  '<textarea aria-label="Block answer" data-ask-answer=""></textarea>',
  "</article>",
  "</div>",
  "</section>",
  '<div data-held-foot-slot=""><div data-held-foot="">',
  '<textarea aria-label="Own answer" data-ask-answer=""></textarea>',
  "</div></div>",
  "</article>",
  "</div>",
].join("");

function cardOf(box: HTMLElement, id: string): Element | null {
  return box.querySelector(`[data-ask-card="${id}"]`);
}

test("from its card, the answer box is the one in the card's held foot, not the box of a card drawn in its document", () => {
  const box = draw(CARD);
  expect(inOwnCard(cardOf(box, "ask-1"), "[data-ask-answer]")?.getAttribute("aria-label")).toBe(
    "Own answer"
  );
});

test("from the row that holds the card, the option and the box are the card's own", () => {
  const row = draw(CARD).querySelector("[data-inbox-row]");
  expect(inOwnCard(row, "[data-ask-option]")?.textContent).toBe("Keep retrying");
  expect(inOwnCard(row, "[data-ask-answer]")?.getAttribute("aria-label")).toBe("Own answer");
});

test("a digit picks the card's own option, and a card drawn in a document keeps its own", () => {
  const box = draw(CARD);
  expect(askOptionForKey(cardOf(box, "ask-1"), "1")?.textContent).toBe("Keep retrying");
  expect(askOptionForKey(cardOf(box, "ask-2"), "1")?.textContent).toBe("Block option");
  expect(askOptionForKey(cardOf(box, "ask-1"), "x")).toBeNull();
});

test("a hand that holds no card takes the first match in it, and no hand finds nothing", () => {
  const box = draw(
    '<button data-ask-option="">First</button><button data-ask-option="">Second</button>'
  );
  expect(inOwnCard(box, "[data-ask-option]")?.textContent).toBe("First");
  expect(inOwnCard(null, "[data-ask-option]")).toBeNull();
  expect(inOwnCard(undefined, "[data-ask-option]")).toBeNull();
});
