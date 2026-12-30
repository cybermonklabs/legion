import { expect, test } from "bun:test";
import { showUnsavedInput } from "@legion/proof-editor/editing-session";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { stubFailedCopy } from "../../__tests__/clipboard";
import { UnsavedInput } from "./UnsavedInput";

test("an entry keeps its copy failure when an entry above it leaves the list", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  const artifactId = "unsaved-input-keys";
  const second = { from: 2, text: "typed second", to: 2 };
  showUnsavedInput(artifactId, [{ from: 1, text: "typed first", to: 1 }, second]);
  const view = render(<UnsavedInput artifactId={artifactId} />);
  try {
    const typedSecond = screen.getAllByRole("listitem")[1] as HTMLElement;
    await user.click(within(typedSecond).getByRole("button", { name: "Copy text" }));
    await waitFor(() =>
      expect(within(typedSecond).getByRole("status")).toHaveTextContent("could not be copied")
    );

    act(() => showUnsavedInput(artifactId, [second]));

    const [left] = screen.getAllByRole("listitem");
    expect(left).toHaveTextContent("typed second");
    expect(within(left as HTMLElement).getByRole("status")).toHaveTextContent(
      "could not be copied"
    );
  } finally {
    view.unmount();
    restoreCopy();
  }
});
