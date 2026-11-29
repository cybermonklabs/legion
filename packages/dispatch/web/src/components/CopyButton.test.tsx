import { expect, jest, spyOn, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { realClock } from "../__tests__/fake-clock";
import { userOnFakeClock } from "../__tests__/user";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { CopyButton } from "./CopyButton";

function withClipboard(
  clipboard: { writeText: (text: string) => Promise<void> } | undefined,
  run: () => Promise<void>
): Promise<void> {
  const original = navigator.clipboard;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
  return run().finally(() => {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: original });
  });
}

test("CopyButton writes its value, confirms briefly, and returns to idle", async () => {
  // The confirmation clears itself on the product's own 1.5 s timer (`CopyButton.tsx`), which the
  // wait below crosses on the fake clock rather than in real time.
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const writeText = spyOn({ writeText: async () => undefined }, "writeText");
  await withClipboard({ writeText }, async () => {
    const view = render(<CopyButton value="LEGION-2" what="issue key" />);
    try {
      const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
      expect(button).toHaveAttribute("title", "Copy issue key LEGION-2");
      await user.click(button);
      await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
      expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
      await waitFor(() =>
        expect(view.queryByText("Copied", { exact: true })).not.toBeInTheDocument()
      );
    } finally {
      realClock();
      view.unmount();
    }
  });
});

test("CopyButton reports a failure when neither clipboard path can copy", async () => {
  const user = userEvent.setup();
  const originalExecCommand = document.execCommand;
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (_command: string) => false,
  });
  try {
    await withClipboard(undefined, async () => {
      const view = render(
        <CopyButton value="dev:4.7" what="tmux target">
          dev:4.7
        </CopyButton>
      );
      try {
        await user.click(view.getByRole("button", { name: "Copy tmux target dev:4.7" }));
        expect(
          await view.findByText("Copy failed - select the text", { exact: true })
        ).toBeTruthy();
        expect(view.getByText("dev:4.7", { exact: true })).toBeTruthy();
      } finally {
        view.unmount();
      }

      // A labelled or icon-only button does not show the value, so the hint prints it.
      const labelled = render(
        <CopyButton value="planner-session" what="session ID">
          ID
        </CopyButton>
      );
      try {
        await user.click(labelled.getByRole("button", { name: "Copy session ID planner-session" }));
        const shownValue = await labelled.findByText("planner-session", { selector: "code" });
        expect(shownValue.parentElement?.textContent).toBe("Copy failed - planner-session");
        expect(
          labelled.queryByText("Copy failed - select the text", { exact: true })
        ).not.toBeInTheDocument();
      } finally {
        labelled.unmount();
      }
    });
  } finally {
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
  }
});

// Inside `NoTooltips` a copy gives a focus on the body back only where `copyText`'s fallback box
// took it and left the page. Here the clipboard answers, so no box ever runs: the reader moves to
// another control while the write is out, and a live update takes that control away, which drops
// the focus to the body. The copy landing leaves it there, and the copy button takes no focus.
test("inside NoTooltips a copy that lands after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const written = Promise.withResolvers<void>();
  const writeText = spyOn({ writeText: () => written.promise }, "writeText");
  await withClipboard({ writeText }, async () => {
    const page = (elsewhere: boolean) => (
      <NoTooltips>
        <CopyButton value="LEGION-2" what="issue key" />
        {elsewhere ? <button type="button">Elsewhere</button> : null}
      </NoTooltips>
    );
    const view = render(page(true));
    try {
      const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
      button.focus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
      expect(button).toHaveAttribute("aria-disabled", "true");

      view.getByRole("button", { name: "Elsewhere" }).focus();
      view.rerender(page(false));
      expect(view.queryByRole("button", { name: "Elsewhere" })).not.toBeInTheDocument();
      expect(document.activeElement).toBe(document.body);

      await act(async () => written.resolve());
      expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
      expect(document.activeElement).toBe(document.body);
    } finally {
      view.unmount();
    }
  });
});
