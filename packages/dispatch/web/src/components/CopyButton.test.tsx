import { expect, jest, spyOn, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { realClock } from "../__tests__/fake-clock";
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

/** A command `document.execCommand` was given, and whether `copyText`'s fallback box held the
 *  focus as it was. */
interface FallbackCommand {
  boxFocused: boolean;
  command: string;
}

/** Runs `run` with `copyText`'s fallback as a browser runs it: the temporary text box's `select()`
 *  takes the focus, and `document.execCommand` copies. Each command it is given is recorded in
 *  `commands`. */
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
  // A browser's `select()` focuses the text box; happy-dom's only selects its text.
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

/** The copy button inside `NoTooltips`, with another control after it while `elsewhere` holds. */
function copyBeside(elsewhere: boolean): ReactNode {
  return (
    <NoTooltips>
      <CopyButton value="LEGION-2" what="issue key" />
      {elsewhere ? <button type="button">Elsewhere</button> : null}
    </NoTooltips>
  );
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

test("a hidden copy button reports success in its supplied visible status host", async () => {
  const writeText = spyOn({ writeText: async () => undefined }, "writeText");
  const host = document.createElement("div");
  document.body.append(host);
  try {
    await withClipboard({ writeText }, async () => {
      const view = render(
        <div hidden>
          <CopyButton statusIn={host} value="dispatch://CORE-1" what="reference" />
        </div>
      );
      try {
        const button = view.container.querySelector("button");
        if (button === null) throw new Error("Copy button was not rendered");
        act(() => button.click());
        await waitFor(() =>
          expect(host.querySelector('[data-copy-status="copied"]')?.textContent).toBe("Copied")
        );
        expect(writeText).toHaveBeenCalledWith("dispatch://CORE-1");
        expect(view.container.querySelector("[data-copy-status]")).toBeNull();
      } finally {
        view.unmount();
      }
    });
  } finally {
    host.remove();
  }
});

test("a hidden copy button reports failure and the original value in its status host", async () => {
  const originalExecCommand = document.execCommand;
  const host = document.createElement("div");
  document.body.append(host);
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
  try {
    await withClipboard(undefined, async () => {
      const view = render(
        <div hidden>
          <CopyButton statusIn={host} value="dispatch://CORE-1" what="reference" />
        </div>
      );
      try {
        const button = view.container.querySelector("button");
        if (button === null) throw new Error("Copy button was not rendered");
        act(() => button.click());
        await waitFor(() =>
          expect(host.querySelector('[data-copy-status="failed"]')?.textContent).toContain(
            "dispatch://CORE-1"
          )
        );
        expect(view.container.querySelector("[data-copy-status]")).toBeNull();
      } finally {
        view.unmount();
      }
    });
  } finally {
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
    host.remove();
  }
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
// took it, and only where the reader did not move on first. Here the clipboard answers, so no box
// ever runs: the reader moves to another control while the write is out, and a live update takes
// that control away, which drops the focus to the body. The copy landing leaves it there, and the
// copy button takes no focus.
test("inside NoTooltips a copy that lands after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const written = Promise.withResolvers<void>();
  const writeText = spyOn({ writeText: () => written.promise }, "writeText");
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

      await act(async () => written.resolve());
      expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
      expect(document.activeElement).toBe(document.body);
    } finally {
      view.unmount();
    }
  });
});

// The row above, with focus moved by script without a reader act and a clipboard that refuses the
// write once the live update has taken the control away. `copyText` copies through its fallback:
// the box takes the focus from the body, where the live update left it, and leaves the page.
// The copy gives the focus to no control: it stays on the body, and the copy button takes none.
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

// The reader's own copy gives its focus back even where the fallback box takes it from the body.
// Safari focuses no button a pointer press lands on: its press focuses the first element above the
// button that takes a focus, and leaves the focus on the body where there is none, as here. Where
// the clipboard then refuses, the box takes the focus from the body and leaves the page. No
// element took the focus between the press and the box, so the loss is the copy's own, and the
// focus goes back to the copy button. The press here is a click whose `mousedown` default, the
// move of the focus to the button, is prevented, and the row checks that the focus was on the
// body as the click landed.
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

// Where an element above the copy button takes a focus, as the page's main element does on every
// page, Safari's pointer press of the button focuses that element. Where the clipboard then
// refuses, the box takes the focus from that element, which holds the button, and gives it back
// to that element as the box leaves the page. The press put the focus there, so the move is the
// copy's own, and the focus goes on to the copy button, not staying on the element. The press
// here is a click whose `mousedown` default, the move of the focus to the button, is prevented,
// and whose `mousedown` focuses the element above it, as WebKit's walk does.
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

// A press elsewhere is the reader moving on too, though it sends no focus: a click on plain text
// drops the focus to the body with no `focusin`. The reader presses the copy button with Enter
// and, while the write is out, clicks on plain text beside it. That act ends the copy, so a
// clipboard refusal runs no fallback box and reports failure. The focus stays on the body
// where the click left it.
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
