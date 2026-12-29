import { afterEach, beforeAll, expect, test } from "bun:test";

import { holdModal, innermostModal, nextAcrossModal } from "./layers";

const release: (() => void)[] = [];

beforeAll(() => {
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get: () => 10,
  });
});

afterEach(() => {
  for (const close of release.splice(0)) close();
  document.body.innerHTML = "";
});

function onThePage(html: string): HTMLElement {
  document.body.insertAdjacentHTML("beforeend", html);
  const added = document.body.lastElementChild;
  if (!(added instanceof HTMLElement)) throw new Error("no element");
  return added;
}

function open(modal: HTMLElement): HTMLElement {
  release.push(holdModal(modal));
  return modal;
}

test("of two dialogs side by side the one opened last owns the focus", () => {
  const first = open(onThePage('<div aria-label="Rename" aria-modal="true" role="dialog"></div>'));
  const second = open(onThePage('<div aria-label="Move" aria-modal="true" role="dialog"></div>'));
  expect(innermostModal()).toBe(second);
  expect(innermostModal()).not.toBe(first);
});

test("a dialog inside another dialog owns the focus", () => {
  const outer = open(
    onThePage(
      '<div aria-label="Rename" aria-modal="true" role="dialog"><div id="inner" aria-label="Sure?" aria-modal="true" role="dialog"></div></div>'
    )
  );
  const inner = outer.querySelector<HTMLElement>("#inner");
  if (inner === null) throw new Error("no inner dialog");
  open(inner);
  expect(innermostModal()).toBe(inner);
});

test("Tab out of a dialog skips a control that is not in the tab order", () => {
  const modal = open(
    onThePage(
      '<div aria-label="Rename" aria-modal="true" role="dialog"><button id="save" type="button">Save</button></div>'
    )
  );
  onThePage(
    '<div class="z-(--layer-notice)"><button id="beside" tabindex="-1" type="button">Beside</button><button id="retry" type="button">Retry</button></div>'
  );
  const save = modal.querySelector<HTMLElement>("#save");
  if (save === null) throw new Error("no control in the dialog");
  expect(nextAcrossModal(modal, save, false)?.id).toBe("retry");
});
