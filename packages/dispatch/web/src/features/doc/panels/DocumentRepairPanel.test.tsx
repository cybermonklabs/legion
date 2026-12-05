import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event cannot drop a file.
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { artifact, createQueryClient } from "../../../__tests__/proof-document";
import { ApiError, api } from "../../../api/client";
import { CLOSED_ISSUE_UPLOAD_REFUSAL } from "../../artifacts/ArtifactUpload";
import { DocumentRepairPanel } from "./DocumentRepairPanel";

const message = "The document is outside the Proof schema.";

function renderRepair(isClosed = false) {
  return render(
    <QueryClientProvider client={createQueryClient()}>
      <DocumentRepairPanel
        artifactName={artifact.name}
        isClosed={isClosed}
        message={message}
        owner={{ kind: "issue", key: "CORE-1" }}
      />
    </QueryClientProvider>
  );
}

test("N1: the alert explains the repair and offers a file picker", () => {
  renderRepair();

  const alert = within(screen.getByRole("alert"));
  expect(alert.getByText(message)).toBeVisible();
  expect(alert.getByText("Upload markdown to replace and repair this document.")).toBeVisible();
  expect(alert.getByRole("button", { name: "Upload" })).toBeEnabled();
  expect(alert.getByLabelText("Upload artifact")).toHaveAttribute("type", "file");
});

test("N2: a picked file replaces the document under its name, not the file's name", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOC_SCHEMA", error: message })
  );
  const upload = spyOn(api, "uploadArtifact").mockResolvedValue({
    artifact,
    version: {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-10-02T00:00:00Z",
      named: true,
      number: 2,
      summary: null,
    },
  });
  const view = renderRepair();
  try {
    const file = new File(["# Repaired\n"], "download (1).md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), file);
    expect(screen.getByText(file.name)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Upload" }));

    await waitFor(() => expect(screen.queryByText(file.name)).not.toBeInTheDocument());
    expect(read.mock.calls).toEqual([[{ issue: "CORE-1" }, "spec.md"]]);
    expect(upload).toHaveBeenCalledTimes(1);
    expect(upload.mock.calls[0]?.slice(0, 2)).toEqual([
      { issue: "CORE-1" },
      { file, name: "spec.md", summary: undefined },
    ]);
  } finally {
    view.unmount();
    read.mockRestore();
    upload.mockRestore();
  }
});

test("N3: a closed issue refuses both picking and dropping a file", async () => {
  const user = userEvent.setup();
  renderRepair(true);

  const button = screen.getByRole("button", { name: "Upload" });
  const input = screen.getByLabelText("Upload artifact");
  expect(button).toHaveAttribute("aria-disabled", "true");
  expect(button).toHaveAccessibleDescription(CLOSED_ISSUE_UPLOAD_REFUSAL);
  expect(screen.getByText(CLOSED_ISSUE_UPLOAD_REFUSAL)).toBeVisible();
  expect(input).toBeDisabled();

  const file = new File(["# Repaired\n"], "replacement.md", { type: "text/markdown" });
  await user.upload(input, file);
  // user-event has no drop: it sends no DragEvent and carries no dataTransfer.
  fireEvent.drop(button, { dataTransfer: { files: [file] } });
  expect(screen.queryByText(file.name)).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Summary (optional)")).not.toBeInTheDocument();
});
