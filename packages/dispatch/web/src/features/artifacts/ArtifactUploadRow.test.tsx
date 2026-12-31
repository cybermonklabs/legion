import { expect, test } from "bun:test";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { CLOSED_ISSUE_UPLOAD_REFUSAL } from "./ArtifactUpload";
import { renderHarness } from "./artifact-upload-fixture";

test("a refused Upload takes the focus, and the words beside it say why", async () => {
  const user = userEvent.setup();
  const view = renderHarness({ refusal: CLOSED_ISSUE_UPLOAD_REFUSAL });

  try {
    await user.tab();
    const upload = screen.getByRole("button", { name: "Upload" });
    expect(upload).toHaveFocus();
    expect(upload).toHaveAttribute("aria-disabled", "true");
    expect(upload).toHaveAttribute("title", CLOSED_ISSUE_UPLOAD_REFUSAL);
    expect(upload).toHaveAccessibleDescription(CLOSED_ISSUE_UPLOAD_REFUSAL);
    expect(screen.getAllByText(CLOSED_ISSUE_UPLOAD_REFUSAL)).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("on the new issue page Upload and the staged line take that page's colours", async () => {
  const user = userEvent.setup();
  const view = renderHarness({ onNewIssuePage: true });

  try {
    expect(screen.getByRole("button", { name: "Upload" })).toHaveAttribute("data-palette", "page");
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    const summary = await screen.findByRole("textbox", { name: "Summary (optional)" });
    for (const control of [summary, ...screen.getAllByRole("button")]) {
      expect(control).toHaveAttribute("data-palette", "page");
    }
  } finally {
    view.unmount();
  }
});
