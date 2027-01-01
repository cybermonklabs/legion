import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the pastes below carry a file, which user-event has no form for
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { expectWords } from "../../__tests__/held-press";
import { untilUploadRefused, uploadLostThenRefused } from "../../__tests__/refused-before-key";
import { stopTheLateWrite, untilAttempted } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { appendToDraft } from "../../lib/textarea-edit";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import {
  ArtifactDropZone,
  type ArtifactUpload,
  ArtifactUploadRow,
  DraftUploadStatus,
  useArtifactUpload,
  useDraftUpload,
} from "./ArtifactUpload";
import { renderHarness, renderWith, UPLOADED } from "./artifact-upload-fixture";
import { SUMMARY_HELD_TEXT } from "./upload-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const CHANGED_UNDER_IT = {
  code: "PRECONDITION_FAILED",
  current: { document: "sha256:live", version: 2 },
  error: "document changed",
};

function DraftHarness(): ReactNode {
  const [draft, setDraft] = useState("");
  const upload = useDraftUpload((text) => setDraft((current) => appendToDraft(current, text)));
  return (
    <>
      <div data-testid="draft" onPaste={(event) => upload.paste(event, { issue: "CORE-1" })}>
        {draft}
      </div>
      <DraftUploadStatus upload={upload} />
    </>
  );
}

test("a second attempt under one key sends the base the first did and takes the first's answer", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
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
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockRejectedValueOnce(
      new ApiError(409, { code: "KEY_IN_FLIGHT", error: "the first attempt is running" }, 1_000)
    )
    .mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await tick(2_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(2);
    expect(ownerArtifactText).toHaveBeenCalledTimes(1);
    const [first, second] = uploadArtifact.mock.calls;
    expect(first?.[1].precondition).toEqual({ document: "sha256:chosen" });
    expect(second?.[1].precondition).toEqual({ document: "sha256:chosen" });
    expect([first?.[1].delete_count, second?.[1].delete_count]).toEqual([1, 1]);
    expect(second?.[2].key).toBe(first?.[2].key);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByText("notes.md")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("pressing Upload again after a refusal reads the base again, under a key of its own", async () => {
  const user = userEvent.setup();
  const ownerArtifactText = spyOn(api, "ownerArtifactText")
    .mockResolvedValueOnce({
      delete_count: 1,
      markdown: "# Notes\n",
      token: "sha256:stale",
      version: 1,
      unsettled: false,
    })
    .mockResolvedValue({
      delete_count: 2,
      markdown: "# Notes\n",
      token: "sha256:now",
      version: 2,
      unsettled: false,
    });
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockRejectedValueOnce(new ApiError(409, CHANGED_UNDER_IT))
    .mockResolvedValue(UPLOADED);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await screen.findByText("notes.md");
    await waitFor(() => expect(ownerArtifactText).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await screen.findByRole("alert");

    await user.click(screen.getByRole("button", { name: "Upload" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(2));
    expect(ownerArtifactText).toHaveBeenCalledTimes(2);
    const [first, second] = uploadArtifact.mock.calls;
    expect(first?.[1].precondition).toEqual({ document: "sha256:stale" });
    expect(second?.[1].precondition).toEqual({ document: "sha256:now" });
    expect([first?.[1].delete_count, second?.[1].delete_count]).toEqual([1, 2]);
    expect(second?.[2].key).not.toBe(first?.[2].key);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

const unreachable = new NetworkError(
  "/api/v1/issues/CORE-1/artifacts",
  new TypeError("Failed to fetch")
);

function expectTheStoppedPressAgain(
  uploadArtifact: Mock<typeof api.uploadArtifact>,
  ownerArtifactText: Mock<typeof api.ownerArtifactText>,
  stopped: number
): void {
  expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
  const first = uploadArtifact.mock.calls[0];
  const again = uploadArtifact.mock.calls.at(-1);
  expect(again?.[1].precondition).toEqual({ document: "sha256:chosen" });
  expect(again?.[1].delete_count).toBe(1);
  expect(again?.[2].key).toBe(first?.[2].key);
  expect(ownerArtifactText).toHaveBeenCalledTimes(1);
}

test("pressing Upload again after a stopped press sends that press's base under its key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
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
      token: "sha256:stored",
      version: 2,
      unsettled: false,
    });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(view.queryClient);
    expect(screen.getByRole("alert")).not.toBeNull();
    const stopped = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expectTheStoppedPressAgain(uploadArtifact, ownerArtifactText, stopped);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("pressing Upload again after a stopped press sends that press's summary, not the field's", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.type(screen.getByLabelText("Summary (optional)"), "First draft");
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await user.clear(screen.getByLabelText("Summary (optional)"));
    await user.type(screen.getByLabelText("Summary (optional)"), "Second thoughts");
    await stopTheLateWrite(view.queryClient);
    const stopped = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const first = uploadArtifact.mock.calls[0];
    const again = uploadArtifact.mock.calls.at(-1);
    expect(first?.[1].summary).toBe("First draft");
    expect(again?.[2].key).toBe(first?.[2].key);
    expect(again?.[1]).toEqual(first?.[1]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("a stopped press holds the summary field at its own summary, the Tab key passes it by, and Upload sends that", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.type(screen.getByLabelText("Summary (optional)"), "First draft");
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(view.queryClient);
    const stopped = uploadArtifact.mock.calls.length;

    const summary = screen.getByLabelText("Summary (optional)");
    expect(summary).toHaveValue("First draft");
    expect(summary).toHaveAttribute("aria-disabled", "true");
    expect(summary).toHaveAttribute("readonly");
    expect(summary).toHaveAccessibleDescription(SUMMARY_HELD_TEXT);
    const press = screen.getByRole("button", { name: "Upload" });
    act(() => press.focus());
    await user.tab({ shift: true });
    expect(press).not.toHaveFocus();
    expect(summary).not.toHaveFocus();
    await user.type(summary, " changed");
    expect(summary).toHaveFocus();
    expect(summary).toHaveValue("First draft");

    uploadArtifact.mockResolvedValue(UPLOADED);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const first = uploadArtifact.mock.calls[0];
    const again = uploadArtifact.mock.calls.at(-1);
    expect(again?.[1].summary).toBe("First draft");
    expect(again?.[2].key).toBe(first?.[2].key);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

function HandedHarness({ hand }: { hand: (upload: ArtifactUpload) => void }): ReactNode {
  const upload = useArtifactUpload({ issue: "CORE-1" });
  hand(upload);
  return (
    <ArtifactDropZone upload={upload}>
      <ArtifactUploadRow upload={upload} />
    </ArtifactDropZone>
  );
}

test("pressing Upload again after a stopped press sends that press's summary, whatever the field says as it goes", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  let upload: ArtifactUpload | undefined;
  const view = renderWith(
    <HandedHarness
      hand={(drawn) => {
        upload = drawn;
      }}
    />
  );

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.type(screen.getByLabelText("Summary (optional)"), "First draft");
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(view.queryClient);
    const stopped = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    act(() => {
      upload?.confirm();
      upload?.setSummary("Second thoughts");
    });
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const first = uploadArtifact.mock.calls[0];
    const again = uploadArtifact.mock.calls.at(-1);
    expect(first?.[1].summary).toBe("First draft");
    expect(again?.[1].summary).toBe("First draft");
    expect(again?.[2].key).toBe(first?.[2].key);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

function NamedHarness({ name }: { name: string }): ReactNode {
  const upload = useArtifactUpload({ issue: "CORE-1" }, { name });
  return (
    <ArtifactDropZone upload={upload}>
      <ArtifactUploadRow upload={upload} />
    </ArtifactDropZone>
  );
}

test("pressing Upload again after a stopped press sends the name that press sent, not the new one", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderWith(<NamedHarness name="Launch notes" />);

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(view.queryClient);
    const stopped = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    view.rerender(
      <QueryClientProvider client={view.queryClient}>
        <NamedHarness name="Release notes" />
      </QueryClientProvider>
    );
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const first = uploadArtifact.mock.calls[0];
    const again = uploadArtifact.mock.calls.at(-1);
    expect(first?.[1].name).toBe("Launch notes");
    expect(again?.[2].key).toBe(first?.[2].key);
    expect(again?.[1]).toEqual(first?.[1]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

function fileSent(input: Parameters<typeof api.uploadArtifact>[1] | undefined): Blob | undefined {
  return input !== undefined && "file" in input ? input.file : undefined;
}

test("a press of another file after a stopped press goes under a key of its own", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    const other = new File(["other words"], "notes.md", { type: "text/markdown" });
    expect(JSON.stringify({ base: { token: "sha256:chosen" }, file })).toBe(
      JSON.stringify({ base: { token: "sha256:chosen" }, file: other })
    );

    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(view.queryClient);
    const stopped = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    await user.upload(screen.getByLabelText("Upload artifact"), [other]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const first = uploadArtifact.mock.calls[0];
    const second = uploadArtifact.mock.calls.at(-1);
    expect(fileSent(second?.[1])).toBe(other);
    expect(second?.[2].key).not.toBe(first?.[2].key);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("a press made again from the form goes out under its own key and is told the document changed", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(view.queryClient);
    const stopped = uploadArtifact.mock.calls.length;

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    uploadArtifact.mockRejectedValue(new ApiError(409, CHANGED_UNDER_IT));
    const afresh = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [afresh]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const first = uploadArtifact.mock.calls[0];
    const second = uploadArtifact.mock.calls.at(-1);
    expect(fileSent(second?.[1])).toBe(afresh);
    expect(second?.[2].key).not.toBe(first?.[2].key);
    expect(screen.getByRole("alert").textContent).toBe(
      "This document changed while you were uploading it. Open it to see what it says now, " +
        "then upload again."
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("a draft's Retry after a stopped upload sends that press's base under its key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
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
      token: "sha256:stored",
      version: 2,
      unsettled: false,
    });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderWith(<DraftHarness />);

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    // user-event's paste carries text, never the file this field uploads.
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [file] } });
    await untilAttempted(uploadArtifact, 1);
    await tick(1_000);
    await stopTheLateWrite(view.queryClient);
    const stopped = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expectTheStoppedPressAgain(uploadArtifact, ownerArtifactText, stopped);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("a draft's Retry pressed while the document the file would replace is still read keeps the focus in the page as it goes", async () => {
  jest.useFakeTimers();
  const missing = new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" });
  const base = Promise.withResolvers<never>();
  const ownerArtifactText = spyOn(api, "ownerArtifactText")
    .mockRejectedValueOnce(missing)
    .mockReturnValue(base.promise);
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockRejectedValueOnce(new ApiError(400, { code: "BAD_REQUEST", error: "refused" }))
    .mockResolvedValue(UPLOADED);
  const view = renderWith(
    <main>
      <DraftHarness />
    </main>
  );

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    // user-event's paste carries text, never the file this field uploads.
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [file] } });
    await untilAttempted(uploadArtifact, 1);
    await tick(100);
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userOnFakeClock().keyboard("{Enter}");
    await tick(1_000, 100);
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
    expect(retry).toHaveFocus();

    await act(async () => base.reject(missing));
    await tick(100);
    expect(uploadArtifact).toHaveBeenCalledTimes(2);
    expect(retry).not.toBeInTheDocument();
    expect(screen.getByRole("main")).toHaveFocus();
  } finally {
    base.reject(new Error("the row is over"));
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

// If this test fails because it is brittle, delete it.
test("an upload the reader stopped says what Upload does, staged and let go", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(view.queryClient);
    expect(screen.getByRole("alert").textContent).toBe(
      stoppedWriteNote("the upload", "stored", {
        again: "Upload",
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("alert").textContent).toBe(
      stoppedWriteNote("the upload of notes.md", "stored", {
        anew: "Uploading the file again is a new upload, which Dispatch may store a second time.",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

// If this test fails because it is brittle, delete it.
test("a draft's upload the reader stopped says Retry makes it again, not that it failed", async () => {
  jest.useFakeTimers();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderWith(<DraftHarness />);

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    // user-event's paste carries text, never the file this field uploads.
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [file] } });
    await untilAttempted(uploadArtifact, 1);
    await tick(1_000);
    await stopTheLateWrite(view.queryClient);

    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the upload", "stored", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test.each([
  { drawn: true, name: "is still drawn is said there alone", rows: [] },
  {
    drawn: false,
    name: "has left is said in Pending changes",
    rows: [
      {
        label: "Upload of chart.png",
        refusal: { message: "the file is too large" },
        status: "refused",
      },
    ],
  },
])("a draft's upload that Dispatch refuses while its box $name", async ({ drawn, rows }) => {
  const refused = Promise.withResolvers<never>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(refused.promise);
  const view = renderWith(<DraftHarness />);
  try {
    fireEvent.paste(screen.getByTestId("draft"), {
      clipboardData: { files: [new File(["b"], "chart.png")] },
    });
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    if (!drawn) view.rerender(null);
    await act(async () => {
      refused.reject(new ApiError(413, { code: "TOO_LARGE", error: "the file is too large" }));
    });
    expect(writesOf(view.queryClient).rows()).toMatchObject(rows);
    expect(screen.queryAllByRole("alert")).toHaveLength(drawn ? 1 : 0);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("an upload whose box is gone and whose document changed since stays in Pending changes with no Retry, and says what to do", async () => {
  const refused = Promise.withResolvers<never>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(refused.promise);
  const view = renderWith(<DraftHarness />);
  try {
    fireEvent.paste(screen.getByTestId("draft"), {
      clipboardData: { files: [new File(["b"], "chart.png")] },
    });
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    view.rerender(
      <QueryClientProvider client={view.queryClient}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    await act(async () => refused.reject(new ApiError(409, CHANGED_UNDER_IT)));
    const row = within(screen.getByTestId("pending-writes")).getByRole("listitem");
    expect(row.textContent).toStartWith(
      "Not saved: Upload of chart.png — the version it replaces is no longer the current one. Read what is there now, then make this change again."
    );
    expect(within(row).getAllByRole("button")).toEqual([
      within(row).getByRole("button", { name: "Discard" }),
    ]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("a draft's Retry with two presses stopped sends the file whose refusal it shows", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(unreachable);
  const view = renderWith(<DraftHarness />);

  try {
    const notes = new File(["content"], "notes.md", { type: "text/markdown" });
    // their text as well as in their files.
    const chart = new File(["bytes"], "chart.png", { type: "image/png" });
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [notes, chart] } });
    await untilAttempted(uploadArtifact, 2);
    await tick(1_000);
    await tick(SEND_DEADLINE_MS + 1_000);
    await tick(SEND_DEADLINE_MS + 1_000);
    const rows = writesOf(view.queryClient).rows();
    expect(rows.map((row) => row.status)).toEqual(["late", "late"]);
    act(() => {
      writesOf(view.queryClient).stop(rows[1]?.id ?? 0);
    });
    await tick(60_000);
    act(() => {
      writesOf(view.queryClient).stop(rows[0]?.id ?? 0);
    });
    await tick(60_000);
    const key = uploadArtifact.mock.calls.find((call) => fileSent(call[1]) === chart)?.[2].key;
    const stopped = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const again = uploadArtifact.mock.calls.at(-1);
    expect(fileSent(again?.[1])).toBe(chart);
    expect(again?.[2].key).toBe(key);
    expect(again?.[1].precondition).toBeUndefined();
    expect(ownerArtifactText).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("a draft's Retry after Dispatch's refusal sends that file and leaves the stopped press alone", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockResolvedValue({
    markdown: "# Notes\n",
    token: "sha256:chosen",
    version: 1,
    unsettled: false,
  });
  const notes = new File(["content"], "notes.md", { type: "text/markdown" });
  const chart = new File(["bytes"], "chart.png", { type: "image/png" });
  const tooLarge = new ApiError(413, {
    code: "ARTIFACT_TOO_LARGE",
    error: "the file is larger than the 25 MB an upload may be",
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation((_owner, input) =>
    Promise.reject(fileSent(input) === chart ? tooLarge : unreachable)
  );
  const view = renderWith(<DraftHarness />);

  try {
    // user-event's paste carries text, never the files this field uploads.
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [notes, chart] } });
    await untilAttempted(uploadArtifact, 2);
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain(tooLarge.message));
    await stopTheLateWrite(view.queryClient);
    expect(screen.getByRole("alert").textContent).toContain(tooLarge.message);
    const notesKey = uploadArtifact.mock.calls.find((call) => fileSent(call[1]) === notes)?.[2].key;
    const chartKey = uploadArtifact.mock.calls.find((call) => fileSent(call[1]) === chart)?.[2].key;
    const sent = uploadArtifact.mock.calls.length;

    uploadArtifact.mockResolvedValue(UPLOADED);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await untilAttempted(uploadArtifact, sent + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(sent + 1);
    const again = uploadArtifact.mock.calls.at(-1);
    expect(fileSent(again?.[1])).toBe(chart);
    expect(again?.[2].key).not.toBe(chartKey);
    expect(again?.[2].key).not.toBe(notesKey);

    // rather than the stopped press made again behind their back.
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [notes] } });
    await untilAttempted(uploadArtifact, sent + 2);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(sent + 2);
    const notesAgain = uploadArtifact.mock.calls.at(-1);
    expect(fileSent(notesAgain?.[1])).toBe(notes);
    expect(notesAgain?.[2].key).not.toBe(notesKey);
    expect(notesAgain?.[2].key).not.toBe(again?.[2].key);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("an upload answered KEY_COMMITTED lets go of the staged file, says it was stored, and a second press sends nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const view = renderHarness();

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await screen.findByText("notes.md");
    await user.click(screen.getByRole("button", { name: "Upload" }));

    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "The upload of notes.md was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    expect(screen.queryByLabelText("Summary (optional)")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Upload" }));
    await tick(20);
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test.each([
  { cancels: true, how: "after Cancel" },
  { cancels: false, how: "in its place" },
])(
  "a file chosen $how, after a refusal that was read, carries no failure of the file before it",
  async ({ cancels }) => {
    const user = userEvent.setup();
    const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
    );
    const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
      new ApiError(400, { code: "ARTIFACT_INPUT", error: "bad.md could not be read" })
    );
    const view = renderHarness();

    try {
      const bad = new File(["bad"], "bad.md", { type: "text/markdown" });
      const good = new File(["good"], "good.md", { type: "text/markdown" });
      await user.upload(screen.getByLabelText("Upload artifact"), [bad]);
      await screen.findByText("bad.md");
      await user.click(screen.getByRole("button", { name: "Upload" }));
      expect((await screen.findByRole("alert")).textContent).toBe("bad.md could not be read");

      if (cancels) {
        await user.click(screen.getByRole("button", { name: "Cancel" }));
        expect(screen.queryByText("bad.md")).not.toBeInTheDocument();
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      }
      await user.upload(screen.getByLabelText("Upload artifact"), [good]);
      await screen.findByText("good.md");

      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      expect(uploadArtifact).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      uploadArtifact.mockRestore();
      ownerArtifactText.mockRestore();
    }
  }
);

const LIST = ["artifacts", "CORE-1"];
const ONE_ARTIFACT = ["artifacts", "CORE-1", "notes-md"];
const ISSUE = ["issue", "CORE-1"];

function holdReads(client: QueryClient): void {
  for (const key of [LIST, ONE_ARTIFACT, ISSUE]) client.setQueryData(key, {});
}

function readAgain(client: QueryClient): (readonly string[])[] {
  return [LIST, ONE_ARTIFACT, ISSUE].filter((key) => client.getQueryState(key)?.isInvalidated);
}

test("an upload refused before its key was read, after a lost answer, says it may be stored and reads the list of artifacts alone", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const uploadArtifact = uploadLostThenRefused("/api/v1/issues/CORE-1/artifacts");
  const view = renderHarness();
  holdReads(view.queryClient);

  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilUploadRefused(uploadArtifact);

    const [first, second] = uploadArtifact.mock.calls;
    expect(second?.[2].key).toBe(first?.[2].key);
    expect(screen.getByRole("alert").textContent).toBe(
      "Dispatch has not confirmed the upload: it may have been stored. Dispatch's last answer: " +
        '"This attempt was forbidden". Pressing Upload again retries it. With a Retry, it can be ' +
        "stored twice."
    );
    expect(readAgain(view.queryClient)).toEqual([LIST]);

    uploadArtifact.mockRejectedValue(new ApiError(409, CHANGED_UNDER_IT));
    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 3);
    await tick(0);
    expect(uploadArtifact.mock.calls[2]?.[2].key).not.toBe(first?.[2].key);
    expect(screen.getByRole("alert").textContent).toStartWith(
      "Dispatch has not confirmed the upload: it may have been stored."
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("a draft's upload refused before its key was read, after a lost answer, says it may be stored, and so after a Retry", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const uploadArtifact = uploadLostThenRefused("/api/v1/issues/CORE-1/artifacts");
  const view = renderWith(<DraftHarness />);
  holdReads(view.queryClient);
  const doubt =
    'Dispatch has not confirmed the upload: it may have been stored. Dispatch\'s last answer: "This attempt was forbidden". With a Retry, it can be stored twice.';
  const said = () => screen.getByRole("alert").querySelector("p")?.textContent;

  try {
    const chart = new File(["bytes"], "chart.png", { type: "image/png" });
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [chart] } });
    await untilUploadRefused(uploadArtifact);
    expect(said()).toBe(doubt);
    expect(readAgain(view.queryClient)).toEqual([LIST]);

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await untilAttempted(uploadArtifact, 3);
    await tick(0);
    expect(said()).toBe(doubt);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    realClock();
  }
});

const STORED_NOTES = {
  delete_count: 2,
  markdown: "# Notes\n",
  token: "sha256:now",
  version: 2,
  unsettled: false,
};

test("an upload whose document could not be read says in Pending changes that nothing was uploaded, and its Retry reads the document again, once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const lost = Promise.withResolvers<never>();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockReturnValue(lost.promise);
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockRejectedValueOnce(
      new ApiError(409, { code: "KEY_IN_FLIGHT", error: "the first attempt is running" }, 1_000)
    )
    .mockResolvedValue(UPLOADED);
  const view = renderWith(<DraftHarness />);
  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [file] } });
    view.rerender(
      <QueryClientProvider client={view.queryClient}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    const refused = (reads: number) =>
      onRealTurns(
        () =>
          ownerArtifactText.mock.calls.length === reads &&
          writesOf(view.queryClient).rows()[0]?.status === "refused",
        `the upload refused after ${reads} reads of its document`
      );
    await act(async () => lost.reject(unreachable));
    await refused(1);
    const row = () => within(screen.getByTestId("pending-writes")).getByRole("listitem");
    const said =
      "Not saved: Upload of notes.md — Could not read the document this upload would replace, so nothing was uploaded.";
    expect(row().textContent).toStartWith(said);

    ownerArtifactText.mockImplementation(() => Promise.reject(unreachable));
    await user.click(within(row()).getByRole("button", { name: "Retry" }));
    await refused(2);
    expect(row().textContent).toStartWith(said);
    expect(uploadArtifact).not.toHaveBeenCalled();

    ownerArtifactText.mockResolvedValue(STORED_NOTES);
    await user.click(within(row()).getByRole("button", { name: "Retry" }));
    await untilAttempted(uploadArtifact, 1);
    await tick(2_000);
    expect(uploadArtifact).toHaveBeenCalledTimes(2);
    expect(ownerArtifactText).toHaveBeenCalledTimes(3);
    for (const [, sent] of uploadArtifact.mock.calls) {
      expect(sent.precondition).toEqual({ document: "sha256:now" });
      expect(sent.delete_count).toBe(2);
    }
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("Upload pressed for one file while its document is read says that it uploads, and holds the Upload of a file chosen after it, in its own words, until the first is sent", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const read = Promise.withResolvers<typeof STORED_NOTES>();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockReturnValue(read.promise);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderHarness();
  try {
    const first = new File(["content"], "notes.md", { type: "text/markdown" });
    const second = new File(["bytes"], "chart.png", { type: "image/png" });
    await user.upload(screen.getByLabelText("Upload artifact"), [first]);
    await tick(0);
    const press = screen.getByRole("button", { name: "Upload" });
    await user.click(press);
    expectWords(press, { words: "Uploading…" });
    await user.upload(screen.getByLabelText("Upload artifact"), [second]);
    await tick(0);
    expect(screen.getByRole("button", { name: "Upload" })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByRole("status").textContent).toBe("Uploading artifact…");

    await act(async () => read.resolve(STORED_NOTES));
    await untilAttempted(uploadArtifact, 1);
    await tick(1_000);
    expect(uploadArtifact.mock.calls.map(([, sent]) => fileSent(sent))).toEqual([first]);
    expect(screen.getByText("chart.png")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Upload" })).not.toHaveAttribute("aria-disabled");

    await user.click(screen.getByRole("button", { name: "Upload" }));
    await untilAttempted(uploadArtifact, 2);
    await tick(1_000);
    expect(uploadArtifact.mock.calls.map(([, sent]) => fileSent(sent))).toEqual([first, second]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

function ImmediateHarness(): ReactNode {
  const upload = useArtifactUpload({ issue: "CORE-1" }, { immediate: true });
  return (
    <ArtifactDropZone upload={upload}>
      <ArtifactUploadRow upload={upload} />
    </ArtifactDropZone>
  );
}

test("a file that uploads as it is chosen says that it uploads while the document it would replace is read", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const read = Promise.withResolvers<typeof STORED_NOTES>();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockReturnValue(read.promise);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(UPLOADED);
  const view = renderWith(<ImmediateHarness />);
  try {
    const file = new File(["content"], "notes.md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), [file]);
    await tick(0);
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(screen.getByRole("status").textContent).toBe("Uploading artifact…");

    await act(async () => read.resolve(STORED_NOTES));
    await untilAttempted(uploadArtifact, 1);
    await tick(1_000);
    expect(screen.queryByRole("status")).toBeNull();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});

test("a draft's Retry says that it goes while the document is read, and another upload that ends meanwhile does not let a second press through", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const read = Promise.withResolvers<typeof STORED_NOTES>();
  const ownerArtifactText = spyOn(api, "ownerArtifactText")
    .mockResolvedValueOnce(STORED_NOTES)
    .mockReturnValue(read.promise);
  const chartStored = Promise.withResolvers<typeof UPLOADED>();
  const refused = new ApiError(413, { code: "TOO_LARGE", error: "the file is too large" });
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockReturnValueOnce(chartStored.promise)
    .mockRejectedValueOnce(refused)
    .mockResolvedValue(UPLOADED);
  const view = renderWith(<DraftHarness />);
  const paste = async (file: File, attempts: number) => {
    fireEvent.paste(screen.getByTestId("draft"), { clipboardData: { files: [file] } });
    await untilAttempted(uploadArtifact, attempts);
    await tick(0);
  };
  try {
    const notes = new File(["content"], "notes.md", { type: "text/markdown" });
    await paste(new File(["bytes"], "chart.png", { type: "image/png" }), 1);
    await paste(notes, 2);

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    const held = () => within(screen.getByRole("alert")).getByRole("button");
    expect(held()).toHaveAttribute("aria-disabled", "true");
    expect(ownerArtifactText).toHaveBeenCalledTimes(2);

    await act(async () => chartStored.resolve(UPLOADED));
    await tick(0);
    expect(held()).toHaveAttribute("aria-disabled", "true");
    await user.click(held());
    await tick(0);
    expect(ownerArtifactText).toHaveBeenCalledTimes(2);

    await act(async () => read.resolve(STORED_NOTES));
    await untilAttempted(uploadArtifact, 3);
    await tick(1_000);
    expect(uploadArtifact).toHaveBeenCalledTimes(3);
    expect(fileSent(uploadArtifact.mock.calls[2]?.[1])).toBe(notes);
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
    realClock();
  }
});
