import { afterEach, expect, test } from "bun:test";
import { holdPageModal } from "@legion/design/ui";

import { canHoldFocus } from "./focus-keeper";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { usableControl } from "./usable-control";

const SAVE = '<button type="button">Save</button>';

function closedDetails(inside: string): string {
  return `<aside ${DETAILS_ATTRIBUTE} hidden style="display: none">${inside}</aside>`;
}

const drawn: HTMLElement[] = [];

afterEach(() => {
  for (const box of drawn.splice(0)) box.remove();
});

const SVG_LINK = '<svg><a href="#save"><text>Save</text></a></svg>';

function drawControl(html: string, selector: string): Element {
  const box = document.createElement("div");
  box.innerHTML = html;
  document.body.append(box);
  drawn.push(box);
  const control = box.querySelector(selector);
  if (control === null) throw new Error(`the case drew no ${selector}: ${html}`);
  return control;
}

function drawButton(html: string): Element {
  return drawControl(html, "button");
}

function removedButton(html: string): Element {
  const button = drawButton(html);
  drawn.pop()?.remove();
  return button;
}

function marked(control: Element, mark: "bound" | "shut"): Element {
  const found = control.closest(`[data-${mark}]`);
  if (found === null) throw new Error(`the case marked no ${mark} around its control`);
  return found;
}

test.each([
  ["a button on the page", () => drawButton(SAVE)],
  [
    "a button in the open Details drawer",
    () => drawButton(`<aside ${DETAILS_ATTRIBUTE}>${SAVE}</aside>`),
  ],
] as const)("%s can hold the focus and takes a press", (_element, draw) => {
  const button = draw();
  expect(canHoldFocus(button), "the button cannot hold the focus").toBe(true);
  expect(usableControl(button), "the button takes no press").toBe(true);
});

test.each([
  ["a removed button", () => removedButton(SAVE)],
  ["a disabled button", () => drawButton('<button disabled type="button">Save</button>')],
  ["a button under a hidden element", () => drawButton(`<div hidden>${SAVE}</div>`)],
  ["a button under an inert element", () => drawButton(`<div inert>${SAVE}</div>`)],
  [
    "a button in the open Details drawer under a hidden element",
    () => drawButton(`<div hidden><aside ${DETAILS_ATTRIBUTE}>${SAVE}</aside></div>`),
  ],
  [
    "a button in the open Details drawer under an inert element",
    () => drawButton(`<div inert><aside ${DETAILS_ATTRIBUTE}>${SAVE}</aside></div>`),
  ],
] as const)("%s can hold no focus and takes no press", (_element, draw) => {
  const button = draw();
  expect(canHoldFocus(button), "the button can hold the focus").toBe(false);
  expect(usableControl(button), "the button takes a press").toBe(false);
});

test("an SVG link can hold no focus and takes no press", () => {
  const link = drawControl(SVG_LINK, "svg a");
  expect(canHoldFocus(link), "the SVG link can hold the focus").toBe(false);
  expect(usableControl(link), "the SVG link takes a press").toBe(false);
});

test.each([
  [
    "an aria-disabled button",
    () => drawButton('<button aria-disabled="true" type="button">Save</button>'),
  ],
  [
    "a button under an aria-hidden element",
    () => drawButton(`<div aria-hidden="true">${SAVE}</div>`),
  ],
] as const)("%s can hold the focus and takes no press", (_element, draw) => {
  const button = draw();
  expect(canHoldFocus(button), "the button cannot hold the focus").toBe(true);
  expect(usableControl(button), "the button takes a press").toBe(false);
});

test("a button that an open dialog hides from a screen reader takes a press, and one that the page hides takes none", () => {
  const save = drawButton(`<header>${SAVE}</header>`);
  const copy = drawButton(`<div aria-hidden="true">${SAVE}</div>`);
  const dialog = document.createElement("div");
  document.body.append(dialog);
  drawn.push(dialog);
  const close = holdPageModal(dialog);
  try {
    expect(save.closest('[aria-hidden="true"]'), "the dialog hides nothing").not.toBeNull();
    expect(usableControl(save), "the button behind the dialog takes no press").toBe(true);
    expect(usableControl(copy), "the page's own hidden button takes a press").toBe(false);
  } finally {
    close();
  }
});

test("a button in the closed Details drawer can hold no focus and takes a press", () => {
  const button = drawButton(closedDetails(SAVE));
  expect(canHoldFocus(button), "the button can hold the focus").toBe(false);
  expect(usableControl(button), "the button takes no press").toBe(true);
});

test.each([
  ["a button removed with the closed Details drawer", () => removedButton(closedDetails(SAVE))],
  [
    "a disabled button in the closed Details drawer",
    () => drawButton(closedDetails('<button disabled type="button">Save</button>')),
  ],
  [
    "an aria-disabled button in the closed Details drawer",
    () => drawButton(closedDetails('<button aria-disabled="true" type="button">Save</button>')),
  ],
  [
    "a button under a hidden element in the closed Details drawer",
    () => drawButton(closedDetails(`<div hidden>${SAVE}</div>`)),
  ],
  [
    "a button under an inert element in the closed Details drawer",
    () => drawButton(closedDetails(`<div inert>${SAVE}</div>`)),
  ],
  [
    "a button under an aria-hidden element in the closed Details drawer",
    () => drawButton(closedDetails(`<div aria-hidden="true">${SAVE}</div>`)),
  ],
  ["an SVG link in the closed Details drawer", () => drawControl(closedDetails(SVG_LINK), "svg a")],
] as const)("%s takes no press", (_element, draw) => {
  expect(usableControl(draw()), "the element takes a press").toBe(false);
});

test.each([
  ["a button in a hidden bound", `<div data-bound hidden>${SAVE}</div>`],
  ["a button in an inert bound", `<div data-bound inert>${SAVE}</div>`],
  ["a button in a bound under a hidden element", `<div hidden><div data-bound>${SAVE}</div></div>`],
] as const)("%s can hold the focus within the bound", (_element, html) => {
  const button = drawButton(html);
  expect(canHoldFocus(button), "the button can hold the focus with no bound").toBe(false);
  expect(
    canHoldFocus(button, marked(button, "bound")),
    "the button cannot hold the focus within the bound"
  ).toBe(true);
});

test.each([
  [
    "a hidden button",
    '<div data-bound hidden><button data-shut hidden type="button">Save</button></div>',
  ],
  [
    "a button under a hidden element",
    `<div data-bound hidden><div data-shut hidden>${SAVE}</div></div>`,
  ],
  [
    "a button under an inert element",
    `<div data-bound hidden><div data-shut inert>${SAVE}</div></div>`,
  ],
] as const)("%s in a hidden bound can hold no focus within it", (_element, html) => {
  const button = drawButton(html);
  const bound = marked(button, "bound");
  expect(canHoldFocus(button, bound), "the button can hold the focus within the bound").toBe(false);
  const shut = marked(button, "shut");
  shut.removeAttribute("hidden");
  shut.removeAttribute("inert");
  expect(
    canHoldFocus(button, bound),
    "the button cannot hold the focus within the bound once nothing below it is shut"
  ).toBe(true);
});

test("a button under a hidden element can hold no focus within a bound beside it", () => {
  const button = drawButton(`<div hidden><span data-beside></span>${SAVE}</div>`);
  const beside = button.parentElement?.querySelector("[data-beside]") ?? null;
  if (beside === null) throw new Error("the case drew nothing beside the button");
  expect(canHoldFocus(button, beside), "the button can hold the focus").toBe(false);
});

test("with no checkVisibility, a button on the page takes a press and a button off it takes none", () => {
  const checkVisibility = Object.getOwnPropertyDescriptor(Element.prototype, "checkVisibility");
  try {
    Reflect.deleteProperty(Element.prototype, "checkVisibility");
    expect(checkVisibility, "the DOM has no checkVisibility of its own to take away").toBeDefined();
    expect(typeof document.body.checkVisibility).toBe("undefined");
    expect(
      usableControl(drawButton(SAVE)),
      "with no checkVisibility, a button on the page takes no press"
    ).toBe(true);
    expect(
      usableControl(document.createElement("button")),
      "with no checkVisibility, a control that is not on the page takes a press"
    ).toBe(false);
  } finally {
    if (checkVisibility !== undefined) {
      Object.defineProperty(Element.prototype, "checkVisibility", checkVisibility);
    }
  }
});
