import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { pressHeld } from "../../__tests__/held-press";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { lateEndings } from "../../__tests__/late-endings";
import { pressIsArmedOwn } from "../../components/focus-place";
import { stoppedWriteNote } from "../writes/keyed-write";
import { NameVersionDialog } from "./NameVersionDialog";

test("renders nothing when closed", () => {
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => {}}
      onSave={() => {}}
      open={false}
      saving={false}
    />
  );
  try {
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("Save is held and says why until the input is non-empty", async () => {
  const user = userEvent.setup();
  const saved: { armed: boolean; summary: string }[] = [];
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => {}}
      onSave={(summary) =>
        saved.push({
          armed: pressIsArmedOwn(screen.getByRole("button", { name: "Save" })),
          summary,
        })
      }
      open
      saving={false}
    />
  );
  const reason = "The new version needs a summary of what changed.";
  try {
    const save = screen.getByRole("button", { name: "Save" });
    const input = screen.getByLabelText("What changed?");
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).toHaveAccessibleDescription(reason);
    expect(save).toHaveAttribute("title", reason);

    await user.click(input);
    await user.paste("   ");
    expect(save).toHaveAttribute("aria-disabled", "true");
    await user.tab();
    expect(screen.getByRole("button", { name: "Cancel" })).toHaveFocus();
    await user.tab();
    expect(save).not.toHaveFocus();
    await user.click(save);
    expect(save).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(saved).toEqual([]);

    await user.clear(input);
    await user.click(input);
    await user.paste("Tightened the intro");
    expect(save).not.toHaveAttribute("aria-disabled");
    expect(save).not.toHaveAttribute("title");
    expect(save).toHaveAccessibleDescription("");
    await user.tab();
    await user.tab();
    expect(save).toHaveFocus();
    await user.click(save);
    expect(saved).toEqual([{ armed: true, summary: "Tightened the intro" }]);
  } finally {
    view.unmount();
  }
});

test("Enter submits the trimmed summary", async () => {
  const user = userEvent.setup();
  const saved: string[] = [];
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => {}}
      onSave={(summary) => saved.push(summary)}
      open
      saving={false}
    />
  );
  try {
    const input = screen.getByLabelText("What changed?");
    await user.click(input);
    await user.paste("  Tightened the intro  ");
    await user.keyboard("{Enter}");
    expect(saved).toEqual(["Tightened the intro"]);
  } finally {
    view.unmount();
  }
});

test.each([
  ["Save keeps the focus while the version is named", "button", "Save"],
  [
    "Enter in the version box keeps the focus in the box while the version is named",
    "textbox",
    "What changed?",
  ],
] as const)("%s", async (_title, role, name) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  const saved: string[] = [];
  function Dialog() {
    const [saving, setSaving] = useState(false);
    return (
      <NameVersionDialog
        error={null}
        onClose={() => {}}
        onSave={(summary) => {
          saved.push(summary);
          setSaving(true);
          void answer.promise.then(() => setSaving(false));
        }}
        open
        saving={saving}
      />
    );
  }
  const view = render(<Dialog />);
  try {
    const field = screen.getByLabelText("What changed?");
    await user.click(field);
    await user.paste("Tightened the intro");
    await pressHeld(user, screen.getByRole(role, { name }), { name, sent: () => saved.length });
    expect(screen.getByRole("button", { name: "Saving…" })).toBeInTheDocument();
  } finally {
    await act(async () => answer.resolve());
    view.unmount();
  }
});

test("Enter does nothing while the input is empty", async () => {
  const user = userEvent.setup();
  const saved: string[] = [];
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => {}}
      onSave={(summary) => saved.push(summary)}
      open
      saving={false}
    />
  );
  try {
    const input = screen.getByLabelText("What changed?");
    await user.click(input);
    await user.keyboard("{Enter}");
    expect(saved).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("the Enter that confirms an input method's word saves no version, and a plain Enter saves", async () => {
  const user = userEvent.setup();
  const saved: string[] = [];
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => {}}
      onSave={(summary) => saved.push(summary)}
      open
      saving={false}
    />
  );
  try {
    const input = screen.getByLabelText("What changed?");
    await user.click(input);
    await user.paste("Tightened the intro");
    expect(
      pressAsInputMethod(input, "Enter", { beforePlain: () => expect(saved).toEqual([]) })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(saved).toEqual(["Tightened the intro"]);
  } finally {
    view.unmount();
  }
});

test("Cancel calls onClose", async () => {
  const user = userEvent.setup();
  let closed = 0;
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => (closed += 1)}
      onSave={() => {}}
      open
      saving={false}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(closed).toBe(1);
  } finally {
    view.unmount();
  }
});

test("a failed save keeps the dialog and the typed summary and shows the error inside it", () => {
  const view = render(
    <NameVersionDialog
      error={new Error("Failed to fetch")}
      onClose={() => {}}
      onSave={() => {}}
      open
      saving={false}
    />
  );
  try {
    expect(
      within(screen.getByRole("dialog", { name: "Name this version" })).getByRole("alert")
    ).toHaveTextContent("Could not name this version");
    expect(
      within(screen.getByRole("dialog", { name: "Name this version" })).getByRole("button", {
        name: "Save",
      })
    ).toHaveAttribute("aria-disabled", "true");
  } finally {
    view.unmount();
  }
});

test.each(lateEndings)(
  "a version %s says it may have been named, not that it failed",
  (_ending, { stopped }) => {
    const view = render(
      <NameVersionDialog error={stopped} onClose={() => {}} onSave={() => {}} open saving={false} />
    );
    try {
      expect(
        within(screen.getByRole("dialog", { name: "Name this version" })).getByRole("alert")
          .textContent
      ).toBe(
        stoppedWriteNote("the new version", "made", {
          anew: "Saving it again names a new version.",
          stopped,
        })
      );
    } finally {
      view.unmount();
    }
  }
);
