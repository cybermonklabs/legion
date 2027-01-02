import { expect, test } from "bun:test";
import type { AuthenticatedUser } from "@legion/contracts";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { IconRail } from "./IconRail";

const USER: AuthenticatedUser = { event_head: "7", kind: "user", login: "alice" };

test("the rail's Inbox is named Inbox until its count has answered and at 0, and Inbox 3 at 3", () => {
  const cases: readonly (readonly [number | undefined, string])[] = [
    [undefined, "Inbox"],
    [0, "Inbox"],
    [3, "Inbox 3"],
  ];
  for (const [inboxCount, name] of cases) {
    const view = render(
      <MemoryRouter>
        <IconRail
          inboxCount={inboxCount}
          navigationOpen={false}
          onOpenNavigation={() => {}}
          project="CORE"
          search={{ onOpen: () => {}, open: false }}
          user={USER}
        />
      </MemoryRouter>
    );
    const inbox = screen.getByRole("link", { name: /^Inbox/ });
    expect(inbox, `count ${inboxCount}`).toHaveAccessibleName(name);
    view.unmount();
  }
});
