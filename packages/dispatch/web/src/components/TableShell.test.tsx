import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";

import { installResizeObserver } from "../__tests__/scroll-box";
import { TABLE_SHELL } from "../__tests__/table-shell";
import { overflowing } from "../features/issue-page/words-scroll-fixtures";
import { SCROLLER_LABELS } from "./scroller-labels";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "./TableShell";

const SHELL_CSS =
  ".sticky{position:sticky}.py-3{padding-top:0.75rem;padding-bottom:0.75rem}" +
  ".py-1{padding-top:0.25rem;padding-bottom:0.25rem}" +
  ".px-2{padding-left:0.5rem;padding-right:0.5rem}.first\\:pl-3:first-child{padding-left:0.75rem}" +
  ".last\\:pr-3:last-child{padding-right:0.75rem}.h-11{height:2.75rem}.h-9{height:2.25rem}" +
  ".overflow-x-auto{overflow-x:auto}";

async function withStylesheet(body: () => void | Promise<void>): Promise<void> {
  const style = document.createElement("style");
  style.textContent = SHELL_CSS;
  document.head.appendChild(style);
  try {
    await body();
  } finally {
    style.remove();
  }
}

function shell(): HTMLElement {
  const found = document.querySelector<HTMLElement>(TABLE_SHELL);
  if (found === null) throw new Error("no table shell is drawn");
  return found;
}

function Projects({ rows }: { rows: readonly string[] }) {
  return (
    <TableShell className="mt-6 max-w-4xl" label="Projects">
      <TableHead>
        <TableHeadCell>Key</TableHeadCell>
        <TableHeadCell>
          <span className="sr-only">Actions</span>
        </TableHeadCell>
      </TableHead>
      <TableBody>
        {rows.length === 0 ? (
          <TableEmpty colSpan={2}>No projects yet.</TableEmpty>
        ) : (
          rows.map((row) => (
            <TableRow data-project={row} key={row}>
              <TableCell mono tone="primary">
                {row}
              </TableCell>
              <TableCell align="right">
                <button type="button">Delete</button>
              </TableCell>
            </TableRow>
          ))
        )}
      </TableBody>
    </TableShell>
  );
}

test("the table takes the caller's name, and the box its layout class and the control's name", () => {
  const view = render(<Projects rows={["CORE"]} />);
  try {
    expect(screen.getByRole("table", { name: "Projects" })).toBeDefined();
    expect(shell().className).toContain("mt-6 max-w-4xl");
    expect(shell().contains(screen.getByRole("table", { name: "Projects" }))).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a header cell is a column header, and a row's data attributes and cells are the caller's", () => {
  const view = render(<Projects rows={["CORE"]} />);
  try {
    const key = screen.getByRole("columnheader", { name: "Key" });
    expect(key.tagName).toBe("TH");
    expect(key).toHaveAttribute("scope", "col");
    expect(screen.getByRole("columnheader", { name: "Actions" })).toBeDefined();

    const row = screen.getByRole("row", { name: /CORE/ });
    expect(row).toHaveAttribute("data-project", "CORE");
    expect(within(row).getAllByRole("cell")).toHaveLength(2);
    expect(within(row).getByRole("button", { name: "Delete" })).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("the empty state is the one line in place of the rows, spanning every column", () => {
  const view = render(<Projects rows={[]} />);
  try {
    const empty = screen.getByRole("cell", { name: "No projects yet." });
    expect(empty).toHaveAttribute("colspan", "2");
    expect(screen.getAllByRole("row")).toHaveLength(2);
  } finally {
    view.unmount();
  }
});

test("a head cell carries the caller's own attributes through", () => {
  const view = render(
    <TableShell label="Slowest jobs" size="compact">
      <TableHead>
        <TableHeadCell align="right" colSpan={2} title="Both halves of the week">
          Median
        </TableHeadCell>
      </TableHead>
      <TableBody>
        <TableRow>
          <TableCell colSpan={2}>93m</TableCell>
        </TableRow>
      </TableBody>
    </TableShell>
  );
  try {
    const median = screen.getByRole("columnheader", { name: "Median" });
    expect(median).toHaveAttribute("colspan", "2");
    expect(median).toHaveAttribute("title", "Both halves of the week");
    expect(screen.getByRole("cell", { name: "93m" })).toHaveAttribute("colspan", "2");
  } finally {
    view.unmount();
  }
});

test("the head stays at the top of the box only when the caller asks for it", async () => {
  await withStylesheet(() => {
    const loose = render(
      <TableShell label="Per day">
        <TableHead>
          <TableHeadCell>Day</TableHeadCell>
        </TableHead>
        <TableBody>
          <TableRow>
            <TableCell>2026-09-05</TableCell>
          </TableRow>
        </TableBody>
      </TableShell>
    );
    try {
      const head = screen.getByRole("table", { name: "Per day" }).querySelector("thead");
      expect(head).not.toBeNull();
      expect(getComputedStyle(head as HTMLElement).position).not.toBe("sticky");
    } finally {
      loose.unmount();
    }

    const stuck = render(
      <TableShell label="Per day" size="compact" stickyHead>
        <TableHead>
          <TableHeadCell>Day</TableHeadCell>
        </TableHead>
        <TableBody>
          <TableRow>
            <TableCell>2026-09-05</TableCell>
          </TableRow>
        </TableBody>
      </TableShell>
    );
    try {
      const head = screen.getByRole("table", { name: "Per day" }).querySelector("thead");
      expect(getComputedStyle(head as HTMLElement).position).toBe("sticky");
    } finally {
      stuck.unmount();
    }
  });
});

test("the compact density draws a shorter cell than the comfortable one", async () => {
  await withStylesheet(() => {
    for (const [size, padding] of [
      ["comfortable", "12px"],
      ["compact", "4px"],
    ] as const) {
      const view = render(
        <TableShell label={`Jobs ${size}`} size={size}>
          <TableHead>
            <TableHeadCell>Job</TableHeadCell>
          </TableHead>
          <TableBody>
            <TableRow>
              <TableCell>build / unit</TableCell>
            </TableRow>
          </TableBody>
        </TableShell>
      );
      try {
        const cell = screen.getByRole("cell", { name: "build / unit" });
        expect(getComputedStyle(cell).paddingTop).toBe(padding);
      } finally {
        view.unmount();
      }
    }
  });
});

test("the snug density sets a row at 44 px under a 36 px head, its cells 8 px a side and 12 px at the row's edges", async () => {
  await withStylesheet(() => {
    const view = render(
      <TableShell label="Tokens" size="snug">
        <TableHead>
          <TableHeadCell>Name</TableHeadCell>
          <TableHeadCell>Token</TableHeadCell>
          <TableHeadCell>Expires</TableHeadCell>
        </TableHead>
        <TableBody>
          <TableRow>
            <TableCell>architect</TableCell>
            <TableCell>dsp_AbCdEf12</TableCell>
            <TableCell>28 Feb 2027</TableCell>
          </TableRow>
        </TableBody>
      </TableShell>
    );
    try {
      const sides = (name: string) => {
        const cell = getComputedStyle(screen.getByRole("cell", { name }));
        return [cell.paddingLeft, cell.paddingRight];
      };
      expect(sides("architect")).toEqual(["12px", "8px"]);
      expect(sides("dsp_AbCdEf12")).toEqual(["8px", "8px"]);
      expect(sides("28 Feb 2027")).toEqual(["8px", "12px"]);
      const row = screen.getByRole("cell", { name: "architect" }).closest("tr");
      expect(row === null ? "no row" : getComputedStyle(row).height).toBe("44px");
      const head = getComputedStyle(screen.getByRole("columnheader", { name: "Token" }));
      expect([head.height, head.paddingLeft, head.paddingRight]).toEqual(["36px", "8px", "8px"]);
    } finally {
      view.unmount();
    }
  });
});

function Removable({ rows }: { rows: readonly string[] }) {
  return (
    <TableShell holdsControls={rows.length > 0} label="Removable">
      <TableHead>
        <TableHeadCell>Key</TableHeadCell>
        <TableHeadCell>
          <span className="sr-only">Actions</span>
        </TableHeadCell>
      </TableHead>
      <TableBody>
        {rows.length === 0 ? (
          <TableEmpty colSpan={2}>Nothing to remove.</TableEmpty>
        ) : (
          rows.map((row) => (
            <TableRow key={row}>
              <TableCell>{row}</TableCell>
              <TableCell align="right">
                <button type="button">Delete {row}</button>
              </TableCell>
            </TableRow>
          ))
        )}
      </TableBody>
    </TableShell>
  );
}

test("a box whose rows hold a control takes tabindex -1, and its controls keep their Tab stops", () => {
  const view = render(<Removable rows={["CORE"]} />);
  try {
    expect(shell().getAttribute("tabindex")).toBe("-1");
    expect(screen.getByRole("button", { name: "Delete CORE" }).hasAttribute("tabindex")).toBe(
      false
    );
    view.rerender(<Removable rows={[]} />);
    expect(shell().hasAttribute("tabindex")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a box whose rows hold no control takes no tabindex at any density", () => {
  for (const size of ["comfortable", "compact", "dense", "snug"] as const) {
    const view = render(
      <TableShell fadeTrailing={size === "dense"} label={`Days ${size}`} size={size}>
        <TableHead>
          <TableHeadCell>Day</TableHeadCell>
        </TableHead>
        <TableBody>
          <TableRow>
            <TableCell>2026-11-27</TableCell>
          </TableRow>
        </TableBody>
      </TableShell>
    );
    try {
      expect(shell().hasAttribute("tabindex")).toBe(false);
    } finally {
      view.unmount();
    }
  }
});

test("a box whose rows hold no control takes region and table label while overflowing, and drops them when it fits or holds controls", async () => {
  await withStylesheet(async () => {
    const sizes = installResizeObserver();
    let restore = overflowing(TABLE_SHELL);
    try {
      const view = render(<Removable rows={[]} />);
      try {
        await act(async () => {});
        expect(shell().hasAttribute("tabindex")).toBe(false);
        expect(shell().getAttribute("role")).toBe("region");
        expect(shell().getAttribute("aria-label")).toBe(SCROLLER_LABELS.table);

        restore();
        restore = () => {};
        sizes.resize(shell());
        expect(shell().getAttribute("role")).toBeNull();
        expect(shell().getAttribute("aria-label")).toBeNull();

        restore = overflowing(TABLE_SHELL);
        sizes.resize(shell());
        expect(shell().getAttribute("aria-label")).toBe(SCROLLER_LABELS.table);
        view.rerender(<Removable rows={["CORE"]} />);
        expect(shell().getAttribute("tabindex")).toBe("-1");
        expect(shell().getAttribute("role")).toBeNull();
        expect(shell().getAttribute("aria-label")).toBeNull();
      } finally {
        view.unmount();
      }
      expect(sizes.live()).toBe(0);
    } finally {
      restore();
      sizes.restore();
    }
  });
});
