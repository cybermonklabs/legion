import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { createRef } from "react";
import { Row, type RowStatusState } from "./Row";

const STATES: readonly (readonly [RowStatusState, string | undefined])[] = [
  ["idle", undefined],
  ["pending", "Pending"],
  ["saving", "Saving…"],
  ["saved", "Saved"],
  ["failed", "Could not save."],
  ["conflict", "Changed elsewhere"],
  ["proposed", "Proposed"],
  ["settled", "Settled"],
  ["overtaken", "Overtaken"],
];

function part(root: HTMLElement, name: string): HTMLElement {
  const place = root.querySelector<HTMLElement>(`[data-row-part="${name}"]`);
  if (place === null) throw new Error(`Row has no ${name} place`);
  return place;
}

test("general Row changes only the words in its reserved status place", () => {
  const press = mock(() => {});
  const draw = (state: RowStatusState) => (
    <Row
      actions={[{ kind: "button", label: "Edit requirement", onPress: press }]}
      author={{ kind: "person", name: "Robin Diaz" }}
      kind={{ kind: "requirement", word: "Requirement" }}
      mark={{ bullet: true }}
      status={state}
      time={{ relative: "2 d", full: "9 December 2026, 10:00 UTC" }}
      title="Keep the source available"
    />
  );
  const { container, rerender } = render(draw("idle"));
  const words = part(container, "words");
  const status = part(container, "status");
  const action = screen.getByRole("button", { name: "Edit requirement" });
  action.focus();
  for (const [state, label] of STATES) {
    rerender(draw(state));
    expect(part(container, "words")).toBe(words);
    expect(words.textContent).toBe("Keep the source available");
    expect(part(container, "status")).toBe(status);
    expect(status.textContent).toBe(label ?? "");
    expect(screen.getByRole("button", { name: "Edit requirement" })).toBe(action);
    expect(document.activeElement).toBe(action);
  }
  fireEvent.click(action);
  expect(press).toHaveBeenCalledTimes(1);
  expect(part(container, "attribution").textContent).toContain("Robin Diaz");
  expect(part(container, "attribution").querySelector("time")?.textContent).toBe("2 d");
});

test("general Row keeps the host's tree attributes, ref, fold and linked words", () => {
  const root = createRef<HTMLDivElement>();
  const toggle = mock(() => {});
  const hostPress = mock(() => {});
  const { container, rerender } = render(
    <Row
      contextLines={[{ id: "ancestor", label: "Shaped by:", text: "The requested design" }]}
      depth={9}
      fold={{ expanded: false, label: "Expand the requirement", onToggle: toggle }}
      href="#requirement"
      mark={{ domain: "issue", state: "testing" }}
      onKeyDown={hostPress}
      ref={root}
      selected
      tabIndex={0}
      title="One shared row"
      treeItem={{ level: 3, expanded: false, current: "true" }}
    />
  );
  const row = screen.getByRole("treeitem");
  expect<HTMLElement | null>(root.current).toBe(row);
  expect(row.getAttribute("aria-level")).toBe("3");
  expect(row.getAttribute("aria-expanded")).toBe("false");
  expect(row.getAttribute("aria-current")).toBe("true");
  expect(row.hasAttribute("data-selected")).toBe(true);
  expect(part(container, "words").parentElement?.style.paddingInlineStart).toBe("168px");
  expect(screen.getByRole("link", { name: "One shared row" }).getAttribute("href")).toBe(
    "#requirement"
  );
  expect(screen.getByRole("img", { name: "Testing" })).toBeDefined();
  expect(part(container, "context").textContent).toBe("Shaped by: The requested design");
  fireEvent.keyDown(row, { key: "ArrowDown" });
  expect(hostPress).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("button", { name: "Expand the requirement" }));
  expect(toggle).toHaveBeenCalledTimes(1);
  rerender(<Row status={{ word: "Pending handoff", tone: "attention" }} />);
  expect(part(container, "status").textContent).toBe("Pending handoff");
});

test("compact Row puts typed facts in both lines and children in the fixed preview", () => {
  render(
    <Row
      approval={{ tone: "success", words: "Approved v3" }}
      kind={{ kind: "question", word: "Question" }}
      layout="compact"
      previewText="Read the original note"
      priority={{ level: 1, urgency: "blocking" }}
      reference={{ key: "CORE-72", href: "#issue", status: { domain: "issue", state: "todo" } }}
      selection={{ checked: false, label: "Mark CORE-72", onCheckedChange: () => {} }}
      time={{ relative: "8m", full: "21 December 2026, 10:00 UTC" }}
      title="Retain the review layout"
      unread
      writer={{ kind: "agent", name: "Legion architect" }}
    >
      Read the <a href="#note">original note</a>
    </Row>
  );
  const row = screen
    .getByRole("checkbox", { name: "Mark CORE-72" })
    .closest<HTMLElement>('[data-row-layout="compact"]');
  if (row === null || row === undefined) throw new Error("Compact Row is missing");
  const first = part(row, "line-one");
  expect(within(first).getByRole("img", { name: "Unread" })).toBeDefined();
  expect(within(first).getByRole("img", { name: "Todo" })).toBeDefined();
  expect(within(first).getByRole("link", { name: "CORE-72" }).getAttribute("href")).toBe("#issue");
  expect(within(first).getByText("P1")).toBeDefined();
  expect(within(first).getByText("Blocking")).toBeDefined();
  const second = part(row, "line-two");
  expect(within(second).getByText("Approved v3")).toBeDefined();
  expect(within(second).getByRole("link", { name: "original note" }).getAttribute("href")).toBe(
    "#note"
  );
  expect(second.querySelector("time")?.textContent).toBe("8m");
});
