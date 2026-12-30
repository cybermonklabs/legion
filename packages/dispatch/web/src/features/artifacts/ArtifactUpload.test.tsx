import { expect, type Mock, spyOn, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { ApiError, api, NetworkError } from "../../api/client";
import { ArtifactDropZone, captureUploadBase, useArtifactUpload } from "./ArtifactUpload";
import { renderHarness, renderWith, UPLOADED } from "./artifact-upload-fixture";

test("choosing a file stages it behind a summary field instead of uploading immediately", async () => {
  const user = userEvent.setup();
  const uploadArtifact = spyOn(api, "uploadArtifact");
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    const input = screen.getByLabelText("Upload artifact");
    expect(input instanceof HTMLInputElement && input.disabled).toBe(false);
    await user.upload(input, [file]);

    expect(await screen.findByText("notes.md")).not.toBeNull();
    expect(screen.getByLabelText("Summary (optional)")).not.toBeNull();
    expect(uploadArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("confirming the staged file uploads it with the typed summary", async () => {
  const user = userEvent.setup();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue({
    artifact: {
      created_at: "2026-09-11T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "doc",
      name: "notes.md",
      primary: false,
      project: "CORE",
      ref_key: "CORE-1/notes-md",
      session_id: null,
      slug: "notes-md",
      versions: [],
    },
    version: {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-11T00:00:00Z",
      named: false,
      number: 1,
      summary: "First draft",
    },
  });
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await screen.findByText("notes.md");
    await user.click(screen.getByLabelText("Summary (optional)"));
    await user.paste("First draft");
    await user.click(screen.getByRole("button", { name: "Upload" }));

    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await screen.findByText("Upload");
    const [, input] = uploadArtifact.mock.calls[0] ?? [];
    expect(input?.name).toBe("notes.md");
    expect(input?.summary).toBe("First draft");
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("while a staged file's upload is out, its Upload and Cancel are held and a press of either does nothing", async () => {
  const user = userEvent.setup();
  const uploaded = Promise.withResolvers<typeof UPLOADED>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(uploaded.promise);
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    for (const name of ["Upload", "Cancel"]) {
      const control = screen.getByRole("button", { name });
      expect(control).toHaveAttribute("aria-disabled", "true");
      await user.click(control);
      await user.keyboard("{Enter}");
      expect(control).toHaveFocus();
    }
    expect(screen.getByText("notes.md")).toBeInTheDocument();

    await act(async () => uploaded.resolve(UPLOADED));
    await waitFor(() => expect(screen.queryByText("notes.md")).not.toBeInTheDocument());
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
  } finally {
    uploaded.resolve(UPLOADED);
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test.each(["second.md", "first.md"])(
  "%s staged while first.md is uploading stays, with its own summary, when that upload succeeds",
  async (name) => {
    const user = userEvent.setup();
    const uploaded = Promise.withResolvers<typeof UPLOADED>();
    const uploadArtifact = spyOn(api, "uploadArtifact")
      .mockReturnValueOnce(uploaded.promise)
      .mockResolvedValue(UPLOADED);
    const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
    );
    const view = renderHarness();

    try {
      const first = new File(["first"], "first.md", { type: "text/markdown" });
      await user.upload(screen.getByLabelText("Upload artifact"), [first]);
      await user.type(await screen.findByLabelText("Summary (optional)"), "Of the first");
      await user.click(screen.getByRole("button", { name: "Upload" }));
      await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));

      const second = new File(["second"], name, { type: "text/markdown" });
      await user.upload(screen.getByLabelText("Upload artifact"), [second]);
      expect(screen.getByText(name)).toBeInTheDocument();
      expect(screen.getByLabelText("Summary (optional)")).toHaveValue("");
      await user.type(screen.getByLabelText("Summary (optional)"), "Of the second");
      await act(async () => uploaded.resolve(UPLOADED));
      await waitFor(() =>
        expect(screen.queryByText("Uploading artifact…")).not.toBeInTheDocument()
      );

      expect(screen.getByText(name)).toBeInTheDocument();
      expect(screen.getByLabelText("Summary (optional)")).toHaveValue("Of the second");

      await user.click(screen.getByRole("button", { name: "Upload" }));
      await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(2));
      expect(uploadArtifact.mock.calls.map(([, input]) => input.summary)).toEqual([
        "Of the first",
        "Of the second",
      ]);
      expect(uploadArtifact.mock.calls[1]?.[1].file).toBe(second);
      await waitFor(() => expect(screen.queryByText(name)).not.toBeInTheDocument());
    } finally {
      uploaded.resolve(UPLOADED);
      view.unmount();
      uploadArtifact.mockRestore();
      ownerArtifactText.mockRestore();
    }
  }
);

function ImmediateHarness(): ReactNode {
  const upload = useArtifactUpload({ project: "CORE" }, { immediate: true });
  return (
    <ArtifactDropZone upload={upload}>
      <input
        aria-label="Summary"
        onChange={(event) => upload.setSummary(event.target.value)}
        value={upload.summary}
      />
    </ArtifactDropZone>
  );
}

test("a form that uploads a file at once sends the summary typed before it, and clears it on success", async () => {
  const user = userEvent.setup();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderWith(<ImmediateHarness />);

  try {
    await user.type(screen.getByLabelText("Summary"), "First draft");
    expect(screen.getByLabelText("Summary")).toHaveValue("First draft");
    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["bytes"], "data.bin")]);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]?.[1].summary).toBe("First draft");
    await waitFor(() => expect(screen.getByLabelText("Summary")).toHaveValue(""));
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

async function uploadNotes(text: Mock<typeof api.ownerArtifactText>): Promise<void> {
  const user = userEvent.setup();
  const file = new File(["content"], "notes.md", { type: "text/markdown" });
  await user.upload(screen.getByLabelText("Upload artifact"), [file]);
  await screen.findByText("notes.md");
  await waitFor(() => expect(text).toHaveBeenCalledTimes(1));
  await user.click(screen.getByRole("button", { name: "Upload" }));
}

test("an upload over a document the issue already holds names the base it replaces", async () => {
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    delete_count: 2,
    markdown: "# Notes\n",
    token: "sha256:live-notes",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(ownerArtifactText.mock.calls[0]).toEqual([{ issue: "CORE-1" }, "notes.md"]);
    const [, input] = uploadArtifact.mock.calls[0] ?? [];
    expect(input?.precondition).toEqual({ document: "sha256:live-notes" });
    expect(input?.delete_count).toBe(2);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("a base read that answers no count of deletes names none", async () => {
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:live-notes",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    const [, input] = uploadArtifact.mock.calls[0] ?? [];
    expect(input?.precondition).toEqual({ document: "sha256:live-notes" });
    expect(input?.delete_count).toBeUndefined();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("the first upload of a name has no base to name, and names none", async () => {
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    const [, input] = uploadArtifact.mock.calls[0] ?? [];
    expect(input?.precondition).toBeUndefined();
    expect(input?.delete_count).toBeUndefined();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("the base is read when the file is chosen, and the press sends that one", async () => {
  const user = userEvent.setup();
  const ownerArtifactText = spyOn(api, "ownerArtifactText")
    .mockResolvedValueOnce({
      delete_count: 1,
      markdown: "# Notes\n",
      token: "sha256:chosen",
      version: 1,
      unsettled: false,
    })
    .mockResolvedValue({
      delete_count: 2,
      markdown: "# Notes\n",
      token: "sha256:moved-on",
      version: 2,
      unsettled: false,
    });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await screen.findByText("notes.md");
    await waitFor(() => expect(ownerArtifactText).toHaveBeenCalledTimes(1));
    expect(uploadArtifact).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "Upload" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(ownerArtifactText).toHaveBeenCalledTimes(1);
    const [, input] = uploadArtifact.mock.calls[0] ?? [];
    expect(input?.precondition).toEqual({ document: "sha256:chosen" });
    expect(input?.delete_count).toBe(1);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("a markdown file whose declared type carries a charset names its base", async () => {
  const user = userEvent.setup();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:live-notes",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown; charset=utf-8" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await screen.findByText("notes.md");
    await waitFor(() => expect(ownerArtifactText).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: "Upload" }));

    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    const [, input] = uploadArtifact.mock.calls[0] ?? [];
    expect(input?.precondition).toEqual({ document: "sha256:live-notes" });
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("only a missing document and a tree outside the Proof schema mean no base to name", async () => {
  const file = new File(["content"], "notes.md", { type: "text/markdown" });
  const owner = { issue: "CORE-1" };
  const text = spyOn(api, "ownerArtifactText");

  try {
    text.mockRejectedValueOnce(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
    );
    expect(await captureUploadBase(owner, file)).toEqual({
      deleteCount: undefined,
      token: undefined,
    });

    const outsideSchema = {
      code: "DOC_SCHEMA",
      error:
        "document is outside the Proof schema; replace the document from markdown to repair it",
    };
    const counted = { ...outsideSchema, delete_count: 2 };
    text.mockRejectedValueOnce(new ApiError(409, counted));
    expect(await captureUploadBase(owner, file)).toEqual({ deleteCount: 2, token: undefined });

    text.mockRejectedValueOnce(new ApiError(409, outsideSchema));
    expect(await captureUploadBase(owner, file)).toEqual({
      deleteCount: undefined,
      token: undefined,
    });

    const unreachable = new NetworkError(
      "/api/v1/issues/CORE-1/artifacts/notes.md/text",
      new TypeError("Failed to fetch")
    );
    text.mockRejectedValueOnce(unreachable);
    expect(await captureUploadBase(owner, file)).toEqual({ unreadable: unreachable });

    const lapsed = new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "not signed in" });
    text.mockRejectedValueOnce(lapsed);
    expect(await captureUploadBase(owner, file)).toEqual({ unreadable: lapsed });

    const down = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
    text.mockRejectedValueOnce(down);
    expect(await captureUploadBase(owner, file)).toEqual({ unreadable: down });
  } finally {
    text.mockRestore();
  }
});

test("a repair of a document outside the Proof schema sends the count its refusal answered", async () => {
  const refusal = {
    code: "DOC_SCHEMA",
    delete_count: 2,
    error: "document is outside the Proof schema; replace the document from markdown to repair it",
  };
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(409, refusal)
  );
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    const [, input] = uploadArtifact.mock.calls[0] ?? [];
    expect(input?.precondition).toBeUndefined();
    expect(input?.delete_count).toBe(2);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("a base read Dispatch refused ends the upload with its own message and posts nothing", async () => {
  const ambiguous =
    '"notes.md" names 2 documents on this issue; use a slug: notes-md (notes.md), ' +
    "notes-md-2 (notes.md)";
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(400, { code: "ARTIFACT_REFERENCE_AMBIGUOUS", error: ambiguous })
  );
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(
      `Could not read the document this upload would replace, so nothing was uploaded. ${ambiguous}`
    );
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(screen.getByText("notes.md")).not.toBeNull();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("a refused upload tells the person the document changed, not a command to run", async () => {
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:stale-notes",
    version: 1,
    unsettled: false,
  });
  const changed = {
    code: "PRECONDITION_FAILED",
    current: { document: "sha256:live-notes", version: 2 },
    error:
      "document edit precondition failed: document changed; read the document with " +
      "`dispatch doc-read`, which prints `Document token: sha256:…`, and upload again naming " +
      'that token as `--precondition-json \'{"document":"sha256:…"}\'`',
  };
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(new ApiError(409, changed));
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("changed");
    expect(alert.textContent).not.toContain("dispatch doc-read");
    expect(alert.textContent).not.toContain("--precondition-json");
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("an upload Dispatch required a version of is told it named none, not that the document changed", async () => {
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(400, {
      code: "PRECONDITION_REQUIRED",
      error:
        'an upload replacing document "notes.md" must name the token of the version it ' +
        "replaces: read the " +
        "document with `dispatch doc-read`, which prints `Document token: sha256:…`, and " +
        'upload again naming that token as `--precondition-json \'{"document":"sha256:…"}\'`',
    })
  );
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(
      "The page could not say which text this upload replaces, and Dispatch requires it. " +
        "Open the document to see what it says now, then upload again."
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("cancel discards the staged file without uploading", async () => {
  const user = userEvent.setup();
  const uploadArtifact = spyOn(api, "uploadArtifact");
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await screen.findByText("notes.md");
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    expect(screen.queryByText("notes.md")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Upload" })).not.toBeNull();
    expect(uploadArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test.each([
  [
    "a technical",
    '"notes.md" has no token for an upload to name: send it again naming no token',
    '"notes.md" has no token for an upload to name: send it again naming no token',
  ],
  ["a long", "x".repeat(400), "x".repeat(400)],
  ["an empty", "", "Dispatch gave no reason."],
  ["a blank", "  ", "Dispatch gave no reason."],
])(
  "an upload over a document a delete took says what to do, then %s reason",
  async (_kind, refusal, said) => {
    const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
      markdown: "# Notes\n",
      token: "sha256:before-the-delete",
      version: 1,
      unsettled: false,
    });
    const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
      new ApiError(409, { code: "PRECONDITION_FAILED", error: refusal })
    );
    const view = renderHarness();

    try {
      await uploadNotes(ownerArtifactText);
      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toBe(`Choose the file again and upload it. ${said}`);
      expect(uploadArtifact).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      uploadArtifact.mockRestore();
      ownerArtifactText.mockRestore();
    }
  }
);

test("an upload refused with an empty reason still says that it failed", async () => {
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(400, { code: "ARTIFACT_INPUT", error: "" })
  );
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    expect((await screen.findByRole("alert")).textContent).toBe("Could not upload the artifact.");
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});
