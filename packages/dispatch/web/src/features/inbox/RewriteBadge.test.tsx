import { expect, mock, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { RewriteBadge, RewriteBadgeSizes } from "./RewriteBadge";

// The one mark a rewrite leaves: Rewriting… while it runs, Rewritten once it is
// in place, Original while the original wording shows, and Rewrite failed with its reason only
// in the tooltip.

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
    expect(badge).toHaveAttribute("aria-pressed", "false");
    expect(badge).toHaveAttribute("title", "Show the original wording (w)");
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
    expect(original).toHaveAttribute("aria-pressed", "true");
    expect(original).toHaveAttribute("title", "Show the rewrite (w)");
  } finally {
    view.unmount();
  }
});

test("a surface with no key for the original names none in the tooltip", () => {
  const view = render(
    <RewriteBadge onToggle={() => {}} rewrite={{ state: "rewritten" }} showingOriginal={false} />
  );
  try {
    expect(screen.getByRole("button", { name: "Rewritten" })).toHaveAttribute(
      "title",
      "Show the original wording"
    );
  } finally {
    view.unmount();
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
    expect(badge).toHaveAttribute("title", `${reason} Try again (r)`);
    await user.click(badge);
    expect(onRetry).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

// The card draws the badge in its header after who asked, in the page's main content
// (`AskHeader`'s `badge`), and the press draws Rewriting… in the button's place at once
// (`useAskRewrite`'s `running`).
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

// The badge's sizes beside the badge itself, as a card's line draws both (`AskHeader`): only the
// badge is a control a reader, a screen reader or the keyboard reaches, and only its own words,
// name and tooltip are there to read.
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
    // Only the badge carries a tooltip, and nothing an id names a description by.
    const described = [...view.container.querySelectorAll("[id], [title], [aria-describedby]")];
    expect(described).toHaveLength(1);
    expect(described[0]).toBe(badge);
    await user.tab();
    expect(document.activeElement).toBe(badge);
    await user.tab();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});
