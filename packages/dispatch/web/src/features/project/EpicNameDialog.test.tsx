import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { KeymapProvider } from "../shell/KeymapProvider";
import { EpicNameDialog } from "./EpicNameDialog";

// The dialog hands its caller the control that submitted the name, read off the browser's submit
// event (`SubmitEvent.submitter`), so a caller arms its hand-off on the button the reader pressed
// (`IssuesTable`), not on the form.
test("a press of the dialog's named submit button submits the trimmed name through that button", async () => {
  const user = userEvent.setup();
  const submitted: { control: HTMLElement; name: string }[] = [];
  const view = render(
    <KeymapProvider>
      <EpicNameDialog
        onCancel={() => {}}
        onSubmit={(name, control) => submitted.push({ control, name })}
        submitLabel="Rename"
        title="Rename epic"
      />
    </KeymapProvider>
  );
  try {
    await user.type(screen.getByRole("textbox", { name: "Name" }), "  Billing  ");
    const button = screen.getByRole("button", { name: "Rename" });
    await user.click(button);
    expect(submitted.map(({ name }) => name)).toEqual(["Billing"]);
    expect(submitted[0]?.control, "the control the dialog's submit names").toBe(button);
  } finally {
    view.unmount();
  }
});
