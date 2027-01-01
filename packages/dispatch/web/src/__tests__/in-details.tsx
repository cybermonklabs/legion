import { expect } from "bun:test";
import { act, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import {
  HeaderDetails,
  HeaderDetailsPanel,
  HeaderDetailsRow,
  HeaderDetailsRows,
  HeaderDetailsToggle,
} from "../features/issue/HeaderDetails";
import { SendStoppedError } from "../features/writes/keyed-write";

export function InDetails({
  children,
  label,
}: {
  readonly children: ReactNode;
  readonly label: string;
}): ReactNode {
  return (
    <HeaderDetails>
      <HeaderDetailsToggle />
      <HeaderDetailsPanel>
        <HeaderDetailsRows>
          <HeaderDetailsRow id="row" label={label}>
            {children}
          </HeaderDetailsRow>
        </HeaderDetailsRows>
      </HeaderDetailsPanel>
    </HeaderDetails>
  );
}

export function pressDetails(expanded: boolean): void {
  const toggle = screen.getByRole("button", { name: "Details" });
  act(() => toggle.click());
  expect(toggle).toHaveAttribute("aria-expanded", String(expanded));
}

export function expectSaidUnderClosedDetails(label: string, words: string, ending: Error): void {
  pressDetails(false);
  expect(screen.queryByTestId("issue-details-refusals")?.textContent).toBe(
    ending instanceof SendStoppedError ? undefined : `${label}: ${words}`
  );
}
