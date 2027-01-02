import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { answerChangeUnderWay, markAnswerChange, useAnswerChanges } from "./answer-changes";

test("the Inbox is drawn again as an answer's change starts and as its last form ends, and not for a mark that says the same", () => {
  const first = Symbol("first form");
  const second = Symbol("second form");
  const drawn: boolean[] = [];
  const view = renderHook(() => {
    useAnswerChanges();
    drawn.push(answerChangeUnderWay("ask-a"));
  });
  const mark = (form: symbol, underWay: boolean) =>
    act(() => markAnswerChange("ask-a", form, underWay));

  mark(first, true);
  mark(first, true);
  expect(drawn).toEqual([false, true]);
  mark(second, true);
  mark(first, false);
  expect(drawn.slice(2)).toEqual([true, true]);
  mark(second, false);
  expect(drawn.slice(4)).toEqual([false]);

  view.unmount();
});
