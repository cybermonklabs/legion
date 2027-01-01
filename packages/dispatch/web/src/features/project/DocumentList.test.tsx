import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the form's own submit, and for the change a file dialog opened by a key makes, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { disarm, pressArms } from "../../__tests__/armed-press";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { untilUploadRefused, uploadLostThenRefused } from "../../__tests__/refused-before-key";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Artifact, ArtifactUploadResponse, ArtifactV2 } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DocumentList } from "./DocumentList";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function document(overrides: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: null,
    kind: "doc",
    name: "Design notes",
    primary: false,
    project: "CORE",
    ref_key: "CORE/design-notes",
    session_id: null,
    slug: "design-notes",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-10T00:05:00Z",
        named: false,
        number: 1,
        summary: null,
      },
    ],
    ...overrides,
  };
}

function summary(overrides: Partial<ArtifactV2> = {}): ArtifactV2 {
  const { versions, ...artifact } = document();
  return {
    ...artifact,
    latest_version: 1,
    latest_version_at: "2026-09-10T00:05:00Z",
    latest_version_size: null,
    version_count: versions?.length ?? 0,
    unsettled: null,
    ...overrides,
  };
}

function Location() {
  return <output data-testid="location">{useLocation().pathname}</output>;
}

function uploadResponse() {
  const artifact = document();
  const version = artifact.versions?.at(0);
  if (version === undefined) {
    throw new Error("document fixture requires a version");
  }
  return { artifact, version };
}

function renderList(artifacts: ArtifactV2[]) {
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockImplementation(
    async (_key, query) => {
      const offset = query.offset ?? 0;
      const limit = query.limit ?? 50;
      return {
        items: artifacts.slice(offset, offset + limit),
        limit,
        offset,
        total: artifacts.length,
      };
    }
  );
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <main>
          <DocumentList project="CORE" />
        </main>
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { listProjectArtifacts, queryClient, view };
}

test("Documents reads every project page and links a document to its project page", async () => {
  const documents = [
    ...Array.from({ length: 200 }, (_, index) =>
      summary({ id: `other-${index}`, slug: `other-${index}`, name: `Other ${index}` })
    ),
    summary({
      approval: { state: "approved", latest_version: 2, version: 2, carries_version: null },
      latest_version: 2,
      latest_version_at: "2026-09-11T00:05:00Z",
      version_count: 2,
    }),
  ];
  const { listProjectArtifacts, view } = renderList(documents);

  try {
    const unlinked = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(unlinked).toHaveTextContent("doc");
    expect(unlinked.querySelector("time")).not.toBeNull();
    expect(unlinked.querySelector("time")).toHaveAttribute("dateTime", "2026-09-11T00:05:00Z");
    expect(unlinked).toHaveTextContent("Approved");
    expect(screen.getAllByRole("listitem").map((row) => row.getAttribute("aria-label"))).toEqual([
      ...Array.from({ length: 200 }, (_, index) => `Other ${index}`),
      "Design notes",
    ]);
    expect(screen.getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes"
    );
    expect(listProjectArtifacts.mock.calls).toEqual([
      ["CORE", { issue: "none", limit: 200, offset: 0 }],
      ["CORE", { issue: "none", limit: 200, offset: 199 }],
    ]);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("a document's row names its latest version's stored size", async () => {
  const { listProjectArtifacts, view } = renderList([
    summary({ latest_version: 2, version_count: 2, latest_version_size: 1_048_475 }),
  ]);

  try {
    const row = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(row).toHaveTextContent("1023.9 KB");
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("a document without a latest version uses its creation time and omits a size", async () => {
  const { listProjectArtifacts, view } = renderList([
    summary({
      latest_version: null,
      latest_version_at: null,
      latest_version_size: null,
      version_count: 0,
    }),
  ]);
  try {
    const row = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(row.querySelector("time")).toHaveAttribute("dateTime", "2026-09-10T00:00:00Z");
    expect(row).not.toHaveTextContent(" · ");
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("New document makes an empty document and opens its document page", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await screen.findByText("No documents yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() =>
      expect(uploadArtifact).toHaveBeenCalledWith(
        { project: "CORE" },
        { name: "Design notes" },
        keyedAttempt
      )
    );
    expect(screen.getByTestId("location").textContent).toBe(
      "/projects/CORE/documents/design-notes"
    );
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document by the keyboard: Enter puts the focus in Title, and Cancel gives it back", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  try {
    const opener = await screen.findByRole("button", { name: "New document" });
    act(() => opener.focus());
    expect(await pressArms(() => user.keyboard("{Enter}"))).toBe(true);
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();
    expect(opener).not.toBeInTheDocument();
    act(() => screen.getByRole("button", { name: "Cancel" }).focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "New document" })).toHaveFocus();
  } finally {
    disarm();
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("New document answered KEY_COMMITTED closes the form, says it was made, and a second press sends nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, view } = renderList([]);
  const lostUpload = Promise.withResolvers<never>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(lostUpload.promise);

  try {
    await screen.findByText("No documents yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await act(async () => {
      lostUpload.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
    });

    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "Document Design notes was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    expect(screen.queryByRole("form", { name: "New document" })).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByTestId("location").textContent).toBe("/");
    await waitFor(() => expect(listProjectArtifacts.mock.calls.length).toBeGreaterThan(1));

    await user.click(screen.getByRole("button", { name: "New document" }));
    expect(screen.getByRole<HTMLInputElement>("textbox", { name: "Title" }).value).toBe("");
    // An empty form submitted on its own, which no control of it offers: Create is disabled.
    fireEvent.submit(screen.getByRole("form", { name: "New document" }));
    await tick(20);
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document refuses a title the project already holds, as a name and as a slug", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([summary()]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await screen.findByText("Design notes");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    const error = await screen.findByRole("alert");
    expect(error).toHaveTextContent(
      "A document on this project already holds that title: Design notes."
    );

    await user.clear(screen.getByRole("textbox", { name: "Title" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("design-notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "A document on this project already holds that title: Design notes."
    );
    expect(uploadArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("a New document over a title Dispatch holds reads the blank write's refusal", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const refusal =
    '"Design notes" names artifact design-notes (Design notes), which exists; a write with no ' +
    "content makes no document and writes no version: edit it with dispatch doc-edit, or give " +
    "the new document another name";
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(400, { code: "ARTIFACT_INPUT", error: refusal })
  );

  try {
    await screen.findByText("No documents yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    const error = await screen.findByRole("alert");
    expect(error.textContent).toBe(refusal);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("a New document the reader stopped says what pressing Create again does", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, queryClient, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new NetworkError("/api/v1/projects/CORE/artifacts", new TypeError("Failed to fetch"))
  );

  try {
    await tick(0);
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await stopTheLateWrite(queryClient);

    expect(screen.getByRole("alert").textContent).toBe(
      "Dispatch has not confirmed the document “Design notes”: it may have been made. Press Create again: if it was, Dispatch says that title is taken and the list shows the document."
    );
    expect(screen.getByRole("form", { name: "New document" })).toBeInTheDocument();
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
    realClock();
  }
});

test("Create pressed again with the title a stopped create carried goes under a key of its own", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, queryClient, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new NetworkError("/api/v1/projects/CORE/artifacts", new TypeError("Failed to fetch"))
  );

  try {
    await tick(0);
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await stopTheLateWrite(queryClient);
    const stoppedKey = uploadArtifact.mock.calls[0]?.[2]?.key;
    const stopped = uploadArtifact.mock.calls.length;

    const made = Promise.withResolvers<ArtifactUploadResponse>();
    uploadArtifact.mockReturnValue(made.promise);
    await user.click(screen.getByRole("button", { name: "Create" }));
    await act(async () => {
      made.resolve(uploadResponse());
    });
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const again = uploadArtifact.mock.calls.at(-1);
    expect(again?.[1]).toEqual({ name: "Design notes" });
    expect(again?.[2]?.key).not.toBe(stoppedKey);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
    realClock();
  }
});

test("Choose file keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([summary()]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const choose = await screen.findByRole("button", { name: /Choose file/ });
    const input = screen.getByLabelText("Upload artifact");
    const files = [new File(["png"], "photo.png", { type: "image/png" })];
    input.addEventListener("click", () => fireEvent.change(input, { target: { files } }), {
      once: true,
    });
    listProjectArtifacts.mockRejectedValue(noAnswer());
    act(() => choose.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not refresh the documents. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("the documents", choose, "Choose file");
  } finally {
    view.unmount();
    stopFixup();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("Choose file hands the focus to the error's Retry when Dispatch refuses the read after it", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([summary()]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const choose = await screen.findByRole("button", { name: /Choose file/ });
    const input = screen.getByLabelText("Upload artifact");
    const files = [new File(["png"], "photo.png", { type: "image/png" })];
    input.addEventListener("click", () => fireEvent.change(input, { target: { files } }), {
      once: true,
    });
    listProjectArtifacts.mockRejectedValue(refusal());
    act(() => choose.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not load documents.");
    await afterFrameAndTasks();
    expectReplaced("Could not load documents.");
  } finally {
    view.unmount();
    stopFixup();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("a file is uploaded as it is chosen, with the summary typed before it, which goes once it is stored", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await user.type(await screen.findByLabelText("Summary (optional)"), "First draft");
    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["b"], "data.bin")]);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]?.[1].summary).toBe("First draft");
    await waitFor(() => expect(screen.getByLabelText("Summary (optional)")).toHaveValue(""));
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    listProjectArtifacts.mockRestore();
  }
});

test("a failed upload starts with the name of its file", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockRejectedValueOnce(new ApiError(413, { code: "TOO_LARGE", error: "the file is too large" }))
    .mockRejectedValueOnce(new ApiError(409, { code: "PRECONDITION_FAILED", error: "it is gone" }));

  try {
    const input = await screen.findByLabelText("Upload artifact");
    await user.upload(input, [new File(["b"], "data.bin")]);
    expect((await screen.findByRole("alert")).textContent).toBe("data.bin: the file is too large");
    await user.upload(input, [new File(["b"], "notes.bin")]);
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe(
        "notes.bin: Upload the file again. it is gone"
      )
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    listProjectArtifacts.mockRestore();
  }
});

const UNAVAILABLE = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

const LIST_LINE = "Could not refresh the documents. Showing what was last loaded.";

function retryOfList(): HTMLElement {
  const line = screen.getByText(LIST_LINE).closest<HTMLElement>("[role=alert]");
  if (line === null) throw new Error("the failed read of the list is no alert");
  return within(line).getByRole("button", { name: "Retry" });
}

test("an upload in doubt keeps its message and the documents while the read of the list is refused, and the list's Retry reads them again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, view } = renderList([summary()]);
  const uploadArtifact = uploadLostThenRefused("/api/v1/projects/CORE/artifacts");
  const doubt = () => screen.getByText(/^Dispatch has not confirmed the upload of data.bin/);

  try {
    await tick(0);
    listProjectArtifacts.mockRejectedValue(UNAVAILABLE);
    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["b"], "data.bin")]);
    await untilUploadRefused(uploadArtifact);

    expect(doubt()).toHaveAttribute("role", "alert");
    expect(doubt().textContent).toBe(
      'Dispatch has not confirmed the upload of data.bin: it may have been stored. Dispatch\'s last answer: "This attempt was forbidden". Uploading the file again is a new upload, which Dispatch may store a second time.'
    );
    expect(screen.getByRole("listitem", { name: /Design notes/ })).toBeInTheDocument();

    listProjectArtifacts.mockResolvedValue({
      items: [summary({ id: "artifact-2", name: "data.bin", slug: "data-bin" })],
      limit: 200,
      offset: 0,
      total: 1,
    });
    await user.click(retryOfList());
    await tick(0);
    expect(screen.getByRole("listitem", { name: /data\.bin/ })).toBeInTheDocument();
    expect(screen.queryByText(LIST_LINE)).not.toBeInTheDocument();
    expect(doubt()).toBeInTheDocument();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    listProjectArtifacts.mockRestore();
    realClock();
  }
});

test("a press on the upload zone opens one chooser and leaves the focus on Choose file, where Enter opens it again", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const opened = spyOn(HTMLInputElement.prototype, "click").mockImplementation(() => {});

  try {
    const choose = await screen.findByRole("button", { name: "Choose file" });
    expect(screen.queryAllByRole("button", { name: /Drop a file here/ })).toEqual([]);

    await user.click(screen.getByText("Drop a file here, or choose one to upload."));
    expect(opened).toHaveBeenCalledTimes(1);
    expect(choose).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(opened).toHaveBeenCalledTimes(2);

    await user.click(choose);
    expect(opened).toHaveBeenCalledTimes(3);
  } finally {
    opened.mockRestore();
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});
