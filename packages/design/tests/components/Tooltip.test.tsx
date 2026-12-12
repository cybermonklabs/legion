import { expect, mock, test } from "bun:test";
import { type SurfaceLooks, SurfaceProvider } from "@legion/design/components/surface";
import { Tooltip } from "@legion/design/components/Tooltip";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const looks: SurfaceLooks = {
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

function Trigger() {
  return (
    <>
      <span id="existing-description">Existing description</span>
      <Tooltip content="Full timestamp">
        <button type="button" aria-describedby="existing-description">
          Time
        </button>
      </Tooltip>
      <button type="button">Next</button>
    </>
  );
}

test("hover waits for the delay, then names the tooltip ID without losing an existing description", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Trigger />);
    try {
      const trigger = screen.getByRole("button", { name: "Time" });
      expect(trigger).toHaveAttribute("aria-describedby", "existing-description");
      await user.hover(trigger);
      await tick(200);
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      await tick(100);
      const popup = screen.getByRole("tooltip");
      expect(popup.id).not.toBe("");
      expect(popup).toHaveTextContent("Full timestamp");
      expect(popup).toHaveClass("z-popup");
      expect(trigger).toHaveAttribute("aria-describedby", `existing-description ${popup.id}`);
      expect(trigger).toHaveAccessibleDescription("Existing description Full timestamp");
      expect(screen.getAllByRole("button")).toHaveLength(2);
    } finally {
      view.unmount();
    }
  }));

test("keyboard focus opens a tooltip with its role and description link", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Trigger />);
    try {
      await user.tab();
      await tick(0);
      const trigger = screen.getByRole("button", { name: "Time" });
      const popup = screen.getByRole("tooltip");
      expect(trigger).toHaveFocus();
      expect(trigger).toHaveAttribute("aria-describedby", `existing-description ${popup.id}`);
    } finally {
      view.unmount();
    }
  }));

test("Escape hides the tooltip and removes only its description ID", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Trigger />);
    try {
      await user.tab();
      await tick(0);
      const popupId = screen.getByRole("tooltip").id;
      const trigger = screen.getByRole("button", { name: "Time" });
      expect(trigger.getAttribute("aria-describedby")?.split(" ")).toContain(popupId);
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(trigger).toHaveAttribute("aria-describedby", "existing-description");
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("blur hides the tooltip and removes only its description ID", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Trigger />);
    try {
      await user.tab();
      await tick(0);
      expect(screen.getByRole("tooltip")).toBeInTheDocument();
      await user.tab();
      await tick(0);
      expect(screen.getByRole("button", { name: "Next" })).toHaveFocus();
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Time" })).toHaveAttribute(
        "aria-describedby",
        "existing-description"
      );
    } finally {
      view.unmount();
    }
  }));

test("a tooltip-free surface adds no popup or description and preserves a focusable, clickable trigger", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const press = mock();
    const view = render(
      <SurfaceProvider looks={looks}>
        <Tooltip content="Forbidden tooltip" delay={0}>
          <button type="button" onClick={press}>
            Time
          </button>
        </Tooltip>
      </SurfaceProvider>
    );
    try {
      const trigger = screen.getByRole("button", { name: "Time" });
      await user.hover(trigger);
      await tick(400);
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(trigger).not.toHaveAttribute("aria-describedby");
      await user.tab();
      await tick(0);
      expect(trigger).toHaveFocus();
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(trigger).not.toHaveAttribute("aria-describedby");
      await user.click(trigger);
      expect(press).toHaveBeenCalledTimes(1);
      expect(trigger).not.toHaveAttribute("data-base-ui-tooltip-trigger");
      expect(screen.getAllByRole("button")).toHaveLength(1);
    } finally {
      view.unmount();
    }
  }));

test.each([
  { disabled: true, content: "Hidden" },
  { disabled: false, content: "" },
])(
  "disabled=$disabled content='$content' renders only the unchanged trigger",
  async ({ disabled, content }) => {
    const user = userEvent.setup();
    const view = render(
      <Tooltip disabled={disabled} content={content} delay={0}>
        <button type="button" aria-describedby="existing-description">
          Time
        </button>
      </Tooltip>
    );
    try {
      const trigger = screen.getByRole("button", { name: "Time" });
      await user.hover(trigger);
      await user.tab();
      expect(trigger).toHaveFocus();
      expect(trigger).toHaveAttribute("aria-describedby", "existing-description");
      expect(trigger).not.toHaveAttribute("data-base-ui-tooltip-trigger");
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);

test("a controlled tooltip appends and removes only its stable popup ID", () =>
  onFakeClock(async () => {
    const view = render(
      <Tooltip content="Full timestamp" open>
        <button type="button" aria-describedby="first second">
          Time
        </button>
      </Tooltip>
    );
    try {
      await tick(0);
      const popupId = screen.getByRole("tooltip").id;
      const trigger = screen.getByRole("button", { name: "Time" });
      expect(trigger).toHaveAttribute("aria-describedby", `first second ${popupId}`);
      view.rerender(
        <Tooltip content="Full timestamp" open={false}>
          <button type="button" aria-describedby="first second">
            Time
          </button>
        </Tooltip>
      );
      await tick(0);
      expect(trigger).toHaveAttribute("aria-describedby", "first second");
      view.rerender(
        <Tooltip content="Full timestamp" open>
          <button type="button" aria-describedby="first second">
            Time
          </button>
        </Tooltip>
      );
      await tick(0);
      expect(screen.getByRole("tooltip").id).toBe(popupId);
      expect(trigger).toHaveAttribute("aria-describedby", `first second ${popupId}`);
    } finally {
      view.unmount();
    }
  }));

test("a kept trigger stays one focused element, bare while empty, as its content comes, opens, goes and comes back", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const kept = (content: string) => (
      <>
        <span id="existing-description">Existing description</span>
        <Tooltip content={content} keepTrigger>
          <button type="button" aria-describedby="existing-description">
            Time
          </button>
        </Tooltip>
      </>
    );
    const view = render(kept(""));
    try {
      const trigger = screen.getByRole("button", { name: "Time" });
      const expectBare = () => {
        expect(screen.getByRole("button", { name: "Time" })).toBe(trigger);
        expect(trigger).toHaveFocus();
        expect(trigger.getAttributeNames().sort()).toEqual(["aria-describedby", "type"]);
        expect(trigger).toHaveAttribute("aria-describedby", "existing-description");
        expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      };
      await user.tab();
      await tick(0);
      expectBare();
      view.rerender(kept("Full timestamp"));
      await tick(0);
      expect(screen.getByRole("button", { name: "Time" })).toBe(trigger);
      expect(trigger).toHaveFocus();
      await user.hover(trigger);
      await tick(300);
      const popup = screen.getByRole("tooltip");
      expect(popup).toHaveTextContent("Full timestamp");
      expect(trigger).toHaveAttribute("aria-describedby", `existing-description ${popup.id}`);
      view.rerender(kept(""));
      await tick(0);
      expectBare();
      view.rerender(kept("Full timestamp"));
      await tick(0);
      expect(screen.getByRole("button", { name: "Time" })).toBe(trigger);
      expect(trigger).toHaveFocus();
      expect(trigger).toHaveAttribute("aria-describedby", "existing-description");
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));
