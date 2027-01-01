import { expect } from "bun:test";
import { screen, within } from "@testing-library/react";

import { ApiError } from "../api/client";
import type { PageRead } from "../api/page-error";
import { focusedName } from "./held-press";

export const currentRead = {
  ended: { error: null },
  fetchStatus: "idle",
  hash: "document",
  kind: "current",
  refetch: () => Promise.reject(new Error("a current read is not asked again")),
  replaced: false,
  stateNow: () => ({ kind: "current", replaced: false }),
} satisfies PageRead;

export const noAnswer = (): ApiError => new ApiError(503, { error: "Dispatch is starting" });

export function expectKept(what: string, control: Element, name: string): void {
  expect(
    screen.getByText(`Could not refresh ${what}. Showing what was last loaded.`)
  ).toBeInTheDocument();
  expect(focusedName(control, name)).toBe(name);
}

export const refusal = (): ApiError => new ApiError(403, { error: "You cannot read this" });

export function expectReplaced(message: string): void {
  const alert = screen.getByText(message).closest<HTMLElement>('[role="alert"]');
  if (alert === null) throw new Error(`"${message}" stands in no alert`);
  const retry = within(alert).getByRole("button", { name: "Retry" });
  expect(focusedName(retry, "the error's Retry")).toBe("the error's Retry");
}

export function expectNothingActsAtOnce(): void {
  expect(document.body).not.toHaveFocus();
  const acts =
    "[data-acts-at-once], [type='submit'], [role='switch'], [role='checkbox'], [role='radio'], [type='checkbox'], [type='radio']";
  const { activeElement: focused } = document;
  expect(focused?.matches(acts) === true ? focused.outerHTML : "nothing acts at once").toBe(
    "nothing acts at once"
  );
}
