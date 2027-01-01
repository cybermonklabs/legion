import { afterEach, expect, test } from "bun:test";
import { holdModal } from "@legion/design/ui";

import { aDialogIsOpen } from "./after-dialogs";

afterEach(() => document.body.replaceChildren());

test("a dialog of the page counts as open while it is held or has the focus, and one of the browser while it is open", () => {
  expect(aDialogIsOpen()).toBe(false);

  const layer = document.body.appendChild(document.createElement("div"));
  const release = holdModal(layer);
  expect(aDialogIsOpen(), "held, with nothing in it focused").toBe(true);
  release();
  expect(aDialogIsOpen()).toBe(false);

  layer.setAttribute("aria-modal", "true");
  layer.appendChild(document.createElement("textarea")).focus();
  expect(aDialogIsOpen(), "focused before it is held").toBe(true);
  layer.remove();
  expect(aDialogIsOpen()).toBe(false);

  document.body.appendChild(document.createElement("dialog")).setAttribute("open", "");
  expect(aDialogIsOpen(), "the browser's own").toBe(true);
});
