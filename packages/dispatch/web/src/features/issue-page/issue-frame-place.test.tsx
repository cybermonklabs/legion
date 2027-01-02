import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";

import { LOADING_HOLD_MS } from "../../lib/loading-hold";
import { IssuePageFrame } from "./IssuePageFrame";

beforeEach(() => void jest.useFakeTimers());
afterEach(() => void jest.useRealTimers());

test("while the hold lasts, the frame's head and body keep the place the page comes in, unseen, and the hold's end shows them where they stand", () => {
  render(
    <>
      <IssuePageFrame contents={false} part="head" />
      <IssuePageFrame contents={false} part="body" />
    </>
  );
  const head = screen.getByTestId("issue-loading-head");
  const body = screen.getByTestId("issue-loading-body");
  for (const part of [head, body]) {
    expect(part.parentElement).toHaveClass("invisible");
  }
  act(() => void jest.advanceTimersByTime(LOADING_HOLD_MS));
  expect(screen.getByTestId("issue-loading-head")).toBe(head);
  expect(screen.getByTestId("issue-loading-body")).toBe(body);
  for (const part of [head, body]) {
    expect(part.parentElement).not.toHaveClass("invisible");
  }
});
