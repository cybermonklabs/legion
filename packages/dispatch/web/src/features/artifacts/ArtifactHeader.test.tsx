import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { statesOf } from "../../__tests__/registry-states";
import { keptWriteOf, signedInClient } from "../../__tests__/reloaded-write";
import { ApiError, api, NetworkError, writeRequest } from "../../api/client";
import type { Artifact } from "../../api/types";
import { highlightRing } from "../../theme/classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { listed } from "../refs/agent-name-fixture";
import { writesOf } from "../writes/write-store";
import { ArtifactHeader } from "./ArtifactHeader";

afterEach(cleanup);

const artifact: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

function renderHeader(
  highlight: boolean,
  shown = artifact,
  toolbar?: DocumentToolbar,
  isClosed = false,
  client = new QueryClient()
) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ArtifactHeader
          artifact={shown}
          highlight={highlight}
          isClosed={isClosed}
          showVersionPicker
          {...(toolbar === undefined ? {} : { toolbar })}
          version={undefined}
        >
          <p>the document</p>
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

test("the header carries data-highlighted for as long as it carries the ring", async () => {
  await onFakeClock(async () => {
    const view = renderHeader(true);

    try {
      const header = screen.getByTestId("artifact-header");
      expect(header.className).toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      await tick(1_900);
      expect(header.className).toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      await tick(200);
      expect(header.className).not.toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(false);
    } finally {
      view.unmount();
    }
  });
});

test("a header with no landing highlight carries neither the ring nor the mark", () => {
  const view = renderHeader(false);

  try {
    const header = screen.getByTestId("artifact-header");
    expect(header.className).not.toContain(highlightRing);
    expect(header.hasAttribute("data-highlighted")).toBe(false);
  } finally {
    view.unmount();
  }
});

const notes: Artifact = {
  ...artifact,
  name: "Notes",
  primary: false,
  ref_key: "CORE-1/notes",
  slug: "notes",
};

function documentToolbar(artifactId: string, documentDelete: boolean | undefined) {
  const base: DocumentToolbar = {
    artifactId,
    connection: "connected",
    copyBlockLink: () => Promise.resolve(true),
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions: [],
  };
  return { ...base, documentDelete };
}

test("an enabled closed issue allows deleting its document but not correcting its title", async () => {
  const user = userEvent.setup();
  renderHeader(false, notes, documentToolbar(notes.id, true), true);

  expect(screen.getByRole("button", { name: "Correct title" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await user.click(screen.getByRole("button", { name: "Delete" }));
  const dialog = screen.getByRole("dialog", { name: "Delete Notes?" });
  expect(dialog).toHaveTextContent(/\bRestore brings it back\b/i);
  expect(dialog).not.toHaveTextContent(/\bpermanent\b/i);
});

test("an enabled project document offers recoverable delete", async () => {
  const user = userEvent.setup();
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  renderHeader(false, projectNotes, documentToolbar(projectNotes.id, true));

  await user.click(screen.getByRole("button", { name: "Delete" }));
  const dialog = screen.getByRole("dialog", { name: "Delete Notes?" });
  expect(dialog).toHaveTextContent(/\bRestore brings it back\b/i);
  expect(dialog).not.toHaveTextContent(/\bpermanent\b/i);
  await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
});

test("a project document offers no Delete before its toolbar answers", () => {
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  renderHeader(false, projectNotes, documentToolbar(projectNotes.id, undefined));
  expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
});

test("a project that stops allowing Delete refuses the open confirmation", async () => {
  const user = userEvent.setup();
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  const read = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(false);
  const remove = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
  const view = renderHeader(false, projectNotes, documentToolbar(projectNotes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /\bproject does not allow deleting\b/i
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(remove).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    remove.mockRestore();
    read.mockRestore();
  }
});

test("an explicit false text answer keeps permanent removal", async () => {
  const user = userEvent.setup();
  renderHeader(false, notes, documentToolbar(notes.id, false));

  await user.click(screen.getByRole("button", { name: "Delete" }));
  const dialog = screen.getByRole("dialog", { name: "Delete Notes?" });
  expect(dialog).toHaveTextContent(/\bnothing brings it back\b/i);
  expect(dialog).not.toHaveTextContent(/\bRestore\b/i);
});

test.each([
  { mode: "no answer for the current document", artifactId: notes.id, enabled: undefined },
  { mode: "another document's true answer", artifactId: "previous-artifact", enabled: true },
])("the header does not assume permanent removal with $mode", async ({ artifactId, enabled }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<boolean | undefined>();
  const read = spyOn(api, "getArtifactDeleteMode").mockReturnValue(answer.promise);
  const view = renderHeader(false, notes, documentToolbar(artifactId, enabled));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(read).toHaveBeenCalledWith(notes.id, expect.any(AbortSignal));
    await act(async () =>
      answer.reject(new ApiError(503, { error: "Cannot read the target document" }))
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("Cannot read the target document");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    read.mockResolvedValue(true);
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete Notes?" });
    expect(dialog).toHaveTextContent(/\bRestore brings it back\b/i);
    expect(dialog).not.toHaveTextContent(/\bpermanent\b/i);
  } finally {
    answer.resolve(undefined);
    view.unmount();
    read.mockRestore();
  }
});

test.each([true, false])(
  "a flag change from %s asks again without sending Delete",
  async (openedWith) => {
    const user = userEvent.setup();
    const read = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(!openedWith);
    const remove = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
    const view = renderHeader(false, notes, documentToolbar(notes.id, openedWith));
    try {
      await user.click(screen.getByRole("button", { name: "Delete" }));
      const dialog = screen.getByRole("dialog", { name: "Delete Notes?" });
      const confirm = () => within(dialog).getByRole("button", { name: "Delete" });
      await user.click(confirm());
      expect(read).toHaveBeenCalledWith(notes.id, expect.any(AbortSignal));
      expect(remove).not.toHaveBeenCalled();
      await waitFor(() =>
        expect(dialog).toHaveTextContent(
          openedWith ? /\bnothing brings it back\b/i : /\bRestore brings it back\b/i
        )
      );
      expect(confirm()).not.toHaveAttribute("aria-disabled");
      expect(remove).not.toHaveBeenCalled();
      expect(read).toHaveBeenCalledTimes(1);

      await user.click(confirm());
      await waitFor(() => expect(remove).toHaveBeenCalledWith(notes.id, keyedAttempt));
      expect(read).toHaveBeenCalledTimes(2);
    } finally {
      view.unmount();
      remove.mockRestore();
      read.mockRestore();
    }
  }
);

test.each([
  { kind: "an omitted mode", failure: null, problem: /could not check/i },
  {
    kind: "an already marked document",
    failure: new ApiError(410, {
      code: "ARTIFACT_DELETED",
      error: "Already marked before Confirm",
    }),
    problem: /already marked before confirm/i,
  },
])("Confirm with $kind refuses the delete", async ({ failure, problem }) => {
  const user = userEvent.setup();
  const read = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(undefined);
  if (failure !== null) read.mockRejectedValue(failure);
  const remove = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
  const view = renderHeader(false, notes, documentToolbar(notes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(problem);
    expect(dialog).toBeVisible();
    expect(remove).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    remove.mockRestore();
    read.mockRestore();
  }
});

test("cancel during the confirmation read stops a late mode answer from sending Delete", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<boolean>();
  const read = spyOn(api, "getArtifactDeleteMode").mockReturnValue(answer.promise);
  const remove = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
  const view = renderHeader(false, notes, documentToolbar(notes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(read).toHaveBeenCalledTimes(1);
    const signal = read.mock.calls[0]?.[1];
    expect(signal?.aborted).toBe(false);
    expect(remove).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(signal?.aborted).toBe(true);
    await act(async () => answer.resolve(true));
    expect(remove).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    answer.resolve(true);
    remove.mockRestore();
    read.mockRestore();
  }
});

test("a keyed retry rechecks the mode before it sends another Delete", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(true)
    .mockResolvedValue(false);
  const remove = spyOn(api, "deleteArtifact")
    .mockRejectedValueOnce(new NetworkError("/api/v1/artifacts/notes", new Error("no answer")))
    .mockResolvedValue(undefined);
  const view = renderHeader(false, notes, documentToolbar(notes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(remove.mock.calls.length + read.mock.calls.length).toBe(3), {
      timeout: 3000,
    });
    expect(remove).toHaveBeenCalledTimes(1);
    expect(read).toHaveBeenCalledTimes(2);
    expect(dialog).toHaveTextContent(/\bnothing brings it back\b/i);
    expect(dialog).toHaveTextContent(/\bfirst request may have reached Dispatch\b/i);
  } finally {
    view.unmount();
    remove.mockRestore();
    read.mockRestore();
  }
});

test.each([
  { mode: "recoverable", enabled: true, status: 410, code: "ARTIFACT_DELETED" },
  { mode: "permanent", enabled: false, status: 404, code: "ARTIFACT_TEXT_NOT_FOUND" },
])("a lost $mode delete answer can finish once the text confirms it is gone", async (row) => {
  const user = userEvent.setup();
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(row.enabled)
    .mockRejectedValue(new ApiError(row.status, { code: row.code }));
  const remove = spyOn(api, "deleteArtifact").mockRejectedValueOnce(
    new NetworkError("/api/v1/artifacts/notes", new Error("no answer"))
  );
  const client = signedInClient();
  const writes = writesOf(client);
  const refresh = spyOn(client, "invalidateQueries");
  const view = renderHeader(false, notes, documentToolbar(notes.id, row.enabled), false, client);

  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2), { timeout: 3000 });
    expect(remove).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(dialog).not.toBeInTheDocument(), { timeout: 1200 });
    expect(refresh).toHaveBeenCalledWith({ queryKey: ["artifacts", notes.issue_key] });
  } finally {
    view.unmount();
    writes.clear();
    refresh.mockRestore();
    remove.mockRestore();
    read.mockRestore();
  }
});

test.each([
  { label: "the confirmed mode", enabled: true, stopped: false },
  { label: "a different mode", enabled: false, stopped: false },
  { label: "the confirmed mode after Stop", enabled: true, stopped: true },
])("a reloaded Delete reads $label", async ({ enabled, stopped }) => {
  const user = userEvent.setup();
  const heldRead = Promise.withResolvers<boolean>();
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(true)
    .mockReturnValue(heldRead.promise);
  const response = Promise.withResolvers<void>();
  const request = writeRequest("delete", "/api/v1/artifacts/{id}", { id: notes.id });
  const first = spyOn(api, "deleteArtifact")
    .mockImplementationOnce((_id, bounds) => {
      bounds.sent?.(request);
      return response.promise;
    })
    .mockResolvedValue(undefined);
  const uncheckedSend = spyOn(api, "send").mockResolvedValue(undefined);
  const originalClient = signedInClient();
  const original = writesOf(originalClient);
  const afterReload = writesOf(signedInClient());
  const view = renderHeader(false, notes, documentToolbar(notes.id, true), false, originalClient);
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(original.rows()[0]?.sent).toBe(true));
    const key = original.rows()[0]?.key ?? "";
    const kept = keptWriteOf(key);
    view.unmount();
    original.clear();
    const persisted = stopped ? { ...kept, state: { status: "late", stopping: false } } : kept;
    window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(persisted));

    act(() => afterReload.resume("alice"));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
    if (stopped) {
      const write = afterReload.rows()[0];
      expect(write?.status).toBe("late");
      act(() => {
        expect(afterReload.stop(write?.id ?? 0)).toBe(true);
      });
    }
    await act(async () => heldRead.resolve(enabled));
    expect(uncheckedSend).not.toHaveBeenCalled();
    if (enabled && !stopped) {
      await waitFor(() => expect(first).toHaveBeenCalledTimes(2));
      expect(first.mock.calls[1]?.[1].key).toBe(key);
    } else {
      expect(first).toHaveBeenCalledTimes(1);
      await waitFor(() => expect(afterReload.rows()[0]?.status).toBe("refused"));
    }
  } finally {
    view.unmount();
    original.clear();
    afterReload.clear();
    await act(async () => response.resolve());
    heldRead.resolve(enabled);
    uncheckedSend.mockRestore();
    first.mockRestore();
    read.mockRestore();
  }
});

test.each([
  { label: "a primary document", shown: artifact },
  { label: "a role document", shown: { ...notes, role: "plan" } },
])("an enabled toolbar cannot offer Delete for $label", ({ shown }) => {
  renderHeader(false, shown, documentToolbar(shown.id, true));

  expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
});

test("an enabled toolbar cannot offer Delete for a session artifact", async () => {
  const session = { ...notes, issue_key: null, project: "", session_id: "session-1" };
  const states = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed("session-1", "Writing agent")])
  );
  const view = renderHeader(false, session, documentToolbar(session.id, true));

  try {
    await screen.findByRole("link", { name: "Writing agent" });
    expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    states.mockRestore();
  }
});
