import { expect, spyOn, test } from "bun:test";
import type { ArtifactVersionBlob } from "@legion/contracts";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { DispatchQueryClient } from "../../api/query-client";
import type { ArtifactWithTrees } from "../../api/types";
import { ArtifactRoutePanel } from "../artifacts/ArtifactRoutePanel";
import { FileView } from "../artifacts/FileView";
import { DocumentPage } from "../document/DocumentPage";
import { AgentFilePage } from "./AgentFilePage";

const artifact: ArtifactWithTrees = {
  created_at: "2026-12-01T00:00:00Z",
  created_by: { id: "ses-1", kind: "session" },
  id: "artifact-1",
  issue_key: null,
  kind: "image",
  name: "shot.png",
  primary: false,
  project: "",
  ref_key: "agent/ses-1/shot-png",
  session_id: "ses-1",
  slug: "shot-png",
  versions: [],
};

test("a refused read takes the artifact, and its name off the tab, until a read succeeds, and a read with no answer keeps both", async () => {
  const getAgentArtifact = spyOn(api, "getAgentArtifact").mockResolvedValue(artifact);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "artifact-1", kind: "artifact" }),
  });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/agents/ses-1/artifacts/shot-png"]}>
      <QueryClientProvider client={queryClient}>
        <AgentFilePage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const drawn = () => screen.queryByRole("heading", { name: "shot.png" });
  const readAgain = () =>
    act(() => queryClient.refetchQueries({ queryKey: ["agent-artifacts", "ses-1", "shot-png"] }));

  try {
    await waitFor(() => expect(document.title).toBe("shot.png · Dispatch"));
    expect(drawn()).not.toBeNull();

    getAgentArtifact.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    await readAgain();
    expect(document.title).toBe("Dispatch");
    expect(drawn()).toBeNull();

    getAgentArtifact.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("Dispatch");

    getAgentArtifact.mockResolvedValue(artifact);
    await readAgain();
    expect(document.title).toBe("shot.png · Dispatch");

    getAgentArtifact.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("shot.png · Dispatch");
    expect(drawn()).not.toBeNull();
    expect(
      screen.getByText("Could not refresh this artifact. Showing what was last loaded.")
    ).toBeInTheDocument();
  } finally {
    view.unmount();
    queryClient.clear();
    getReferences.mockRestore();
    getAgentArtifact.mockRestore();
  }
});

test("a text file whose read is asked again shows its text, also where the list of versions was opened meanwhile", async () => {
  const written = { authors: [], created_at: "2026-12-01T00:00:00Z", named: false, summary: null };
  const getAgentArtifact = spyOn(api, "getAgentArtifact").mockResolvedValue({
    ...artifact,
    kind: "file",
    name: "notes.txt",
    versions: [1, 2].map((number) => ({ ...written, mime: "text/plain", number, size: 5 })),
  });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "artifact-1", kind: "artifact" }),
  });
  const first = Promise.withResolvers<never>();
  const getArtifactVersionBytes = spyOn(api, "getArtifactVersionBytes")
    .mockResolvedValue({
      blob: new Blob(["hello"], { type: "text/plain" }),
      mime: "text/plain",
      version: 2,
    })
    .mockReturnValueOnce(first.promise);
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retryDelay: 1, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/agents/ses-1/artifacts/shot-png"]}>
      <QueryClientProvider client={queryClient}>
        <AgentFilePage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const menu = await screen.findByRole("button", { name: /^Version\b/u });
    await waitFor(() => expect(getArtifactVersionBytes).toHaveBeenCalledTimes(1));
    act(() => menu.click());
    expect(screen.getByRole("option", { name: /^Version 1\b/u })).toBeInTheDocument();
    await act(async () => first.reject(noAnswer()));
    expect(await screen.findByText("hello")).toBeInTheDocument();
  } finally {
    view.unmount();
    queryClient.clear();
    getReferences.mockRestore();
    getAgentArtifact.mockRestore();
    getArtifactVersionBytes.mockRestore();
  }
});

test.each(["first", "later"] as const)(
  "the %s read of a file answered 200 with a page that is no file of Dispatch's is a failed read, and Retry reads the file",
  async (when) => {
    const version = {
      authors: [],
      created_at: "2026-12-01T00:00:00Z",
      mime: "text/plain",
      named: false,
      number: 1,
      size: 5,
      summary: null,
    };
    const getAgentArtifact = spyOn(api, "getAgentArtifact").mockResolvedValue({
      ...artifact,
      kind: "file",
      name: "notes.txt",
      versions: [version],
    });
    const getReferences = spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "artifact-1", kind: "artifact" }),
    });
    let signIn = when === "first";
    answerRequests(
      http.get("/api/v2/artifacts/artifact-1/versions/1", () =>
        signIn
          ? new Response("<h1>Sign in</h1>", { headers: { "Content-Type": "text/html" } })
          : new Response("hello", {
              headers: { "Content-Disposition": "attachment", "Content-Type": "text/plain" },
            })
      )
    );
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const view = render(
      <MemoryRouter initialEntries={["/agents/ses-1/artifacts/shot-png"]}>
        <QueryClientProvider client={queryClient}>
          <AgentFilePage />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const old = "Could not refresh this artifact. Showing what was last loaded.";
    const failed = when === "first" ? /^Dispatch could not read this file/u : old;

    try {
      if (when === "later") {
        expect(await screen.findByText("hello")).toBeVisible();
        signIn = true;
        await act(() =>
          queryClient.refetchQueries({
            exact: true,
            queryKey: ["artifact", "artifact-1", "version", 1, "bytes"],
          })
        );
      }
      expect(await screen.findByText(failed)).toBeVisible();
      expect(screen.queryByText("hello") !== null).toBe(when === "later");
      expect(screen.queryByText(/Sign in/u)).toBeNull();

      signIn = false;
      act(() => screen.getByRole("button", { name: "Retry" }).click());
      await waitFor(() => expect(screen.queryByText(failed)).toBeNull());
      expect(await screen.findByText("hello")).toBeVisible();
    } finally {
      view.unmount();
      queryClient.clear();
      getReferences.mockRestore();
      getAgentArtifact.mockRestore();
    }
  }
);

function IssueFilePage() {
  const queryKey = ["artifact", "artifact-1"];
  const artifact = useQuery({ queryFn: () => api.getArtifactWithVersions("artifact-1"), queryKey });
  const read = usePageRead(queryKey, artifact);
  const route = { key: "CORE-1", kind: "artifact" as const, slug: "shot-png" };
  return (
    <ArtifactRoutePanel
      active
      artifact={artifact.data}
      artifactRead={read}
      artifactReadKey={queryKey}
      artifactRoute={route}
      isClosed={false}
      isPrimaryArtifactRoute={false}
      listSearch=""
      mounted
      onShowDiffChange={() => undefined}
      route={route}
      showDiff={false}
      toolbar={undefined}
    >
      {null}
    </ArtifactRoutePanel>
  );
}

test.each(
  (["agent page", "project page", "issue page", "standalone"] as const).flatMap((surface) =>
    (
      [
        ["text", "notes.txt", "text/plain", "hello"],
        [
          "typed picture",
          "map.svg",
          "image/svg+xml",
          '<svg xmlns="http://www.w3.org/2000/svg"><text>Private map</text></svg>',
        ],
        ["audio", "tone.wav", "audio/wav", "RIFF"],
      ] as const
    ).flatMap(([kind, name, mime, contents]) =>
      (["bytes refusal", "no answer"] as const).map(
        (ending) => [surface, kind, ending, name, mime, contents] as const
      )
    )
  )
)(
  "a %s %s file recovers from %s through the reads that failed",
  async (surface, kind, ending, name, mime, contents) => {
    const written = {
      authors: [],
      created_at: "2026-12-01T00:00:00Z",
      named: false,
      summary: null,
    };
    const version = { ...written, mime, number: 2, size: contents.length };
    const file: ArtifactWithTrees = {
      ...artifact,
      kind: "file",
      name,
      versions: [{ ...version, number: 1 }, version],
      ...(surface === "project page"
        ? { project: "CORE", ref_key: "CORE/shot-png", session_id: null }
        : surface === "issue page"
          ? { issue_key: "CORE-1", project: "CORE", ref_key: "CORE-1/shot-png", session_id: null }
          : {}),
    };
    const content: ArtifactVersionBlob = {
      blob: new Blob([contents], { type: mime }),
      mime,
      version: 2,
    };
    const getAgentArtifact = spyOn(api, "getAgentArtifact").mockResolvedValue(file);
    const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(file);
    const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue(file);
    const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue({
      rows: [],
    });
    const metadataRead =
      surface === "project page"
        ? getProjectArtifact
        : surface === "issue page"
          ? getArtifactWithVersions
          : getAgentArtifact;
    const metadataKey =
      surface === "project page"
        ? ["artifact-ref", "CORE/shot-png"]
        : surface === "issue page"
          ? ["artifact", "artifact-1"]
          : ["agent-artifacts", "ses-1", "shot-png"];
    const getReferences = spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "artifact-1", kind: "artifact" }),
    });
    const getArtifactVersionBytes = spyOn(api, "getArtifactVersionBytes").mockResolvedValue(
      content
    );
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const view = render(
      <MemoryRouter
        initialEntries={[
          surface === "project page"
            ? "/projects/CORE/documents/shot-png"
            : surface === "issue page"
              ? "/issues/CORE-1/artifacts/shot-png"
              : "/agents/ses-1/artifacts/shot-png",
        ]}
      >
        <QueryClientProvider client={queryClient}>
          {surface === "agent page" ? (
            <AgentFilePage />
          ) : surface === "project page" ? (
            <DocumentPage />
          ) : surface === "issue page" ? (
            <IssueFilePage />
          ) : (
            <FileView artifact={file} version={version} />
          )}
        </QueryClientProvider>
      </MemoryRouter>
    );
    const player = () => view.container.querySelector("audio");
    const drawn = () => {
      if (kind === "audio") return player() !== null;
      const copy = view.container.querySelector("[data-file-view-drawn]");
      return kind === "text"
        ? copy?.textContent?.trim() === "hello"
        : copy?.getAttribute("src")?.startsWith("data:image/svg+xml;") === true;
    };
    const readMetadata = async () => {
      if (surface === "standalone") return;
      await act(() =>
        queryClient.refetchQueries({
          exact: true,
          queryKey: metadataKey,
        })
      );
    };
    const readBytes = async () => {
      await act(() =>
        queryClient.refetchQueries({
          exact: true,
          queryKey: ["artifact", "artifact-1", "version", 2, kind === "audio" ? "media" : "bytes"],
        })
      );
      await afterFrameAndTasks();
    };
    const retryOf = (message: string) => {
      const retry = screen
        .queryByText(message)
        ?.closest('[role="alert"]')
        ?.querySelector<HTMLButtonElement>("button");
      if (retry === undefined || retry === null) throw new Error(`No Retry for "${message}".`);
      return retry;
    };
    const versionRead: Parameters<typeof api.getArtifactVersionBytes> =
      kind === "audio" ? ["artifact-1", 2, { cache: "no-store" }] : ["artifact-1", 2];
    const denied = "Dispatch could not read this file (403).";
    const old = `Could not refresh this ${
      surface === "project page" ? "document" : "artifact"
    }. Showing what was last loaded.`;
    const title =
      surface === "agent page"
        ? `${name} · Dispatch`
        : surface === "project page"
          ? `${name} · CORE · Dispatch`
          : undefined;

    try {
      await waitFor(() => expect(drawn()).toBe(true), { onTimeout: (error) => error });
      if (title !== undefined) expect(document.title).toBe(title);
      const loadedPlayer = player();
      const samePlayer = () => player() === loadedPlayer;

      if (ending === "no answer") {
        metadataRead.mockRejectedValue(noAnswer());
        await readMetadata();
        getArtifactVersionBytes.mockRejectedValue(noAnswer());
        await readBytes();
        expect(drawn()).toBe(true);
        expect(samePlayer()).toBe(true);
        if (title !== undefined) expect(document.title).toBe(title);
        expect(screen.queryAllByText(/^Could not refresh/).map((line) => line.textContent)).toEqual(
          surface === "standalone" ? [] : [old]
        );
        if (surface === "standalone") {
          getArtifactVersionBytes.mockResolvedValue(content);
          await readBytes();
          expect(drawn()).toBe(true);
          expect(screen.queryAllByText(/^Could not refresh/)).toEqual([]);
          return;
        }

        const refreshed = Promise.withResolvers<ArtifactVersionBlob>();
        const metadata = Promise.withResolvers<ArtifactWithTrees>();
        getArtifactVersionBytes.mockReturnValue(refreshed.promise);
        metadataRead.mockReturnValue(metadata.promise);
        const before = {
          bytes: getArtifactVersionBytes.mock.calls.length,
          metadata: metadataRead.mock.calls.length,
        };
        const retry = retryOf(old);
        act(() => retry.click());
        await afterFrameAndTasks();
        expect(getArtifactVersionBytes.mock.calls.length).toBe(before.bytes + 1);
        expect(getArtifactVersionBytes.mock.calls.at(-1)).toEqual(versionRead);
        expect(metadataRead.mock.calls.length).toBe(before.metadata + 1);
        expect(retry.getAttribute("aria-disabled")).toBe("true");
        expect(drawn()).toBe(true);
        await act(async () => metadata.resolve(file));
        await afterFrameAndTasks();
        expect(drawn()).toBe(true);
        expect(screen.queryAllByText(/^Could not refresh/).map((line) => line.textContent)).toEqual(
          [old]
        );
        await act(async () => refreshed.resolve(content));
        await waitFor(() => expect(screen.queryByText(old) !== null).toBe(false), {
          onTimeout: (error) => error,
        });
        expect(drawn()).toBe(true);
        expect(samePlayer()).toBe(true);
        return;
      }

      metadataRead.mockRejectedValue(noAnswer());
      await readMetadata();
      getArtifactVersionBytes.mockRejectedValue(refusal());
      await readBytes();
      expect(drawn()).toBe(false);
      if (title !== undefined) expect(document.title).toBe("Dispatch");
      expect(screen.queryByText(denied) !== null).toBe(true);

      metadataRead.mockResolvedValue(file);
      await readMetadata();
      expect(drawn()).toBe(false);
      if (title !== undefined) expect(document.title).toBe("Dispatch");

      getArtifactVersionBytes.mockRejectedValue(noAnswer());
      await readBytes();
      expect(drawn()).toBe(false);
      if (title !== undefined) expect(document.title).toBe("Dispatch");
      expect(screen.queryByText(denied) !== null).toBe(true);
      expect(screen.queryByText("Dispatch could not read this file (503).") !== null).toBe(false);

      getArtifactVersionBytes.mockRejectedValue(new TypeError("The bytes broke off."));
      await readBytes();
      expect(drawn()).toBe(false);
      if (title !== undefined) expect(document.title).toBe("Dispatch");
      expect(screen.queryByText(denied) !== null).toBe(true);

      const recovered = Promise.withResolvers<ArtifactVersionBlob>();
      getArtifactVersionBytes.mockReturnValue(recovered.promise);
      const reads = {
        bytes: getArtifactVersionBytes.mock.calls.length,
        metadata: metadataRead.mock.calls.length,
      };
      const retry = retryOf(denied);
      act(() => retry.click());
      await waitFor(() => expect(getArtifactVersionBytes.mock.calls.length).toBe(reads.bytes + 1), {
        onTimeout: (error) => error,
      });
      expect(getArtifactVersionBytes.mock.calls.at(-1)).toEqual(versionRead);
      expect(metadataRead.mock.calls.length).toBe(reads.metadata);
      await waitFor(() => expect(retry.getAttribute("aria-disabled")).toBe("true"), {
        onTimeout: (error) => error,
      });
      expect(retry.textContent).toBe("Retrying…");
      expect(retry.disabled).toBe(false);
      expect(drawn()).toBe(false);
      if (title !== undefined) expect(document.title).toBe("Dispatch");

      await act(async () => recovered.resolve(content));
      await waitFor(() => expect(drawn()).toBe(true), { onTimeout: (error) => error });
      if (title !== undefined) expect(document.title).toBe(title);
      expect(screen.queryByText(denied) !== null).toBe(false);
    } finally {
      view.unmount();
      queryClient.clear();
      getReferences.mockRestore();
      getAgentArtifact.mockRestore();
      getProjectArtifact.mockRestore();
      getArtifactWithVersions.mockRestore();
      getArtifactSubscribers.mockRestore();
      getArtifactVersionBytes.mockRestore();
    }
  }
);

test("an audio file whose first read gets no answer says so, and Retry brings the player", async () => {
  const version = {
    authors: [],
    created_at: "2026-12-01T00:00:00Z",
    mime: "audio/wav",
    named: false,
    number: 1,
    size: 4,
    summary: null,
  };
  const file = { ...artifact, kind: "file" as const, name: "tone.wav", versions: [version] };
  const getArtifactVersionBytes = spyOn(api, "getArtifactVersionBytes").mockRejectedValue(
    noAnswer()
  );
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <FileView artifact={file} version={version} />
    </QueryClientProvider>
  );
  try {
    expect(await screen.findByText(/^Dispatch could not read this file/)).toBeVisible();
    expect(view.container.querySelector("audio")).toBeNull();

    getArtifactVersionBytes.mockResolvedValue({
      blob: new Blob(["RIFF"], { type: "audio/wav" }),
      mime: "audio/wav",
      version: 1,
    });
    act(() => screen.getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(view.container.querySelector("audio")).not.toBeNull());
    expect(screen.queryByText(/^Dispatch could not read this file/)).toBeNull();
  } finally {
    view.unmount();
    queryClient.clear();
    getArtifactVersionBytes.mockRestore();
  }
});
