import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QuestionDialog } from "./QuestionDialog";
import { DEFAULT_PROMPT } from "./words";

const FORM_NOTE =
  "Left empty, the agent fills in the standard report form. Your own words come above the form.";

function drawDialog(prompt: string) {
  const saved: string[] = [];
  const view = render(
    <QuestionDialog
      onCancel={() => undefined}
      onSave={(text) => saved.push(text)}
      pending={false}
      prompt={prompt}
      restoreFocusTo={() => undefined}
    />
  );
  return {
    box: screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Question" }),
    saved,
    user: userEvent.setup(),
    view,
  };
}

test("a check-in of the old default prompt shows an empty question and says that the agent fills in the standard form", async () => {
  for (const stored of [DEFAULT_PROMPT, ` ${DEFAULT_PROMPT}\n`]) {
    const { box, saved, user, view } = drawDialog(stored);
    expect(box.value).toBe("");
    expect(screen.getByText(FORM_NOTE)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Use the usual question" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(saved).toEqual([DEFAULT_PROMPT]);
    view.unmount();
  }
});

test("a person's own words stay in the question, and an emptied question keeps the standard form alone", async () => {
  const { box, saved, user, view } = drawDialog("Name the pull requests.");
  expect(box.value).toBe("Name the pull requests.");
  expect(screen.getByText(FORM_NOTE)).toBeTruthy();
  await user.click(screen.getByRole("button", { name: "Save" }));
  await user.clear(box);
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect(saved).toEqual(["Name the pull requests.", DEFAULT_PROMPT]);
  view.unmount();
});
