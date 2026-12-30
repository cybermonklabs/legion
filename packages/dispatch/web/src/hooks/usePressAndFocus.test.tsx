import { afterEach, beforeEach, expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { armHeldClick } from "../components/held-press";
import { usePressAndFocus } from "./usePressAndFocus";

beforeEach(disarm);
afterEach(disarm);

function List({
  armed = false,
  dialog = false,
  drew,
  remove = false,
  read,
}: {
  armed?: boolean;
  dialog?: boolean;
  drew?: (answer: unknown) => void;
  remove?: boolean;
  read: () => Promise<unknown>;
}): ReactNode {
  const [rows, setRows] = useState(0);
  const { busy, press } = usePressAndFocus();
  const contents = (
    <>
      {Array.from({ length: rows }, (_, index) => `Row ${index}`).map((name) => (
        <button key={name} type="button">
          {name}
        </button>
      ))}
      <a href="#elsewhere">Elsewhere</a>
      {remove && rows > 0 ? null : (
        <button
          aria-disabled={busy || undefined}
          onClick={(event) => {
            if (armed) armHeldClick(event);
            void press({
              draw: (answer) => {
                drew?.(answer);
                setRows(rows + 1);
              },
              focusTarget: () => screen.queryByRole("button", { name: `Row ${rows}` }),
              read,
            });
          }}
          type="button"
        >
          <span>Show more</span>
        </button>
      )}
    </>
  );
  return dialog ? (
    <div aria-label="Details" role="dialog">
      {contents}
    </div>
  ) : (
    contents
  );
}

test("two presses of Show more before a render send one read, and its row is drawn with the focus on it", async () => {
  const next = Promise.withResolvers<void>();
  let reads = 0;
  const view = render(
    <List
      read={() => {
        reads += 1;
        return next.promise;
      }}
    />
  );
  try {
    const more = screen.getByRole("button", { name: "Show more" });
    act(() => {
      more.click();
      more.click();
    });
    expect(reads, "the second press sent a read of its own").toBe(1);
    expect(more).toHaveAttribute("aria-disabled", "true");

    await act(async () => next.resolve());
    expect(screen.getAllByRole("button", { name: /^Row / })).toHaveLength(1);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Row 0" }));
    expect(more).not.toHaveAttribute("aria-disabled");
  } finally {
    view.unmount();
  }
});

for (const dialog of [false, true]) {
  for (const armed of [false, true]) {
    const control = `${armed ? "a held control" : "an unarmed control"}${dialog ? " in a dialog" : ""}`;

    test(`${control}: Shift+Tab while the read is pending keeps the row's arrival but not its focus`, async () => {
      const user = userEvent.setup();
      const next = Promise.withResolvers<void>();
      const view = render(<List armed={armed} dialog={dialog} read={() => next.promise} />);
      try {
        const more = screen.getByRole("button", { name: "Show more" });
        const elsewhere = screen.getByRole("link", { name: "Elsewhere" });
        act(() => more.focus());
        await user.keyboard("{Enter}");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();

        await act(async () => next.resolve());
        expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
        expect(elsewhere).toHaveFocus();
        expect(more).not.toHaveAttribute("aria-disabled");
      } finally {
        view.unmount();
      }
    });

    test(`${control}: Shift+Tab and returning while the read is pending permanently leaves the press`, async () => {
      const user = userEvent.setup();
      const next = Promise.withResolvers<void>();
      const view = render(<List armed={armed} dialog={dialog} read={() => next.promise} />);
      try {
        const more = screen.getByRole("button", { name: "Show more" });
        const elsewhere = screen.getByRole("link", { name: "Elsewhere" });
        act(() => more.focus());
        await user.keyboard("{Enter}");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();
        await user.tab();
        expect(more).toHaveFocus();

        await act(async () => next.resolve());
        expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
        expect(more).toHaveFocus();
        expect(more).not.toHaveAttribute("aria-disabled");
      } finally {
        view.unmount();
      }
    });

    test(`${control}: a rejected read after Shift+Tab draws the row without taking focus`, async () => {
      const user = userEvent.setup();
      const next = Promise.withResolvers<void>();
      const view = render(<List armed={armed} dialog={dialog} read={() => next.promise} />);
      try {
        const more = screen.getByRole("button", { name: "Show more" });
        const elsewhere = screen.getByRole("link", { name: "Elsewhere" });
        act(() => more.focus());
        await user.keyboard("{Enter}");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();

        await act(async () => next.reject(new Error("the next page is down")));
        expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
        expect(elsewhere).toHaveFocus();
        expect(more).not.toHaveAttribute("aria-disabled");
      } finally {
        view.unmount();
      }
    });

    test(`${control}: staying on the control while the read is pending hands focus to the arriving row`, async () => {
      const user = userEvent.setup();
      const next = Promise.withResolvers<void>();
      const view = render(<List armed={armed} dialog={dialog} read={() => next.promise} />);
      try {
        const more = screen.getByRole("button", { name: "Show more" });
        act(() => more.focus());
        await user.keyboard("{Enter}");
        expect(more).toHaveFocus();
        expect(more).toHaveAttribute("aria-disabled", "true");

        await act(async () => next.resolve());
        expect(screen.getByRole("button", { name: "Row 0" })).toHaveFocus();
        expect(more).not.toHaveAttribute("aria-disabled");
      } finally {
        view.unmount();
      }
    });
  }
}

test("an unarmed control: a second press on the label of Show more while the read is pending keeps the press for its success and its failure", async () => {
  for (const settles of ["success", "failure"] as const) {
    const user = userEvent.setup();
    const next = Promise.withResolvers<void>();
    const view = render(<List read={() => next.promise} />);
    try {
      const more = screen.getByRole("button", { name: "Show more" });
      act(() => more.focus());
      await user.keyboard("{Enter}");
      await user.click(screen.getByText("Show more"));
      expect(more).toHaveFocus();

      await act(async () => {
        if (settles === "success") next.resolve();
        else next.reject(new Error("the next page is down"));
      });
      expect(screen.getByRole("button", { name: "Row 0" })).toHaveFocus();
    } finally {
      view.unmount();
    }
  }
});

test("a focusable dialog is not the press's control: a nonfocusing activation followed by internal Tab leaves the press", async () => {
  const user = userEvent.setup();
  const next = Promise.withResolvers<void>();
  const view = render(<List armed dialog read={() => next.promise} />);
  try {
    const dialog = screen.getByRole("dialog", { name: "Details" });
    dialog.setAttribute("tabindex", "-1");
    const more = screen.getByRole("button", { name: "Show more" });
    act(() => {
      dialog.focus();
      more.click();
    });
    expect(dialog).toHaveFocus();
    await user.tab();
    const elsewhere = screen.getByRole("link", { name: "Elsewhere" });
    expect(elsewhere).toHaveFocus();

    await act(async () => next.resolve());
    expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
    await afterFrameAndTasks();
    expect(elsewhere).toHaveFocus();
  } finally {
    view.unmount();
  }
});

for (const settles of ["success", "failure"] as const) {
  test(`a held control in a dialog: Shift+Tab and immediate return before a microtask ${settles} never hands focus from its removed control`, async () => {
    const user = userEvent.setup({ delay: null });
    const next = Promise.withResolvers<void>();
    const view = render(<List armed dialog read={() => next.promise} remove />);
    try {
      const more = screen.getByRole("button", { name: "Show more" });
      const elsewhere = screen.getByRole("link", { name: "Elsewhere" });
      act(() => more.focus());
      await user.keyboard("{Enter}");
      let left = false;
      elsewhere.addEventListener(
        "focus",
        () => {
          left = document.activeElement === elsewhere;
          more.focus();
          queueMicrotask(() => {
            if (settles === "success") next.resolve();
            else next.reject(new Error("the next page is down"));
          });
        },
        { once: true }
      );

      await user.tab({ shift: true });
      await act(async () => {});
      await afterFrameAndTasks();
      expect(left).toBe(true);
      expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
      expect(more.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
    } finally {
      view.unmount();
    }
  });
}

test("a press whose read fails lets go of Show more, and draws and moves the focus as one whose read answered", async () => {
  const view = render(<List read={() => Promise.reject(new Error("the next page is down"))} />);
  try {
    const more = screen.getByRole("button", { name: "Show more" });
    await act(async () => more.click());
    expect(more).not.toHaveAttribute("aria-disabled");
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Row 0" }));
  } finally {
    view.unmount();
  }
});

test("a press draws with its read's answer, and with none when its read fails", async () => {
  for (const { answer, read } of [
    { answer: "the next rows", read: () => Promise.resolve("the next rows") },
    { answer: undefined, read: () => Promise.reject(new Error("the next page is down")) },
  ]) {
    const drawn: unknown[] = [];
    const view = render(<List drew={(given) => drawn.push(given)} read={read} />);
    try {
      await act(async () => screen.getByRole("button", { name: "Show more" }).click());
      expect(drawn).toEqual([answer]);
    } finally {
      view.unmount();
    }
  }
});
