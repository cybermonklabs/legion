import { expect } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { Margin } from "../margin/Margin";
import { parseIssuePath } from "../refs/page-routes";
import { useMarginDrawerState } from "./margin-drawer-state";
import { MarginSlotProvider } from "./margin-slot";

export function NewPageDetailsHost({ children }: { readonly children: ReactNode }): ReactNode {
  const drawer = useMarginDrawerState(parseIssuePath(useLocation().pathname)?.key);
  return (
    <MarginSlotProvider drawer={drawer} drawsSlot>
      {children}
      <Margin />
    </MarginSlotProvider>
  );
}

export async function openNewPageDetails(user: UserEvent): Promise<HTMLElement> {
  const control = await screen.findByTestId("issue-details-control");
  if (control.getAttribute("aria-expanded") !== "true") await user.click(control);
  const panel = screen.getByTestId("desktop-margin-shell");
  await waitFor(() => expect(panel).toBeVisible());
  return panel;
}
