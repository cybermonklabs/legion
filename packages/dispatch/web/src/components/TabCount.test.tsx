import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { Tabs } from "./Tabs";

const TWO_FIGURES = ["min-w-[calc(2ch+1rem)]!", "justify-center", "tabular-nums"];

function Row({ count }: { count?: number }) {
  return (
    <Tabs
      activeTab="issues"
      ariaLabel="Project"
      idPrefix="project"
      onSelect={() => {}}
      tabs={[
        { id: "issues", label: "Issues" },
        count === undefined
          ? { counted: true, id: "documents", label: "Documents" }
          : { count, counted: true, id: "documents", label: "Documents" },
      ]}
    />
  );
}

function room(tab: HTMLElement): Element | null {
  return tab.querySelector("span:last-child");
}

test("a tab that can carry a count holds two tabular figures from its first drawing, empty and unread until the count comes", () => {
  const view = render(<Row />);
  try {
    const documents = screen.getByRole("tab", { name: "Documents" });
    const held = room(documents);
    expect(held).toHaveAttribute("aria-hidden", "true");
    expect(held).toHaveAttribute("data-count-room", "");
    expect([...(held?.classList ?? [])]).toEqual(
      expect.arrayContaining(["invisible", "before:content-['00']", ...TWO_FIGURES])
    );
    expect(held?.childNodes).toHaveLength(0);
    expect(documents.textContent?.trim()).toBe("Documents");

    view.rerender(<Row count={7} />);
    const shown = room(screen.getByRole("tab", { name: "Documents 7" }));
    expect(shown?.textContent).toBe("7");
    expect(shown).not.toHaveAttribute("aria-hidden");
    expect([...(shown?.classList ?? [])]).toEqual(expect.arrayContaining(TWO_FIGURES));
    expect([...(shown?.classList ?? [])]).not.toContain("invisible");
  } finally {
    view.unmount();
  }
});
