import { expect, jest, spyOn, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { realClock } from "../__tests__/fake-clock";
import {
  BELOW_VIEW_AT,
  COLUMN_PLACES,
  landingFrom,
  layOutColumn,
  watchMoves,
} from "../__tests__/laid-out-rows";
import { userOnFakeClock } from "../__tests__/user";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { COPY_FALLBACK_ATTRIBUTE } from "../lib/clipboard";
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

interface FallbackCommand {
  boxFocused: boolean;
  command: string;
}

async function withCopyFallback(
  run: (commands: FallbackCommand[]) => Promise<void>
): Promise<void> {
  const originalExecCommand = document.execCommand;
  const commands: FallbackCommand[] = [];
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string) => {
      const boxFocused = document.activeElement?.hasAttribute(COPY_FALLBACK_ATTRIBUTE) ?? false;
      commands.push({ boxFocused, command });
      return true;
    },
  });
  const select = spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (
    this: HTMLTextAreaElement
  ) {
    this.focus();
  });
  try {
    await run(commands);
  } finally {
    select.mockRestore();
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
  }
}

function copyBeside(elsewhere: boolean): ReactNode {
  return (
    <NoTooltips>
      <CopyButton value="LEGION-2" what="issue key" />
      {elsewhere ? <button type="button">Elsewhere</button> : null}
    </NoTooltips>
  );
}

test("CopyButton writes its value, confirms briefly, and returns to idle", async () => {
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

test("inside NoTooltips a copy whose clipboard refuses after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<void>();
  const writeText = spyOn({ writeText: () => refused.promise }, "writeText");
  await withCopyFallback(async (commands) => {
    await withClipboard({ writeText }, async () => {
      const view = render(copyBeside(true));
      try {
        const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
        button.focus();
        await user.keyboard("{Enter}");
        await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
        expect(button).toHaveAttribute("aria-disabled", "true");

        view.getByRole("button", { name: "Elsewhere" }).focus();
        view.rerender(copyBeside(false));
        expect(view.queryByRole("button", { name: "Elsewhere" })).not.toBeInTheDocument();
        expect(document.activeElement).toBe(document.body);

        await act(async () => refused.reject(new Error("denied")));
        expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
        expect(commands).toEqual([{ boxFocused: true, command: "copy" }]);
        expect(document.activeElement).toBe(document.body);
      } finally {
        view.unmount();
      }
    });
  });
});

test("inside NoTooltips a pointer press of copy, as Safari makes it, whose clipboard refuses gives the focus back to the copy button", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<void>();
  const writeText = spyOn({ writeText: () => refused.promise }, "writeText");
  await withCopyFallback(async (commands) => {
    await withClipboard({ writeText }, async () => {
      const view = render(copyBeside(false));
      try {
        const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
        const focusAtClick: (Element | null)[] = [];
        button.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
        button.addEventListener("click", () => focusAtClick.push(document.activeElement), {
          capture: true,
          once: true,
        });
        expect(document.activeElement).toBe(document.body);
        await user.click(button);
        expect(focusAtClick).toEqual([document.body]);
        await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
        expect(button).toHaveAttribute("aria-disabled", "true");
        expect(document.activeElement).toBe(document.body);

        await act(async () => refused.reject(new Error("denied")));
        expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
        expect(commands).toEqual([{ boxFocused: true, command: "copy" }]);
        expect(document.activeElement).toBe(button);
      } finally {
        view.unmount();
      }
    });
  });
});

test.each(COLUMN_PLACES)(
  "inside NoTooltips the focus a refused copy gives back to the copy button drawn %s leaves it in view, scrolling only where it was out of it",
  async (_place, at) => {
    const user = userEvent.setup();
    const refused = Promise.withResolvers<void>();
    const writeText = spyOn({ writeText: () => refused.promise }, "writeText");
    await withCopyFallback(async () => {
      await withClipboard({ writeText }, async () => {
        const view = render(copyBeside(false));
        view.container.setAttribute("data-inbox-pane-scroller", "");
        const moves = watchMoves();
        try {
          const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
          button.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
          await user.click(button);
          await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
          const column = layOutColumn(view.container, at);
          try {
            await act(async () => refused.reject(new Error("denied")));
            expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
            expect(document.activeElement).toBe(button);
            expect(column.landing(button)).toEqual(landingFrom(at));
          } finally {
            column.restore();
          }
          expect(moves.focused.filter(({ target }) => target === button).at(-1)?.options).toEqual({
            preventScroll: true,
          });
        } finally {
          moves.restore();
          view.unmount();
        }
      });
    });
  }
);

test("inside NoTooltips outside the reading column the focus a refused copy gives back to the copy button is the engine's own, writing no scroll", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<void>();
  const writeText = spyOn({ writeText: () => refused.promise }, "writeText");
  await withCopyFallback(async () => {
    await withClipboard({ writeText }, async () => {
      const view = render(copyBeside(false));
      const moves = watchMoves();
      try {
        const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
        button.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
        await user.click(button);
        await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
        const column = layOutColumn(view.container, BELOW_VIEW_AT);
        try {
          const from = moves.focused.length;
          await act(async () => refused.reject(new Error("denied")));
          expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
          expect(button).toHaveFocus();
          expect(
            moves.focused
              .slice(from)
              .filter(({ target }) => target === button)
              .map(({ options }) => options)
          ).toEqual([undefined]);
          expect(column.landing(button).scrolled).toBe(false);
        } finally {
          column.restore();
        }
      } finally {
        moves.restore();
        view.unmount();
      }
    });
  });
});

test("inside NoTooltips a pointer press of copy, as Safari makes it where an element above takes the focus, whose clipboard refuses gives the focus back to the copy button", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<void>();
  const writeText = spyOn({ writeText: () => refused.promise }, "writeText");
  await withCopyFallback(async (commands) => {
    await withClipboard({ writeText }, async () => {
      const view = render(
        <NoTooltips>
          <div data-testid="above" tabIndex={-1}>
            <CopyButton value="LEGION-2" what="issue key" />
          </div>
        </NoTooltips>
      );
      try {
        const above = view.getByTestId("above");
        const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
        const focusAtClick: (Element | null)[] = [];
        button.addEventListener(
          "mousedown",
          (event) => {
            event.preventDefault();
            above.focus();
          },
          { once: true }
        );
        button.addEventListener("click", () => focusAtClick.push(document.activeElement), {
          capture: true,
          once: true,
        });
        await user.click(button);
        expect(focusAtClick).toEqual([above]);
        await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
        expect(button).toHaveAttribute("aria-disabled", "true");
        expect(document.activeElement).toBe(above);

        await act(async () => refused.reject(new Error("denied")));
        expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
        expect(commands).toEqual([{ boxFocused: true, command: "copy" }]);
        expect(document.activeElement).toBe(button);
      } finally {
        view.unmount();
      }
    });
  });
});

test("inside NoTooltips a copy whose clipboard refuses after the reader clicked on plain text leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<void>();
  const writeText = spyOn({ writeText: () => refused.promise }, "writeText");
  await withCopyFallback(async (commands) => {
    await withClipboard({ writeText }, async () => {
      const view = render(
        <NoTooltips>
          <CopyButton value="LEGION-2" what="issue key" />
          <p>Plain text</p>
        </NoTooltips>
      );
      try {
        const button = view.getByRole("button", { name: "Copy issue key LEGION-2" });
        button.focus();
        await user.keyboard("{Enter}");
        await waitFor(() => expect(writeText).toHaveBeenCalledWith("LEGION-2"));
        expect(button).toHaveAttribute("aria-disabled", "true");

        const focusedDuringClick: (EventTarget | null)[] = [];
        const noteFocus = (event: FocusEvent) => focusedDuringClick.push(event.target);
        document.addEventListener("focusin", noteFocus);
        try {
          await user.click(view.getByText("Plain text", { exact: true }));
        } finally {
          document.removeEventListener("focusin", noteFocus);
        }
        expect(focusedDuringClick).toEqual([]);
        expect(document.activeElement).toBe(document.body);

        await act(async () => refused.reject(new Error("denied")));
        expect(await view.findByText(/^Copy failed -/)).toHaveTextContent("Copy failed - LEGION-2");
        expect(view.queryByText("Copied", { exact: true })).not.toBeInTheDocument();
        expect(commands).toEqual([]);
        expect(document.activeElement).toBe(document.body);
      } finally {
        view.unmount();
      }
    });
  });
});
