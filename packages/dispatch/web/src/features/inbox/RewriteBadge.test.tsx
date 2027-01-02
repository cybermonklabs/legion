import { expect, mock, test } from "bun:test";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { disarm } from "../../__tests__/armed-press";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { NoTooltips } from "../issue-page/NoTooltips";
import { RewriteBadge, RewriteBadgeSizes } from "./RewriteBadge";

function expectTip(badge: HTMLElement, tip: string): void {
  expect(within(badge).getByTitle(tip).textContent).toBe(badge.textContent);
  expect(badge).toHaveAccessibleDescription(tip);
}

test("a rewrite that runs reads Rewriting…, which is no control", () => {
  const view = render(
    <RewriteBadge
      onToggle={() => {}}
      rewrite={{ state: "rewriting" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    expect(screen.getByRole("status").textContent).toBe("Rewriting…");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("the reader's own press reads Rewriting… before the read says so", () => {
  const view = render(
    <RewriteBadge onToggle={() => {}} rewrite={undefined} running showingOriginal={false} />
  );
  try {
    expect(screen.getByRole("status").textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
  }
});

test("a rewrite in place reads Rewritten, and the badge or w shows the original as Original", async () => {
  const user = userEvent.setup();
  const onToggle = mock(() => {});
  const view = render(
    <RewriteBadge
      onToggle={onToggle}
      rewrite={{ state: "rewritten" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewritten" });
    expect(badge, "a press whose words change says no pressed state").not.toHaveAttribute(
      "aria-pressed"
    );
    expectTip(badge, "Show the original wording (w)");
    await user.click(badge);
    expect(onToggle).toHaveBeenCalledTimes(1);

    view.rerender(
      <RewriteBadge
        onToggle={onToggle}
        rewrite={{ state: "rewritten" }}
        showingOriginal
        toggleKey="w"
      />
    );
    const original = screen.getByRole("button", { name: "Original" });
    expect(original).not.toHaveAttribute("aria-pressed");
    expectTip(original, "Show the rewrite (w)");
  } finally {
    view.unmount();
  }
});

test("a surface with no key for the original names none in the tooltip", () => {
  const view = render(
    <RewriteBadge onToggle={() => {}} rewrite={{ state: "rewritten" }} showingOriginal={false} />
  );
  try {
    expectTip(screen.getByRole("button", { name: "Rewritten" }), "Show the original wording");
  } finally {
    view.unmount();
  }
});

test("a rewrite that kept what its instructions asked to change names the rule in its tooltip", () => {
  const reason = "A rewrite keeps each option's label.";
  const view = render(
    <RewriteBadge
      onToggle={() => {}}
      rewrite={{ reason, state: "rewritten" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewritten" });
    expect(badge.textContent).toBe("Rewritten");
    expectTip(badge, `${reason} Show the original wording (w)`);
    view.rerender(
      <RewriteBadge
        onToggle={() => {}}
        rewrite={{ reason, state: "rewritten" }}
        showingOriginal
        toggleKey="w"
      />
    );
    expectTip(screen.getByRole("button", { name: "Original" }), `${reason} Show the rewrite (w)`);
  } finally {
    view.unmount();
  }
  const page = render(
    <NoTooltips>
      <RewriteBadge
        onToggle={() => {}}
        rewrite={{ reason, state: "rewritten" }}
        showingOriginal={false}
        toggleKey="w"
      />
    </NoTooltips>
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewritten" });
    expect(within(badge).queryByTitle(/./)).toBeNull();
    expect(badge).toHaveAccessibleDescription(`${reason} Show the original wording (w)`);
  } finally {
    page.unmount();
  }
});

test("a failed rewrite reads Rewrite failed, says why only in its tooltip, and tries again", async () => {
  const user = userEvent.setup();
  const onRetry = mock(() => {});
  const reason = "The rewrite changed an option's label.";
  const view = render(
    <RewriteBadge
      onRetry={onRetry}
      onToggle={() => {}}
      rewrite={{ reason, state: "failed" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewrite failed" });
    expect(badge.textContent).toBe("Rewrite failed");
    expect(view.container.textContent).not.toContain(reason);
    expectTip(badge, `${reason} Try again (r)`);
    await user.click(badge);
    expect(onRetry).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a failed rewrite of the person's instructions offers them again to change in place of Try again", async () => {
  const user = userEvent.setup();
  const onRetry = mock(() => {});
  const reason = "A rewrite keeps each option's label. Option 1 has the label “Go” in the rewrite.";
  const view = render(
    <RewriteBadge
      onRetry={onRetry}
      onToggle={() => {}}
      rewrite={{ instructions: "Rename the option Go to Ship.", reason, state: "failed" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewrite failed" });
    expectTip(badge, `${reason} Change the instructions (Shift+R)`);
    await user.click(badge);
    expect(onRetry).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("Rewrite failed hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  function Header() {
    const [running, setRunning] = useState(false);
    return (
      <main>
        <a href="#asker">Implementer</a>
        <RewriteBadge
          onRetry={() => setRunning(true)}
          onToggle={() => {}}
          rewrite={{ reason: "The rewrite changed an option's label.", state: "failed" }}
          running={running}
          showingOriginal={false}
          toggleKey="w"
        />
      </main>
    );
  }
  const view = render(<Header />);
  try {
    const retry = screen.getByRole("button", { name: "Rewrite failed" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    expect(retry).not.toBeInTheDocument();
    expect(screen.getByRole("status").textContent).toBe("Rewriting…");
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("link", { name: "Implementer" }));
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test("no rewrite, and a state this release does not know, draw nothing", () => {
  for (const rewrite of [undefined, { state: "queued" }]) {
    const view = render(
      <RewriteBadge onToggle={() => {}} rewrite={rewrite} showingOriginal={false} />
    );
    try {
      expect(view.container.textContent).toBe("");
    } finally {
      view.unmount();
    }
  }
});

test("the badge's sizes beside the badge add no control, name, words, description or Tab stop", async () => {
  const user = userEvent.setup();
  const reason = "The rewrite changed an option's label.";
  const view = render(
    <>
      <RewriteBadge
        onRetry={() => {}}
        onToggle={() => {}}
        rewrite={{ reason, state: "failed" }}
        showingOriginal={false}
        toggleKey="w"
      />
      <RewriteBadgeSizes box="ml-1" />
    </>
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewrite failed" });
    const buttons = screen.getAllByRole("button");
    expect(buttons).toHaveLength(1);
    expect(buttons[0]).toBe(badge);
    expect(screen.queryAllByRole("status")).toHaveLength(0);
    expect(screen.getAllByText("Rewrite failed")).toHaveLength(1);
    expect(view.container.textContent).toBe("Rewrite failed");
    const described = [...view.container.querySelectorAll("[id], [title], [aria-describedby]")];
    expect(described).toHaveLength(1);
    expect(badge.contains(described[0] ?? null)).toBe(true);
    await user.tab();
    expect(document.activeElement).toBe(badge);
    await user.tab();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

test("the framed badge of a failed rewrite holds its reason and its press in the panel it opens", async () => {
  const user = userEvent.setup();
  const onRetry = mock(() => {});
  const reason = "A rewrite keeps each option's label.";
  const view = render(
    <RewriteBadge
      onRetry={onRetry}
      onToggle={() => {}}
      reasonPanel
      rewrite={{ instructions: "Rename the option Go to Ship.", reason, state: "failed" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewrite failed" });
    expect(badge).toHaveAttribute("aria-haspopup", "dialog");
    expect(badge).toHaveAttribute("aria-expanded", "false");
    expectTip(badge, `${reason} Change the instructions (Shift+R)`);
    expect(document.body.textContent).not.toContain(reason);

    await user.click(badge);
    const panel = await screen.findByRole("dialog", { name: "Rewrite failed" });
    expect(badge).toHaveAttribute("aria-expanded", "true");
    expect(within(panel).getByText(reason)).toBeTruthy();

    await user.click(
      within(panel).getByRole("button", { name: "Change the instructions (Shift+R)" })
    );
    expect(onRetry).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  } finally {
    disarm();
    view.unmount();
  }
});

test("the framed badge of a rewritten question holds the rule it kept and the toggle in its panel", async () => {
  const user = userEvent.setup();
  const onToggle = mock(() => {});
  const reason = "A rewrite keeps each option's label.";
  const view = render(
    <RewriteBadge
      onToggle={onToggle}
      reasonPanel
      rewrite={{ reason, state: "rewritten" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewritten" });
    expect(badge).not.toHaveAttribute("aria-pressed");
    await user.click(badge);
    const panel = await screen.findByRole("dialog", { name: "Rewritten" });
    expect(within(panel).getByText(reason)).toBeTruthy();
    const toggle = within(panel).getByRole("button", { name: "Show the original wording (w)" });
    expect(toggle, "a press whose words change says no pressed state").not.toHaveAttribute(
      "aria-pressed"
    );
    await user.click(toggle);
    expect(onToggle).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(badge).toHaveFocus();
    view.rerender(
      <RewriteBadge
        onToggle={onToggle}
        reasonPanel
        rewrite={{ reason, state: "rewritten" }}
        showingOriginal
        toggleKey="w"
      />
    );
    await user.click(screen.getByRole("button", { name: "Original" }));
    const shown = await screen.findByRole("dialog", { name: "Original" });
    expect(
      within(shown).getByRole("button", { name: "Show the rewrite (w)" }),
      "the same press, the original shown"
    ).not.toHaveAttribute("aria-pressed");
  } finally {
    disarm();
    view.unmount();
  }
});

test("the framed badge of a rewrite with no rule to give keeps its own press", async () => {
  const user = userEvent.setup();
  const onToggle = mock(() => {});
  const view = render(
    <RewriteBadge
      onToggle={onToggle}
      reasonPanel
      rewrite={{ state: "rewritten" }}
      showingOriginal={false}
      toggleKey="w"
    />
  );
  try {
    const badge = screen.getByRole("button", { name: "Rewritten" });
    expect(badge).not.toHaveAttribute("aria-haspopup");
    await user.click(badge);
    expect(onToggle).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    view.unmount();
  }
});
