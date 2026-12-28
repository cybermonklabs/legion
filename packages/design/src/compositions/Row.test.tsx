import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { createRef } from "react";
import { ROW_MAX_DEPTH, Row, type RowStatusState, rowIndentPx } from "./Row";

const STATES = [
  ["idle", undefined, undefined],
  ["pending", "Pending", "text-text-muted"],
  ["saving", "Saving…", "text-text-muted"],
  ["saved", "Saved", "text-text-muted"],
  ["failed", "Could not save.", "text-danger"],
  ["conflict", "Changed elsewhere", "text-danger"],
  ["proposed", "Proposed", "text-attention-text"],
  ["settled", "Settled", "text-success"],
  ["overtaken", "Overtaken", "text-text-muted"],
] as const satisfies readonly (readonly [RowStatusState, string | undefined, string | undefined])[];

function part(root: HTMLElement, name: string): HTMLElement {
  const place = root.querySelector<HTMLElement>(`[data-row-part="${name}"]`);
  if (place === null) throw new Error(`Row has no ${name} place`);
  return place;
}

test("general Row changes only the words in its reserved status place", () => {
  const press = mock(() => {});
  const draw = (state: RowStatusState | { state: "failed"; word: string; detail: string }) => (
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
  for (const [state, label, tone] of STATES) {
    rerender(draw(state));
    expect(part(container, "words")).toBe(words);
    expect(words.textContent).toBe("Keep the source available");
    expect(part(container, "status")).toBe(status);
    expect(status.textContent).toBe(label ?? "");
    if (label !== undefined) {
      expect(within(status).getByText(label).classList.contains(tone)).toBe(true);
    }
    expect(screen.getByRole("button", { name: "Edit requirement" })).toBe(action);
    expect(document.activeElement).toBe(action);
  }
  fireEvent.click(action);
  expect(press).toHaveBeenCalledTimes(1);
  expect(part(container, "attribution").textContent).toContain("Robin Diaz");
  expect(part(container, "attribution").querySelector("time")?.textContent).toBe("2 d");
  const refusal = "Refused: the node moved.";
  rerender(draw({ state: "failed", word: refusal, detail: "Read the moved node first." }));
  expect(within(status).getByText(refusal).classList.contains("text-danger")).toBe(true);
  const details = within(status).getByRole("button", { name: `Details: ${refusal}` });
  fireEvent.click(details);
  expect(within(status).getByText("Read the moved node first.")).toBeDefined();
  expect(part(container, "words")).toBe(words);
});

test("general Row keeps the host's tree attributes, ref, fold and linked words", () => {
  const root = createRef<HTMLDivElement>();
  const toggle = mock(() => {});
  const hostPress = mock(() => {});
  const { container, rerender } = render(
    <Row
      contextLines={[
        { id: "ancestor", label: "Shaped by:", text: "The requested design" },
        { id: "constraint", label: "Constrained by:", text: "Keep the reviewed layout" },
        { id: "parent", text: "Also under CORE-72" },
      ]}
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
  expect(screen.getByRole("link", { name: "One shared row" }).getAttribute("href")).toBe(
    "#requirement"
  );
  const context = part(container, "context");
  const before = [...context.querySelectorAll("[data-row-context]")];
  expect(before.map((line) => line.getAttribute("data-row-context"))).toEqual([
    "ancestor",
    "constraint",
    "parent",
  ]);
  expect(before.map((line) => line.textContent)).toEqual([
    "Shaped by: The requested design",
    "Constrained by: Keep the reviewed layout",
    "Also under CORE-72",
  ]);
  for (const line of before) expect(line.closest(".text-xs.text-text-muted")).not.toBeNull();
  fireEvent.keyDown(row, { key: "ArrowDown" });
  expect(hostPress).toHaveBeenCalledTimes(1);
  const mark = part(container, "mark");
  const fold = within(mark).getByRole("button", { name: "Expand the requirement" });
  expect(within(mark).getByRole("img", { name: "Testing" })).toBeDefined();
  expect(fold.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(fold);
  expect(toggle).toHaveBeenCalledTimes(1);
  rerender(
    <Row
      contextLines={[
        { id: "ancestor", label: "Shaped by:", text: "The requested design" },
        { id: "parent", text: "Also under CORE-72" },
      ]}
      fold={{ expanded: true, label: "Fold the requirement", onToggle: toggle }}
    />
  );
  expect(within(mark).getByRole("button", { name: "Fold the requirement" })).toBe(fold);
  expect(fold.getAttribute("aria-expanded")).toBe("true");
  expect(fold.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
  const after = [...context.querySelectorAll("[data-row-context]")];
  expect(after.map((line) => line.getAttribute("data-row-context"))).toEqual([
    "ancestor",
    "parent",
  ]);
  expect(after.map((line) => line.textContent)).toEqual([
    "Shaped by: The requested design",
    "Also under CORE-72",
  ]);
  for (const line of after) expect(line.closest(".text-xs.text-text-muted")).not.toBeNull();
  expect(toggle).toHaveBeenCalledTimes(1);
  rerender(<Row status={{ word: "Pending handoff", tone: "attention" }} />);
  expect(part(container, "status").textContent).toBe("Pending handoff");
});

test.each([
  [{ domain: "issue", state: "done" }, "Done"],
  [{ kind: "decision", word: "Decision" }, "Decision"],
] as const)("general Row exposes %j beside, not inside, its fold", (value, name) => {
  const { container } = render(
    <Row
      fold={{ expanded: false, label: "Unfold", onToggle: () => {} }}
      mark={value}
      title="Words"
    />
  );
  const mark = part(container, "mark");
  const button = within(mark).getByRole("button", { name: "Unfold" });
  const semantic = within(mark).getByRole("img", { name });
  expect(button.contains(semantic)).toBe(false);
  expect(semantic.parentElement?.parentElement).toBe(mark);
  expect(within(button).queryByRole("img")).toBeNull();
  expect(button.querySelector('[aria-hidden="true"] [role="img"]')).not.toBeNull();
});

test("general Row's fold names the content it opens only while it is open", () => {
  const draw = (expanded: boolean) => (
    <Row
      fold={{ controls: "opened-words", expanded, label: "Unfold", onToggle: () => {} }}
      title="Words"
    />
  );
  const { container, rerender } = render(draw(false));
  const fold = within(part(container, "mark")).getByRole("button", { name: "Unfold" });
  expect(fold.hasAttribute("aria-controls")).toBe(false);
  rerender(draw(true));
  expect(fold.getAttribute("aria-controls")).toBe("opened-words");
});

test("a press on a general Row's words folds it, unless it lands on a control or ends a selection", () => {
  const toggle = mock(() => {});
  render(
    <Row
      fold={{ expanded: false, label: "Unfold", onToggle: toggle }}
      title="Words"
      words={<button type="button">Copy</button>}
    />
  );
  fireEvent.click(screen.getByText("Words"));
  expect(toggle).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("button", { name: "Copy" }));
  expect(toggle).toHaveBeenCalledTimes(1);
  window.getSelection()?.selectAllChildren(screen.getByText("Words"));
  fireEvent.click(screen.getByText("Words"));
  expect(toggle).toHaveBeenCalledTimes(1);
  window.getSelection()?.removeAllRanges();
});

test("general Row's title link hands a press to onNavigate", () => {
  const navigate = mock(() => {});
  render(<Row href="#child" onNavigate={navigate} title="Child" />);
  fireEvent.click(screen.getByRole("link", { name: "Child" }));
  expect(navigate).toHaveBeenCalledTimes(1);
});

test("general Row draws its third column only for a status or an attribution", () => {
  const { container, rerender } = render(<Row title="Words" />);
  expect(container.querySelector('[data-row-part="status"]')).toBeNull();
  expect(container.querySelector('[data-row-part="attribution"]')).toBeNull();
  rerender(<Row status="idle" title="Words" />);
  expect(part(container, "status").textContent).toBe("");
  rerender(<Row time={{ relative: "2 d", full: "9 December 2026, 10:00 UTC" }} title="Words" />);
  expect(part(container, "attribution").querySelector("time")).not.toBeNull();
});

test("general Row's words stand on the title's line, after the title", () => {
  const { container } = render(
    <Row href="#task" title="Count the files" words={<span>task running</span>} />
  );
  const line = part(container, "words");
  expect(line.textContent).toBe("Count the files task running");
  expect(part(line, "title").textContent).toBe("Count the files");
  expect(within(line).getByRole("link", { name: "Count the files" })).toBeDefined();
});

// If this test fails because it is brittle, delete it.
test("general Row keeps the 28 px indent and caps the depth at six", () => {
  expect(ROW_MAX_DEPTH).toBe(6);
  const { container, rerender } = render(<Row title="Words" />);
  const heading = container.querySelector<HTMLElement>("[data-row-heading]");
  for (const [depth, px] of [
    [0, 0],
    [1, 28],
    [2, 56],
    [3, 84],
    [4, 112],
    [5, 140],
    [6, 168],
    [7, 168],
    [8, 168],
    [12, 168],
    [-1, 0],
    [2.7, 56],
    [Number.NaN, 0],
  ] as const) {
    expect(rowIndentPx(depth)).toBe(px);
    rerender(<Row depth={depth} title="Words" />);
    expect(heading?.style.paddingInlineStart).toBe(`${px}px`);
  }
});

test("general Row draws a bullet, a named check status, or a named kind mark", () => {
  const { container, rerender } = render(<Row mark={{ bullet: true }} title="Words" />);
  const mark = part(container, "mark");
  const bullet = mark.querySelector("svg");
  expect(bullet?.getAttribute("aria-hidden")).toBe("true");
  expect(bullet?.querySelector("circle")).not.toBeNull();
  expect(screen.queryByRole("button")).toBeNull();

  rerender(<Row mark={{ domain: "check", state: "passed" }} title="Words" />);
  expect(within(mark).getByRole("img", { name: "Passed" })).toBeDefined();
  expect(screen.queryByRole("button")).toBeNull();

  rerender(<Row mark={{ kind: "requirement", word: "Requirement" }} title="Words" />);
  const kind = within(mark).getByRole("img", { name: "Requirement" });
  expect(kind.querySelector('[data-kind-mark="requirement"]')?.getAttribute("aria-hidden")).toBe(
    "true"
  );
  expect(screen.queryByRole("button")).toBeNull();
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
