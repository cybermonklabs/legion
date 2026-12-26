import { afterEach, beforeEach, expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { armHeldClick } from "../components/held-press";
import { usePressAndFocus } from "./usePressAndFocus";

beforeEach(disarm);
afterEach(disarm);

function List({
  armed = false,
  read,
}: {
  armed?: boolean;
  read: () => Promise<unknown>;
}): ReactNode {
  const [rows, setRows] = useState(0);
  const { busy, press } = usePressAndFocus();
  return (
    <>
      {Array.from({ length: rows }, (_, index) => (
        <button key={`row-${index}`} type="button">
          Row {index}
        </button>
      ))}
      <button
        aria-disabled={busy || undefined}
        onClick={(event) => {
          if (armed) armHeldClick(event);
          void press({
            draw: () => setRows(rows + 1),
            focusTarget: () => screen.queryByRole("button", { name: `Row ${rows}` }),
            read,
          });
        }}
        type="button"
      >
        Show more
      </button>
      <button type="button">Elsewhere</button>
    </>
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

for (const armed of [false, true]) {
  const control = armed ? "a held control" : "an unarmed control";

  test(`${control}: a reader who moves out while the read is pending keeps the row's arrival but not its focus`, async () => {
    const next = Promise.withResolvers<void>();
    const view = render(<List armed={armed} read={() => next.promise} />);
    try {
      const more = screen.getByRole("button", { name: "Show more" });
      const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
      act(() => {
        more.focus();
        more.click();
        elsewhere.focus();
      });
      expect(document.activeElement).toBe(elsewhere);

      await act(async () => next.resolve());
      expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
      expect(document.activeElement).toBe(elsewhere);
      expect(more).not.toHaveAttribute("aria-disabled");
    } finally {
      view.unmount();
    }
  });

  test(`${control}: a reader who moves out and back while the read is pending has left the press`, async () => {
    const next = Promise.withResolvers<void>();
    const view = render(<List armed={armed} read={() => next.promise} />);
    try {
      const more = screen.getByRole("button", { name: "Show more" });
      const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
      act(() => {
        more.focus();
        more.click();
        elsewhere.focus();
        more.focus();
      });
      expect(document.activeElement).toBe(more);

      await act(async () => next.resolve());
      expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
      expect(document.activeElement).toBe(more);
      expect(more).not.toHaveAttribute("aria-disabled");
    } finally {
      view.unmount();
    }
  });

  test(`${control}: a rejected read after the reader moves out draws the row without taking focus`, async () => {
    const next = Promise.withResolvers<void>();
    const view = render(<List armed={armed} read={() => next.promise} />);
    try {
      const more = screen.getByRole("button", { name: "Show more" });
      const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
      act(() => {
        more.focus();
        more.click();
        elsewhere.focus();
      });

      await act(async () => next.reject(new Error("the next page is down")));
      expect(screen.getByRole("button", { name: "Row 0" })).toBeInTheDocument();
      expect(document.activeElement).toBe(elsewhere);
      expect(more).not.toHaveAttribute("aria-disabled");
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
