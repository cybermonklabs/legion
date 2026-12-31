import { expect, mock, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { NoTooltips } from "../issue-page/NoTooltips";
import { StopTrying } from "./StopTrying";
import { STOP_TRYING_LABEL, STOPPING_LABEL, STOPPING_REASON } from "./write-words";

function Anywhere({ children }: { readonly children: ReactNode }): ReactNode {
  return children;
}

test.each([
  ["the new issue page", NoTooltips, { palette: "page", title: null }],
  ["another page", Anywhere, { palette: null, title: STOPPING_REASON }],
] as const)(
  "on %s a pressed Stop trying keeps the focus, says why it waits and stops nothing twice",
  async (_, Page, { palette, title }) => {
    const user = userEvent.setup();
    const onStop = mock();
    const drawn = (stopping: boolean) => (
      <Page>
        <StopTrying onStop={onStop} stopping={stopping} />
      </Page>
    );
    const { rerender } = render(drawn(false));
    const stop = screen.getByRole("button", { name: STOP_TRYING_LABEL });
    expect(stop.getAttribute("data-palette")).toBe(palette);
    expect(stop).not.toHaveAttribute("aria-disabled");

    await user.tab();
    await user.keyboard("{Enter}");
    expect(onStop).toHaveBeenCalledTimes(1);

    rerender(drawn(true));
    expect(screen.getByRole("button", { name: STOPPING_LABEL })).toBe(stop);
    expect(stop).toHaveFocus();
    expect(stop).toHaveAttribute("aria-disabled", "true");
    expect(stop).toHaveAccessibleDescription(STOPPING_REASON);
    expect(stop.getAttribute("title")).toBe(title);
    expect(stop.getAttribute("data-palette")).toBe(palette);
    await user.keyboard("{Enter}");
    await user.click(stop);
    expect(onStop).toHaveBeenCalledTimes(1);
  }
);
