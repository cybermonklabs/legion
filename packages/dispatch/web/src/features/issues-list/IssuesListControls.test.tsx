import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { usePageAddress } from "../../lib/page-address";
import { IssuesListControls } from "./IssuesListControls";
import { useListAddress } from "./list-address";

function Controls() {
  const [address, onChange] = useListAddress();
  const location = usePageAddress();
  return (
    <>
      <IssuesListControls address={address} onChange={onChange} rows={[]} visibleProjects={[]} />
      <output aria-label="Address">{location.search}</output>
    </>
  );
}

test("the shared Parent field sets either scope and Roots only clears the named issue", async () => {
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter>
      <Controls />
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    const panel = await screen.findByRole("dialog", { name: "Filters" });
    const parent = within(panel).getByRole("searchbox", { name: "Parent" });
    await user.type(parent, "CORE-1");
    await user.click(within(panel).getByRole("button", { name: "Parent scope" }));
    await user.click(await screen.findByRole("radio", { name: "Whole subtree" }));
    await user.click(within(panel).getByRole("button", { name: "Set parent" }));
    expect(screen.getByLabelText("Address")).toHaveTextContent("?ancestor=CORE-1");
    await user.click(within(panel).getByRole("button", { name: "Parent scope" }));
    await user.click(await screen.findByRole("radio", { name: "Direct children" }));
    expect(screen.getByLabelText("Address")).toHaveTextContent("?parent=CORE-1");
    await user.click(within(panel).getByRole("button", { name: "Roots only" }));
    expect(screen.getByLabelText("Address")).toHaveTextContent("?roots=true");
    expect(parent).toHaveValue("");
    expect(within(panel).getByRole("button", { name: "Roots only" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    act(() => view.unmount());
  }
});

test("a direct hierarchy address restores its controls and Clear filters removes the hierarchy", async () => {
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={["/issues?ancestor=CORE-1"]}>
      <Controls />
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    const panel = await screen.findByRole("dialog", { name: "Filters" });
    expect(within(panel).getByRole("searchbox", { name: "Parent" })).toHaveValue("CORE-1");
    await user.click(within(panel).getByRole("button", { name: "Parent scope" }));
    expect(await screen.findByRole("radio", { name: "Whole subtree" })).toBeChecked();
    await user.keyboard("{Escape}{Escape}");
    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(screen.getByLabelText("Address")).toBeEmptyDOMElement();
  } finally {
    act(() => view.unmount());
  }
});
