import { afterEach, expect, jest, mock, spyOn, test } from "bun:test";
import {
  type DocumentConnection,
  deletePendingEdits,
  openPendingEdits,
} from "@legion/proof-editor/transport";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, renderHook, waitFor } from "@testing-library/react";
import { Profiler, type ReactNode, useEffect } from "react";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import type { ArtifactText } from "../../api/types";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ConnectionDot } from "./ConnectionDot";
import type { ConnectDocument } from "./connection";
import type { EditorHandle } from "./editor";
import { createPendingWaiter } from "./pending-waiter";
import { DocumentRuntime } from "./runtime";
import { compiledBlockSchema, compiledSchemaCreatable } from "./schema";
import { type LiveEditorOptions, useLiveDocument } from "./useLiveDocument";

const ID = "hook-document";
const TEXT_KEY = ["artifact", ID, "text"];
const TEXT: ArtifactText = {
  markdown: "A live document",
  token: "sha256:live",
  version: null,
  unsettled: true,
};
const SCHEMA_ERROR = new ApiError(409, { code: "DOC_SCHEMA", error: "Cannot read this tree" });
const REBUILD_ERROR = new ApiError(409, {
  code: "DOCUMENT_UNLOADABLE",
  error: "Cannot load the stored history",
});
const NEWER_ERROR = new ApiError(409, {
  code: "DOC_NEWER_CONTENT",
  error: "This content requires a newer build",
});

let restoreTextReads: (() => void) | undefined;
afterEach(() => {
  restoreTextReads?.();
  restoreTextReads = undefined;
});

const editorOptions = (): LiveEditorOptions => ({
  onAskBlockHosts() {},
  user: { color: "#0369a1", name: "alice" },
  watchPicture: () => () => {},
});
const access = (readOnly: boolean) => (readOnly ? "read" : "edit");

function fixture() {
  const root = document.createElement("div");
  const rootRef = { current: root };
  const fake = fakeDocumentRuntime({ text: TEXT.markdown });
  const loadTransport = spyOn(fake.runtime, "loadTransport");
  const readText = spyOn(api, "getArtifactText").mockResolvedValue(TEXT);
  restoreTextReads = () => readText.mockRestore();
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: Infinity, retry: false, staleTime: Infinity } },
  });
  const waiter = createPendingWaiter();
  const onConstructed = mock((_editor: Pick<EditorHandle, "view">) => {});
  const unbind = mock(() => {});
  const onBuilt = mock((_editor: EditorHandle, _connection: DocumentConnection) => unbind);
  const onTorndown = mock(() => {});
  const underRuntime = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <DocumentRuntime.Provider value={fake.runtime}>{children}</DocumentRuntime.Provider>
    </QueryClientProvider>
  );
  const render = (artifactId = ID) =>
    renderHook(
      (artifactId: string) => {
        const live = useLiveDocument({
          access,
          artifactId,
          root: rootRef,
          editorOptions,
          onConstructed,
          onBuilt,
          onTorndown,
        });
        useEffect(() => waiter.follow(artifactId, live.pending), [artifactId, live.pending]);
        return live;
      },
      { initialProps: artifactId, wrapper: underRuntime }
    );
  return {
    client,
    fake,
    loadTransport,
    onBuilt,
    onConstructed,
    onTorndown,
    readText,
    render,
    root,
    unbind,
    waiter,
  };
}

async function flush() {
  await act(settle);
}

// Move exactly across one retry boundary. Bun runs a zero-delay timer one ms after it is set.
async function advance(ms: number) {
  await act(async () => {
    jest.advanceTimersByTime(ms);
    await settle();
  });
}

test("H1: mounting starts one transport load and a fresh read even with fresh cached text", async () => {
  const f = fixture();
  f.client.setQueryData(TEXT_KEY, TEXT);
  const text = Promise.withResolvers<ArtifactText>();
  f.readText.mockReturnValue(text.promise);
  const hook = f.render();
  expect(hook.result.current).toMatchObject({ phase: "admitting", connection: "connecting" });
  expect(f.readText.mock.calls).toEqual([[ID]]);
  expect(f.loadTransport).toHaveBeenCalledTimes(1);
  expect(f.fake.connections).toHaveLength(0);
  hook.unmount();
  await act(async () => text.resolve(TEXT));
});

test("H2: settling a read and transport after unmount opens no connection or editor", async () => {
  const f = fixture();
  const text = Promise.withResolvers<ArtifactText>();
  const transport = Promise.withResolvers<ConnectDocument>();
  const open = await f.fake.runtime.loadTransport();
  f.loadTransport.mockReturnValue(transport.promise);
  f.readText.mockReturnValue(text.promise);
  const hook = f.render();
  expect(hook.result.current.phase).toBe("admitting");
  hook.unmount();
  await act(async () => {
    text.resolve(TEXT);
    transport.resolve(open);
  });
  expect(f.fake.connections).toHaveLength(0);
  expect(f.fake.editors).toHaveLength(0);
});

test.each([undefined, 0, 3])(
  "H3: the socket waits for both reads and sends the compiled schema and the read's delete count %s",
  async (deleteCount) => {
    const f = fixture();
    const open = await f.fake.runtime.loadTransport();
    const transport = Promise.withResolvers<typeof open>();
    const text = Promise.withResolvers<ArtifactText>();
    f.loadTransport.mockReturnValue(transport.promise);
    f.readText.mockReturnValue(text.promise);
    const hook = f.render();
    await act(async () => text.resolve({ ...TEXT, delete_count: deleteCount }));
    expect(hook.result.current.phase).toBe("admitting");
    expect(f.fake.connections).toHaveLength(0);
    await act(async () => transport.resolve(open));
    expect(hook.result.current.phase).toBe("connecting");
    expect(f.fake.connections).toHaveLength(1);
    expect(f.fake.callbacks[0]).toMatchObject({
      deleteCount,
      schemaCreatable: compiledSchemaCreatable,
      schemaVersion: compiledBlockSchema.version,
    });
  }
);

test("H4: an outside-schema text read blocks the connection and offers repair", async () => {
  const f = fixture();
  f.readText.mockRejectedValue(SCHEMA_ERROR);
  const { result } = f.render();
  await flush();
  expect(result.current).toMatchObject({
    phase: "blocked",
    admission: { kind: "repair", message: SCHEMA_ERROR.message },
    connection: "failed",
  });
  expect(f.fake.connections).toHaveLength(0);
});

test("H5: unloadable history blocks the connection and offers rebuild", async () => {
  const f = fixture();
  f.readText.mockRejectedValue(REBUILD_ERROR);
  const { result } = f.render();
  await flush();
  expect(result.current).toMatchObject({
    phase: "blocked",
    admission: { kind: "rebuild", message: REBUILD_ERROR.message },
    connection: "failed",
  });
  expect(f.fake.connections).toHaveLength(0);
});

test("H6: newer content is reread after 0, 1, 2, 4, 8, 60 and 60 seconds", async () => {
  await onFakeClock(async () => {
    const f = fixture();
    f.readText.mockRejectedValue(NEWER_ERROR);
    const hook = f.render();
    try {
      await flush();
      for (const [i, delay] of [0, 1_000, 2_000, 4_000, 8_000, 60_000, 60_000].entries()) {
        expect(hook.result.current).toMatchObject({
          phase: "newer",
          admission: { kind: "newer", message: NEWER_ERROR.message },
          connection: "connecting",
        });
        expect(f.fake.connections).toHaveLength(0);
        expect(f.readText).toHaveBeenCalledTimes(i + 1);
        if (i === 6) f.readText.mockResolvedValue(TEXT);
        if (delay > 0) {
          await advance(delay - 1);
          expect(f.readText).toHaveBeenCalledTimes(i + 1);
        }
        await advance(delay === 0 ? 0 : 1);
        expect(f.readText).toHaveBeenCalledTimes(i + 2);
      }
      expect(hook.result.current.phase).toBe("connecting");
      expect(hook.result.current.admission).toBeUndefined();
      expect(f.fake.connections).toHaveLength(1);
    } finally {
      hook.unmount();
    }
  });
});

test("H7: another failed read reports its error without connecting", async () => {
  const f = fixture();
  f.readText.mockRejectedValue(new Error("Text read failed"));
  const { result } = f.render();
  await flush();
  expect(result.current).toMatchObject({
    phase: "blocked",
    admission: { kind: "failed", message: "Text read failed" },
    connection: "failed",
  });
  expect(f.fake.connections).toHaveLength(0);
});

test.each([
  [404, "ARTIFACT_NOT_FOUND", 0],
  [404, "PROXY_NOT_FOUND", 1],
  [410, "ARTIFACT_DELETED", 0],
  [410, "PROXY_NOT_FOUND", 1],
] as const)("H8: a %d with %s leaves %d saved edits", async (status, code, kept) => {
  const artifactId = `${ID}-${status}-${code}`;
  const store = await openPendingEdits(artifactId, 1);
  if (store === undefined) throw new Error("Could not open pending edits");
  await store.record(Uint8Array.of(0)).written;
  store.close();
  const f = fixture();
  f.readText.mockRejectedValue(new ApiError(status, { code, error: "Not found" }));
  const hook = f.render(artifactId);
  try {
    await waitFor(() => expect(hook.result.current.admission?.kind).toBe("failed"));
    const reopened = await openPendingEdits(artifactId, 2);
    if (reopened === undefined) throw new Error("Could not reopen pending edits");
    try {
      expect(await reopened.count()).toBe(kept);
    } finally {
      reopened.close();
    }
    expect(f.fake.connections).toHaveLength(0);
  } finally {
    hook.unmount();
    await deletePendingEdits(artifactId);
  }
});

test.each([SCHEMA_ERROR, REBUILD_ERROR])(
  "H9: a successful refetch after %s starts a new admission",
  async (error) => {
    const f = fixture();
    f.readText.mockRejectedValue(error);
    const { result } = f.render();
    await flush();
    expect(result.current.phase).toBe("blocked");
    const fresh = Promise.withResolvers<ArtifactText>();
    f.readText.mockResolvedValueOnce(TEXT).mockReturnValue(fresh.promise);
    await act(async () => {
      await f.client.invalidateQueries({ queryKey: TEXT_KEY });
    });
    await waitFor(() => expect(result.current.phase).toBe("admitting"));
    expect(f.fake.connections).toHaveLength(0);
    await act(async () => fresh.resolve(TEXT));
    expect(result.current.phase).toBe("connecting");
    expect(f.fake.connections).toHaveLength(1);
  }
);

test("H10: a read-only socket admission sets schemaReadOnly before any editor exists", async () => {
  const f = fixture();
  const { result } = f.render();
  await flush();
  expect(result.current.phase).toBe("connecting");
  act(() => f.fake.admit(true));
  expect(result.current.schemaReadOnly).toBe(true);
  expect(f.fake.editors).toHaveLength(0);
});

test("H11: sync builds from the socket's document and gives the host its view before it finishes", async () => {
  const f = fixture();
  const release = f.fake.holdBuilds();
  const { result } = f.render();
  await flush();
  await act(async () => {
    f.fake.admit(true);
    f.fake.sync();
  });
  expect(result.current.phase).toBe("building");
  expect(result.current.editor).toBeUndefined();
  const view = f.onConstructed.mock.calls[0]?.[0].view;
  if (view === undefined) throw new Error("Sync did not construct an editor");
  expect(view.dom.textContent).toContain(TEXT.markdown);
  expect(view.editable).toBe(false);
  expect(f.onConstructed).toHaveBeenCalledTimes(1);
  expect(f.onBuilt).not.toHaveBeenCalled();
  await act(async () => release());
});

test("H12: a read-only admission changes the construction's access during the build", async () => {
  const f = fixture();
  const release = f.fake.holdBuilds();
  const { result } = f.render();
  await flush();
  await act(async () => f.fake.sync());
  expect(result.current.phase).toBe("building");
  expect(f.onConstructed).toHaveBeenCalledTimes(1);
  const view = f.onConstructed.mock.calls[0]?.[0].view;
  expect(view?.editable).toBe(true);
  act(() => f.fake.admit(true));
  expect(result.current.phase).toBe("building");
  expect(result.current.schemaReadOnly).toBe(true);
  expect(f.onConstructed).toHaveBeenCalledTimes(1);
  expect(view?.editable).toBe(false);
  await act(async () => release());
});

test("H13: a completed build reveals its editor and hands it to the host once", async () => {
  const f = fixture();
  const release = f.fake.holdBuilds();
  const { result } = f.render();
  await flush();
  await act(async () => f.fake.sync());
  expect(result.current.phase).toBe("building");
  expect(f.root.style.display).toBe("none");
  await act(async () => release());
  expect(result.current.phase).toBe("built");
  const editor = result.current.editor;
  if (editor === undefined) throw new Error("The build did not expose its editor");
  expect(editor.view.dom).toBe(f.root);
  expect(f.root.style.display).toBe("");
  expect(f.onBuilt).toHaveBeenCalledTimes(1);
  expect(f.onBuilt.mock.calls[0]?.[0]).toBe(editor);
  expect(f.onBuilt.mock.calls[0]?.[1]).toBe(f.fake.connections[0]);
});

test("H14: successful and failed refetches leave the built editor and connection in place", async () => {
  const f = fixture();
  const { result } = f.render();
  await flush();
  await act(async () => {
    f.fake.status("connected");
    f.fake.sync();
  });
  const editor = result.current.editor;
  expect(editor).toBeDefined();
  for (const error of [
    new ApiError(500, { code: "INTERNAL", error: "Server failed" }),
    new ApiError(503, { code: "DOC_SERVICE_UNAVAILABLE", error: "Store unavailable" }),
    new TypeError("Failed to fetch"),
    undefined,
  ]) {
    if (error === undefined) f.readText.mockResolvedValue(TEXT);
    else f.readText.mockRejectedValue(error);
    await act(async () => {
      await f.client.invalidateQueries({ queryKey: TEXT_KEY });
    });
    expect(f.client.getQueryState(TEXT_KEY)?.status).toBe(
      error === undefined ? "success" : "error"
    );
    expect(result.current).toMatchObject({ phase: "built", connection: "connected" });
    expect(result.current.editor).toBe(editor);
    expect(f.fake.connections).toHaveLength(1);
    expect(f.fake.connections[0]?.destroyed).toBe(false);
    expect(f.fake.editors).toHaveLength(1);
    expect(f.fake.editors[0]?.destroyed).toBe(false);
    expect(f.onTorndown).not.toHaveBeenCalled();
  }
  expect(f.readText).toHaveBeenCalledTimes(5);
});

test("H15: losing and recovering the socket keeps the editor and pending edits reach the waiter", async () => {
  const f = fixture();
  const { result } = f.render();
  await flush();
  await act(async () => f.fake.sync());
  const editor = result.current.editor;
  act(() => f.fake.status("offline"));
  expect(result.current).toMatchObject({ phase: "built", connection: "offline", editor });
  const initial = { count: 1, readOnly: false, rebuiltAt: undefined, stored: true };
  act(() => f.fake.pending(initial));
  expect(result.current.pending.read()).toEqual(initial);
  const sent = mock(() => {});
  void f.waiter.whenSent(ID, 60_000).then(sent);
  await flush();
  expect(sent).not.toHaveBeenCalled();
  const drained = { ...initial, count: 0 };
  await act(async () => f.fake.pending(drained));
  expect(result.current.pending.read()).toEqual(drained);
  expect(sent).toHaveBeenCalledTimes(1);
  act(() => f.fake.status("connected"));
  expect(result.current).toMatchObject({ phase: "built", connection: "connected", editor });
});

test("H22: the header gets a connected document's kept edits, their clearing by its admission, and a later edit's wait", async () => {
  await onFakeClock(async () => {
    const f = fixture();
    const hook = f.render();
    let header: RenderResult | undefined;
    try {
      await flush();
      const kept = {
        count: 4,
        oldestAt: Date.now() - SEND_DEADLINE_MS + 1_000,
        readOnly: false,
        rebuiltAt: undefined,
        stored: true,
      };
      act(() => f.fake.pending(kept));
      act(() => f.fake.status("connected"));
      await act(async () => f.fake.sync());
      expect(hook.result.current.connection).toBe("connected");
      expect(hook.result.current.pending.read()).toEqual(kept);
      header = render(
        <ConnectionDot
          connection={hook.result.current.connection}
          pending={hook.result.current.pending}
        />
      );
      await advance(999);
      expect(header.getByRole("status")).toHaveTextContent(/^connected$/u);
      await advance(1);
      expect(
        header.getByText("4 edits saved in this browser, not confirmed by Dispatch yet.")
      ).toBeVisible();

      const cleared = { count: 0, readOnly: false, rebuiltAt: undefined, stored: true };
      await act(async () => f.fake.pending(cleared));
      expect(hook.result.current.pending.read()).toEqual(cleared);
      expect(header.getByRole("status")).toHaveTextContent(/^connected$/u);
      const typed = { ...kept, count: 1, oldestAt: Date.now() };
      await act(async () => f.fake.pending(typed));
      expect(hook.result.current.pending.read()).toEqual(typed);
      await advance(SEND_DEADLINE_MS - 1);
      expect(header.getByRole("status")).toHaveTextContent(/^connected$/u);
      await advance(1);
      expect(
        header.getByText("1 edit saved in this browser, not confirmed by Dispatch yet.")
      ).toBeVisible();
    } finally {
      header?.unmount();
      hook.unmount();
    }
  });
});

test.each([true, false])(
  "H25: the header reads growing counts at its unchanged deadline (oldest timestamp: %s)",
  async (timestamped) => {
    await onFakeClock(async () => {
      const f = fixture();
      const hook = f.render();
      let header: RenderResult | undefined;
      try {
        await flush();
        act(() => f.fake.status("connected"));
        await act(async () => f.fake.sync());
        const first = {
          count: 1,
          readOnly: false,
          rebuiltAt: undefined,
          stored: true,
          ...(timestamped ? { oldestAt: Date.now() } : {}),
        };
        act(() => f.fake.pending(first));
        let commits = 0;
        header = render(
          <Profiler id="pending-header" onRender={() => commits++}>
            <ConnectionDot
              connection={hook.result.current.connection}
              pending={hook.result.current.pending}
            />
          </Profiler>
        );
        const initialCommits = commits;
        await advance(1_000);
        act(() => f.fake.pending({ ...first, count: 3 }));
        expect(hook.result.current.pending.read()?.count).toBe(3);
        await advance(SEND_DEADLINE_MS - 1_001);
        expect(header.getByRole("status")).toHaveTextContent(/^connected$/u);
        expect(commits - initialCommits).toBe(0);
        await advance(1);
        expect(
          header.getByText("3 edits saved in this browser, not confirmed by Dispatch yet.")
        ).toBeVisible();
        act(() => f.fake.pending({ ...first, count: 4 }));
        expect(
          header.getByText("4 edits saved in this browser, not confirmed by Dispatch yet.")
        ).toBeVisible();
        act(() => f.fake.pending({ ...first, count: 0, oldestAt: undefined }));
        expect(header.getByRole("status")).toHaveTextContent(/^connected$/u);
      } finally {
        header?.unmount();
        hook.unmount();
      }
    });
  }
);

test.each(["onOutsideSchema", "onDeletedSinceOpened"] as const)(
  "H16: consecutive %s closes back off and the sixth stops with a reload message",
  async (refusal) => {
    await onFakeClock(async () => {
      const f = fixture();
      const hook = f.render();
      try {
        await flush();
        for (const [i, delay] of [0, 1_000, 2_000, 4_000, 8_000].entries()) {
          expect(hook.result.current.phase).toBe("connecting");
          act(() => f.fake.callbacks.at(-1)?.[refusal]());
          expect(hook.result.current).toMatchObject({ phase: "refused", connection: "connecting" });
          expect(f.fake.connections[i]?.destroyed).toBe(true);
          if (delay > 0) {
            await advance(delay - 1);
            expect(f.fake.connections).toHaveLength(i + 1);
          }
          await advance(delay === 0 ? 0 : 1);
          expect(f.fake.connections).toHaveLength(i + 2);
        }
        act(() => f.fake.callbacks.at(-1)?.[refusal]());
        expect(f.fake.connections[5]?.destroyed).toBe(true);
        expect(hook.result.current).toMatchObject({
          phase: "failed",
          connection: "failed",
          loadError: "the server keeps refusing its connection; reload the page to try again",
        });
        await advance(60_000);
        expect(f.fake.connections).toHaveLength(6);
        expect(f.readText).toHaveBeenCalledTimes(6);
      } finally {
        hook.unmount();
      }
    });
  }
);

// A socket closed as opened before a delete and one refused as outside the schema end in the same
// read of the text, so one run of refusals counts both.
test("H16: a delete close and a schema refusal count in one run of refusals", async () => {
  await onFakeClock(async () => {
    const f = fixture();
    const hook = f.render();
    try {
      await flush();
      act(() => f.fake.callbacks.at(-1)?.onDeletedSinceOpened());
      await advance(0);
      expect(f.fake.connections).toHaveLength(2);
      act(() => f.fake.refuse());
      await advance(999);
      expect(f.fake.connections).toHaveLength(2);
      await advance(1);
      expect(f.fake.connections).toHaveLength(3);
    } finally {
      hook.unmount();
    }
  });
});

// The close itself drops no saved edit: the read after it answers the count the next connection
// sends, and that connection's sweep drops the rows written at a lower count
// (`deleteStalePendingEdits`).
test("H23: a delete close reads the document again and connects with the new count, keeping every saved edit", async () => {
  const artifactId = `${ID}-delete-close`;
  for (const [client, count] of [
    [1, 0],
    [2, 1],
  ] as const) {
    const store = await openPendingEdits(artifactId, client, count);
    if (store === undefined) throw new Error("Could not open pending edits");
    await store.record(Uint8Array.of(0)).written;
    store.close();
  }
  const f = fixture();
  f.readText
    .mockResolvedValueOnce({ ...TEXT, delete_count: 0 })
    .mockResolvedValue({ ...TEXT, delete_count: 1 });
  const hook = f.render(artifactId);
  try {
    await flush();
    await act(async () => f.fake.sync());
    expect(hook.result.current.phase).toBe("built");
    act(() => f.fake.callbacks[0]?.onDeletedSinceOpened());
    await waitFor(() => expect(f.fake.connections).toHaveLength(2));
    expect(f.fake.connections[0]?.destroyed).toBe(true);
    expect(f.fake.editors[0]?.destroyed).toBe(true);
    expect(f.onTorndown).toHaveBeenCalledTimes(1);
    expect(f.fake.callbacks[1]?.deleteCount).toBe(1);
    const reopened = await openPendingEdits(artifactId, 3);
    if (reopened === undefined) throw new Error("Could not reopen pending edits");
    try {
      expect(await reopened.count()).toBe(2);
    } finally {
      reopened.close();
    }
  } finally {
    hook.unmount();
    await deletePendingEdits(artifactId);
  }
});

// A read that finds the document deleted drops the rows written at the count this tab last read,
// in this mount or an earlier one, or lower: a row at a higher count is a tab's that read the
// document after a restore this tab has not heard of.
test("H24: a 410 ARTIFACT_DELETED drops the saved edits through the count an earlier mount read", async () => {
  const artifactId = `${ID}-deleted-through-count`;
  for (const [client, count] of [
    [1, 0],
    [2, 1],
    [3, 2],
  ] as const) {
    const store = await openPendingEdits(artifactId, client, count);
    if (store === undefined) throw new Error("Could not open pending edits");
    await store.record(Uint8Array.of(0)).written;
    store.close();
  }
  const f = fixture();
  f.readText.mockResolvedValue({ ...TEXT, delete_count: 1 });
  const first = f.render(artifactId);
  try {
    await flush();
    expect(f.fake.callbacks[0]?.deleteCount).toBe(1);
  } finally {
    first.unmount();
  }
  f.readText.mockRejectedValue(
    new ApiError(410, { code: "ARTIFACT_DELETED", error: "artifact spec.md was deleted" })
  );
  const second = f.render(artifactId);
  try {
    await waitFor(() => expect(second.result.current.admission?.kind).toBe("failed"));
    const higher = await openPendingEdits(artifactId, 9, 2);
    if (higher === undefined) throw new Error("Could not reopen pending edits");
    try {
      await waitFor(async () =>
        expect((await higher.restoreRows()).map((row) => row.key[1])).toEqual([3])
      );
    } finally {
      higher.close();
    }
    expect(f.fake.connections).toHaveLength(1);
  } finally {
    second.unmount();
    await deletePendingEdits(artifactId);
  }
});

test("H16: a sync resets the refusal count and refusing a built editor destroys its bindings", async () => {
  await onFakeClock(async () => {
    const f = fixture();
    const hook = f.render();
    try {
      await flush();
      act(() => f.fake.refuse());
      await advance(0);
      expect(f.fake.connections).toHaveLength(2);
      await act(async () => f.fake.callbacks[1]?.onSynced());
      expect(hook.result.current.phase).toBe("built");
      act(() => f.fake.refuse());
      expect(hook.result.current.phase).toBe("refused");
      expect(hook.result.current.editor).toBeUndefined();
      expect(f.fake.connections[1]?.destroyed).toBe(true);
      expect(f.fake.editors[0]?.destroyed).toBe(true);
      expect(f.unbind).toHaveBeenCalledTimes(1);
      expect(f.onTorndown).toHaveBeenCalledTimes(1);
      await advance(0);
      expect(f.fake.connections).toHaveLength(3);
      expect(hook.result.current.phase).toBe("connecting");
    } finally {
      hook.unmount();
    }
  });
});

test("H17: a failed transport chunk reports the load error and never connects", async () => {
  const f = fixture();
  const chunk = Promise.withResolvers<ConnectDocument>();
  f.loadTransport.mockReturnValue(chunk.promise);
  const { result } = f.render();
  expect(result.current.phase).toBe("admitting");
  await act(async () => chunk.reject(new Error("Transport chunk unavailable")));
  expect(result.current).toMatchObject({
    phase: "failed",
    connection: "failed",
    loadError: "Transport chunk unavailable",
  });
  act(() => f.fake.status("connected"));
  expect(result.current.connection).toBe("failed");
  expect(f.fake.connections).toHaveLength(0);
});

test("H18: an editor chunk failure after sync cannot be overwritten by provider status", async () => {
  const f = fixture();
  spyOn(f.fake.runtime, "createEditor").mockRejectedValue(new Error("Editor chunk unavailable"));
  const { result } = f.render();
  await flush();
  expect(result.current.phase).toBe("connecting");
  await act(async () => f.fake.sync());
  expect(result.current).toMatchObject({
    phase: "failed",
    connection: "failed",
    loadError: "Editor chunk unavailable",
  });
  act(() => f.fake.status("connected"));
  expect(result.current.connection).toBe("failed");
  expect(result.current.editor).toBeUndefined();
  expect(f.onBuilt).not.toHaveBeenCalled();
});

test("H19: readmit asks a built socket again but starts a fresh read when blocked", async () => {
  const f = fixture();
  f.readText.mockRejectedValue(SCHEMA_ERROR);
  const { result } = f.render();
  await flush();
  expect(result.current.phase).toBe("blocked");
  const fresh = Promise.withResolvers<ArtifactText>();
  f.readText.mockReturnValue(fresh.promise);
  act(() => result.current.readmit());
  expect(result.current.phase).toBe("admitting");
  expect(f.readText).toHaveBeenCalledTimes(2);
  await act(async () => fresh.resolve(TEXT));
  expect(result.current.phase).toBe("connecting");
  await act(async () => f.fake.sync());
  expect(result.current.phase).toBe("built");
  act(() => result.current.readmit());
  expect(f.fake.connections[0]?.readmitted).toBe(1);
  expect(f.fake.connections).toHaveLength(1);
  expect(f.readText).toHaveBeenCalledTimes(2);
});

test("H20: unmount destroys a construction and never hands over its late build", async () => {
  const f = fixture();
  const release = f.fake.holdBuilds();
  const createEditor = f.fake.runtime.createEditor;
  const destroyLateHandle = mock(() => {});
  spyOn(f.fake.runtime, "createEditor").mockImplementation(async (root, options) => {
    const handle = await createEditor(root, options);
    const destroy = handle.destroy;
    handle.destroy = () => {
      destroyLateHandle();
      return destroy();
    };
    return handle;
  });
  const hook = f.render();
  await flush();
  await act(async () => f.fake.sync());
  expect(hook.result.current.phase).toBe("building");
  expect(f.onConstructed).toHaveBeenCalledTimes(1);
  hook.unmount();
  expect(f.fake.editors[0]?.destroyed).toBe(true);
  expect(f.fake.connections[0]?.destroyed).toBe(true);
  expect(f.onTorndown).toHaveBeenCalledTimes(1);
  await act(async () => release());
  expect(destroyLateHandle).toHaveBeenCalledTimes(1);
  expect(f.fake.editors[0]?.revealed).toBe(false);
  expect(f.onBuilt).not.toHaveBeenCalled();
});

test("H21: an artifact change destroys the old editor and admits the new document", async () => {
  const f = fixture();
  const hook = f.render();
  await flush();
  await act(async () => f.fake.sync());
  expect(hook.result.current.phase).toBe("built");
  const fresh = Promise.withResolvers<ArtifactText>();
  f.readText.mockReturnValue(fresh.promise);
  hook.rerender("another-document");
  expect(hook.result.current).toMatchObject({ phase: "admitting", connection: "connecting" });
  expect(hook.result.current.editor).toBeUndefined();
  expect(f.fake.connections[0]?.destroyed).toBe(true);
  expect(f.fake.editors[0]?.destroyed).toBe(true);
  expect(f.unbind).toHaveBeenCalledTimes(1);
  expect(f.onTorndown).toHaveBeenCalledTimes(1);
  expect(f.readText.mock.calls).toEqual([[ID], ["another-document"]]);
  await act(async () => fresh.resolve(TEXT));
  expect(hook.result.current.phase).toBe("connecting");
  expect(f.fake.connections).toHaveLength(2);
});
