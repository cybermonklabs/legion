import { expect, mock, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";
import type { TimeValue } from "@legion/design/components/forms/types";
import {
  ItemRow,
  ROW_MAX_DEPTH,
  Row,
  type RowProps,
  type RowStatusState,
  rowIndentPx,
} from "@legion/design/components/Row";
import { buttonClassName } from "@legion/design/components/recipes";
import { TREE_ITEM } from "@legion/design/components/Tree";
import { SIZES } from "@legion/design/theme/tokens";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef } from "react";

const css = readFileSync(new URL("../../css/compositions.css", import.meta.url), "utf8");
const blocks = topLevelBlocks(withoutComments(css));
const tokensCss = readFileSync(new URL("../../css/tokens.css", import.meta.url), "utf8");

/** The declarations of the one rule whose prelude is `prelude`, among `scope`'s blocks. */
function rule(prelude: string, scope = blocks): Record<string, string> {
  const found = scope.filter((block) => block.prelude === prelude);
  expect(found).toHaveLength(1);
  return Object.fromEntries(
    ruleDeclarations(found[0]?.body ?? "").map(({ property, value }) => [property, value])
  );
}

/** The lines of a `grid-template-areas` value, each with its cells single-spaced. */
function areaLines(value: string | undefined): string[] {
  return [...(value ?? "").matchAll(/"([^"]*)"/g)].map(([, line]) =>
    (line ?? "").trim().replace(/\s+/g, " ")
  );
}

function partOf(container: HTMLElement, part: string): HTMLElement {
  const element = container.querySelector<HTMLElement>(`[data-row-part="${part}"]`);
  if (element === null) throw new Error(`no ${part} part`);
  return element;
}

function partsOf(container: HTMLElement): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>("[data-row-part]")];
}

const time: TimeValue = {
  relative: "2 d",
  full: "9 December 2026, 10:00 UTC",
  dateTime: "2026-12-09T10:00:00Z",
};

const full: RowProps = {
  title: "Each view is designed for the largest real issues at their real counts.",
  mark: { kind: "statement", word: "Requirement" },
  fold: { expanded: true, label: "Fold the requirement", onToggle: () => {} },
  status: { state: "saving" },
  kind: { kind: "statement", word: "Requirement" },
  author: { kind: "person", name: "Example person" },
  time,
  contextLines: [{ id: "shaped", label: "Shaped by:", text: "Design against the largest" }],
  actions: [{ kind: "button", id: "edit", label: "Edit", onPress: () => {} }],
};

test("the indent stops after six levels", () => {
  expect(ROW_MAX_DEPTH).toBe(6);
  expect(SIZES.indent).toBe(28);
  expect([0, 1, 2, 3, 4, 5, 6].map((depth) => rowIndentPx(depth))).toEqual([
    0, 28, 56, 84, 112, 140, 168,
  ]);
  expect([7, 8, 12].map((depth) => rowIndentPx(depth))).toEqual([168, 168, 168]);
  expect([-1, 2.7, Number.NaN].map((depth) => rowIndentPx(depth))).toEqual([0, 56, 0]);
  for (const [depth, pixels] of [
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
  ] as const) {
    const view = render(<Row title="Words" depth={depth} />);
    try {
      const row = view.container.querySelector<HTMLElement>(".design-row");
      expect(row?.style.paddingInlineStart).toBe(`${pixels}px`);
    } finally {
      view.unmount();
    }
  }
});

test("below 900 px the status and attribution stand under the words", () => {
  expect(rule(".design-row-frame")).toEqual({
    "container-type": "inline-size",
    "container-name": "item-row",
  });
  const wide = rule(".design-row");
  expect(areaLines(wide["grid-template-areas"])).toEqual([
    "fold mark words status attribution actions",
    ". . context context context context",
  ]);
  expect(wide["column-gap"]).toBe("var(--space-2)");
  expect(wide["grid-template-columns"]?.replace(/\s+/g, " ")).toBe(
    "auto var(--size-mark) minmax(0, 1fr) var(--size-status-place-min-width) auto auto"
  );
  expect(SIZES.rowNarrow).toBe(900);
  expect(tokensCss).toContain("--size-row-narrow: 900px;");
  const narrowBlocks = blocks.filter(
    ({ prelude }) => prelude === "@container item-row (width < 900px)"
  );
  expect(narrowBlocks).toHaveLength(1);
  const narrow = rule(".design-row", topLevelBlocks(narrowBlocks[0]?.body ?? ""));
  expect(areaLines(narrow["grid-template-areas"])).toEqual([
    "fold mark words words",
    ". . status status",
    ". . attribution actions",
    ". . context context",
  ]);
  // The layout reads the frame it is given, never the window.
  expect(blocks.filter(({ prelude }) => prelude.startsWith("@media"))).toEqual([]);
  const parts = ["fold", "mark", "words", "status", "attribution", "actions", "context"];
  for (const part of parts) expect(rule(`.design-row-${part}`)["grid-area"]).toBe(part);

  const view = render(<Row {...full} />);
  try {
    const { container } = view;
    const frame = container.firstElementChild;
    expect(frame).toHaveClass("design-row-frame");
    expect(frame?.firstElementChild).toHaveClass("design-row");
    expect(partsOf(container).map((part) => part.dataset.rowPart)).toEqual(parts);
    for (const part of parts) expect(partOf(container, part)).toHaveClass(`design-row-${part}`);
    const attribution = partOf(container, "attribution");
    expect(within(attribution).getByText("Requirement")).toBeVisible();
    expect(within(attribution).getByText("Example person")).toBeVisible();
    expect(within(attribution).getByText("2 d").tagName).toBe("TIME");
    expect(within(partOf(container, "status")).getByText("Saving…")).toBeVisible();
  } finally {
    view.unmount();
  }
});

const STATES: readonly (readonly [RowStatusState, string | undefined, string])[] = [
  ["idle", undefined, "text-text-muted"],
  ["pending", "Pending", "text-text-muted"],
  ["saving", "Saving…", "text-text-muted"],
  ["saved", "Saved", "text-text-muted"],
  ["failed", "Could not save.", "text-danger"],
  ["conflict", "Changed elsewhere", "text-danger"],
];

test("a row's status place holds pending, saving, failed and conflict without moving the words", () => {
  const view = render(<Row {...full} status={{ state: "idle" }} />);
  try {
    const { container } = view;
    const parts = partsOf(container);
    const words = partOf(container, "words");
    const wordsHtml = words.outerHTML;
    const status = partOf(container, "status");
    const statusClass = status.className;
    expect(status).toHaveClass(
      "min-h-[var(--size-control-fine)]",
      "pointer-coarse:min-h-[var(--size-control-coarse)]"
    );
    expect(status).toBeEmptyDOMElement();
    for (const [state, word, tone] of STATES) {
      view.rerender(<Row {...full} status={{ state }} />);
      partsOf(container).forEach((part, index) => {
        expect(part).toBe(parts[index] as HTMLElement);
      });
      expect(partOf(container, "words").outerHTML).toBe(wordsHtml);
      expect(status.className).toBe(statusClass);
      if (word === undefined) expect(status).toBeEmptyDOMElement();
      else expect(within(status).getByText(word)).toHaveClass("type-meta", tone);
    }
    const refusal = "Refused: the node moved.";
    view.rerender(<Row {...full} status={{ state: "failed", word: refusal, detail: "Long" }} />);
    expect(within(status).getByText(refusal)).toHaveClass("text-danger");
    expect(within(status).getByRole("button", { name: `Details: ${refusal}` })).toBeVisible();
    expect(partOf(container, "words").outerHTML).toBe(wordsHtml);
  } finally {
    view.unmount();
  }
});

test("the fold button names its state and toggles, and context lines stand at type-meta", async () => {
  const user = userEvent.setup();
  const onToggle = mock();
  const view = render(
    <ItemRow
      {...full}
      href="/issues/INFRA-1196#requirement"
      fold={{ expanded: false, label: "Unfold the requirement", onToggle }}
      contextLines={[
        { id: "shaped", label: "Shaped by:", text: "Design against the largest real issues" },
        { id: "constrained", label: "Constrained by:", text: "root R33" },
        { id: "parent", text: "Also under INFRA-6968" },
      ]}
    />
  );
  try {
    const { container } = view;
    const fold = within(partOf(container, "fold")).getByRole("button", {
      name: "Unfold the requirement",
    });
    expect(fold.className).toBe(buttonClassName({ variant: "ghost", iconOnly: true }));
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
    await user.click(fold);
    expect(onToggle).toHaveBeenCalledTimes(1);
    view.rerender(
      <ItemRow {...full} fold={{ expanded: true, label: "Fold the requirement", onToggle }} />
    );
    expect(screen.getByRole("button", { name: "Fold the requirement" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    view.rerender(
      <ItemRow
        {...full}
        href="/issues/INFRA-1196#requirement"
        contextLines={[
          { id: "shaped", label: "Shaped by:", text: "Design against the largest real issues" },
          { id: "parent", text: "Also under INFRA-6968" },
        ]}
      />
    );
    const words = partOf(container, "words");
    const link = within(words).getByRole("link", { name: full.title });
    expect(link).toHaveAttribute("href", "/issues/INFRA-1196#requirement");
    expect(link.parentElement).toHaveClass("type-prose", "text-text");
    const lines = [
      ...partOf(container, "context").querySelectorAll<HTMLElement>("[data-row-context]"),
    ];
    expect(lines.map((line) => line.dataset.rowContext)).toEqual(["shaped", "parent"]);
    expect(lines.map((line) => line.textContent)).toEqual([
      "Shaped by: Design against the largest real issues",
      "Also under INFRA-6968",
    ]);
    for (const line of lines) expect(line).toHaveClass("type-meta", "text-text-muted");
  } finally {
    view.unmount();
  }
});

test("the 16 px mark is a bullet, a state mark or a kind's glyph, with the row unfolded", () => {
  const view = render(<Row title="Words" mark={{ bullet: true }} />);
  try {
    const { container } = view;
    const mark = partOf(container, "mark");
    expect(mark.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
    expect(mark.querySelector("svg")).toHaveClass("size-4");
    expect(partOf(container, "fold")).toBeEmptyDOMElement();
    expect(partOf(container, "fold")).toHaveClass(
      "min-w-[var(--size-control-fine)]",
      "pointer-coarse:min-w-[var(--size-control-coarse)]"
    );
    view.rerender(<Row title="Words" mark={{ domain: "check", state: "passed" }} />);
    expect(within(mark).getByRole("img", { name: "Passed" })).toHaveClass("size-4");
    view.rerender(<Row title="Words" mark={{ kind: "statement", word: "Requirement" }} />);
    expect(mark.querySelector('[data-kind-mark="statement"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(within(mark).getByText("Requirement")).toBeInTheDocument();
    expect(mark.firstElementChild).toHaveClass("[&>span>span]:sr-only");
  } finally {
    view.unmount();
  }
});

test("a rich tree Row keeps its native node, ref, marks, events and owned selection state", async () => {
  const user = userEvent.setup();
  const ref = createRef<HTMLDivElement>();
  const focused = mock();
  const pressed = mock();
  const view = render(
    <Row
      {...TREE_ITEM}
      aria-label="Statement"
      aria-level={1}
      className="host-row"
      data-node-id="statement"
      data-selected="host"
      id="statement-row"
      onFocus={focused}
      onKeyDown={pressed}
      ref={ref}
      selected
      tabIndex={0}
    >
      <span data-node-words="">Statement words</span>
    </Row>
  );
  try {
    const row = screen.getByRole("treeitem", { name: "Statement" });
    if (!(row instanceof HTMLDivElement)) throw new Error("the row is not a div");
    expect(ref.current).toBe(row);
    expect(view.container.firstElementChild).toBe(row);
    expect(row).toHaveAttribute("id", "statement-row");
    expect(row).toHaveAttribute("data-node-id", "statement");
    expect(row).toHaveAttribute("aria-level", "1");
    expect(row).toHaveAttribute("data-selected", "true");
    expect(row).toHaveClass("design-row-frame", "host-row", "bg-surface-hover");
    expect(row.childElementCount).toBe(1);
    expect(row.firstElementChild).toHaveAttribute("data-node-words", "");
    await user.tab();
    expect(row).toHaveFocus();
    expect(focused).toHaveBeenCalledTimes(1);
    await user.keyboard("{Enter}");
    expect(pressed).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
  expect(ref.current).toBeNull();
});
