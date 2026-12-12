import { expect, mock, test } from "bun:test";
import { Button } from "@legion/design/components/Button";
import { Field, FieldBox, FieldControl } from "@legion/design/components/Field";
import {
  Button as FormButton,
  Field as FormField,
  FieldBox as FormFieldBox,
  FieldControl as FormFieldControl,
} from "@legion/design/components/forms";
import { Kind } from "@legion/design/components/forms/Kind";
import { IssueLink, Link, PullRequestLink } from "@legion/design/components/forms/Link";
import { Person } from "@legion/design/components/forms/Person";
import type { PersonValue } from "@legion/design/components/forms/types";
import { PanelPopup, PanelRoot } from "@legion/design/components/PanelTrigger";
import { FOCUS_RING_CLASS } from "@legion/design/components/recipes";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useState } from "react";
import { MemoryRouter, Link as RouterLink } from "react-router-dom";

test("the forms barrel reuses the foundation Field controls and Button", () => {
  expect(FormButton).toBe(Button);
  expect(FormField).toBe(Field);
  expect(FormFieldBox).toBe(FieldBox);
  expect(FormFieldControl).toBe(FieldControl);
});

test.each(["person", "role"] as const)(
  "a %s has a round, avatar-sized uppercase initial",
  (kind) => {
    const view = render(<Person value={{ kind, name: "alice" }} />);
    try {
      expect(screen.getByText("alice")).toBeVisible();
      const avatar = screen.getByText("A");
      expect(avatar).toHaveClass("rounded-full", "size-[var(--size-avatar)]");
      expect(avatar).not.toHaveClass("rounded-control");
      expect(avatar).toHaveAttribute("aria-hidden", "true");
    } finally {
      view.unmount();
    }
  }
);

test("a person's photo stays inside the round avatar without repeating their name", () => {
  const view = render(
    <Person value={{ kind: "person", name: "Alice", avatarUrl: "/avatars/alice.png" }} />
  );
  try {
    const photo = view.container.querySelector("img");
    expect(photo).toHaveAttribute("src", "/avatars/alice.png");
    expect(photo).toHaveAttribute("alt", "");
    expect(photo?.parentElement).toHaveClass("rounded-full", "size-[var(--size-avatar)]");
    expect(screen.getByText("Alice")).toBeVisible();
    expect(screen.queryByText("A")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an agent has a square control-radius initial avatar, even when a photo URL is supplied", () => {
  const view = render(
    <Person value={{ kind: "agent", name: "builder", avatarUrl: "/avatars/ignored.png" }} />
  );
  try {
    expect(screen.getByText("builder")).toBeVisible();
    expect(screen.getByText("B")).toHaveClass("rounded-control", "size-[var(--size-avatar)]");
    expect(screen.getByText("B")).not.toHaveClass("rounded-full");
    expect(view.container.querySelector("img")).toBeNull();
  } finally {
    view.unmount();
  }
});

test.each([
  { kind: "unknown", name: "Unattributed" },
  { kind: "person" },
  { kind: "person", name: "   " },
  { kind: "agent", name: "" },
] satisfies PersonValue[])(
  "missing attribution $kind/$name remains explicit and neutral",
  (value) => {
    const view = render(<Person value={value} />);
    try {
      expect(screen.getByText("Author unknown")).toBeVisible();
      expect(screen.getByText("?")).toHaveClass("rounded-full", "text-text-muted");
      expect(screen.queryByText("Unattributed")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);

test("the optional live status precedes the name as a compact named mark", () => {
  const view = render(
    <Person
      value={{ kind: "agent", name: "builder", status: { domain: "agent", state: "running" } }}
    />
  );
  try {
    const mark = screen.getByRole("img", { name: "Running" });
    expect(mark).toHaveClass("text-progress");
    expect(screen.queryByText("Running")).not.toBeInTheDocument();
    expect(screen.getByText("builder").previousElementSibling).toContainElement(mark);
  } finally {
    view.unmount();
  }
});

test("a named person's destination uses the foundation link without linking the avatar", () => {
  const view = render(
    <Person
      value={{
        kind: "agent",
        name: "builder",
        href: "#builder",
        dataAttributes: { "data-person-name": "" },
      }}
    />
  );
  try {
    const link = screen.getByRole("link", { name: "builder" });
    expect(link).toHaveAttribute("href", "#builder");
    expect(link).toHaveAttribute("data-person-name", "");
    expect(link).toHaveClass("text-accent", ...FOCUS_RING_CLASS.split(" "));
    expect(link).not.toContainElement(screen.getByText("B"));
  } finally {
    view.unmount();
  }
});

// A name that opens a panel is the trigger of the panel root around it: the button the name
// names, inside the identity container, after the live mark, carrying the person's tooltip on
// hover, whose panel the root keeps and closes back onto it. The person's destination is then a
// link of its own after the attribution, outside the button.
test("a name that opens a panel is its root's trigger, and the destination is its own link after the attribution", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const navigate = mock();
    function Host() {
      const [open, setOpen] = useState(false);
      return (
        <PanelRoot onOpenChange={setOpen} open={open}>
          <Person
            value={{
              kind: "agent",
              name: "builder",
              href: "#builder",
              attribution: { text: " (for alice)" },
              status: { domain: "agent", state: "running" },
              statusDescription: "Running · seen 3 minutes ago",
              tooltip: "builder · session-1",
              containerDataAttributes: { "data-person": "" },
              dataAttributes: { "data-person-name": "" },
              disclosure: { hrefLabel: "Open builder's page" },
              onNavigate: navigate,
            }}
          />
          <PanelPopup label="builder's handles">
            <button type="button">Copy</button>
          </PanelPopup>
        </PanelRoot>
      );
    }
    const view = render(<Host />);
    try {
      const trigger = screen.getByRole("button", { name: "builder" });
      expect(trigger).toHaveAttribute("aria-haspopup", "dialog");
      expect(trigger).toHaveAttribute("aria-expanded", "false");
      expect(trigger.querySelector("[data-person-name]")).toHaveTextContent("builder");
      expect(trigger).not.toHaveAttribute("title");
      const mark = screen.getByRole("img", { name: "Running" });
      expect(mark.compareDocumentPosition(trigger) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(screen.queryByRole("link", { name: "builder" })).not.toBeInTheDocument();
      const container = view.container.querySelector<HTMLElement>("[data-person]");
      expect(container).toContainElement(trigger);
      expect(container).not.toHaveAttribute("data-base-ui-tooltip-trigger");
      expect(container?.textContent).toContain("builder (for alice)");
      const link = screen.getByRole("link", { name: "Open builder's page" });
      expect(link).toHaveAttribute("href", "#builder");
      expect(container).toContainElement(link);
      expect(trigger).not.toContainElement(link);

      await user.hover(trigger);
      await tick(300);
      expect(screen.getByRole("tooltip")).toHaveTextContent("builder · session-1");
      expect(trigger).toHaveAccessibleDescription("builder · session-1");

      await user.click(trigger);
      expect(trigger).toHaveAttribute("aria-expanded", "true");
      const panel = screen.getByRole("dialog", { name: "builder's handles" });
      expect(within(panel).getByRole("button", { name: "Copy" })).toBeTruthy();
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();

      await user.click(link);
      expect(navigate).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  }));

const kindNames = [
  "issue",
  "document",
  "image",
  "file",
  "question",
  "approval",
  "ask",
  "comment",
  "message",
  "decision",
  "statement",
  "check",
  "step",
  "thread",
  "component",
  "future-kind",
] as const;

test("each kind and its fallback has a distinct neutral shape and a small semibold word", () => {
  const view = render(
    <div>
      {kindNames.map((kind) => (
        <Kind key={kind} value={{ kind, word: kind }} />
      ))}
    </div>
  );
  try {
    const shapes = new Set<string>();
    for (const kind of kindNames) {
      const word = screen.getByText(kind);
      expect(word).toHaveClass("type-meta", "font-semibold", "text-text-muted");
      const mark = word.parentElement?.querySelector("svg");
      if (!mark) throw new Error(`${kind} has no kind mark`);
      expect(mark).toHaveClass("size-4", "text-text-muted");
      expect(mark).toHaveAttribute("aria-hidden", "true");
      expect(mark).toHaveAttribute("viewBox", "0 0 16 16");
      expect([...mark.classList].filter((name) => name.startsWith("text-"))).toEqual([
        "text-text-muted",
      ]);
      expect([...word.classList].filter((name) => name.startsWith("text-"))).toEqual([
        "text-text-muted",
      ]);
      expect(shapes.has(mark.innerHTML)).toBe(false);
      shapes.add(mark.innerHTML);
    }
    expect(shapes.size).toBe(kindNames.length);
  } finally {
    view.unmount();
  }
});

test.each([false, true])(
  "prose=%s selects the link underline treatment and keeps the focus ring",
  (prose) => {
    const view = render(
      <Link href="/issues/TEST-1" prose={prose}>
        An issue
      </Link>
    );
    try {
      const link = screen.getByRole("link", { name: "An issue" });
      expect(link).toHaveClass("text-accent", ...FOCUS_RING_CLASS.split(" "));
      if (prose) {
        expect(link).toHaveClass("underline");
        expect(link).not.toHaveClass("no-underline");
      } else {
        expect(link).toHaveClass("no-underline", "hover:underline", "focus-visible:underline");
        expect(link).not.toHaveClass("underline");
      }
    } finally {
      view.unmount();
    }
  }
);

test("native anchor attributes, reader presses and refs pass through Link", async () => {
  const pressed = mock();
  const user = userEvent.setup();
  const ref = createRef<HTMLAnchorElement>();
  const view = render(
    <Link
      ref={ref}
      href="#destination"
      onClick={(event) => {
        event.preventDefault();
        pressed();
      }}
      aria-label="Open destination"
      rel="bookmark"
    >
      Destination
    </Link>
  );
  try {
    const link = screen.getByRole("link", { name: "Open destination" });
    expect<HTMLElement | null>(ref.current).toBe(link);
    expect(link).toHaveAttribute("href", "#destination");
    expect(link).toHaveAttribute("rel", "bookmark");
    await user.click(link);
    expect(pressed).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a host can render Link with its own router while retaining the link treatment", () => {
  const view = render(
    <MemoryRouter>
      <Link
        href="/issues/TEST-2"
        render={({ href, ...props }) => <RouterLink {...props} to={href ?? "/"} />}
      >
        Routed issue
      </Link>
    </MemoryRouter>
  );
  try {
    const link = screen.getByRole("link", { name: "Routed issue" });
    expect(link).toHaveAttribute("href", "/issues/TEST-2");
    expect(link).toHaveClass("text-accent", ...FOCUS_RING_CLASS.split(" "));
    expect(view.container.querySelectorAll("a")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test.each([false, true])(
  "IssueLink has one anchor containing the key and title, status=%s",
  (status) => {
    const view = render(
      <IssueLink
        href="/issues/TEST-3"
        issueKey="TEST-3"
        title="One whole issue link"
        status={status ? { domain: "issue", state: "in_progress" } : undefined}
      />
    );
    try {
      expect(view.container.querySelectorAll("a")).toHaveLength(1);
      const link = screen.getByRole("link");
      expect(link).toHaveTextContent("TEST-3");
      expect(link).toHaveTextContent("One whole issue link");
      expect(link).toHaveAccessibleName(
        `${status ? "In progress " : ""}TEST-3 One whole issue link`
      );
      expect(link).toContainElement(screen.getByText("TEST-3"));
      expect(link).toContainElement(screen.getByText("One whole issue link"));
      expect(screen.getByText("TEST-3")).toHaveClass("tabular-nums", "font-medium");
      if (status) {
        expect(link).toContainElement(screen.getByRole("img", { name: "In progress" }));
        expect(screen.queryByText("In progress")).not.toBeInTheDocument();
      } else {
        expect(screen.queryByRole("img")).not.toBeInTheDocument();
      }
    } finally {
      view.unmount();
    }
  }
);

test("PullRequestLink has one anchor containing repository, number and title", () => {
  const view = render(
    <PullRequestLink
      href="https://example.com/team/repo/pull/42"
      repo="team/repo"
      number={42}
      title="One whole pull request link"
    />
  );
  try {
    expect(view.container.querySelectorAll("a")).toHaveLength(1);
    const link = screen.getByRole("link");
    expect(link).toHaveTextContent("team/repo#42");
    expect(link).toHaveTextContent("One whole pull request link");
    expect(link).toHaveAccessibleName("team/repo#42 One whole pull request link");
    expect(link).toContainElement(screen.getByText("team/repo#42"));
    expect(link).toContainElement(screen.getByText("One whole pull request link"));
  } finally {
    view.unmount();
  }
});
