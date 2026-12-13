import { expect, mock, test } from "bun:test";
import { TooltipsProvider } from "@legion/design/components/surface";
import { Tooltip } from "@legion/design/components/Tooltip";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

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
    const view = render(
      <TooltipsProvider>
        <Trigger />
      </TooltipsProvider>
    );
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

test("a trigger inside a link adds no Tab stop: the link's focus opens the tooltip, and the link is described by it", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <>
        <a href="/broadcasts/1" aria-describedby="row-note">
          Broadcast{" "}
          <Tooltip content="The whole message">
            <span>The first words</span>
          </Tooltip>
        </a>
        <span id="row-note">Sent</span>
        <button type="button">Next</button>
      </>
    );
    try {
      const link = screen.getByRole("link");
      const trigger = screen.getByText("The first words");
      expect(trigger).not.toHaveAttribute("tabindex");
      await user.tab();
      await tick(0);
      expect(link).toHaveFocus();
      const popup = screen.getByRole("tooltip");
      expect(popup).toHaveTextContent("The whole message");
      expect(link).toHaveAttribute("aria-describedby", `row-note ${popup.id}`);
      expect(trigger).not.toHaveAttribute("aria-describedby");
      await user.tab();
      await tick(0);
      expect(screen.getByRole("button", { name: "Next" })).toHaveFocus();
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(link).toHaveAttribute("aria-describedby", "row-note");
    } finally {
      view.unmount();
    }
  }));

test("a trigger that holds a link adds no Tab stop: the link's focus opens the tooltip, and the link is described by it", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <>
        <Tooltip content="host on /home/agent">
          <span data-testid="directory">
            <a href="/machines/host">host</a>
          </span>
        </Tooltip>
        <button type="button">Next</button>
      </>
    );
    try {
      const wrapper = screen.getByTestId("directory");
      const link = screen.getByRole("link", { name: "host" });
      expect(wrapper).not.toHaveAttribute("tabindex");
      await user.tab();
      await tick(0);
      expect(link).toHaveFocus();
      const popup = screen.getByRole("tooltip");
      expect(popup).toHaveTextContent("host on /home/agent");
      expect(link).toHaveAttribute("aria-describedby", popup.id);
      expect(wrapper).not.toHaveAttribute("aria-describedby");
      await user.tab();
      await tick(0);
      expect(screen.getByRole("button", { name: "Next" })).toHaveFocus();
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("closing takes away only the tooltip's own ID from the link's description, keeping one added while it was open", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <>
        <a href="/broadcasts/1" aria-describedby="row-note">
          <Tooltip content="The whole message">
            <span>The first words</span>
          </Tooltip>
        </a>
        <button type="button">Next</button>
      </>
    );
    try {
      const link = screen.getByRole("link");
      await user.tab();
      await tick(0);
      const popupId = screen.getByRole("tooltip").id;
      link.setAttribute("aria-describedby", `row-note ${popupId} refusal-note`);
      await user.tab();
      await tick(0);
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(link).toHaveAttribute("aria-describedby", "row-note refusal-note");
    } finally {
      view.unmount();
    }
  }));

test("a controlled tooltip hears its link's focus through onOpenChange and opens only when its host opens it", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const changes: [boolean, string][] = [];
    const view = render(
      <>
        <a href="/broadcasts/1">
          <Tooltip
            content="The whole message"
            open={false}
            onOpenChange={(next, details) => void changes.push([next, details.reason])}
          >
            <span>The first words</span>
          </Tooltip>
        </a>
        <button type="button">Next</button>
      </>
    );
    try {
      await user.tab();
      await tick(0);
      expect(screen.getByRole("link")).toHaveFocus();
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      await user.tab();
      await tick(0);
      expect(changes).toEqual([
        [true, "trigger-focus"],
        [false, "trigger-focus"],
      ]);
    } finally {
      view.unmount();
    }
  }));

test("of two triggers in one link, the link's focus opens the first one's tooltip alone", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <a href="/broadcasts/1">
        <Tooltip content="The whole message">
          <span>The first words</span>
        </Tooltip>{" "}
        <Tooltip content="Sent at noon">
          <span>12:00</span>
        </Tooltip>
      </a>
    );
    try {
      await user.tab();
      await tick(0);
      const popups = screen.getAllByRole("tooltip");
      expect(popups).toHaveLength(1);
      expect(popups[0]).toHaveTextContent("The whole message");
      expect(screen.getByRole("link")).toHaveAttribute("aria-describedby", popups[0]?.id);
    } finally {
      view.unmount();
    }
  }));

test("a link with no address is no focus owner: the button around it takes the focus and opens its tooltip", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <button type="button">
        <Tooltip content="Opens the agent">
          {/* biome-ignore lint/a11y/useValidAnchor: an anchor with no address is the case under test. */}
          <a>agent</a>
        </Tooltip>
      </button>
    );
    try {
      await user.tab();
      await tick(0);
      const button = screen.getByRole("button");
      expect(button).toHaveFocus();
      expect(button).toHaveAttribute("aria-describedby", screen.getByRole("tooltip").id);
    } finally {
      view.unmount();
    }
  }));

test("an option the list reaches by aria-activedescendant is no focus owner: the list's focus opens nothing", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <div aria-activedescendant="first" aria-label="Agents" role="listbox" tabIndex={0}>
        {/* biome-ignore lint/a11y/useFocusableInteractive: an option reached by aria-activedescendant takes no focus, which is the case under test. */}
        <div aria-selected="true" id="first" role="option">
          <Tooltip content="planner on host">
            <span>planner</span>
          </Tooltip>
        </div>
      </div>
    );
    try {
      await user.tab();
      await tick(0);
      expect(screen.getByRole("listbox")).toHaveFocus();
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
      expect(screen.getByRole("option")).not.toHaveAttribute("aria-describedby");
    } finally {
      view.unmount();
    }
  }));

test("a trigger whose element around it becomes a link, with no remount, answers that link's focus", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const drawn = (linked: boolean) => (
      <>
        {/* biome-ignore lint/a11y/useValidAnchor: the anchor gains its address in the rerender under test. */}
        <a href={linked ? "/broadcasts/1" : undefined}>
          Broadcast{" "}
          <Tooltip content="The whole message">
            <span>The first words</span>
          </Tooltip>
        </a>
        <button type="button">Next</button>
      </>
    );
    const view = render(drawn(false));
    try {
      view.rerender(drawn(true));
      await tick(0);
      await user.tab();
      await tick(0);
      expect(screen.getByRole("link")).toHaveFocus();
      expect(screen.getByRole("tooltip")).toHaveTextContent("The whole message");
    } finally {
      view.unmount();
    }
  }));

test("a tooltip-free surface adds no popup or description and preserves a focusable, clickable trigger", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const press = mock();
    const view = render(
      <TooltipsProvider enabled={false}>
        <Tooltip content="Forbidden tooltip" delay={0}>
          <button type="button" onClick={press}>
            Time
          </button>
        </Tooltip>
      </TooltipsProvider>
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
