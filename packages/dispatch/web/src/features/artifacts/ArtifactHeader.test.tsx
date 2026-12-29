import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { documentDeleteMode } from "../../__tests__/document-delete-mode";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { statesOf } from "../../__tests__/registry-states";
import { keptWriteOf, signedInClient } from "../../__tests__/reloaded-write";
import { requestPath } from "../../__tests__/request-path";
import {
  ApiError,
  type ArtifactDeleteMode,
  api,
  NetworkError,
  type WriteBounds,
  writeRequest,
} from "../../api/client";
import type { Artifact, Version } from "../../api/types";
import { highlightRing } from "../../theme/classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { listed } from "../refs/agent-name-fixture";
import { WriteConfirmationRequiredError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { ArtifactHeader } from "./ArtifactHeader";
import { DeleteModeRefused, DocumentDeleteUnconfirmed } from "./document-delete-write";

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
  client = signedInClient()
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

function version(number: number): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    named: false,
    number,
    summary: null,
  };
}

test("the version list's last row reads a failed page again, then the older versions", async () => {
  const user = userEvent.setup();
  const listArtifactVersions = spyOn(api, "listArtifactVersions")
    .mockRejectedValueOnce(new ApiError(400, { code: "INVALID", error: "refused" }))
    .mockResolvedValueOnce({ items: [version(3), version(2)], limit: 2, offset: 0, total: 3 })
    .mockResolvedValueOnce({ items: [version(1)], limit: 2, offset: 2, total: 3 });
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>
        <ArtifactHeader
          artifact={artifact}
          highlight={false}
          showVersionPicker
          toolbar={{
            artifactId: artifact.id,
            connection: "connected",
            copyBlockLink: () => Promise.resolve(true),
            isNamingVersion: false,
            pending: undefined,
            requestNamedVersion: () => {},
            versionCount: 3,
            versions: [version(3)],
          }}
          version={undefined}
        >
          {null}
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: /^Version/ }));
    await user.click(await screen.findByRole("button", { name: "Retry loading versions" }));
    expect(await screen.findByRole("option", { name: "Version 2" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Load older versions" }));
    expect(await screen.findByRole("option", { name: "Version 1" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Load older versions" })).not.toBeInTheDocument();
    expect(listArtifactVersions.mock.calls.map(([, offset]) => offset)).toEqual([0, 0, 2]);
  } finally {
    view.unmount();
    listArtifactVersions.mockRestore();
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

function deleteAtWire(answer: (id: string, bounds: WriteBounds) => Promise<void> = async () => {}) {
  const wire = mock(answer);
  const stub = spyOn(api, "deleteArtifact").mockImplementation(async (id, bounds, guard) => {
    const receipt = (await guard.prepare("first", bounds.stopSignal))();
    const result = wire(id, bounds);
    receipt.started();
    await result;
  });
  return { wire, restore: () => stub.mockRestore() };
}

test("an enabled closed issue allows deleting its document but not correcting its title", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(documentDeleteMode(true));
  renderHeader(false, notes, documentToolbar(notes.id, true), true);

  expect(screen.getByRole("button", { name: "Correct title" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete Notes?" });
    expect(dialog).toHaveTextContent(/\bRestore brings it back\b/i);
    expect(dialog).not.toHaveTextContent(/\bpermanent\b/i);
  } finally {
    read.mockRestore();
  }
});

test("an enabled project document offers recoverable delete", async () => {
  const user = userEvent.setup();
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  const read = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(documentDeleteMode(true));
  renderHeader(false, projectNotes, documentToolbar(projectNotes.id, true));

  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete Notes?" });
    expect(dialog).toHaveTextContent(/\bRestore brings it back\b/i);
    expect(dialog).not.toHaveTextContent(/\bpermanent\b/i);
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
  } finally {
    read.mockRestore();
  }
});

test("a project document offers no Delete before its toolbar answers", () => {
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  renderHeader(false, projectNotes, documentToolbar(projectNotes.id, undefined));
  expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
});

test("the initial confirmation waits for the project answer, then refuses a newly disabled project", async () => {
  const user = userEvent.setup();
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  const answer = Promise.withResolvers<ArtifactDeleteMode>();
  const read = spyOn(api, "getArtifactDeleteMode").mockReturnValue(answer.promise);
  const view = renderHeader(false, projectNotes, documentToolbar(projectNotes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(read).toHaveBeenCalledWith(projectNotes.id, expect.any(AbortSignal));
    await act(async () => answer.resolve(documentDeleteMode(false)));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /\bproject does not allow deleting\b/i
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    answer.resolve(documentDeleteMode(false));
    read.mockRestore();
  }
});

test("a project that stops allowing Delete refuses the open confirmation", async () => {
  const user = userEvent.setup();
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(documentDeleteMode(true))
    .mockResolvedValue(documentDeleteMode(false));
  const { wire: remove, restore } = deleteAtWire();
  const view = renderHeader(false, projectNotes, documentToolbar(projectNotes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /\bproject does not allow deleting\b/i
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(remove).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    restore();
    read.mockRestore();
  }
});

test("an explicit false text answer keeps permanent removal", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(documentDeleteMode(false));
  renderHeader(false, notes, documentToolbar(notes.id, false));

  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete Notes?" });
    expect(dialog).toHaveTextContent(/\bnothing brings it back\b/i);
    expect(dialog).not.toHaveTextContent(/\bRestore\b/i);
  } finally {
    read.mockRestore();
  }
});

test.each([true, false])(
  "the initial confirmation waits for a new answer even when the toolbar says %s",
  async (cached) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<ArtifactDeleteMode>();
    const read = spyOn(api, "getArtifactDeleteMode").mockReturnValue(answer.promise);
    const view = renderHeader(false, notes, documentToolbar(notes.id, cached));
    try {
      await user.click(screen.getByRole("button", { name: "Delete" }));
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(read).toHaveBeenCalledWith(notes.id, expect.any(AbortSignal));
      await act(async () => answer.resolve(documentDeleteMode(!cached)));
      const dialog = await screen.findByRole("dialog", { name: "Delete Notes?" });
      expect(dialog).toHaveTextContent(
        cached ? /\bnothing brings it back\b/i : /\bRestore brings it back\b/i
      );
    } finally {
      view.unmount();
      answer.resolve(documentDeleteMode(!cached));
      read.mockRestore();
    }
  }
);

test.each([
  { mode: "no answer for the current document", artifactId: notes.id, enabled: undefined },
  { mode: "another document's true answer", artifactId: "previous-artifact", enabled: true },
])("the header does not assume permanent removal with $mode", async ({ artifactId, enabled }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ArtifactDeleteMode | undefined>();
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

    read.mockResolvedValue(documentDeleteMode(true));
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
    const read = spyOn(api, "getArtifactDeleteMode")
      .mockResolvedValueOnce(documentDeleteMode(openedWith))
      .mockResolvedValue(documentDeleteMode(!openedWith));
    const { wire: remove, restore } = deleteAtWire();
    const view = renderHeader(false, notes, documentToolbar(notes.id, openedWith));
    try {
      await user.click(screen.getByRole("button", { name: "Delete" }));
      const dialog = await screen.findByRole("dialog", { name: "Delete Notes?" });
      const confirm = () =>
        within(dialog).getByRole("button", { name: /^(Delete|Confirm again)$/ });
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
      expect(read).toHaveBeenCalledTimes(2);

      await user.click(confirm());
      await waitFor(() => expect(remove).toHaveBeenCalledWith(notes.id, keyedAttempt));
      expect(read).toHaveBeenCalledTimes(3);
    } finally {
      view.unmount();
      restore();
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
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(documentDeleteMode(true))
    .mockResolvedValue(undefined);
  if (failure !== null) read.mockRejectedValue(failure);
  const { wire: remove, restore } = deleteAtWire();
  const view = renderHeader(false, notes, documentToolbar(notes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(problem);
    expect(dialog).toBeVisible();
    expect(remove).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    restore();
    read.mockRestore();
  }
});

test("cancel during the confirmation read stops a late mode answer from sending Delete", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ArtifactDeleteMode>();
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(documentDeleteMode(true))
    .mockReturnValue(answer.promise);
  const { wire: remove, restore } = deleteAtWire();
  const view = renderHeader(false, notes, documentToolbar(notes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(read).toHaveBeenCalledTimes(2);
    const signal = read.mock.calls[1]?.[1];
    expect(signal?.aborted).toBe(false);
    expect(remove).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(signal?.aborted).toBe(true);
    await act(async () => answer.resolve(documentDeleteMode(true)));
    expect(remove).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    answer.resolve(documentDeleteMode(true));
    restore();
    read.mockRestore();
  }
});

test("an explicit retry rechecks the mode before it sends another Delete", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(documentDeleteMode(true))
    .mockResolvedValueOnce(documentDeleteMode(true))
    .mockResolvedValueOnce(documentDeleteMode(true))
    .mockResolvedValue(documentDeleteMode(false));
  const { wire: remove, restore } = deleteAtWire(async () => {
    throw new NetworkError("/api/v1/artifacts/notes", new Error("no answer"));
  });
  const view = renderHeader(false, notes, documentToolbar(notes.id, true));
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(/could not confirm/i);
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(dialog).toHaveTextContent(/\bnothing brings it back\b/i), {
      timeout: 3000,
    });
    expect(remove).toHaveBeenCalledTimes(1);
    expect(read).toHaveBeenCalledTimes(4);
    expect(dialog).toHaveTextContent(
      /\bmay\b[^.!?]*\b(?:reach\w*|receiv\w*)\b[^.!?]*\bDispatch\b/iu
    );
  } finally {
    view.unmount();
    restore();
    read.mockRestore();
  }
});

test.each([
  { label: "a marked issue document", enabled: true, status: 410, code: "ARTIFACT_DELETED" },
  {
    label: "an absent issue document",
    enabled: false,
    status: 404,
    code: "ARTIFACT_TEXT_NOT_FOUND",
    list: "/api/v1/issues/CORE-1/artifacts?include_deleted=true",
  },
  {
    label: "a project document that is still listed",
    enabled: true,
    status: 404,
    code: "ARTIFACT_TEXT_NOT_FOUND",
    list: "/api/v1/projects/CORE/artifacts?include_deleted=true&unlinked=true",
    listed: true,
  },
])("a lost Delete answer for $label", async (row) => {
  const user = userEvent.setup();
  const shown = row.listed ? { ...notes, issue_key: null, ref_key: "CORE/notes" } : notes;
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(documentDeleteMode(row.enabled))
    .mockResolvedValueOnce(documentDeleteMode(row.enabled))
    .mockRejectedValue(new ApiError(row.status, { code: row.code }));
  const { wire: remove, restore } = deleteAtWire(async () => {
    throw new NetworkError("/api/v1/artifacts/notes", new Error("no answer"));
  });
  const client = signedInClient();
  const writes = writesOf(client);
  const refresh = spyOn(client, "invalidateQueries");
  const receive = async (input: RequestInfo | URL) => {
    if (row.list === undefined) throw new Error(`Unexpected list request ${String(input)}`);
    expect(input).toBe(row.list);
    return Response.json(row.listed ? [shown] : []);
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  const view = renderHeader(false, shown, documentToolbar(shown.id, row.enabled), false, client);

  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(3), { timeout: 3000 });
    expect(remove).toHaveBeenCalledTimes(1);
    if (row.listed) {
      const alert = await within(dialog).findByRole("alert");
      expect(alert).toHaveTextContent(shown.project);
      expect(dialog).toBeVisible();
      expect(refresh).not.toHaveBeenCalled();
    } else {
      await waitFor(() => expect(dialog).not.toBeInTheDocument(), { timeout: 1200 });
      expect(refresh).toHaveBeenCalledWith({ queryKey: ["artifacts", notes.issue_key] });
    }
    expect(fetch).toHaveBeenCalledTimes(row.list === undefined ? 0 : 1);
    if (row.list !== undefined) expect(fetch.mock.calls[0]?.[0]).toBe(row.list);
  } finally {
    view.unmount();
    writes.clear();
    refresh.mockRestore();
    fetch.mockRestore();
    restore();
    read.mockRestore();
  }
});

const detachedCases = [
  "list refused",
  "stopped",
  "late unmount",
  "retry refused",
  "canceled retry",
] as const;
test.each([...detachedCases])("a detached Delete keeps the %s outcome", async (how) => {
  const user = userEvent.setup();
  const client = signedInClient();
  const writes = writesOf(client);
  const reply = Promise.withResolvers<Response>();
  const readingList = Promise.withResolvers<void>();
  const outcome = Promise.withResolvers<string>();
  const retryCheck = Promise.withResolvers<AbortSignal | null | undefined>();
  const retryAnswer = Promise.withResolvers<Response>();
  const requests: string[] = [];
  const textPath = `/api/v1/artifacts/${notes.id}/text`;
  const deletePath = `/api/v1/artifacts/${notes.id}`;
  const issue = notes.issue_key;
  if (issue === null) throw new Error("The fixture must belong to an issue.");
  const listPath = `/api/v1/issues/${issue}/artifacts?include_deleted=true`;
  let retrying = false;
  let holdRetryCheck = false;
  const receive = async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = `${init?.method ?? "GET"} ${requestPath(input, init?.method)}`;
    requests.push(request);
    if (request === `GET ${textPath}`) {
      if (retrying) return Response.json({ document_delete: true, delete_count: 0 });
      if (holdRetryCheck) {
        retryCheck.resolve(init?.signal);
        return retryAnswer.promise;
      }
      return requests.includes(`DELETE ${deletePath}`)
        ? Response.json({ code: "ARTIFACT_TEXT_NOT_FOUND" }, { status: 404 })
        : Response.json({ document_delete: false, delete_count: 0 });
    }
    if (request === `DELETE ${deletePath}`) return new Response("Not found", { status: 404 });
    if (request === `GET ${listPath}`) {
      readingList.resolve();
      return reply.promise;
    }
    throw new Error(`Unexpected request ${request}`);
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  const view = renderHeader(false, notes, documentToolbar(notes.id, false), false, client);
  let indicator: ReturnType<typeof render> | undefined;
  const unlisten = writes.onOutcome((result) => outcome.resolve(result.kind));
  const listRefusal = "List access was refused.";
  const refusedList = () => Response.json({ error: listRefusal }, { status: 403 });
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await Promise.race([readingList.promise, outcome.promise])).toBeUndefined();
    const key = writes.rows()[0]?.key ?? "";
    expect(keptWriteOf(key)).toMatchObject({ phase: "S", wireRevision: 1 });
    if (how === "late unmount") view.unmount();
    if (how === "stopped") {
      act(() => expect(writes.stop(writes.rows()[0]?.id ?? 0)).toBe(true));
    }
    indicator = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );

    await act(async () => {
      reply.resolve(refusedList());
      expect(await outcome.promise).toBe("refused");
    });
    if (how !== "stopped" && how !== "late unmount") {
      expect((await within(dialog).findByRole("alert")).textContent).toContain(listRefusal);
      expect(writes.rows()).toMatchObject([{ key, sent: true, status: "refused", claimed: true }]);
      expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
      if (how === "canceled retry") {
        holdRetryCheck = true;
        await user.click(within(dialog).getByRole("button", { name: "Delete" }));
        const signal = await retryCheck.promise;
        expect(signal?.aborted).toBe(false);
        await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
        expect(signal?.aborted).toBe(true);
        await act(async () =>
          retryAnswer.resolve(Response.json({ document_delete: false, delete_count: 0 }))
        );
        await waitFor(() => expect(writes.rows()).toMatchObject([{ key, status: "refused" }]));
        holdRetryCheck = false;
      }
    }
    view.unmount();
    const pending = screen.getByTestId("pending-writes");
    expect(pending).toHaveTextContent(notes.name);
    if (how === "retry refused") {
      retrying = true;
      await user.click(within(pending).getByRole("button", { name: "Retry" }));
      await waitFor(() => {
        const write = writes.rows()[0];
        expect(write?.status === "refused" && write.refusal).toBeInstanceOf(DeleteModeRefused);
      });
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    }
    expect(writes.rows()).toMatchObject([{ key, sent: true, status: "refused", claimed: false }]);
    const saved = keptWriteOf(key);
    indicator.unmount();
    writes.clear();

    const next = signedInClient();
    const reloaded = writesOf(next);
    window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(saved));
    const reopened = render(
      <QueryClientProvider client={next}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      act(() => reloaded.resume("alice"));
      const pending = screen.getByTestId("pending-writes");
      expect(pending).toHaveTextContent(notes.name);
      if (how === "list refused" || how === "late unmount") {
        expect(pending).toHaveTextContent(listRefusal);
        expect(pending).toHaveTextContent(issue);
      }
      expect(reloaded.rows()).toMatchObject([{ key, sent: true, status: "refused" }]);
      if (retrying || how === "canceled retry") {
        const write = reloaded.rows()[0];
        expect(write?.status === "refused" && write.refusal).toBeInstanceOf(
          WriteConfirmationRequiredError
        );
        expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      } else {
        expect(screen.getByRole("button", { name: "Retry" })).toBeVisible();
      }
      expect(requests).toEqual([
        `GET ${textPath}`,
        `GET ${textPath}`,
        `DELETE ${deletePath}`,
        `GET ${textPath}`,
        `GET ${listPath}`,
        ...(how === "canceled retry" ? [`GET ${textPath}`] : []),
        ...(retrying ? [`GET ${textPath}`] : []),
      ]);
    } finally {
      reopened.unmount();
      reloaded.clear();
    }
  } finally {
    unlisten();
    view.unmount();
    indicator?.unmount();
    reply.resolve(refusedList());
    retryAnswer.resolve(refusedList());
    writes.clear();
    fetch.mockRestore();
  }
});
test("a same-mode count change requires Confirm again at the new count", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(documentDeleteMode(true, 6))
    .mockResolvedValue(documentDeleteMode(true, 7));
  const { wire, restore } = deleteAtWire();
  const client = signedInClient();
  const writes = writesOf(client);
  const view = renderHeader(false, notes, documentToolbar(notes.id, true), false, client);
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      /\bdelete count\b.*changed/iu
    );
    expect(wire).not.toHaveBeenCalled();
    expect(keptWriteOf(writes.rows()[0]?.key ?? "")).toMatchObject({
      phase: "R",
      approval: { deleteCount: 6 },
      outcome: { observed: { deleteCount: 7 } },
    });
    await user.click(within(dialog).getByRole("button", { name: "Confirm again" }));
    await waitFor(() => expect(wire).toHaveBeenCalledTimes(1));
    expect(read).toHaveBeenCalledTimes(3);
  } finally {
    view.unmount();
    writes.clear();
    restore();
    read.mockRestore();
  }
});

test.each([
  { label: "the confirmed mode", enabled: true, stopped: false, count: 7 },
  { label: "a different mode", enabled: false, stopped: false, count: 7 },
  { label: "a newer restored generation", enabled: true, stopped: false, count: 8 },
  {
    label: "confirmed absence on the saved issue",
    enabled: true,
    stopped: false,
    count: 7,
    absent: true,
  },
  { label: "the confirmed mode after Stop", enabled: true, stopped: true, count: 7 },
])("a reloaded Delete reads $label", async ({ enabled, stopped, count, absent }) => {
  const user = userEvent.setup();
  const heldRead = Promise.withResolvers<ArtifactDeleteMode>();
  const read = spyOn(api, "getArtifactDeleteMode")
    .mockResolvedValueOnce(documentDeleteMode(true, 7))
    .mockResolvedValueOnce(documentDeleteMode(true, 7))
    .mockReturnValue(heldRead.promise);
  const response = Promise.withResolvers<void>();
  const { wire: first, restore } = deleteAtWire(() => response.promise);
  const uncheckedSend = spyOn(api, "send").mockResolvedValue(undefined);
  const receive = async (input: RequestInfo | URL) => {
    expect(input).toBe("/api/v1/issues/CORE-1/artifacts?include_deleted=true");
    return Response.json([]);
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  const originalClient = signedInClient();
  const original = writesOf(originalClient);
  const afterReload = writesOf(signedInClient());
  const view = renderHeader(false, notes, documentToolbar(notes.id, true), false, originalClient);
  try {
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(original.rows()[0]?.sent).toBe(true));
    const key = original.rows()[0]?.key ?? "";
    const kept = keptWriteOf(key);
    expect(kept).toMatchObject({
      id: notes.id,
      approval: { recoverable: true, deleteCount: 7 },
      owner: { kind: "issue", key: "CORE-1" },
    });
    view.unmount();
    original.clear();
    const persisted = stopped ? { ...kept, phase: "X", revoked: "stop" } : kept;
    window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(persisted));

    act(() => afterReload.resume("alice"));
    if (!stopped) await waitFor(() => expect(read).toHaveBeenCalledTimes(3));
    else {
      expect(read).toHaveBeenCalledTimes(2);
      expect(afterReload.rows()[0]?.status).toBe("refused");
      expect(afterReload.stop(afterReload.rows()[0]?.id ?? 0)).toBe(false);
    }
    await act(async () => {
      if (absent) heldRead.reject(new ApiError(404, { code: "ARTIFACT_NOT_FOUND" }));
      else heldRead.resolve(documentDeleteMode(enabled, count));
    });
    expect(uncheckedSend).not.toHaveBeenCalled();
    expect(first).toHaveBeenCalledTimes(1);
    await waitFor(() => {
      const write = afterReload.rows()[0];
      if (count > 7 || absent) expect(write).toBeUndefined();
      else expect(write).toMatchObject({ status: "refused" });
    });
    expect(fetch).toHaveBeenCalledTimes(absent ? 1 : 0);
  } finally {
    view.unmount();
    original.clear();
    afterReload.clear();
    await act(async () => response.resolve());
    heldRead.resolve(documentDeleteMode(enabled, count));
    uncheckedSend.mockRestore();
    fetch.mockRestore();
    restore();
    read.mockRestore();
  }
});

test.each([
  {
    label: "recoverable",
    mode: true,
    count: 0,
    stopping: false,
    result: "reconfirm",
    trace: ["GET"],
  },
  {
    label: "permanent",
    mode: false,
    count: 0,
    stopping: false,
    result: "delete",
    trace: ["GET"],
  },
  {
    label: "previously deleted",
    mode: false,
    count: 1,
    stopping: false,
    result: "delete",
    trace: ["GET"],
  },
  {
    label: "hidden or absent",
    mode: false,
    count: 0,
    stopping: false,
    missing: true,
    result: "unconfirmed",
    trace: ["GET"],
  },
  { label: "stopping", mode: false, count: 0, stopping: true, result: "stopped", trace: [] },
])("a legacy saved delete reads without replay for a $label answer", async (row) => {
  const key = "legacy-delete";
  const deletePath = `/api/v1/artifacts/${notes.id}`;
  const otherDeletePath = "/api/v1/issues/CORE-1/subscribers/session-1";
  const request = writeRequest("delete", "/api/v1/artifacts/{id}", { id: notes.id });
  const stored = {
    version: 1,
    key,
    kind: "write",
    detail: null,
    login: "alice",
    label: "Delete Notes",
    presentation: "indicator",
    target: null,
    pressedAt: Date.now(),
    sent: true,
    carried: "DELETE",
    request,
    state: row.stopping ? { status: "late", stopping: true } : { status: "sending" },
  };
  window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(stored));
  const other = writeRequest("delete", "/api/v1/issues/{key}/subscribers/{session_id}", {
    key: "CORE-1",
    session_id: "session-1",
  });
  if (row.stopping) {
    window.sessionStorage.setItem(
      "dispatch.write:other-delete",
      JSON.stringify({
        ...stored,
        key: "other-delete",
        request: other,
        state: { status: "sending" },
      })
    );
  }
  const otherTrace: string[] = [];
  const trace: string[] = [];
  const receive = async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = requestPath(input, init?.method);
    if (path === otherDeletePath) {
      otherTrace.push(init?.method ?? "GET");
      return new Response(null, { status: 204 });
    }
    if (path === `${deletePath}/text`) {
      trace.push("GET");
      if (row.missing) {
        return Response.json({ code: "ARTIFACT_TEXT_NOT_FOUND" }, { status: 404 });
      }
      return Response.json({
        markdown: "",
        version: 1,
        unsettled: false,
        token: "sha256:empty",
        document_delete: row.mode,
        delete_count: row.count,
      });
    }
    expect(path).toBe(deletePath);
    expect(init?.method).toBe("DELETE");
    trace.push("DELETE");
    return new Response(null, { status: 204 });
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  const client = signedInClient();
  const writes = writesOf(client);
  const view = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    act(() => writes.resume("alice"));
    await waitFor(() => {
      expect(trace).toEqual([...row.trace]);
      expect(otherTrace).toEqual(row.stopping ? ["DELETE"] : []);
      expect(writes.rows().find((write) => write.key === key)).toMatchObject({ status: "refused" });
    });
    const notice = writes.rows().find((write) => write.key === key);
    expect(keptWriteOf(key)).toMatchObject({
      approval: { recoverable: false, deleteCount: null },
      phase: row.stopping ? "X" : "U",
    });
    if (row.stopping) {
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      return;
    }
    if (row.result === "unconfirmed") {
      expect(notice?.status === "refused" && notice.refusal).toBeInstanceOf(
        DocumentDeleteUnconfirmed
      );
      if (notice?.status !== "refused") throw new Error("Delete must remain unresolved.");
      expect(notice.refusal.message).toMatch(
        /\b(?:could not|cannot|unable to)\b.*\b(?:confirm|verify)\b[^.!?]*\bdelet\w*/iu
      );
      expect(notice.refusal.message).toMatch(/\bcheck\b[^.!?]*\b(?:artifacts|documents)\b/iu);
      return;
    }
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    if (row.result === "delete") {
      await waitFor(() => {
        expect(trace).toEqual(["GET", "GET", "DELETE"]);
        expect(writes.rows().find((write) => write.key === key)).toBeUndefined();
      });
      return;
    }
    if (row.result === "reconfirm") {
      await waitFor(() => {
        expect(trace).toEqual(["GET", "GET"]);
        const changed = writes.rows().find((write) => write.key === key);
        expect(changed?.status === "refused" && changed.refusal).toBeInstanceOf(DeleteModeRefused);
        expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      });

      const saved = keptWriteOf(key);
      const next = signedInClient();
      const reloaded = writesOf(next);
      view.unmount();
      writes.clear();
      window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(saved));
      const reopened = render(
        <QueryClientProvider client={next}>
          <PendingWritesIndicator />
        </QueryClientProvider>
      );
      try {
        act(() => reloaded.resume("alice"));
        expect(screen.getByTestId("pending-writes")).toBeVisible();
        expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
        const write = reloaded.rows()[0];
        expect(write).toMatchObject({ status: "refused" });
        expect(write?.status === "refused" && write.refusal).toBeInstanceOf(
          WriteConfirmationRequiredError
        );
        if (write === undefined) throw new Error("The refused delete did not reload");
        act(() => reloaded.retry(write.id));
        expect(reloaded.rows()[0]).toMatchObject({ status: "refused" });
        await waitFor(() => expect(trace).toEqual(["GET", "GET", "GET"]));
      } finally {
        reopened.unmount();
        reloaded.clear();
      }
    }
  } finally {
    view.unmount();
    writes.clear();
    fetch.mockRestore();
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
