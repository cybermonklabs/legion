import { expect, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import type { InboxGroupBy, InboxShow, InboxSort } from "../refs/routes";
import type { ThreadOrder } from "../threads/thread-order";
import { ViewMenu } from "./ViewMenu";

function Host(): ReactNode {
  const [open, setOpen] = useState(false);
  const [sort, setSort] = useState<InboxSort>("newest");
  const [group, setGroup] = useState<InboxGroupBy>("priority");
  const [show, setShow] = useState<InboxShow>("inbox");
  const [threadOrder, setThreadOrder] = useState<ThreadOrder>("oldest");
  return (
    <ViewMenu
      group={group}
      onGroupChange={setGroup}
      onOpenChange={setOpen}
      onShowChange={setShow}
      onSortChange={setSort}
      onThreadOrderChange={setThreadOrder}
      open={open}
      show={show}
      sort={sort}
      threadOrder={threadOrder}
    />
  );
}

// dispatch://INFRA-5614: the panel holds four radio groups rather than menu items, so it is a
// non-modal dialog named "View" rather than a menu, Escape closes it back to its trigger, and the
// radio groups keep their native radio choices.
test("opens as a non-modal View dialog with four radio groups and closes on Escape back to the trigger", async () => {
  const user = userEvent.setup();
  const view = render(<Host />);
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    expect(trigger).toHaveAttribute("aria-haspopup", "dialog");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(screen.queryByRole("menu", { name: "View" })).toBeNull();

    await user.click(trigger);

    expect(trigger).toHaveAttribute("aria-expanded", "true");
    expect(screen.queryByRole("menu", { name: "View" })).toBeNull();
    const dialog = screen.getByRole("dialog", { name: "View" });
    expect(dialog).not.toHaveAttribute("aria-modal", "true");

    for (const section of ["Sort by", "Group by", "Show", "Thread order"]) {
      expect(within(dialog).getByRole("group", { name: section })).toBeInTheDocument();
    }

    const newestReplies = within(
      within(dialog).getByRole("group", { name: "Thread order" })
    ).getByRole("radio", { name: "Newest first" });
    await user.click(newestReplies);
    expect(newestReplies).toBeChecked();
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(document.activeElement).toBe(trigger);
  } finally {
    view.unmount();
  }
});
