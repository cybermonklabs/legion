import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact, ArtifactVersionBlob, ArtifactVersionContent } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode } from "../../__tests__/graph-fixture";
import { listOf, pickNamed, textBoxes } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { refreshQueries } from "../../api/query-refresh";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView } from "./ArtifactHeader";
import { FileText } from "./FileText";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "image",
  name: "diagram.png",
  primary: false,
  ref_key: "CORE-1/diagram-png",
  session_id: null,
  slug: "diagram-png",
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-09T00:00:00Z",
      mime: "image/png",
      named: false,
      number: 1,
      sha256: "first-sha",
      size: 10,
      summary: null,
    },
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-09T01:00:00Z",
      mime: "image/png",
      named: false,
      number: 2,
      sha256: "second-sha",
      size: 20,
      summary: null,
    },
  ],
} satisfies Artifact;

function renderDetails(target: Artifact) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ArtifactDetails artifact={target} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function noReferences(target: Artifact) {
  const owner = target.issue_key ?? target.project;
  return spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({
      id: target.id,
      issue_key: target.issue_key ?? undefined,
      kind: "artifact",
      project: target.project,
      ref: `dispatch://${owner}/artifact/${target.slug}`,
    }),
  });
}

async function pickCompared(user: UserEvent, side: string, version: string): Promise<void> {
  await user.click(screen.getByRole("button", { name: pickNamed(side) }));
  await user.click(
    within(screen.getByRole("listbox", { name: `${side} options` })).getByRole("option", {
      name: version,
    })
  );
}

test("ArtifactDetails compares selected blob versions side by side", async () => {
  const user = userEvent.setup();
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
    ...artifact,
  });
  const getReferences = noReferences(artifact);

  try {
    const view = renderDetails(artifact);

    expect(screen.queryByLabelText("Compare diagram.png from")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Show comparison" }));
    await pickCompared(user, "Compare diagram.png from", "Version 1");
    await pickCompared(user, "Compare diagram.png to", "Version 2");

    const comparison = await screen.findByLabelText("Blob version comparison");
    expect(comparison.textContent).toContain("Version 1");
    expect(comparison.textContent).toContain("10 B");
    expect(comparison.textContent).toContain("first-sha");
    expect(comparison.textContent).toContain("Version 2");
    expect(comparison.textContent).toContain("20 B");
    expect(comparison.textContent).toContain("second-sha");
    await pickCompared(user, "Compare diagram.png to", "Version 1");
    expect(await screen.findByText("Identical blobs.")).not.toBeNull();
    view.unmount();
  } finally {
    getArtifact.mockRestore();
    getReferences.mockRestore();
  }
});

test("a file's preview reads its bytes at /api/v2 again after a refresh while its comparison is open", async () => {
  const user = userEvent.setup();
  const file = {
    ...artifact,
    kind: "file",
    name: "notes.txt",
    slug: "notes-txt",
    versions: artifact.versions.map((version) => ({ ...version, mime: "text/plain" })),
  } satisfies Artifact;
  const read: string[] = [];
  const answer = ({ request }: { readonly request: Request }) => {
    read.push(new URL(request.url).pathname);
    return new Response("The stored notes.", {
      headers: { "Content-Disposition": "attachment", "Content-Type": "text/plain" },
    });
  };
  answerRequests(
    http.get("/api/v1/artifacts/:id/versions/:number", answer),
    http.get("/api/v2/artifacts/:id/versions/:number", answer)
  );
  const getReferences = noReferences(file);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ArtifactBlobView artifact={file} version={undefined} />
        <ArtifactDetails artifact={file} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(await screen.findByText("The stored notes.")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Show comparison" }));
    expect(await screen.findByLabelText("Blob version comparison")).toBeVisible();
    await act(async () => refreshQueries(queryClient, [{ queryKey: ["artifact", file.id] }]));

    await waitFor(() => expect(read).toHaveLength(2));
    const bytes = "/api/v2/artifacts/artifact-1/versions/2";
    expect(read).toEqual([bytes, bytes]);
  } finally {
    view.unmount();
    getReferences.mockRestore();
  }
});

test("the compare's From and To lists each hold a text box that narrows their versions", async () => {
  const user = userEvent.setup();
  const getReferences = noReferences(artifact);
  const view = renderDetails(artifact);

  try {
    await user.click(screen.getByRole("button", { name: "Show comparison" }));
    const sides = [
      { side: "Compare diagram.png from", word: "2", kept: "Version 2", gone: "Version 1" },
      { side: "Compare diagram.png to", word: "1", kept: "Version 1", gone: "Version 2" },
    ];
    for (const { side, word, kept, gone } of sides) {
      const before = new Set(textBoxes());
      await user.click(screen.getByLabelText(side));
      await waitFor(() =>
        expect(screen.queryAllByRole("option", { name: gone }).length).toBeGreaterThan(0)
      );
      const own = textBoxes().filter((box) => !before.has(box));
      expect(own, `the ${side} list holds no text box of its own`).toHaveLength(1);
      const list = listOf(own[0] as HTMLElement);
      await user.type(own[0] as HTMLElement, word);
      await waitFor(() =>
        expect(
          within(list).queryAllByRole("option", { name: gone }),
          `"${word}" leaves ${gone} in the ${side} list`
        ).toHaveLength(0)
      );
      await user.click(within(list).getByRole("option", { name: kept }));
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(screen.getByLabelText(side)).toHaveFocus();
    }
    const comparison = await screen.findByLabelText("Blob version comparison");
    expect(comparison.textContent).toContain("From · Version 2");
    expect(comparison.textContent).toContain("To · Version 1");
    view.unmount();
  } finally {
    getReferences.mockRestore();
  }
});

test("ArtifactDetails names each document version's stored size", async () => {
  const user = userEvent.setup();
  const doc: Artifact = {
    ...artifact,
    id: "artifact-doc",
    kind: "doc",
    name: "spec.md",
    slug: "spec-md",
    versions: artifact.versions.map(({ mime: _mime, sha256: _sha256, ...version }) => ({
      ...version,
      size: version.number === 1 ? 512 : 1_048_475,
    })),
  };

  const getReferences = noReferences(doc);
  const view = renderDetails(doc);
  try {
    await user.click(screen.getByRole("button", { name: "Show all versions" }));
    const versions = screen.getByRole("region", { name: "Versions for spec.md" });
    expect(versions.textContent).toContain("512 B");
    expect(versions.textContent).toContain("1023.9 KB");
    expect(versions.textContent).not.toContain("SHA-256");
  } finally {
    view.unmount();
    getReferences.mockRestore();
  }
});

test("ArtifactDetails links each inbound source to the record that cites it", async () => {
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [
      {
        created_at: "2026-09-09T01:00:00Z",
        direction: "in",
        excerpt: { text: "See dispatch://CORE-1/artifact/diagram-png before deciding." },
        kind: "mentions",
        node: graphNode({
          id: "comment-1",
          issue_key: "CORE-1",
          kind: "comment",
          project: "CORE",
          ref: "dispatch://CORE-1/comment/comment-1",
        }),
        source_seq: 1,
      },
      {
        created_at: "2026-09-09T00:30:00Z",
        direction: "in",
        excerpt: { text: "Source artifact" },
        kind: "mentions",
        node: graphNode({
          id: "artifact-source",
          issue_key: "CORE-1",
          kind: "artifact",
          project: "CORE",
          ref: "dispatch://CORE-1/artifact/source-doc",
        }),
        source_seq: 2,
      },
    ],
    node: graphNode({
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "artifact",
      project: "CORE",
      ref: "dispatch://CORE-1/artifact/diagram-png",
    }),
  });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Fix the thing",
  });
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation(
    async (refs) => ({
      targets: refs.map((ref) => ({ gone: true, kind: "artifact", name: "", ref })),
    })
  );

  try {
    const view = renderDetails(artifact);

    expect(
      (await screen.findByRole("link", { name: "Comment · CORE-1" })).getAttribute("href")
    ).toBe("/issues/CORE-1/comments/comment-1");
    expect(screen.getByRole("link", { name: "Artifact · CORE-1" }).getAttribute("href")).toBe(
      "/issues/CORE-1/artifacts/source-doc"
    );
    view.unmount();
  } finally {
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
    getReferences.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("ArtifactDetails groups a source's edges into one card and expands its clamped excerpt", async () => {
  const user = userEvent.setup();
  const long = `${"A cited passage that runs well past the clamp. ".repeat(8)}End of block.`;
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [
      {
        created_at: "2026-09-09T01:00:00Z",
        direction: "in",
        excerpt: { block_id: "b-1", text: long },
        kind: "mentions",
        node: graphNode({
          id: "artifact-source",
          issue_key: "CORE-1",
          kind: "artifact",
          project: "CORE",
          ref: "dispatch://CORE-1/artifact/source-doc",
        }),
        source_seq: 3,
      },
      {
        created_at: "2026-09-09T00:30:00Z",
        direction: "in",
        excerpt: { text: "spec.md" },
        kind: "anchored_to",
        node: graphNode({
          id: "artifact-source",
          issue_key: "CORE-1",
          kind: "artifact",
          project: "CORE",
          ref: "dispatch://CORE-1/artifact/source-doc",
        }),
        source_seq: null,
      },
    ],
    node: graphNode({
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "artifact",
      project: "CORE",
      ref: "dispatch://CORE-1/artifact/diagram-png",
    }),
  });

  try {
    const view = renderDetails(artifact);

    const references = await screen.findByRole("region", { name: "Referenced by" });
    expect(
      await within(references).findAllByRole("link", { name: "Artifact · CORE-1" })
    ).toHaveLength(1);
    expect(within(references).getByText("Anchored item")).toBeTruthy();

    const excerpt = within(references).getByText(long);
    expect(excerpt.className).toContain("line-clamp-3");
    await user.click(within(references).getByRole("button", { name: "Show more" }));
    expect(within(references).getByText(long).className).not.toContain("line-clamp-3");
    expect(within(references).getByRole("button", { name: "Show less" })).toBeTruthy();
    view.unmount();
  } finally {
    getReferences.mockRestore();
  }
});

test("ArtifactDetails fetches and renders a document diff only after the reader opens the comparison", async () => {
  const user = userEvent.setup();
  const doc: Artifact = {
    ...artifact,
    id: "artifact-doc",
    kind: "doc",
    name: "spec.md",
    slug: "spec-md",
    versions: artifact.versions.map(
      ({ mime: _mime, sha256: _sha256, size: _size, ...version }) => version
    ),
  };
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue(doc);
  const getReferences = noReferences(doc);
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_id, version) => ({
      authors: [],
      created_at: "2026-09-14T00:00:00Z",
      markdown: version === 1 ? "Before\n" : "After\n",
      named: false,
      number: version,
      summary: null,
    })
  );

  try {
    const view = renderDetails(doc);
    await screen.findByRole("button", { name: "Show comparison" });
    expect(getArtifactVersion).not.toHaveBeenCalled();
    expect(screen.queryByLabelText("Compare spec.md from")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Show comparison" }));
    expect(await screen.findByLabelText("Compare spec.md from")).not.toBeNull();
    await screen.findByText("After", { exact: false });
    expect(getArtifactVersion).toHaveBeenCalledTimes(2);

    await user.click(screen.getByRole("button", { name: "Hide comparison" }));
    expect(screen.queryByLabelText("Compare spec.md from")).not.toBeInTheDocument();
    view.unmount();
  } finally {
    getArtifact.mockRestore();
    getReferences.mockRestore();
    getArtifactVersion.mockRestore();
  }
});

test("ArtifactDetails's document compare stops loading at a version kept from a file, and diffs an empty version", async () => {
  const user = userEvent.setup();
  const doc: Artifact = {
    ...artifact,
    id: "artifact-doc",
    kind: "doc",
    name: "plan.md",
    slug: "plan-md",
    versions: [1, 2, 3].map((number) => ({
      authors: [{ id: "alice", kind: "user" as const }],
      created_at: `2026-09-09T0${number}:00:00Z`,
      named: false,
      number,
      summary: null,
    })),
  };
  const fileRead = Promise.withResolvers<ArtifactVersionContent>();
  const getReferences = noReferences(doc);
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_id, version) =>
      version === 1
        ? fileRead.promise
        : {
            authors: [],
            created_at: "2026-09-14T00:00:00Z",
            markdown: version === 2 ? "" : "After\n",
            named: false,
            number: version,
            summary: null,
          }
  );

  try {
    const view = renderDetails(doc);
    await user.click(screen.getByRole("button", { name: "Show comparison" }));
    expect(await screen.findByTestId("change-view")).toHaveTextContent("After");

    await pickCompared(user, "Compare plan.md from", "Version 1");
    expect(screen.getByText("Loading versions to compare…")).toBeInTheDocument();
    expect(screen.queryByTestId("change-view")).not.toBeInTheDocument();

    await act(async () => {
      fileRead.resolve({
        blob: new Blob(['{"markdown":""}'], { type: "application/json" }),
        mime: "application/json",
        version: 1,
      });
    });
    expect(await screen.findByText("Could not load versions to compare.")).toBeInTheDocument();
    expect(screen.queryByText("Loading versions to compare…")).not.toBeInTheDocument();
    expect(screen.queryByTestId("change-view")).not.toBeInTheDocument();
    view.unmount();
  } finally {
    getReferences.mockRestore();
    getArtifactVersion.mockRestore();
  }
});

test.each([
  ["stored-after/loaded", "to", false],
  ["stored-before/other read pending", "from", true],
  ["stored-after/other read pending", "to", true],
] as const)(
  "ArtifactDetails's document compare fails for %s",
  async (_pairing, storedSide, otherReadPending) => {
    const user = userEvent.setup();
    const doc: Artifact = {
      ...artifact,
      id: "artifact-doc",
      kind: "doc",
      name: "plan.md",
      slug: "plan-md",
      versions: [1, 2, 3].map((number) => ({
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: `2026-09-09T0${number}:00:00Z`,
        named: false,
        number,
        summary: null,
      })),
    };
    const stored: ArtifactVersionContent = {
      blob: new Blob(['{"markdown":""}'], { type: "application/json" }),
      mime: "application/json",
      version: 1,
    };
    const otherVersion = storedSide === "from" ? 3 : 2;
    const otherContent: ArtifactVersionContent = {
      authors: [],
      created_at: "2026-09-14T00:00:00Z",
      markdown: "Other version\n",
      named: false,
      number: otherVersion,
      summary: null,
    };
    const fileRead = Promise.withResolvers<ArtifactVersionContent>();
    const otherRead = Promise.withResolvers<ArtifactVersionContent>();
    const getReferences = noReferences(doc);
    const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
      async (_id, version) => {
        if (version === 1) return fileRead.promise;
        if (otherReadPending && version === otherVersion) return otherRead.promise;
        return {
          authors: [],
          created_at: "2026-09-14T00:00:00Z",
          markdown: version === 2 ? "Before\n" : "After\n",
          named: false,
          number: version,
          summary: null,
        };
      }
    );
    const view = renderDetails(doc);

    try {
      await user.click(screen.getByRole("button", { name: "Show comparison" }));
      if (otherReadPending) {
        expect(screen.getByText("Loading versions to compare…")).toBeInTheDocument();
      } else {
        expect(await screen.findByTestId("change-view")).toHaveTextContent("After");
      }

      await pickCompared(user, `Compare plan.md ${storedSide}`, "Version 1");
      expect(screen.getByText("Loading versions to compare…")).toBeInTheDocument();
      expect(screen.queryByTestId("change-view")).not.toBeInTheDocument();

      await act(async () => {
        fileRead.resolve(stored);
      });
      expect(await screen.findByText("Could not load versions to compare.")).toBeInTheDocument();
      expect(screen.queryByText("Loading versions to compare…")).not.toBeInTheDocument();
      expect(screen.queryByTestId("change-view")).not.toBeInTheDocument();
    } finally {
      view.unmount();
      await act(async () => {
        fileRead.resolve(stored);
        otherRead.resolve(otherContent);
      });
      getReferences.mockRestore();
      getArtifactVersion.mockRestore();
    }
  }
);

test("a cached stored file remains a comparison failure after the artifact becomes a document", async () => {
  const one = {
    authors: [{ id: "alice", kind: "user" as const }],
    created_at: "2026-09-09T00:00:00Z",
    mime: "text/plain",
    named: false,
    number: 1,
    sha256: "file-sha",
    size: 15,
    summary: null,
  };
  const file: Artifact = {
    ...artifact,
    id: "legacy-plan",
    kind: "file",
    name: "plan-md",
    ref_key: "CORE-1/plan-md",
    slug: "plan-md",
    versions: [one],
  };
  const doc: Artifact = {
    ...file,
    kind: "doc",
    versions: [one, { ...one, mime: "text/markdown", number: 2, sha256: "doc-sha", size: 9 }],
  };
  const bytes: ArtifactVersionBlob = {
    blob: new Blob(["Legacy version\n"], { type: "text/plain" }),
    mime: "text/plain",
    version: 1,
  };
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_id, version) =>
      version === 1
        ? bytes
        : {
            authors: [],
            created_at: one.created_at,
            markdown: "New text\n",
            named: false,
            number: 2,
            summary: null,
          }
  );
  const getArtifactVersionBytes = spyOn(api, "getArtifactVersionBytes").mockResolvedValue(bytes);
  const getReferences = noReferences(doc);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const frame = (children: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(frame(<FileText artifact={file} version={one} />));

  try {
    await screen.findByText("Legacy version", { exact: false });
    view.rerender(frame(<ArtifactDetails artifact={doc} />));
    await userEvent.setup().click(screen.getByRole("button", { name: "Show comparison" }));
    expect(await screen.findByText("Could not load versions to compare.")).toBeInTheDocument();
    expect(screen.queryByTestId("change-view")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    queryClient.clear();
    getArtifactVersion.mockRestore();
    getArtifactVersionBytes.mockRestore();
    getReferences.mockRestore();
  }
});

test("ArtifactDetails encodes an author-set block id in the source deep link", async () => {
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [
      {
        created_at: "2026-09-09T01:00:00Z",
        direction: "in",
        excerpt: { block_id: "two words%", text: "A decision block cites this." },
        kind: "mentions",
        node: graphNode({
          id: "artifact-source",
          issue_key: "CORE-1",
          kind: "artifact",
          project: "CORE",
          ref: "dispatch://CORE-1/artifact/source-doc",
        }),
        source_seq: 3,
      },
    ],
    node: graphNode({
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "artifact",
      project: "CORE",
      ref: "dispatch://CORE-1/artifact/diagram-png",
    }),
  });

  try {
    const view = renderDetails(artifact);
    const references = await screen.findByRole("region", { name: "Referenced by" });
    const source = await within(references).findByRole("link", { name: "Artifact · CORE-1" });
    expect(source.getAttribute("href")).toContain("#b-two%20words%25");
    view.unmount();
  } finally {
    getReferences.mockRestore();
  }
});
