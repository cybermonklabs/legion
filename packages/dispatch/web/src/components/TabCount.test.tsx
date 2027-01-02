import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { Tabs } from "./Tabs";

const FIGURE = [
  "ml-1",
  "inline-block",
  "min-w-[2ch]",
  "text-xs",
  "leading-4",
  "font-normal",
  "tabular-nums",
  "text-text-muted",
];

function Row({ count, subject = "a" }: { count?: number; subject?: string }) {
  return (
    <Tabs
      activeTab="documents"
      ariaLabel="Project"
      idPrefix="project"
      onSelect={() => {}}
      subject={subject}
      tabs={[
        { id: "issues", label: "Issues" },
        count === undefined
          ? { counted: true, id: "documents", label: "Documents" }
          : { count, counted: true, id: "documents", label: "Documents" },
      ]}
    />
  );
}

function place(tab: HTMLElement): Element | null {
  return tab.querySelector("[data-count-room], [data-tab-count]");
}

function classes(element: Element | null): string[] {
  return [...(element?.classList ?? [])];
}

test("a tab that can carry a count holds a place of two small figures from its first drawing, empty until the count comes", () => {
  const view = render(<Row />);
  try {
    const documents = screen.getByRole("tab", { name: "Documents" });
    const held = place(documents);
    expect(held).toHaveAttribute("aria-hidden", "true");
    expect(classes(held)).toEqual(expect.arrayContaining(FIGURE));
    expect(classes(held).some((name) => name.startsWith("before:"))).toBe(false);
    expect(held?.childNodes).toHaveLength(0);
    expect(held).not.toHaveAttribute("data-kept");
    expect(documents.textContent).toBe("Documents");
    expect(screen.getByRole("tab", { name: "Issues" }).children).toHaveLength(0);

    view.rerender(<Row count={7} />);
    const tab = screen.getByRole("tab", { name: "Documents 7", selected: true });
    const shown = place(tab);
    expect(shown?.textContent).toBe("7");
    expect(shown).toHaveAttribute("data-tab-count", "");
    expect(shown).not.toHaveAttribute("aria-hidden");
    expect(classes(shown)).toEqual(expect.arrayContaining(FIGURE));
    expect(classes(shown).some((name) => name.startsWith("rounded"))).toBe(false);
    expect(tab.textContent).toBe("Documents 7");
  } finally {
    view.unmount();
  }
});

test("a zero draws no figure, and a count that goes keeps the width of its figures on its subject only", () => {
  const view = render(<Row count={0} />);
  try {
    const zero = place(screen.getByRole("tab", { name: "Documents 0" }));
    expect(zero).toHaveAttribute("aria-hidden", "true");
    expect(zero?.childNodes).toHaveLength(0);

    view.rerender(<Row count={123} />);
    expect(place(screen.getByRole("tab", { name: "Documents 123" }))?.textContent).toBe("123");
    view.rerender(<Row />);
    const kept = place(screen.getByRole("tab", { name: "Documents" }));
    expect(classes(kept)).toContain("min-w-[3ch]");
    expect(classes(kept)).not.toContain("min-w-[2ch]");
    view.rerender(<Row subject="b" />);
    expect(classes(place(screen.getByRole("tab", { name: "Documents" })))).toContain("min-w-[2ch]");
  } finally {
    view.unmount();
  }
});
