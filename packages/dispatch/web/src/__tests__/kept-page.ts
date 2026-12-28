import { expect } from "bun:test";
import { screen, within } from "@testing-library/react";

import { ApiError } from "../api/client";
import { focusedName } from "./held-press";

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
