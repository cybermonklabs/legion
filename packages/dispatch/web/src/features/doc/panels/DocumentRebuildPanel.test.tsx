import { expect, mock, spyOn, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { NoTooltips } from "../../issue-page/NoTooltips";
import { SendStoppedError } from "../../writes/keyed-write";
import { DocumentRebuildPanel } from "./DocumentRebuildPanel";

const message = "The document's stored history cannot load.";
const rebuildLabel = "Rebuild from the latest version";

test("N4: the alert explains the rebuild and offers its button", () => {
  render(<DocumentRebuildPanel artifactName="spec.md" message={message} onRebuild={mock()} />);

  const alert = within(screen.getByRole("alert"));
  expect(alert.getByText(message)).toBeVisible();
  expect(alert.getByText(/restores its latest saved version/)).toBeVisible();
  expect(alert.getByRole("button", { name: rebuildLabel })).toBeEnabled();
});

test("N5: only a confirmed press starts a rebuild", async () => {
  const user = userEvent.setup();
  const onRebuild = mock();
  const confirm = spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
  try {
    render(<DocumentRebuildPanel artifactName="spec.md" message={message} onRebuild={onRebuild} />);
    const button = screen.getByRole("button", { name: rebuildLabel });

    await user.click(button);
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(onRebuild).not.toHaveBeenCalled();

    await user.click(button);
    expect(confirm).toHaveBeenCalledTimes(2);
    expect(onRebuild).toHaveBeenCalledTimes(1);
  } finally {
    confirm.mockRestore();
  }
});

test.each([true, false])(
  "N6: a pending rebuild ignores a press (tooltips: %s)",
  async (tooltips) => {
    const user = userEvent.setup();
    const onRebuild = mock();
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    try {
      const panel = (
        <DocumentRebuildPanel
          artifactName="spec.md"
          isPending
          message={message}
          onRebuild={onRebuild}
        />
      );
      render(tooltips ? panel : <NoTooltips>{panel}</NoTooltips>);
      const button = screen.getByRole("button", { name: "Rebuilding…" });
      if (tooltips) {
        expect(button).toBeDisabled();
        expect(button).not.toHaveAttribute("aria-disabled");
      } else {
        expect(button).toBeEnabled();
        expect(button).toHaveAttribute("aria-disabled", "true");
      }
      await user.click(button);
      expect(confirm).not.toHaveBeenCalled();
      expect(onRebuild).not.toHaveBeenCalled();
    } finally {
      confirm.mockRestore();
    }
  }
);

test.each([
  [new SendStoppedError(), /the rebuild of spec\.md: it may have been made/],
  [
    new Error("The saved version could not be restored."),
    "The saved version could not be restored.",
  ],
] as const)("N7: the alert explains a failed or stopped rebuild (%s)", (error, note) => {
  render(
    <DocumentRebuildPanel
      artifactName="spec.md"
      error={error}
      isError
      message={message}
      onRebuild={mock()}
    />
  );

  expect(within(screen.getByRole("alert")).getByText(note)).toBeVisible();
});
