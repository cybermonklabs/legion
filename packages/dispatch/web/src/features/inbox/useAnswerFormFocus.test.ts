import { expect, test } from "bun:test";

import { handOffFocus } from "./useAnswerFormFocus";

test("a closing answer form hands off focus from its external option and its descendants, but not from another control", () => {
  const outer = document.createElement("div");
  outer.tabIndex = -1;
  const card = document.createElement("div");
  card.dataset.askCard = "ask-1";
  const form = document.createElement("form");
  form.id = "answer-focus-test";
  const option = document.createElement("input");
  option.type = "radio";
  option.setAttribute("form", form.id);
  const inside = document.createElement("button");
  const outside = document.createElement("button");
  form.append(inside);
  card.append(option, form);
  outer.append(card, outside);
  document.body.append(outer);
  try {
    expect(option.form).toBe(form);
    expect(form.contains(option)).toBe(false);
    option.focus();
    handOffFocus(form, true);
    expect(document.activeElement).toBe(outer);
    inside.focus();
    handOffFocus(form, true);
    expect(document.activeElement).toBe(outer);
    outside.focus();
    handOffFocus(form, true);
    expect(document.activeElement).toBe(outside);
  } finally {
    outer.remove();
  }
});
