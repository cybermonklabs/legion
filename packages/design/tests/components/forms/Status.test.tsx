import { expect, test } from "bun:test";
import { STATUS_DOMAINS, Status, statusDescriptor } from "@legion/design/components/forms/Status";
import type { StatusDomain } from "@legion/design/components/forms/types";
import { SHEET_COLORS } from "@legion/design/theme/tokens";
import { render, screen, within } from "@testing-library/react";

const domains = [
  {
    domain: "issue",
    states: [
      ["triage", "Triage", "text-text-muted"],
      ["icebox", "Icebox", "text-text-muted"],
      ["backlog", "Backlog", "text-text-muted"],
      ["todo", "Todo", "text-text"],
      ["in_progress", "In progress", "text-progress"],
      ["testing", "Testing", "text-progress"],
      ["needs_review", "Needs review", "text-attention"],
      ["retro", "Retro", "text-accent"],
      ["done", "Done", "text-success"],
    ],
  },
  {
    domain: "check",
    states: [
      ["passed", "Passed", "text-success"],
      ["failed", "Failed", "text-danger"],
      ["no-result", "No result", "text-text-muted"],
      ["older", "Out of date", "text-progress"],
      ["retracted", "Retracted", "text-text-muted"],
      ["unmarked", "Cannot tell", "text-attention"],
      ["unreadable", "Could not read", "text-danger"],
    ],
  },
  {
    domain: "agent",
    states: [
      ["running", "Running", "text-progress"],
      ["not_running", "Not running", "text-text-muted"],
      ["unresponsive", "Unresponsive", "text-danger"],
      ["unknown", "Running state unknown", "text-text-muted"],
    ],
  },
  {
    domain: "pull-request",
    states: [
      ["open", "Open", "text-accent"],
      ["draft", "Draft", "text-text-muted"],
      ["merged", "Merged", "text-merged"],
      ["closed", "Closed", "text-danger"],
    ],
  },
  {
    domain: "ask",
    states: [
      ["open", "Open", "text-attention"],
      ["answered", "Answered", "text-success"],
      ["resolved", "Resolved", "text-success"],
      ["retracted", "Retracted", "text-text-muted"],
      ["superseded", "Superseded", "text-text-muted"],
    ],
  },
  {
    domain: "approval",
    states: [
      ["pending", "Pending", "text-attention"],
      ["approved", "Approved", "text-success"],
      ["changes_requested", "Changes requested", "text-danger"],
      ["superseded", "Superseded", "text-text-muted"],
    ],
  },
] as const satisfies readonly {
  domain: StatusDomain;
  states: readonly (readonly [string, string, string])[];
}[];

test("the public domain inventory includes all six domains without duplicates", () => {
  expect([...STATUS_DOMAINS].sort()).toEqual(domains.map(({ domain }) => domain).sort());
});

test.each([...domains])(
  "$domain has an exact word, role and distinct geometry for every state",
  ({ domain, states }) => {
    const view = render(
      <div>
        {states.map(([state]) => (
          <div key={state} data-testid={state}>
            <Status value={{ domain, state }} />
          </div>
        ))}
      </div>
    );
    try {
      const marks = new Set<string>();
      const shapes = new Set<string>();
      for (const [state, word, tone] of states) {
        const row = screen.getByTestId(state);
        expect(within(row).getByText(word)).toBeVisible();
        const svg = row.querySelector("svg");
        expect(svg).not.toBeNull();
        if (!svg) throw new Error(`${domain}:${state} has no status mark`);
        expect(svg).toHaveAttribute("aria-hidden", "true");
        expect(svg).not.toHaveAttribute("role");
        expect(svg).toHaveAttribute("viewBox", "0 0 16 16");
        expect(svg).toHaveAttribute("stroke-width", "1.5");
        expect(svg).toHaveClass("size-4", tone);
        const mark = svg.getAttribute("data-status-mark");
        expect(mark).toBeTruthy();
        if (!mark) throw new Error(`${domain}:${state} has no mark identifier`);
        expect(mark).not.toBe("unknown-status");
        expect(marks.has(mark)).toBe(false);
        expect(svg.innerHTML).not.toBe("");
        expect(shapes.has(svg.innerHTML)).toBe(false);
        marks.add(mark);
        shapes.add(svg.innerHTML);
        expect(statusDescriptor({ domain, state }).word).toBe(word);
      }
      expect(marks.size).toBe(states.length);
      expect(shapes.size).toBe(states.length);
    } finally {
      view.unmount();
    }
  }
);

test.each([...STATUS_DOMAINS])(
  "an unknown %s state keeps the supplied word and a neutral fallback",
  (domain) => {
    const view = render(<Status value={{ domain, state: "paused", word: "Paused by operator" }} />);
    try {
      expect(screen.getByText("Paused by operator")).toBeVisible();
      const mark = view.container.querySelector("svg");
      expect(mark).toHaveAttribute("data-status-mark", "unknown-status");
      expect(mark).toHaveClass("text-text-muted");
      view.rerender(<Status value={{ domain, state: "toString" }} />);
      expect(screen.getByText("toString")).toBeVisible();
      expect(view.container.querySelector("svg")).toHaveAttribute(
        "data-status-mark",
        "unknown-status"
      );
    } finally {
      view.unmount();
    }
  }
);

test.each([...domains])(
  "compact $domain status is a named image without a visible word",
  ({ domain, states }) => {
    const [state, word] = states[0];
    const view = render(<Status value={{ domain, state }} compact />);
    try {
      const mark = screen.getByRole("img", { name: word });
      expect(mark.tagName.toLowerCase()).toBe("svg");
      expect(mark).toHaveAttribute("aria-label", word);
      expect(mark).not.toHaveAttribute("aria-hidden");
      expect(screen.queryByText(word)).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);

test("agent Running and Unresponsive use the approved roles in both schemes", () => {
  const view = render(
    <>
      <Status value={{ domain: "agent", state: "running" }} compact />
      <Status value={{ domain: "agent", state: "unresponsive" }} compact />
    </>
  );
  try {
    expect(screen.getByRole("img", { name: "Running" })).toHaveClass("text-progress");
    expect(screen.getByRole("img", { name: "Running" })).not.toHaveClass("text-success");
    expect(screen.getByRole("img", { name: "Unresponsive" })).toHaveClass("text-danger");
    expect(screen.getByRole("img", { name: "Unresponsive" })).not.toHaveClass("text-attention");
    expect([SHEET_COLORS.progress.light, SHEET_COLORS.progress.dark]).toEqual([
      "#806800",
      "#ffb900",
    ]);
    expect([SHEET_COLORS.danger.light, SHEET_COLORS.danger.dark]).toEqual(["#b91c1c", "#ff6467"]);
  } finally {
    view.unmount();
  }
});

test("a merged pull request uses the merged role", () => {
  const view = render(<Status value={{ domain: "pull-request", state: "merged" }} compact />);
  try {
    expect(screen.getByRole("img", { name: "Merged" })).toHaveClass("text-merged");
  } finally {
    view.unmount();
  }
});
