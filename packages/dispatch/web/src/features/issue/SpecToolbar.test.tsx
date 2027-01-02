import { beforeAll, expect, spyOn, test } from "bun:test";
import type { ArtifactText, Version } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: User-event yields between Save and Escape, but this row needs both in one act without a render.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { focusedName, tabComesBackTo } from "../../__tests__/held-press";
import { answerRequests } from "../../__tests__/network";
import {
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { ApiError, api } from "../../api/client";
import { pressIsArmedOwn } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { NameVersionDialog } from "../doc/NameVersionDialog";
import { type DocumentToolbar, ProofDocument } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SpecToolbar } from "./SpecToolbar";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function toolbarView(toolbar: DocumentToolbar, isClosed = false, version?: number) {
  return (
    <SpecToolbar
      isClosed={isClosed}
      onShowDiffChange={() => {}}
      onVersionChange={() => {}}
      reference={{ key: "CORE-1", kind: "spec" }}
      showDiff={false}
      toolbar={toolbar}
      version={version}
    />
  );
}

function withQueryClient() {
  const client = createQueryClient();
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
}

function renderToolbar(copied: boolean) {
  return render(
    toolbarView({
      artifactId: "artifact-1",
      connection: "connected",
      copyBlockLink: async () => copied,
      isNamingVersion: false,
      pending: undefined,
      requestNamedVersion: () => {},
      versions: [],
    }),
    { wrapper: withQueryClient() }
  );
}

test("SpecToolbar reports whether copying a document link succeeded", async () => {
  const user = userEvent.setup();
  for (const [copied, message] of [
    [true, "Copied"],
    [false, "Copy failed - select the text"],
  ] as const) {
    const view = renderToolbar(copied);
    try {
      await user.click(screen.getByRole("button", { name: "Copy link to block" }));
      expect((await screen.findByText(message)).textContent).toBe(message);
    } finally {
      view.unmount();
    }
  }
});

function unlistedToolbar(versionCount: number): DocumentToolbar {
  return {
    artifactId: "artifact-1",
    connection: "connected",
    copyBlockLink: async () => false,
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versionCount,
    versions: [],
  };
}

function versionPage(total: number, offset: number) {
  const length = Math.min(50, total - offset);
  return {
    items: Array.from(
      { length },
      (_, index): Version => ({
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-10T00:00:00Z",
        named: false,
        number: total - offset - index,
        summary: null,
      })
    ),
    limit: 50,
    offset,
    total,
  };
}

const versionTrigger = () => screen.getByRole("button", { name: /^Version/ });

test.each([1, 2, 205])(
  "the version menu reads its versions when it opens, 50 at a time, and lists all %i",
  async (total) => {
    const user = userEvent.setup();
    const read = spyOn(api, "listArtifactVersions").mockImplementation(async (_id, offset) =>
      versionPage(total, offset)
    );
    const view = render(toolbarView(unlistedToolbar(total)), { wrapper: withQueryClient() });
    try {
      expect(read).not.toHaveBeenCalled();
      await user.click(versionTrigger());
      const offsets = [0, 50, 100, 150, 200].filter((offset) => offset < total);
      for (const offset of offsets.slice(1)) {
        await user.click(await screen.findByRole("button", { name: "Load older versions" }));
        await screen.findByText(`Version ${total - offset}`);
      }
      await screen.findByText("Version 1");
      expect(screen.getAllByRole("option")).toHaveLength(total + 1);
      expect(screen.queryByRole("button", { name: "Load older versions" })).toBeNull();
      expect(read.mock.calls.map(([, offset]) => offset)).toEqual(offsets);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
);

test("the version menu offers the approved version before it has read that far", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "listArtifactVersions").mockImplementation(async (_id, offset) =>
    versionPage(53, offset)
  );
  const view = render(toolbarView({ ...unlistedToolbar(53), approvedVersion: 1 }), {
    wrapper: withQueryClient(),
  });
  try {
    await user.click(versionTrigger());
    await screen.findByText("Version 4");
    const shown = () => screen.getAllByRole("option").map((option) => option.textContent);
    expect(shown().slice(-2)).toEqual(["Version 4", "Version 1Approved"]);
    await user.click(screen.getByRole("button", { name: "Load older versions" }));
    await screen.findByText("Version 2");
    expect(shown().slice(-3)).toEqual(["Version 3", "Version 2", "Version 1Approved"]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the version menu says that its versions could not be read, and reads them again on Retry", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "listArtifactVersions")
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "down" }))
    .mockResolvedValue(versionPage(2, 0));
  const view = render(toolbarView(unlistedToolbar(2)), { wrapper: withQueryClient() });
  try {
    await user.click(versionTrigger());
    expect(await screen.findByText("Could not load older versions.")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Retry loading versions" }));
    expect(await screen.findByRole("option", { name: "Version 2" })).toBeVisible();
    expect(screen.queryByText("Could not load older versions.")).toBeNull();
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the version menu opened again shows the versions it has while it reads them again", async () => {
  const user = userEvent.setup();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0 } } });
  const first = Promise.withResolvers<ReturnType<typeof versionPage>>();
  const read = spyOn(api, "listArtifactVersions")
    .mockReturnValueOnce(first.promise)
    .mockReturnValue(Promise.withResolvers<ReturnType<typeof versionPage>>().promise);
  const view = render(
    <QueryClientProvider client={client}>{toolbarView(unlistedToolbar(2))}</QueryClientProvider>
  );
  try {
    await user.click(versionTrigger());
    expect(screen.getByText("Loading versions…")).toBeVisible();
    await act(async () => first.resolve(versionPage(2, 0)));
    expect(await screen.findByRole("option", { name: "Version 2" })).toBeVisible();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("option")).toBeNull();
    await user.click(versionTrigger());
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
    expect(screen.getByRole("option", { name: "Version 2" })).toBeVisible();
    expect(screen.queryByText("Loading versions…")).toBeNull();
  } finally {
    view.unmount();
    client.clear();
    read.mockRestore();
  }
});

test("Name on a closed issue is held and says why, keeps the focus and opens nothing", async () => {
  const user = userEvent.setup();
  const asked: string[] = [];
  const toolbar: DocumentToolbar = {
    artifactId: "artifact-1",
    connection: "connected",
    copyBlockLink: async () => false,
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () =>
      asked.push(pressIsArmedOwn(document.activeElement) ? "armed press" : "press"),
    versions: [],
  };
  const view = render(toolbarView(toolbar, true), { wrapper: withQueryClient() });
  try {
    const name = screen.getByRole("button", { name: "Name version" });
    const reason = "This issue is closed. Reopen it to name a version.";
    expect(name).toHaveAttribute("aria-disabled", "true");
    expect(name).toHaveAccessibleDescription(reason);
    expect(name).toHaveAttribute("title", reason);
    act(() => name.focus());
    await user.keyboard("{Enter}");
    await user.click(name);
    expect(name).toHaveFocus();
    expect(asked).toEqual([]);
    expect(await tabComesBackTo(user, name)).toBe(false);

    view.rerender(toolbarView({ ...toolbar, isNamingVersion: true }));
    expect(name).toHaveAttribute("aria-disabled", "true");
    expect(await tabComesBackTo(user, name)).toBe(true);
    view.rerender(toolbarView(toolbar));
    expect(name).not.toHaveAttribute("aria-disabled");
    await user.click(name);
    expect(asked).toEqual(["armed press"]);
  } finally {
    view.unmount();
  }
});

test("Name keeps the focus once its dialog closes while the version is named", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  const saved: string[] = [];
  function NamingToolbar() {
    const [open, setOpen] = useState(false);
    const [saving, setSaving] = useState(false);
    return (
      <>
        {toolbarView({
          artifactId: "artifact-1",
          connection: "connected",
          copyBlockLink: async () => false,
          isNamingVersion: saving,
          pending: undefined,
          requestNamedVersion: () => setOpen(true),
          versions: [],
        })}
        <NameVersionDialog
          error={null}
          onClose={() => setOpen(false)}
          onSave={(summary) => {
            saved.push(summary);
            setSaving(true);
            setOpen(false);
            void answer.promise.then(() => setSaving(false));
          }}
          open={open}
          saving={saving}
        />
      </>
    );
  }
  const view = render(<NamingToolbar />, { wrapper: withQueryClient() });
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const opener = screen.getByRole("button", { name: "Name version" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    const summary = within(dialog).getByRole("textbox", { name: "What changed?" });
    act(() => summary.focus());
    await user.keyboard("Tightened the intro{Enter}");
    expect(saved).toEqual(["Tightened the intro"]);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(focusedName(opener, "Name")).toBe("Name");
    expect(opener).toHaveAttribute("aria-disabled", "true");

    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(opener);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(saved).toHaveLength(1);
    expect(opener).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve());
    view.unmount();
  }
});

const summary = "Tightened the intro";
const namedVersion: Version = {
  authors: [{ id: "alice", kind: "user" }],
  created_at: "2026-09-10T00:00:00Z",
  named: true,
  number: 1,
  summary,
};

function renderNamingSpec() {
  const queryClient = createQueryClient();
  answerRequests(
    http.get("/api/v1/artifacts/:id/text", () =>
      Response.json({
        markdown: "The live document",
        token: "sha256:spec-text",
        unsettled: true,
        version: null,
      })
    ),
    ...documentSurfaceHandlers()
  );
  const { runtime } = fakeDocumentRuntime({ text: "The live document" });
  const answer = Promise.withResolvers<Version>();
  const write = spyOn(api, "createArtifactVersion").mockReturnValue(answer.promise);

  function NamingSpec() {
    const [toolbar, setToolbar] = useState<DocumentToolbar>();
    return (
      <>
        {toolbar === undefined ? null : toolbarView(toolbar)}
        <ProofDocument
          artifact={artifact}
          highlight={undefined}
          isClosed={false}
          onToolbarChange={setToolbar}
          onVersionChange={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          showDiff={false}
          user={{ kind: "user", login: "alice" }}
        />
      </>
    );
  }

  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>
              <NamingSpec />
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const stopFocusFixup = emulateChromiumFocusFixup();
  return {
    answer,
    write,
    async saveAndEscape(user: UserEvent) {
      const opener = screen.getByRole("button", { name: "Name version" });
      act(() => opener.focus());
      await user.keyboard("{Enter}");
      const dialog = screen.getByRole("dialog", { name: "Name this version" });
      const field = within(dialog).getByRole("textbox", { name: "What changed?" });
      act(() => field.focus());
      await user.keyboard(`${summary}{Enter}`);
      await waitFor(() => expect(write).toHaveBeenCalledTimes(1));
      expect(dialog).toBeInTheDocument();
      await user.keyboard("{Escape}");
      expect(dialog).not.toBeInTheDocument();
      return opener;
    },
    async close() {
      stopFocusFixup();
      view.unmount();
      await act(async () => answer.resolve(namedVersion));
      write.mockRestore();
    },
  };
}

test("a version that the address names is shown, and named in the menu's button, with no read of the list", async () => {
  const queryClient = createQueryClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  answerRequests(
    http.get("/api/v1/artifacts/:id/text", () =>
      Response.json({
        markdown: "The live document",
        token: "sha256:live",
        unsettled: true,
        version: null,
      } satisfies ArtifactText)
    ),
    ...documentSurfaceHandlers()
  );
  const read = spyOn(api, "listArtifactVersions");
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    ...namedVersion,
    markdown: "The third version",
    number: 3,
  });
  const { runtime } = fakeDocumentRuntime({ text: "The live document" });
  const unlisted = { ...artifact, version_count: 250, versions: null };

  function NamedVersion() {
    const [toolbar, setToolbar] = useState<DocumentToolbar>();
    return (
      <>
        {toolbar === undefined ? null : toolbarView(toolbar, false, 3)}
        <ProofDocument
          artifact={unlisted}
          highlight={undefined}
          isClosed={false}
          onToolbarChange={setToolbar}
          onVersionChange={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          showDiff={false}
          user={{ kind: "user", login: "alice" }}
          version={3}
        />
      </>
    );
  }

  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>
              <NamedVersion />
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(await screen.findByTestId("version-view")).toBeVisible();
    await waitFor(() => expect(versionTrigger()).toHaveTextContent(`Version 3 — ${summary}`));
    expect(getArtifactVersion).toHaveBeenCalledWith("artifact-1", 3);
    expect(read).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
    read.mockRestore();
  }
});

test("Name says it is busy once its dialog closes while the version is named", async () => {
  const naming = renderNamingSpec();
  try {
    const opener = await naming.saveAndEscape(userEvent.setup());
    expect(opener.textContent).toBe("Naming…");
    expect(opener).toHaveAccessibleName("Naming version…");
    expect(opener).toHaveAttribute("aria-disabled", "true");
    expect(opener).toHaveFocus();
  } finally {
    await naming.close();
  }
});

test("Escape in the version dialog keeps Name held while the version is named", async () => {
  const user = userEvent.setup();
  const naming = renderNamingSpec();
  try {
    const opener = await naming.saveAndEscape(user);
    expect(opener).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(naming.write).toHaveBeenCalledTimes(1);

    await act(async () => naming.answer.resolve(namedVersion));
    await waitFor(() => expect(opener).not.toHaveAttribute("aria-disabled"));
    expect(opener.textContent).toBe("Name");
    expect(opener).toHaveAccessibleName("Name version");
    expect(opener).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("dialog", { name: "Name this version" })).toBeInTheDocument();
    expect(naming.write).toHaveBeenCalledTimes(1);
  } finally {
    await naming.close();
  }
});

test("a naming save refused after Escape does not show its error on the next opening", async () => {
  const user = userEvent.setup();
  const naming = renderNamingSpec();
  try {
    const opener = await naming.saveAndEscape(user);
    expect(opener.getAttribute("aria-disabled")).toBe("true");
    await act(async () => {
      naming.answer.reject(new ApiError(400, { code: "INVALID_VERSION", error: "refused" }));
    });
    await waitFor(() => expect(opener).not.toHaveAttribute("aria-disabled"));

    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    await naming.close();
  }
});

test("Escape in the same moment as Save keeps Name held while the version is named", async () => {
  const user = userEvent.setup();
  const naming = renderNamingSpec();
  try {
    const opener = screen.getByRole("button", { name: "Name version" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    await user.type(within(dialog).getByRole("textbox", { name: "What changed?" }), summary);
    const save = within(dialog).getByRole("button", { name: "Save" });

    // Escape reaches the close handler before React draws the pending write.
    act(() => {
      save.focus();
      save.click();
      fireEvent.keyDown(save, { code: "Escape", key: "Escape" });
    });

    await waitFor(() => expect(naming.write).toHaveBeenCalledTimes(1));
    expect(dialog).not.toBeInTheDocument();
    expect(opener.getAttribute("aria-disabled")).toBe("true");
    expect(opener.textContent).toBe("Naming…");
    expect(opener).toHaveAccessibleName("Naming version…");
    expect(opener).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(naming.write).toHaveBeenCalledTimes(1);
  } finally {
    await naming.close();
  }
});
