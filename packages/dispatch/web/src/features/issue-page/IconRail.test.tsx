import { expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import type { AuthenticatedUser } from "../../api/types";
import { IconRail } from "./IconRail";

const USER: AuthenticatedUser = { event_head: "7", kind: "user", login: "alice" };

function renderRail(user: AuthenticatedUser, inboxCount: number | undefined = 0) {
  return render(
    <MemoryRouter>
      <IconRail
        inboxCount={inboxCount}
        navigationOpen={false}
        onOpenNavigation={() => {}}
        project="CORE"
        user={user}
      />
    </MemoryRouter>
  );
}

// The rail's Inbox carries the count in its name as the sidebar's does: none while a read it adds
// up is still to answer (`useInboxCount` answers undefined until then), none at zero, and the
// number after the word above zero.
test("the rail's Inbox is named Inbox until its count has answered and at 0, and Inbox 3 at 3", () => {
  const cases: readonly (readonly [number | undefined, string])[] = [
    [undefined, "Inbox"],
    [0, "Inbox"],
    [3, "Inbox 3"],
  ];
  for (const [inboxCount, name] of cases) {
    const view = renderRail(USER, inboxCount);
    const inbox = screen.getByRole("link", { name: /^Inbox/ });
    expect(inbox, `count ${inboxCount}`).toHaveAccessibleName(name);
    view.unmount();
  }
});

// The Settings page's sections are a person's own (their tokens, their sign-ins, their grants), so
// the rail offers it to a person and not to an agent viewer, as the sidebar does; every other entry
// is the same for both.
test("the rail offers Settings to a person and not to an agent viewer", () => {
  try {
    renderRail(USER);
    expect(screen.getByRole("link", { name: "Settings" })).toHaveAttribute("href", "/settings");
    expect(screen.getByRole("link", { name: "Evals" })).toBeInTheDocument();
    cleanup();

    renderRail({ event_head: "0", kind: "agent", login: "agent", session: null });
    expect(screen.queryByRole("link", { name: "Settings" })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Evals" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "CORE" })).toHaveAttribute("href", "/projects/CORE");
  } finally {
    cleanup();
  }
});
