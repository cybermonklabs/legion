import { expect, test } from "bun:test";
import { Attribution } from "@legion/design/components/forms/Attribution";
import { Time } from "@legion/design/components/forms/Time";
import type { TimeValue } from "@legion/design/components/forms/types";
import { type SurfaceLooks, SurfaceProvider } from "@legion/design/components/surface";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { render, screen } from "@testing-library/react";

const time: TimeValue = {
  relative: "2h ago",
  full: "11 December 2026, 09:30 UTC",
  dateTime: "2026-12-11T09:30:00Z",
};

const tooltipFreeLooks: SurfaceLooks = {
  chip: {
    colours: { resting: "", warning: "", neutral: "", blocking: "", high: "", low: "", med: "" },
    pillShape: "",
    composer: { shape: "", control: "" },
  },
  copyButton: { look: "", copied: "", failed: "" },
  multiSelect: {
    checkbox: "",
    clear: "",
    detail: "",
    empty: "",
    failure: "",
    panel: "",
    search: "",
    trigger: "",
    rowBorder: "",
    rowText: "",
    rowHover: "",
    rowActive: "",
  },
  pill: { tones: { label: "", "selected-label": "", status: "" }, statusDot: "" },
  refusableButton: { primary: "", secondary: "", "secondary-compact": "" },
  searchBox: { field: "" },
  splitButton: {
    frame: "",
    item: "",
    key: "",
    live: "",
    liveFrame: "",
    menu: "",
    menuRule: "",
    refusedAction: "",
    refusedLive: "",
    rule: "",
    ruleRefused: "",
  },
};

test("Time draws the supplied relative word as tabular native time with its machine date", () => {
  const view = render(<Time value={time} />);
  try {
    const trigger = screen.getByText(time.relative);
    expect(trigger.tagName).toBe("TIME");
    expect(trigger).toHaveClass("tabular-nums", "type-meta", "text-text-muted");
    expect(trigger).toHaveAttribute("datetime", time.dateTime);
    expect(trigger).toHaveAttribute("tabindex", "0");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a compact header age keeps both words in one machine-readable time", () => {
  const view = render(<Time value={{ ...time, relative: "2 hours ago", compact: "2h ago" }} />);
  try {
    const instant = view.container.querySelector("time");
    expect(instant).toHaveAttribute("datetime", time.dateTime);
    expect(instant?.querySelector('[data-time-form="long"]')).toHaveTextContent("2 hours ago");
    expect(instant?.querySelector('[data-time-form="long"]')).toHaveClass("design-time-long");
    expect(instant?.querySelector('[data-time-form="short"]')).toHaveTextContent("2h ago");
    expect(instant?.querySelector('[data-time-form="short"]')).toHaveClass("design-time-compact");
    expect(view.container.querySelectorAll("time")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("Time opens the foundation tooltip with the full date on hover", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Time value={time} />);
    try {
      const trigger = screen.getByText(time.relative);
      await user.hover(trigger);
      await tick(300);
      const tooltip = screen.getByRole("tooltip");
      expect(tooltip).toHaveTextContent(time.full);
      expect(trigger).toHaveAccessibleDescription(time.full);
    } finally {
      view.unmount();
    }
  }));

test("Time opens the full date on keyboard focus and closes it with Escape", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Time value={time} />);
    try {
      await user.tab();
      await tick(0);
      const trigger = screen.getByText(time.relative);
      expect(trigger).toHaveFocus();
      expect(screen.getByRole("tooltip")).toHaveTextContent(time.full);
      expect(trigger).toHaveAccessibleDescription(time.full);
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("a tooltip-free surface keeps full time keyboard-accessible without a popup", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <SurfaceProvider looks={tooltipFreeLooks}>
        <Time value={time} />
      </SurfaceProvider>
    );
    try {
      const trigger = view.container.querySelector("time");
      if (!trigger) throw new Error("expected time element");
      expect(trigger).toHaveAttribute("tabindex", "0");
      expect(trigger).toHaveAccessibleDescription(time.full);
      expect(trigger).not.toHaveAttribute("aria-describedby");
      await user.hover(trigger);
      await tick(400);
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      await user.tab();
      await tick(0);
      expect(trigger).toHaveFocus();
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(trigger).not.toHaveAttribute("data-base-ui-tooltip-trigger");
    } finally {
      view.unmount();
    }
  }));

test.each([true, false])(
  "a tooltip-free Time honors focusableWhenNoTooltips=%s and retains its full description",
  (focusable) => {
    const view = render(
      <SurfaceProvider looks={tooltipFreeLooks}>
        <Time value={time} focusableWhenNoTooltips={focusable} />
      </SurfaceProvider>
    );
    try {
      const trigger = view.container.querySelector("time");
      if (!trigger) throw new Error("expected time element");
      expect(trigger).toHaveAccessibleDescription(time.full);
      if (focusable) expect(trigger).toHaveAttribute("tabindex", "0");
      else expect(trigger).not.toHaveAttribute("tabindex");
    } finally {
      view.unmount();
    }
  }
);

test.each(["A caller's description", ""])(
  "a tooltip-free Time preserves the caller's explicit description %j",
  (description) => {
    const view = render(
      <SurfaceProvider looks={tooltipFreeLooks}>
        <Time value={time} aria-description={description} />
      </SurfaceProvider>
    );
    try {
      const instant = view.container.querySelector("time");
      expect(instant).toHaveAttribute("aria-description", description);
      expect(instant).toHaveAccessibleDescription(description);
    } finally {
      view.unmount();
    }
  }
);

test.each([undefined, "The caller's description", ""])(
  "a tooltip-free Time gives a linked description precedence over %j",
  (description) => {
    const view = render(
      <SurfaceProvider looks={tooltipFreeLooks}>
        <span id="time-description">The caller's linked description</span>
        <Time value={time} aria-description={description} aria-describedby="time-description" />
      </SurfaceProvider>
    );
    try {
      const instant = view.container.querySelector("time");
      expect(instant).toHaveAttribute("aria-describedby", "time-description");
      if (description === undefined) expect(instant).not.toHaveAttribute("aria-description");
      else expect(instant).toHaveAttribute("aria-description", description);
      expect(instant).toHaveAccessibleDescription("The caller's linked description");
    } finally {
      view.unmount();
    }
  }
);

test("a tooltip-free Time does not generate a description for an explicit empty link", () => {
  const view = render(
    <SurfaceProvider looks={tooltipFreeLooks}>
      <Time value={time} aria-describedby="" />
    </SurfaceProvider>
  );
  try {
    const instant = view.container.querySelector("time");
    expect(instant).toHaveAttribute("aria-describedby", "");
    expect(instant).not.toHaveAttribute("aria-description");
    expect(instant).toHaveAccessibleDescription("");
  } finally {
    view.unmount();
  }
});

test("Time leaves a missing machine date absent and preserves a host's explicit tab stop", () => {
  const view = render(
    <Time value={{ relative: "Yesterday", full: "10 December 2026" }} tabIndex={-1} />
  );
  try {
    const trigger = screen.getByText("Yesterday");
    expect(trigger).not.toHaveAttribute("datetime");
    expect(trigger).toHaveAttribute("tabindex", "-1");
  } finally {
    view.unmount();
  }
});

test.each(["Deleted by", "Moved by", undefined])(
  "Attribution draws prefix %s, person and time on one line without a header",
  (prefix) => {
    const view = render(
      <Attribution prefix={prefix} person={{ kind: "person", name: "Alice" }} time={time} />
    );
    try {
      const line = view.container.firstElementChild;
      expect(line?.tagName).toBe("SPAN");
      expect(line).toHaveClass(
        "inline-flex",
        "items-center",
        "gap-1",
        "type-meta",
        "text-text-muted"
      );
      expect(line).toHaveClass("whitespace-nowrap");
      expect(line).not.toHaveClass("flex-wrap");
      if (prefix) expect(screen.getByText(prefix)).toBeVisible();
      expect(screen.getByText("Alice")).toBeVisible();
      expect(screen.getByText("·")).toHaveAttribute("aria-hidden", "true");
      expect(screen.getByText(time.relative).tagName).toBe("TIME");
      expect(view.container.querySelector("header")).toBeNull();
      expect(view.container.querySelectorAll("time")).toHaveLength(1);
      const children = Array.from(line?.children ?? []);
      expect(children).toHaveLength(prefix ? 4 : 3);
      expect(children[prefix ? 1 : 0]).toContainElement(screen.getByText("Alice"));
      expect(children.at(-2)).toBe(screen.getByText("·"));
      expect(children.at(-1)).toBe(screen.getByText(time.relative));
    } finally {
      view.unmount();
    }
  }
);

test("Attribution keeps missing authors explicit on a tooltip-free surface", () => {
  const view = render(
    <SurfaceProvider looks={tooltipFreeLooks}>
      <Attribution person={{ kind: "unknown" }} time={time} />
    </SurfaceProvider>
  );
  try {
    expect(screen.getByText("Author unknown")).toBeVisible();
    expect(view.container.querySelector("time")).toHaveAccessibleDescription(time.full);
    expect(view.container.querySelector("header")).toBeNull();
  } finally {
    view.unmount();
  }
});
