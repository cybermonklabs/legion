import { expect, mock, test } from "bun:test";
import { Button } from "@legion/design/components/Button";
import { Checkbox } from "@legion/design/components/Checkbox";
import type { TimeValue } from "@legion/design/components/forms/types";
import {
  ItemRow,
  ROW_MAX_DEPTH,
  Row,
  RowActionFragment,
  RowFragment,
  RowGrid,
  type RowProps,
  type RowStatusState,
  rowIndentPx,
} from "@legion/design/components/Row";
import { buttonClassName } from "@legion/design/components/recipes";
import { SIZES } from "@legion/design/theme/tokens";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { renderToStaticMarkup } from "react-dom/server";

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

test("a row shows its kind, author, native time and saving status", () => {
  const view = render(<Row {...full} />);
  try {
    const { container } = view;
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

function InterleavedRow({ title = true }: { title?: boolean }) {
  const [pinned, setPinned] = useState(false);
  return (
    <Row>
      <RowGrid composition="fragments">
        <RowFragment id="selection" place="fold">
          <Checkbox label="Select session" />
        </RowFragment>
        <RowFragment id="identity" place="words">
          <Button>Open session</Button>
          <a href="/live">Live conversation</a>
        </RowFragment>
        <RowActionFragment
          id="copy-id"
          action={{ kind: "copy", id: "copy-id", value: "session-123", what: "session ID" }}
        />
        {title && (
          <RowActionFragment
            id="copy-title"
            action={{
              kind: "copy",
              id: "copy-title",
              value: "Review session",
              what: "session title",
            }}
          />
        )}
        <RowFragment id="environment" place="context">
          <a href="/machine">Machine</a>
          <Button>More roles</Button>
        </RowFragment>
        <RowFragment id="liveness" place="status" />
        <RowFragment id="activity" place="attribution">
          No activity
        </RowFragment>
        <RowFragment id="counts" place="status">
          <a href="/unread">Unread 2</a>
        </RowFragment>
        <RowActionFragment
          id="pin"
          action={{
            kind: "button",
            id: "pin",
            label: pinned ? "Unpin" : "Pin",
            pressed: pinned,
            onPress: () => setPinned((value) => !value),
          }}
        />
      </RowGrid>
    </Row>
  );
}

test("source-ordered row fragments retain the native control stream and real copy and pin actions", async () => {
  const user = userEvent.setup();
  const view = render(<InterleavedRow />);
  try {
    const controls = [
      screen.getByRole("checkbox", { name: "Select session" }),
      screen.getByRole("button", { name: "Open session" }),
      screen.getByRole("link", { name: "Live conversation" }),
      screen.getByRole("button", { name: "Copy session ID session-123" }),
      screen.getByRole("button", { name: "Copy session title Review session" }),
      screen.getByRole("link", { name: "Machine" }),
      screen.getByRole("button", { name: "More roles" }),
      screen.getByRole("link", { name: "Unread 2" }),
      screen.getByRole("button", { name: "Pin" }),
    ];
    for (const control of controls) {
      await user.tab();
      expect(control).toHaveFocus();
    }
    await user.keyboard("{Enter}");
    expect(screen.getByRole("button", { name: "Unpin" })).toBe(controls[8]);
    expect(controls[8]).toHaveAttribute("aria-pressed", "true");
    await user.click(controls[3] as HTMLElement);
    expect(await navigator.clipboard.readText()).toBe("session-123");
    await user.click(controls[4] as HTMLElement);
    expect(await navigator.clipboard.readText()).toBe("Review session");
  } finally {
    view.unmount();
  }
});

test("removing a conditional copy action preserves the focused pin control and its state", async () => {
  const user = userEvent.setup();
  const view = render(<InterleavedRow />);
  try {
    const pin = screen.getByRole("button", { name: "Pin" });
    await user.click(pin);
    expect(pin).toHaveFocus();
    expect(pin).toHaveAttribute("aria-pressed", "true");
    view.rerender(<InterleavedRow title={false} />);
    expect(screen.getByRole("button", { name: "Unpin" })).toBe(pin);
    expect(pin).toHaveFocus();
    expect(pin).toHaveAttribute("aria-pressed", "true");
    expect(screen.queryByRole("button", { name: "Copy session title Review session" })).toBeNull();
    await user.keyboard("{Enter}");
    expect(pin).toHaveAttribute("aria-pressed", "false");
    expect(pin).toHaveAccessibleName("Pin");
  } finally {
    view.unmount();
  }
});

test("fragmented rows refuse duplicate identities, unowned children and excess place fragments", () => {
  expect(() =>
    renderToStaticMarkup(
      <RowGrid composition="fragments">
        <RowFragment id="same" place="words">
          Name
        </RowFragment>
        <RowFragment id="same" place="status">
          Running
        </RowFragment>
      </RowGrid>
    )
  ).toThrow("duplicate row fragment same");
  expect(() =>
    renderToStaticMarkup(
      <RowGrid composition="fragments">
        <div>Unowned field</div>
      </RowGrid>
    )
  ).toThrow("only RowFragment and RowActionFragment");
  expect(() =>
    renderToStaticMarkup(
      <RowGrid composition="fragments">
        <RowFragment id="name" place="words">
          Name
        </RowFragment>
        <RowFragment id="first" place="status" />
        <RowFragment id="second" place="status" />
        <RowFragment id="third" place="status" />
      </RowGrid>
    )
  ).toThrow("at most 2 status fragments");
});
