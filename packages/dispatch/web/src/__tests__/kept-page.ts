import { expect } from "bun:test";
import { screen } from "@testing-library/react";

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
