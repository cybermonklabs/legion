import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a file picked in the browser's own dialog sends its input a change alone, which user-event has no form for
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { issueSummary, pictureDocument } from "../../__tests__/document-rows";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords } from "../../__tests__/held-press";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { untilAttempted } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { heldLanding, SAVED_BEFORE } from "../inbox/held-landing-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { issue, specArtifact } from "../margin/margin-fixture";
import {
  expectFocusAtError,
  openWholePage,
  pressFromKeys,
  type RereadOf,
  type WholePage,
} from "../margin/whole-page-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { watchPicturePath } from "../refs/reference-target";
import { captureUploadBase, refreshOwnerArtifacts } from "./ArtifactUpload";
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

test("while a staged file's upload is out, its Upload says so, and it and Cancel are held and a press of either does nothing", async () => {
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
    for (const words of ["Uploading…", "Cancel"]) {
      const control = screen.getByRole("button", { name: words });
      expectWords(control, { words });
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

test("while the document a pressed file would replace is still read, its Upload and Cancel are held and the file goes", async () => {
  const user = userEvent.setup();
  const base = Promise.withResolvers<never>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockReturnValue(base.promise);
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    for (const name of ["Uploading…", "Cancel"]) {
      const control = screen.getByRole("button", { name });
      expect(control).toHaveAttribute("aria-disabled", "true");
      await user.click(control);
    }
    expect(screen.getByText("notes.md")).toBeInTheDocument();
    expect(uploadArtifact).not.toHaveBeenCalled();

    await act(async () =>
      base.reject(new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }))
    );
    await waitFor(() => expect(screen.queryByText("notes.md")).not.toBeInTheDocument());
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
  } finally {
    base.reject(new Error("the row is over"));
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

test.each([
  { lost: 0, said: "first.md: This attempt was forbidden", what: "a refusal" },
  {
    lost: 1,
    said:
      "Dispatch has not confirmed the upload of first.md: it may have been stored. " +
      'Dispatch\'s last answer: "This attempt was forbidden". ' +
      "Uploading the file again is a new upload, which Dispatch may store a second time.",
    what: "a refusal after a lost answer",
  },
])(
  "$what that comes while another file is on the line is told there with its file's name, until the next file is chosen",
  async ({ lost, said }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const last = Promise.withResolvers<never>();
    const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(
      (_owner, _input, bounds) => {
        bounds?.sent?.({ method: "POST", path: "/api/v1/issues/CORE-1/artifacts" });
        return uploadArtifact.mock.calls.length > lost
          ? last.promise
          : Promise.reject(
              new NetworkError("/api/v1/issues/CORE-1/artifacts", new TypeError("Failed to fetch"))
            );
      }
    );
    const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
    );
    const view = renderHarness();
    const choose = async (name: string) => {
      const file = new File([name], name, { type: "text/markdown" });
      await user.upload(screen.getByLabelText("Upload artifact"), [file]);
      await tick(0);
      expect(screen.getByText(name)).toBeInTheDocument();
    };

    try {
      await choose("first.md");
      await user.click(screen.getByRole("button", { name: "Upload" }));
      await untilAttempted(uploadArtifact, 1);
      await tick(lost * 1_000);
      await untilAttempted(uploadArtifact, lost + 1);

      await choose("second.md");
      last.reject(refusedBeforeKey());
      await tick(0);
      expect(screen.getByRole("alert").textContent).toBe(said);
      expect(screen.getByText("second.md")).toBeInTheDocument();

      await choose("third.md");
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      expect(uploadArtifact).toHaveBeenCalledTimes(lost + 1);
    } finally {
      view.unmount();
      uploadArtifact.mockRestore();
      ownerArtifactText.mockRestore();
      realClock();
    }
  }
);

test("a summary typed for a file that was not pressed stays when a third file takes the line while the first is out", async () => {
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

    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["2"], "second.md")]);
    await user.type(await screen.findByLabelText("Summary (optional)"), "Typed meanwhile");
    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["3"], "third.md")]);
    expect(await screen.findByText("third.md")).toBeInTheDocument();
    expect(screen.getByLabelText("Summary (optional)")).toHaveValue("Typed meanwhile");
  } finally {
    uploaded.resolve(UPLOADED);
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test.each([
  { refusals: 0, what: "the first press" },
  { refusals: 1, what: "a press after a refusal" },
])(
  "a file that takes the line while $what still reads what it replaces starts with no summary",
  async ({ refusals }) => {
    const user = userEvent.setup();
    const uploadArtifact = spyOn(api, "uploadArtifact")
      .mockResolvedValue(UPLOADED)
      .mockImplementationOnce(() =>
        refusals === 0
          ? Promise.resolve(UPLOADED)
          : Promise.reject(new ApiError(400, { code: "ARTIFACT_INPUT", error: "try it again" }))
      );
    const text = { markdown: "# First\n", token: "sha256:first", unsettled: false, version: 1 };
    const read = Promise.withResolvers<typeof text>();
    const ownerArtifactText = spyOn(api, "ownerArtifactText").mockImplementation(() =>
      ownerArtifactText.mock.calls.length > refusals ? read.promise : Promise.resolve(text)
    );
    const view = renderHarness();

    try {
      const first = new File(["first"], "first.md", { type: "text/markdown" });
      await user.upload(screen.getByLabelText("Upload artifact"), [first]);
      await user.type(await screen.findByLabelText("Summary (optional)"), "Of the first");
      await user.click(screen.getByRole("button", { name: "Upload" }));
      if (refusals > 0) {
        expect((await screen.findByRole("alert")).textContent).toBe("try it again");
        await user.click(screen.getByRole("button", { name: "Upload" }));
      }
      expect(ownerArtifactText).toHaveBeenCalledTimes(refusals + 1);

      const second = new File(["second"], "second.txt", { type: "text/plain" });
      await user.upload(screen.getByLabelText("Upload artifact"), [second]);
      expect(uploadArtifact).toHaveBeenCalledTimes(refusals);
      expect(screen.getByText("second.txt")).toBeInTheDocument();
      expect(screen.getByLabelText("Summary (optional)")).toHaveValue("");

      await act(async () => read.resolve(text));
      await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(refusals + 1));
      expect(uploadArtifact.mock.calls.at(-1)?.[1]).toMatchObject({
        file: first,
        summary: "Of the first",
      });
    } finally {
      read.resolve(text);
      view.unmount();
      uploadArtifact.mockRestore();
      ownerArtifactText.mockRestore();
    }
  }
);

test("after a delete took the document, the line says to press Upload again, and that sends the file with its summary", async () => {
  const user = userEvent.setup();
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockRejectedValueOnce(new ApiError(409, { code: "PRECONDITION_FAILED", error: "it is gone" }))
    .mockResolvedValue(UPLOADED);
  const ownerArtifactText = spyOn(api, "ownerArtifactText")
    .mockResolvedValueOnce({
      markdown: "# Notes\n",
      token: "sha256:before-the-delete",
      unsettled: false,
      version: 1,
    })
    .mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
    );
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await user.type(await screen.findByLabelText("Summary (optional)"), "First draft");
    await user.click(screen.getByRole("button", { name: "Upload" }));
    expect((await screen.findByRole("alert")).textContent).toBe("Press Upload again. it is gone");
    expect(screen.getByLabelText("Summary (optional)")).toHaveValue("First draft");

    await user.click(screen.getByRole("button", { name: "Upload" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(2));
    const [first, again] = uploadArtifact.mock.calls.map(([, input]) => input);
    expect(first).toMatchObject({ precondition: { document: "sha256:before-the-delete" } });
    expect(again).toMatchObject({ file, summary: "First draft" });
    expect(again).not.toHaveProperty("precondition");
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("after a refusal Upload has its own words again, and the summary stays when another file is chosen", async () => {
  const user = userEvent.setup();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(413, { code: "TOO_LARGE", error: "the file is too large" })
  );
  const view = renderHarness();

  try {
    const input = screen.getByLabelText("Upload artifact");
    await user.upload(input, [new File(["bytes"], "large.bin")]);
    await user.type(await screen.findByLabelText("Summary (optional)"), "First draft");
    const press = screen.getByRole("button", { name: "Upload" });
    await user.click(press);
    expect((await screen.findByRole("alert")).textContent).toBe("the file is too large");
    expectWords(press, { words: "Upload" });

    await user.upload(input, [new File(["b"], "small.bin")]);
    expect(await screen.findByText("small.bin")).toBeInTheDocument();
    expect(screen.getByLabelText("Summary (optional)")).toHaveValue("First draft");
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

test("a chosen file in a project, saved before while New document's form holds a title, hands the focus past New document, whose press would drop the title, when Dispatch refuses the documents' read after it", async () => {
  const user = userEvent.setup();
  const whole = openWholePage("a project's Documents");
  const landing = heldLanding(() => whole.holdRereads("artifacts"), SAVED_BEFORE);
  const writes = [
    spyOn(api, "ownerArtifactText").mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
    ),
    spyOn(api, "uploadArtifact").mockImplementation(() => landing.answer(UPLOADED)),
  ];
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await user.click(await screen.findByRole("button", { name: "New document" }));
    await user.type(await screen.findByRole("textbox", { name: "Title" }), "Runbook");
    await LIST_PRESSES["a chosen file"](user);
    await landing.land();
    await whole.refuseRereads(404);
    await expectFocusAtError("a project's Documents", "artifacts", 404);
    await user.keyboard("{Enter}");
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveValue("Runbook");
  } finally {
    whole.restore();
    stopFocusFixup();
    for (const write of writes) write.mockRestore();
  }
});

test.each([
  ["a chosen file", "answered"],
  ["a chosen file", "saved before"],
  ["New document's Create", "saved before"],
  ["New document's Title", "saved before"],
] as const)(
  "%s in a project, %s, hands the focus to the error's place when Dispatch refuses the documents' read after it",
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
    await expectFocusAtError(page, of, 404);
  } finally {
    whole.restore();
    stopFocusFixup();
    for (const write of writes) write.mockRestore();
  }
}

test("an upload over a document a delete took says that Dispatch gave no reason, where the reason is blank", async () => {
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:before-the-delete",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(409, { code: "PRECONDITION_FAILED", error: "  " })
  );
  const view = renderHarness();

  try {
    await uploadNotes(ownerArtifactText);
    expect((await screen.findByRole("alert")).textContent).toBe(
      "Press Upload again. Dispatch gave no reason."
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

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

test("a picture that names the file of an upload has its address once the upload answers, also where the page read the issue before", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
  const reported: (string | undefined)[] = [];
  const stop = watchPicturePath(
    queryClient,
    { key: "CORE-1", kind: "artifact", slug: "shot-png", version: 1 },
    (path) => reported.push(path)
  );
  try {
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(reported.at(-1)).toBeUndefined();
    getIssueSummary.mockResolvedValue(issueSummary([pictureDocument("shot-png")]));

    await refreshOwnerArtifacts(queryClient, { issue: "CORE-1" });

    expect(reported.at(-1)).toBe("/api/v2/artifacts/artifact-shot-png/versions/1");
  } finally {
    stop();
    queryClient.clear();
    getIssueSummary.mockRestore();
  }
});
