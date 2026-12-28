import { expect } from "bun:test";
import { screen, within } from "@testing-library/react";

import { ApiError } from "../api/client";
import { focusedName } from "./held-press";

/** A read's end with no answer about what it asked for, through which a page keeps what it draws. */
export const noAnswer = (): ApiError => new ApiError(503, { error: "Dispatch is starting" });

/** The page still draws `what` under the line that says so, and `control` still has the focus. */
export function expectKept(what: string, control: Element, name: string): void {
  expect(
    screen.getByText(`Could not refresh ${what}. Showing what was last loaded.`)
  ).toBeInTheDocument();
  expect(focusedName(control, name)).toBe(name);
}

/** Dispatch's refusal of a read, at which its error takes the place of what a page draws. */
export const refusal = (): ApiError => new ApiError(403, { error: "You cannot read this" });

/** The error `message` stands where the page was, and its Retry has the focus that the page lost. */
export function expectReplaced(message: string): void {
  const alert = screen.getByText(message).closest<HTMLElement>('[role="alert"]');
  if (alert === null) throw new Error(`"${message}" stands in no alert`);
  const retry = within(alert).getByRole("button", { name: "Retry" });
  expect(focusedName(retry, "the error's Retry")).toBe("the error's Retry");
}
