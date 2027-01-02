import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Version } from "@legion/contracts";
import { COPY_HEARD_ATTRIBUTE } from "@legion/design/ui";
import { QueryClientProvider } from "@tanstack/react-query";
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

function toolbarView(toolbar: DocumentToolbar, isClosed = false) {
  return (
    <SpecToolbar
      isClosed={isClosed}
      onShowDiffChange={() => {}}
      onVersionChange={() => {}}
      reference={{ key: "CORE-1", kind: "spec" }}
      showDiff={false}
      toolbar={toolbar}
      version={undefined}
    />
  );
}

function withQueryClient() {
  const client = createQueryClient();
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
}

const LINK = "https://dispatch.test/CORE-1/spec#b-one";

for (const { heard, link, refused, shown } of [
  { heard: "Copied to the clipboard", link: LINK, refused: false, shown: "Copied" },
  { heard: "Copy failed", link: LINK, refused: true, shown: `Copy failed - ${LINK}` },
  { heard: "Copy failed", link: undefined, refused: false, shown: "Copy failed" },
]) {
  test(`Copy link ${link === undefined ? "with no block selected" : refused ? "in a browser that refuses the clipboard" : "to a block"} says "${heard}" in a line that stood empty before the press`, async () => {
    const user = userEvent.setup();
    const write = spyOn(navigator.clipboard, "writeText").mockImplementation(async () => {
      if (refused) throw new Error("denied");
    });
    document.querySelector(`[${COPY_HEARD_ATTRIBUTE}]`)?.remove();
    const view = render(
      toolbarView({
        artifactId: "artifact-1",
        blockLink: () => link,
        connection: "connected",
        isNamingVersion: false,
        pending: undefined,
        requestNamedVersion: () => {},
        versions: [],
      }),
      { wrapper: withQueryClient() }
    );
    try {
      const copy = screen.getByRole("button", { name: "Copy link to block" });
      const line = document.querySelector(`[${COPY_HEARD_ATTRIBUTE}]`);
      expect(line).toBeEmptyDOMElement();
      await user.click(copy);
      await waitFor(() => expect(line?.textContent).toBe(heard));
      expect(write.mock.calls).toEqual(link === undefined ? [] : [[link]]);
      expect(view.container.querySelector("[data-copy-status]")?.textContent).toBe(shown);
    } finally {
      view.unmount();
      write.mockRestore();
    }
  });
}

test("Name on a closed issue is held and says why, keeps the focus and opens nothing", async () => {
  const user = userEvent.setup();
  const asked: string[] = [];
  const toolbar: DocumentToolbar = {
    artifactId: "artifact-1",
    connection: "connected",
    blockLink: () => undefined,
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
          blockLink: () => undefined,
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
