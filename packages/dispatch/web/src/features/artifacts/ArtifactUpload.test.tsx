import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: a file picked in the browser's own dialog sends its input a change alone, which user-event has no form for
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { ApiError, api, NetworkError } from "../../api/client";
import type { Artifact } from "../../api/types";
import { heldLanding, SAVED_BEFORE } from "../inbox/held-landing-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { issue, specArtifact } from "../margin/margin-fixture";
import {
  errorControlOf,
  focusAt,
  openWholePage,
  pressFromKeys,
  type RereadOf,
  type WholePage,
} from "../margin/whole-page-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { captureUploadBase } from "./ArtifactUpload";
import { renderHarness, UPLOADED } from "./artifact-upload-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(409, {
      code: "PRECONDITION_FAILED",
      error:
        "document edit precondition failed: document changed; read the document with " +
        "`dispatch doc-read`, which prints `Document token: sha256:…`, and upload again naming " +
        'that token as `--precondition-json \'{"document":"sha256:…"}\'`',
    })
  );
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

async function chooseFile(): Promise<void> {
  await act(async () => {
    fireEvent.change(screen.getByLabelText("Upload artifact"), {
      target: { files: [new File(["png"], "photo.png", { type: "image/png" })] },
    });
  });
  await afterFrameAndTasks();
}

const LIST_PRESSES = {
  "Delete on a row": async (user) => {
    const row = await screen.findByTestId("artifact-notes");
    await pressFromKeys(user, within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete notes.md?" });
    await pressFromKeys(user, within(dialog).getByRole("button", { name: "Delete" }));
  },
  "New document's Create": async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: "New document" }));
    await user.type(await screen.findByRole("textbox", { name: "Title" }), "Runbook");
    await pressFromKeys(user, screen.getByRole("button", { name: "Create" }));
  },
  "New document's Title": async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: "New document" }));
    await user.type(await screen.findByRole("textbox", { name: "Title" }), "Runbook{Enter}");
  },
  "a chosen file": async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: /Choose file/ }));
    await chooseFile();
  },
  "a staged file's Upload": async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: "Upload" }));
    await chooseFile();
    await screen.findByRole("textbox", { name: "Summary (optional)" });
    await pressFromKeys(user, screen.getByRole("button", { name: "Upload" }));
  },
} satisfies Record<string, (user: UserEvent) => Promise<void>>;

test.each([
  ["a staged file's Upload", "answered", "artifacts"],
  ["a staged file's Upload", "answered", "page"],
  ["a staged file's Upload", "answered", "page and artifacts"],
  ["a staged file's Upload", "saved before", "page and artifacts"],
  ["New document's Create", "answered", "page"],
  ["New document's Create", "saved before", "artifacts"],
  ["New document's Create", "saved before", "page"],
  ["New document's Title", "answered", "page"],
  ["New document's Title", "saved before", "artifacts"],
  ["New document's Title", "saved before", "page"],
  ["Delete on a row", "answered", "artifacts"],
  ["Delete on a row", "answered", "page"],
  ["Delete on a row", "answered", "page and artifacts"],
] as const)(
  "%s on an issue, %s, hands the focus to the error's control when Dispatch refuses the read of the %s after it",
  (control, end, of) => expectListPressKept("the old issue page", control, end, of)
);

test.each([
  ["a chosen file", "answered"],
  ["a chosen file", "saved before"],
  ["New document's Create", "saved before"],
  ["New document's Title", "saved before"],
] as const)(
  "%s in a project, %s, hands the focus to the error's Retry when Dispatch refuses the documents' read after it",
  (control, end) => expectListPressKept("a project's Documents", control, end, "artifacts")
);

async function expectListPressKept(
  page: WholePage,
  control: keyof typeof LIST_PRESSES,
  end: "answered" | "saved before",
  of: RereadOf
): Promise<void> {
  const user = userEvent.setup();
  const notes: Artifact = {
    ...specArtifact,
    id: "artifact-2",
    name: "notes.md",
    primary: false,
    slug: "notes",
  };
  const whole = openWholePage(page, {
    ...(page === "the old issue page" ? { address: "/issues/CORE-1/artifacts" } : {}),
    of: { ...issue, artifacts: [specArtifact, notes] },
  });
  const landing = heldLanding(
    () => whole.holdRereads(of),
    end === "saved before" ? SAVED_BEFORE : undefined
  );
  const writes = [
    spyOn(api, "ownerArtifactText").mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
    ),
    spyOn(api, "uploadArtifact").mockImplementation(() => landing.answer(UPLOADED)),
    spyOn(api, "deleteArtifact").mockImplementation(() => landing.answer(undefined)),
  ];
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await LIST_PRESSES[control](user);
    await landing.land();
    await whole.refuseRereads(404);
    const error = await errorControlOf(page, of, 404);
    await afterFrameAndTasks();
    expect(focusAt(error, "the error's control")).toBe("the error's control");
  } finally {
    whole.restore();
    stopFocusFixup();
    for (const write of writes) write.mockRestore();
  }
}
