import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { realClock } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { openList } from "../../__tests__/list-picks";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { Artifact, ArtifactReferences, DispatchEvent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { DeletedDocumentRoute } from "./DeletedDocument";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function fileArtifact(overrides: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-11-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "file-1",
    issue_key: "CORE-1",
    kind: "file",
    name: "bundle.tar.gz",
    primary: false,
    project: "CORE",
    ref_key: "CORE-1/bundle-tar-gz",
    session_id: null,
    slug: "bundle-tar-gz",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-11-10T00:00:00Z",
        mime: "application/gzip",
        named: false,
        number: 1,
        sha256: "a".repeat(64),
        size: 1024,
        summary: null,
      },
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-11-11T00:00:00Z",
        mime: "application/gzip",
        named: false,
        number: 2,
        sha256: "b".repeat(64),
        size: 2048,
        summary: null,
      },
    ],
    ...overrides,
  };
}

/** `artifact` with its version `number` deleted, as Dispatch answers it once that version's
 *  delete has landed: marked deleted by alice, and holding no bytes. */
function withVersionDeleted(artifact: Artifact, number: number): Artifact {
  return {
    ...artifact,
    versions: (artifact.versions ?? []).map((item) =>
      item.number === number
        ? {
            ...item,
            deleted_at: "2026-12-01T12:00:00Z",
            deleted_by: { id: "alice", kind: "user" },
            sha256: undefined,
          }
        : item
    ),
  };
}

function Location(): ReactNode {
  const { pathname, search } = useLocation();
  return <output data-testid="location">{`${pathname}${search}`}</output>;
}

/**
 * The file's own page, with its header, its blob view and the owner's list route: when the
 * artifact leaves the issue's list, its address draws `DeletedDocumentRoute`, and when a whole
 * delete lands, the page moves back to the issue's artifacts tab.
 */
function FilePage({ isClosed = false }: { readonly isClosed?: boolean }): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const read = useQuery({
    queryKey: ["artifacts", "CORE-1"],
    queryFn: () => api.listArtifacts("CORE-1"),
  });
  if (route?.kind === "artifacts") {
    return (
      <section aria-label="Issue artifacts">
        <ul>
          {(read.data ?? []).map((item) => (
            <li key={item.id}>{item.name}</li>
          ))}
        </ul>
      </section>
    );
  }
  const slug = route?.kind === "artifact" ? route.slug : undefined;
  const version = route?.kind === "artifact" ? route.version : undefined;
  const artifact = slug === undefined ? undefined : read.data?.find((item) => item.slug === slug);
  if (slug !== undefined && read.data !== undefined && artifact === undefined) {
    return (
      <DeletedDocumentRoute missing={<p>Not found</p>} owner={{ issue: "CORE-1" }} slug={slug} />
    );
  }
  if (artifact === undefined) return null;
  return (
    <ArtifactHeader
      artifact={artifact}
      highlight={false}
      isClosed={isClosed}
      showVersionPicker
      version={version}
    >
      <ArtifactBlobView artifact={artifact} version={version} />
    </ArtifactHeader>
  );
}

/** TanStack's own client, which a row renders under unless it names the app's (`appQueryClient`). */
function testQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
}

/** The file's page at `path` under `queryClient`, signed in as alice, as the app is whenever it
 *  draws a page (`AuthGate`), with `beside` drawn next to it under the same client. `page` draws
 *  the issue's page in place of `FilePage`. */
function renderFilePage(
  path: string,
  {
    beside = null,
    isClosed = false,
    page,
    queryClient = testQueryClient(),
  }: {
    readonly beside?: ReactNode;
    readonly isClosed?: boolean;
    readonly page?: ReactNode;
    readonly queryClient?: QueryClient;
  } = {}
) {
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        {page ?? <FilePage isClosed={isClosed} />}
        <Location />
        {beside}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

const filePath = buildIssuePath({ key: "CORE-1", kind: "artifact", slug: "bundle-tar-gz" });
const version1Path = buildIssuePath({
  key: "CORE-1",
  kind: "artifact",
  slug: "bundle-tar-gz",
  version: 1,
});
const version2Path = buildIssuePath({
  key: "CORE-1",
  kind: "artifact",
  slug: "bundle-tar-gz",
  version: 2,
});
const artifactsListPath = buildIssuePath({ key: "CORE-1", kind: "artifacts" });

const EMPTY_REFERENCES: ArtifactReferences = { outgoing: [], referenced_by: [], screenshots: [] };

// A live file's page: Delete shows; on an earlier version's page Delete version N shows; on the
// latest version's page no Delete version.
test("Delete shows on a file page, Delete version N on an earlier version, none on the latest", async () => {
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);

  const live = renderFilePage(filePath);
  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    expect(screen.getByRole("button", { name: "Delete" })).not.toBeNull();
    expect(screen.queryByRole("button", { name: /Delete version/u })).toBeNull();
  } finally {
    live.unmount();
  }

  const earlier = renderFilePage(version1Path);
  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    expect(screen.getByRole("button", { name: "Delete" })).not.toBeNull();
    expect(screen.getByRole("button", { name: "Delete version 1" })).not.toBeNull();
  } finally {
    earlier.unmount();
  }

  const latest = renderFilePage(version2Path);
  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    expect(screen.getByRole("button", { name: "Delete" })).not.toBeNull();
    expect(screen.queryByRole("button", { name: /Delete version/u })).toBeNull();
  } finally {
    latest.unmount();
    listArtifacts.mockRestore();
  }
});

// Pressing Delete opens the dialog with the spec's text, while the linked items' read is in
// flight.
test("pressing Delete opens the dialog with the spec's text and the linked items' read in flight", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);
  const pending = Promise.withResolvers<ArtifactReferences>();
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockReturnValue(
    pending.promise
  );
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));

    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    expect(dialog).toHaveTextContent(
      "Dispatch deletes every version of this file and its bytes. The history keeps a record of the delete. You cannot undo it."
    );
    expect(dialog).toHaveTextContent("Loading linked items…");
    expect(within(dialog).getByRole("button", { name: "Delete" })).not.toBeNull();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).not.toBeNull();
    expect(getArtifactReferences).toHaveBeenCalledWith("file-1");
  } finally {
    await act(async () => pending.resolve(EMPTY_REFERENCES));
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
  }
});

// The linked items' read answers items: one link for each edge, by the ref Dispatch built for it,
// a project document's comment among them, and each screenshot, and the count line.
test("linked items show one link per edge and screenshot with the count line", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue({
    outgoing: [],
    referenced_by: [
      {
        excerpt: "See the bundle",
        id: "11111111-1111-4111-8111-111111111111",
        issue_key: "CORE-1",
        kind: "comment",
        project: "CORE",
        ref: "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111",
      },
      {
        excerpt: "The bundle is out of date",
        id: "22222222-2222-4222-8222-222222222222",
        issue_key: null,
        kind: "comment",
        project: "CORE",
        ref: "dispatch://CORE/artifact/runbook-md/comment/22222222-2222-4222-8222-222222222222",
      },
    ],
    screenshots: [
      {
        check_block_id: "c-browser",
        check_issue_key: "CORE-1",
        issue_key: "CORE-1",
        ref: "dispatch://CORE-1/artifact/verification-md#b-c-browser",
        result_id: "res-1",
        screenshot: "dispatch://CORE-1/artifact/bundle-tar-gz",
      },
    ],
  });
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));

    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    expect(await within(dialog).findByText("3 items link to this file:")).not.toBeNull();
    const links = within(dialog).getAllByRole("link");
    expect(links).toHaveLength(3);
    expect(links[0]).toHaveAttribute(
      "href",
      "/issues/CORE-1/comments/11111111-1111-4111-8111-111111111111"
    );
    expect(links[1]).toHaveAttribute(
      "href",
      "/projects/CORE/documents/runbook-md?comment=22222222-2222-4222-8222-222222222222"
    );
    expect(links[1]).toHaveTextContent("CORE/runbook-md comment");
    expect(links[2]).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/verification-md#b-c-browser"
    );
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
  }
});

test("when nothing links to the file, the dialog says Nothing links to this file.", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));

    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    expect(await within(dialog).findByText("Nothing links to this file.")).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
  }
});

test("when the linked items read fails, the error shows in the dialog and Delete still sends", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [fileArtifact()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockRejectedValue(
    new ApiError(503, { code: "REFERENCES_TIMEOUT", error: "references timed out" })
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    stored = [];
    return Promise.resolve();
  });
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));

    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("references timed out");

    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledWith("file-1", keyedAttempt));
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("pressing Cancel closes the dialog without sending DELETE and keeps the file", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));

    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(deleteArtifact).not.toHaveBeenCalled();
    expect(screen.getByRole("heading", { name: "bundle.tar.gz" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("pressing Delete sends one DELETE, holds the button busy, and ignores a second press", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [fileArtifact()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(async () => {
    await landed;
    stored = [];
  });
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledTimes(1));
    const held = within(dialog).getByRole("button", { name: "Deleting…" });
    expect(held).toHaveAttribute("aria-disabled", "true");
    expect(held).not.toBeDisabled();
    await user.click(held);
    expect(deleteArtifact).toHaveBeenCalledTimes(1);

    await act(async () => land());
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("after a 204 whole delete, the page navigates to the owner's list without the file", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [fileArtifact()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    stored = [];
    return Promise.resolve();
  });
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe(artifactsListPath));
    const list = await screen.findByRole("region", { name: "Issue artifacts" });
    expect(within(list).queryByText("bundle.tar.gz")).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("after a 204 version delete, the version shows its deleted text and other versions stay", async () => {
  const user = userEvent.setup();
  let stored = fileArtifact();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const deleteArtifactVersion = spyOn(api, "deleteArtifactVersion").mockImplementation(
    (_id, number) => {
      stored = withVersionDeleted(stored, number);
      return Promise.resolve();
    }
  );
  const view = renderFilePage(version1Path);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete version 1" }));
    const dialog = screen.getByRole("dialog", { name: "Delete version 1 of bundle.tar.gz?" });
    expect(dialog).toHaveTextContent(
      "Dispatch deletes the bytes of this version. The other versions do not change. You cannot undo it."
    );
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() =>
      expect(deleteArtifactVersion).toHaveBeenCalledWith("file-1", 1, keyedAttempt)
    );
    const deleted = await screen.findByTestId("deleted-version");
    expect(deleted.textContent).toContain("Version 1 of bundle.tar.gz was deleted by alice at ");
    expect(within(deleted).queryByRole("link", { name: /Download/u })).toBeNull();
    expect(screen.getByTestId("location").textContent).toBe(version1Path);
    // Version 2 is unchanged: the page's version list names it with no "(Deleted)" beside
    // version 1's mark, and its own view still draws its bytes' download.
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const versions = await openList(user, "Version");
    expect(within(versions).getByRole("option", { name: "Version 1 (Deleted)" })).not.toBeNull();
    await user.click(within(versions).getByRole("option", { name: "Version 2" }));
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe(version2Path));
    expect(screen.queryByTestId("deleted-version")).toBeNull();
    expect(screen.getByRole("link", { name: "Download version 2" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifactVersion.mockRestore();
  }
});

// A refusal (409 ARTIFACT_VERSION_LATEST) shows its words in the dialog (role="alert").
test("a 409 ARTIFACT_VERSION_LATEST refusal shows in the dialog alert and Delete tries again", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const refusal =
    "version 1 is the latest live version of bundle.tar.gz: upload a new version first, or delete the whole file";
  const deleteArtifactVersion = spyOn(api, "deleteArtifactVersion").mockRejectedValue(
    new ApiError(409, { code: "ARTIFACT_VERSION_LATEST", error: refusal })
  );
  const view = renderFilePage(version1Path);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete version 1" }));
    const dialog = screen.getByRole("dialog", { name: "Delete version 1 of bundle.tar.gz?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("alert")).toHaveTextContent(refusal);
    expect(deleteArtifactVersion).toHaveBeenCalledTimes(1);

    // Pressing Delete tries again.
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(deleteArtifactVersion).toHaveBeenCalledTimes(2));
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifactVersion.mockRestore();
  }
});

// The request stops (a timeout, offline): the stopped write's note, and nothing reads as deleted.
test("when the delete stops, stoppedWriteNote shows and nothing reads as deleted", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new NetworkError("/api/v1/artifacts/file-1", new TypeError("Failed to fetch"))
  );
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await stopTheLateWrite(view.queryClient);

    expect(within(dialog).getByRole("alert").textContent).toBe(
      stoppedWriteNote("the delete of “bundle.tar.gz”", "made", {
        again: "Delete",
        method: "DELETE",
        stopped: new SendStoppedError(),
      })
    );
    expect(screen.getByRole("heading", { name: "bundle.tar.gz" })).not.toBeNull();
    expect(screen.queryByTestId("deleted-document")).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifact.mockRestore();
    realClock();
  }
});

// The file's `artifact.removed` from another page, while the dialog is open: the dialog closes
// and the page shows the deleted text.
test("artifact.removed from another page closes the open dialog and shows the deleted text", async () => {
  const user = userEvent.setup();
  const deletedFile = fileArtifact({
    deleted_at: "2026-12-01T12:00:00Z",
    deleted_by: { id: "bob", kind: "user" },
  });
  let deleted = false;
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation((_key, query) => {
    if (query?.include_deleted) return Promise.resolve([deleted ? deletedFile : fileArtifact()]);
    return Promise.resolve(deleted ? [] : [fileArtifact()]);
  });
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const view = renderFilePage(filePath);

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    await user.click(screen.getByRole("button", { name: "Delete" }));
    expect(screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" })).not.toBeNull();

    // Another page deletes the file; the event stream delivers artifact.removed.
    deleted = true;
    const removedEvent: DispatchEvent = {
      actor: { id: "bob", kind: "user" },
      created_at: "2026-12-01T12:00:00Z",
      id: 99,
      issue_key: "CORE-1",
      notify: false,
      payload: {
        artifact: {
          created_at: "2026-11-10T00:00:00Z",
          created_by: { id: "alice", kind: "user" },
          id: "file-1",
          issue_key: "CORE-1",
          kind: "file",
          name: "bundle.tar.gz",
          primary: false,
          project: "CORE",
          ref_key: "CORE-1/bundle-tar-gz",
          session_id: null,
          slug: "bundle-tar-gz",
          versions: [],
        },
      },
      project: "CORE",
      seq: 99,
      type: "artifact.removed",
    };
    await act(async () => {
      refreshQueries(view.queryClient, eventRefreshTargets(removedEvent, "alice"));
    });
    const page = await screen.findByTestId("deleted-document");
    expect(page.textContent).toContain("bundle.tar.gz was deleted by bob at ");
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
  }
});

// A closed issue's file is deleted as an open issue's is, back to the owner's list.
test("a closed issue's file can be deleted and returns to the owner's list", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [fileArtifact()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
    EMPTY_REFERENCES
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    stored = [];
    return Promise.resolve();
  });
  const view = renderFilePage(filePath, { isClosed: true });

  try {
    await screen.findByRole("heading", { name: "bundle.tar.gz" });
    const remove = screen.getByRole("button", { name: "Delete" });
    expect(remove).not.toHaveAttribute("aria-disabled");
    await user.click(remove);

    const dialog = screen.getByRole("dialog", { name: "Delete bundle.tar.gz?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledWith("file-1", keyedAttempt));
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe(artifactsListPath));
    const list = await screen.findByRole("region", { name: "Issue artifacts" });
    expect(within(list).queryByText("bundle.tar.gz")).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getArtifactReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

// The tab that deletes the file reads again what names it elsewhere, as the delete's
// `artifact.removed` does once the live stream brings it: the issue's summary and the names reads
// of the file's address, pinned and unpinned, which events alone keep fresh. So with that stream
// down, another page of the tab that embeds the file reads it deleted, rather than drawing it from
// the summary it held and the bytes the browser kept.
test.each([
  ["the whole file", filePath, "Delete"],
  ["an earlier version", version1Path, "Delete version 1"],
] as const)(
  "the delete of %s marks the issue's summary and the file's names reads stale",
  async (_case, path, press) => {
    const user = userEvent.setup();
    const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([fileArtifact()]);
    const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
      EMPTY_REFERENCES
    );
    const deleteArtifact = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
    const deleteArtifactVersion = spyOn(api, "deleteArtifactVersion").mockResolvedValue(undefined);
    const view = renderFilePage(path);
    // What the tab's other pages read of the file, each answered before the delete.
    const naming = [
      [
        ["issue-summary", "CORE-1"],
        {
          documents: [
            {
              id: "file-1",
              kind: "file",
              latest_version: 2,
              name: "bundle.tar.gz",
              primary: false,
              slug: "bundle-tar-gz",
            },
          ],
          key: "CORE-1",
          project: "CORE",
          status: "in_progress",
          title: "Issue one",
        },
      ],
      ...[
        "dispatch://CORE-1/artifact/bundle-tar-gz",
        "dispatch://CORE-1/artifact/bundle-tar-gz@v1",
      ].map(
        (ref) =>
          [
            ["reference-targets", [ref]],
            { targets: [{ gone: false, kind: "artifact", name: "bundle.tar.gz", ref }] },
          ] as const
      ),
    ] as const;
    for (const [queryKey, answer] of naming) view.queryClient.setQueryData(queryKey, answer);

    try {
      await screen.findByRole("heading", { name: "bundle.tar.gz" });
      await user.click(screen.getByRole("button", { name: press }));
      await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

      const fresh = naming
        .map(([queryKey]) => queryKey)
        .filter((queryKey) => view.queryClient.getQueryState(queryKey)?.isInvalidated !== true);
      expect(fresh).toEqual([]);
    } finally {
      view.unmount();
      listArtifacts.mockRestore();
      getArtifactReferences.mockRestore();
      deleteArtifact.mockRestore();
      deleteArtifactVersion.mockRestore();
    }
  }
);

/** The file's own read (`["artifact", id]`), drawn beside its page: a read the delete moves beside
 *  the owner's list. */
function FileRead(): ReactNode {
  useQuery({ queryKey: ["artifact", "file-1"], queryFn: () => api.getArtifact("file-1") });
  return null;
}

// The delete reads each read it moves once, under TanStack's client and the app's alike: its
// refresh (`fileRemovalTargets`) fetches the owner's list and the file's own read, and the wait on
// the list joins the fetch of it that refresh began. A second ask of either read would end that
// fetch and send another under TanStack's client, and send another once it settled under the
// app's (`DispatchQueryClient`).
test.each([
  ["the whole file", "TanStack's client", filePath, "Delete"],
  ["the whole file", "the app's client", filePath, "Delete"],
  ["an earlier version", "TanStack's client", version1Path, "Delete version 1"],
  ["an earlier version", "the app's client", version1Path, "Delete version 1"],
] as const)(
  "the delete of %s reads the owner's list and the file's own read once each, under %s",
  async (_case, client, path, press) => {
    const user = userEvent.setup();
    let stored: Artifact[] = [fileArtifact()];
    const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
      Promise.resolve(stored)
    );
    const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(fileArtifact());
    const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
      EMPTY_REFERENCES
    );
    const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
      stored = [];
      return Promise.resolve();
    });
    const deleteArtifactVersion = spyOn(api, "deleteArtifactVersion").mockImplementation(
      (_id, number) => {
        stored = stored.map((artifact) => withVersionDeleted(artifact, number));
        return Promise.resolve();
      }
    );
    const view = renderFilePage(path, {
      beside: <FileRead />,
      queryClient: client === "the app's client" ? appQueryClient() : testQueryClient(),
    });

    try {
      await screen.findByRole("heading", { name: "bundle.tar.gz" });
      await waitFor(() => expect(getArtifact).toHaveBeenCalledTimes(1));
      expect(listArtifacts).toHaveBeenCalledTimes(1);
      await user.click(screen.getByRole("button", { name: press }));
      await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
      await waitFor(() => {
        expect(screen.queryByRole("dialog")).toBeNull();
        expect(view.queryClient.isFetching()).toBe(0);
      });

      expect(listArtifacts).toHaveBeenCalledTimes(2);
      expect(getArtifact).toHaveBeenCalledTimes(2);
    } finally {
      view.unmount();
      listArtifacts.mockRestore();
      getArtifact.mockRestore();
      getArtifactReferences.mockRestore();
      deleteArtifact.mockRestore();
      deleteArtifactVersion.mockRestore();
    }
  }
);

/** The owner's list, `["artifacts", "CORE-1"]`, as the issue's Artifacts tab draws it: each item a
 *  link to `fileAt`. Each draw adds the names it lists to `drawn`, where one is given. */
function OwnersList({
  drawn,
  fileAt,
}: {
  readonly drawn?: string[][];
  readonly fileAt: string;
}): ReactNode {
  const read = useQuery({
    queryKey: ["artifacts", "CORE-1"],
    queryFn: () => api.listArtifacts("CORE-1"),
  });
  drawn?.push((read.data ?? []).map((item) => item.name));
  return (
    <section aria-label="Issue artifacts">
      <ul>
        {(read.data ?? []).map((item) => (
          <li key={item.id}>
            <Link to={fileAt}>{item.name}</Link>
          </li>
        ))}
      </ul>
    </section>
  );
}

/**
 * The issue's page as a reader who reaches the file at `fileAt` from its Artifacts tab finds it:
 * the tab draws the owner's list (`OwnersList`, each draw of it added to `drawn`), and the file's
 * page draws the file from its own read (`["artifact", id]`), as the issue's page draws it from
 * the issue's, so there the list is held in the cache and drawn by nothing, unless `listBeside`
 * draws it beside the file too.
 */
function TabThenFilePage({
  drawn,
  fileAt,
  listBeside,
}: {
  readonly drawn?: string[][];
  readonly fileAt: string;
  readonly listBeside: boolean;
}): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const file = useQuery({
    enabled: route?.kind === "artifact",
    queryKey: ["artifact", "file-1"],
    queryFn: () => api.getArtifact("file-1"),
  });
  if (route?.kind !== "artifact") return <OwnersList drawn={drawn} fileAt={fileAt} />;
  return (
    <>
      {file.data === undefined ? null : (
        <ArtifactHeader
          artifact={file.data}
          highlight={false}
          isClosed={false}
          showVersionPicker
          version={route.version}
        >
          <ArtifactBlobView artifact={file.data} version={route.version} />
        </ArtifactHeader>
      )}
      {listBeside ? <OwnersList fileAt={fileAt} /> : null}
    </>
  );
}

// A version delete holds its button until a read of the owner's list begun after the delete
// answered has landed, and no earlier read ends the hold: where a read of the list sent before the
// delete - a focus refetch, a stream reconnect's whole-cache refresh - is out across it and answers
// the version as it stood, where none is out, and where nothing on the file's page draws the list,
// which the Artifacts tab the reader came from left in the cache. Every read of the list begun
// after the delete is held until the row lets it land.
test.each([
  ["a read of it out across the delete", true, true],
  ["no read of it out", false, true],
  ["nothing on the file's page drawing it", false, false],
] as const)(
  "a version delete holds its button until a read of the owner's list begun after the delete lands, with %s",
  async (_case, across, listBeside) => {
    const user = userEvent.setup();
    const listKey = ["artifacts", "CORE-1"];
    const answered = [withVersionDeleted(fileArtifact(), 1)];
    let deleted = false;
    // Whether each read of the list began after the delete answered.
    const begun: boolean[] = [];
    const { promise: released, resolve: release } = Promise.withResolvers<void>();
    const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() => {
      begun.push(deleted);
      return deleted ? released.then(() => answered) : Promise.resolve([fileArtifact()]);
    });
    const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(fileArtifact());
    const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
      EMPTY_REFERENCES
    );
    const deleteArtifactVersion = spyOn(api, "deleteArtifactVersion").mockImplementation(() => {
      deleted = true;
      return Promise.resolve();
    });
    const view = renderFilePage(artifactsListPath, {
      page: <TabThenFilePage fileAt={version1Path} listBeside={listBeside} />,
    });
    const { promise: acrossAnswered, resolve: answerAcross } = Promise.withResolvers<Artifact[]>();

    try {
      await user.click(await screen.findByRole("link", { name: "bundle.tar.gz" }));
      await screen.findByRole("heading", { name: "bundle.tar.gz" });
      if (across) {
        listArtifacts.mockImplementationOnce(() => {
          begun.push(false);
          return acrossAnswered;
        });
        act(() => {
          void view.queryClient.refetchQueries({ exact: true, queryKey: listKey });
        });
      }
      await user.click(screen.getByRole("button", { name: "Delete version 1" }));
      const dialogName = "Delete version 1 of bundle.tar.gz?";
      await user.click(
        within(screen.getByRole("dialog", { name: dialogName })).getByRole("button", {
          name: "Delete",
        })
      );
      await waitFor(() => expect(deleteArtifactVersion).toHaveBeenCalledTimes(1));
      if (across) {
        // The read sent before the delete answers once the delete's refresh has asked for the
        // list again, with the version live in it.
        await waitFor(() =>
          expect(view.queryClient.getQueryState(listKey)?.isInvalidated).toBe(true)
        );
        await act(async () => answerAcross([fileArtifact()]));
      }
      await waitFor(() => expect(begun).toContain(true));
      const held = within(screen.getByRole("dialog", { name: dialogName }));
      expect(held.getByRole("button", { name: "Deleting…" })).not.toBeNull();

      await act(async () => release());
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect(view.queryClient.getQueryData<Artifact[]>(listKey)).toEqual(answered);
    } finally {
      view.unmount();
      listArtifacts.mockRestore();
      getArtifact.mockRestore();
      getArtifactReferences.mockRestore();
      deleteArtifactVersion.mockRestore();
    }
  }
);

// A whole delete takes the file out of the owner's list it goes back to at once, so the Artifacts
// tab never draws it, not even while the read of the list begun after the delete is still out. A
// read of the list sent before the delete and out across it, which answers the file as it stood,
// is cancelled, so its answer puts nothing back as it lands; the read begun after the delete still
// runs. The file's page draws no list, as the issue's page does not: the tab the reader came from
// left it in the cache, with the file in it.
test.each([
  ["no read of the list out", false],
  ["a read of the list out across the delete", true],
] as const)(
  "a whole delete takes the file out of the cached owner's list at once, with %s",
  async (_case, across) => {
    const user = userEvent.setup();
    const listKey = ["artifacts", "CORE-1"];
    let deleted = false;
    // Whether each read of the list began after the delete answered.
    const begun: boolean[] = [];
    const { promise: released, resolve: release } = Promise.withResolvers<void>();
    const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() => {
      begun.push(deleted);
      return deleted ? released.then((): Artifact[] => []) : Promise.resolve([fileArtifact()]);
    });
    const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(fileArtifact());
    const getArtifactReferences = spyOn(api, "getArtifactReferences").mockResolvedValue(
      EMPTY_REFERENCES
    );
    const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
      deleted = true;
      return Promise.resolve();
    });
    const drawn: string[][] = [];
    const view = renderFilePage(artifactsListPath, {
      page: <TabThenFilePage drawn={drawn} fileAt={filePath} listBeside={false} />,
    });
    const { promise: acrossAnswered, resolve: answerAcross } = Promise.withResolvers<Artifact[]>();

    try {
      await user.click(await screen.findByRole("link", { name: "bundle.tar.gz" }));
      await screen.findByRole("heading", { name: "bundle.tar.gz" });
      if (across) {
        listArtifacts.mockImplementationOnce(() => {
          begun.push(false);
          return acrossAnswered;
        });
        act(() => {
          void view.queryClient.refetchQueries({ exact: true, queryKey: listKey });
        });
      }
      await user.click(screen.getByRole("button", { name: "Delete" }));
      drawn.length = 0;
      await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
      await waitFor(() =>
        expect(screen.getByTestId("location").textContent).toBe(artifactsListPath)
      );
      expect(view.queryClient.getQueryData<Artifact[]>(listKey)).toEqual([]);
      if (across) {
        await act(async () => answerAcross([fileArtifact()]));
        expect(view.queryClient.getQueryData<Artifact[]>(listKey)).toEqual([]);
      }

      await waitFor(() => expect(begun).toContain(true));
      await act(async () => release());
      await waitFor(() => expect(view.queryClient.isFetching()).toBe(0));
      expect(view.queryClient.getQueryData<Artifact[]>(listKey)).toEqual([]);
      expect(drawn).not.toHaveLength(0);
      expect(drawn.filter((names) => names.includes("bundle.tar.gz"))).toEqual([]);
    } finally {
      view.unmount();
      listArtifacts.mockRestore();
      getArtifact.mockRestore();
      getArtifactReferences.mockRestore();
      deleteArtifact.mockRestore();
    }
  }
);
