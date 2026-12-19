import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import {
  artifactId,
  authenticatedFrame,
  closeStores,
  paragraphText,
  savedEdit,
  serverWith,
  syncStep2Frame,
  Y,
} from "@legion/proof-editor/testing";
import type { DocumentConnection } from "@legion/proof-editor/transport";
import { act, screen, waitFor } from "@testing-library/react";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { loadDocumentTransport } from "./connection";
import { readDocumentCounts } from "./document-counters";
import { createDoc, createEditor } from "./editor";
import { compiledBlockSchema } from "./schema";

beforeAll(async () => {
  await warmMarkdownRenderer();
});
answerTextReadsWithTheSeededText();
beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});
afterEach(closeStores);

test("C1: a synced and built ProofDocument counts one socket, Y.Doc and editor", async () => {
  const counts = readDocumentCounts();
  expect(counts).toEqual({ sockets: 0, ydocs: 0, editors: 0 });
  const { sync, view } = renderProofDocument();
  try {
    await sync();
    const editor = await screen.findByRole("textbox", { name: "Document editor" });
    expect(editor).toHaveTextContent("The live document");
    expect(counts).toEqual({ sockets: 1, ydocs: 1, editors: 1 });
    expect(window.__dispatchDocumentCounts).toBe(counts);
  } finally {
    view.unmount();
  }
});

test("C2: a refusal tears down live work and re-admission counts another socket and Y.Doc", async () => {
  const { connections, editors, refuse, sync, view } = renderProofDocument();
  try {
    await sync();
    await screen.findByRole("textbox", { name: "Document editor" });
    expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1, editors: 1 });

    act(() => refuse());
    await waitFor(() => expect(connections).toHaveLength(2));
    expect(connections[0]?.destroyed).toBe(true);
    expect(editors[0]?.destroyed).toBe(true);
    expect(readDocumentCounts()).toEqual({ sockets: 2, ydocs: 2, editors: 1 });
  } finally {
    view.unmount();
  }
  expect(readDocumentCounts()).toEqual({ sockets: 2, ydocs: 2, editors: 1 });
});

// Extend the preload's WebSocket stub so each test can play the server and independently read
// the sockets the provider actually constructed, even before the server answers.
async function withDocumentConnection(
  artifact: string,
  run: (harness: {
    connection: DocumentConnection;
    socket(index: number): Promise<WebSocket>;
    synced(): boolean;
  }) => Promise<void>
): Promise<void> {
  const WebSocketStub = globalThis.WebSocket;
  const sockets: WebSocket[] = [];
  globalThis.WebSocket = class extends WebSocketStub {
    override readonly url: string;

    constructor(url: string | URL, protocols?: string | string[]) {
      super(url, protocols);
      this.url = String(url);
      sockets.push(this);
    }
  };
  const random = spyOn(Math, "random").mockReturnValue(0);
  let connection: DocumentConnection | undefined;
  try {
    const connect = await loadDocumentTransport();
    let synced = false;
    connection = connect(artifact, {
      deleteCount: undefined,
      onAdmission() {},
      onDeletedSinceOpened() {},
      onOutsideSchema() {},
      onPending() {},
      onStatus() {},
      onSynced() {
        synced = true;
      },
      onUpdateRefused() {},
      schemaCreatable: 1,
      schemaVersion: 1,
      writer: { document: undefined, login: "alice" },
    });
    await run({
      connection,
      socket: (index) =>
        waitFor(() => {
          const socket = sockets[index];
          if (socket === undefined) throw new Error(`Document socket ${index + 1} was not created`);
          return socket;
        }),
      synced: () => synced,
    });
  } finally {
    connection?.destroy();
    random.mockRestore();
    globalThis.WebSocket = WebSocketStub;
  }
}

function receive(socket: WebSocket, frame: Uint8Array): void {
  socket.dispatchEvent(new MessageEvent("message", { data: frame.slice().buffer }));
}

test("C3: the real transport counts each constructed WebSocket, including a reconnect", async () => {
  const artifact = artifactId();
  await withDocumentConnection(artifact, async ({ socket }) => {
    const first = await socket(0);
    expect(new URL(first.url).pathname).toBe(`/ws/doc/${artifact}`);
    expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1, editors: 0 });

    first.dispatchEvent(new Event("open"));
    receive(first, authenticatedFrame("read-write", artifact));
    first.dispatchEvent(new CloseEvent("close", { code: 1006 }));

    expect(await socket(1)).not.toBe(first);
    expect(readDocumentCounts()).toEqual({ sockets: 2, ydocs: 1, editors: 0 });
  });
});

test("C4: createDoc counts a standalone Y.Doc, and createEditor counts before binding it", async () => {
  const doc = await createDoc();
  const root = document.body.appendChild(document.createElement("div"));
  try {
    expect(readDocumentCounts()).toEqual({ sockets: 0, ydocs: 1, editors: 0 });
    let editorsAtConstruction: number | undefined;
    const editor = await createEditor(root, {
      awareness: null,
      blockSchema: compiledBlockSchema,
      onAskBlockHosts() {},
      onConstructed() {
        editorsAtConstruction = readDocumentCounts().editors;
      },
      watchPicture: () => () => {},
      user: { color: "#f59e0b", name: "alice" },
      ydoc: doc,
    });
    await editor.destroy();
    expect(editorsAtConstruction).toBe(1);
    expect(readDocumentCounts()).toEqual({ sockets: 0, ydocs: 1, editors: 1 });
  } finally {
    root.remove();
    doc.destroy();
  }
});

test.each([
  { title: "no stored rows", scope: "read-write", restore: false, scratchDocs: 0, text: "shared" },
  {
    title: "one stale and one valid row",
    scope: "read-write",
    restore: true,
    scratchDocs: 2,
    text: "shared valid",
  },
  {
    // A read-only admission restores no row (pending-sync's admit), so it judges none.
    title: "rows from two clients on read-only admission",
    scope: "readonly",
    restore: true,
    scratchDocs: 0,
    text: "shared",
  },
])(
  "C5: pending sync counts $scratchDocs scratch Y.Docs with $title",
  async ({ scope, restore, scratchDocs, text }) => {
    const artifact = artifactId();
    const server = serverWith("shared", 200);
    try {
      if (restore) {
        const stale = serverWith("before rebuild", 100);
        try {
          await savedEdit(artifact, stale, " stale");
          await savedEdit(artifact, server, " valid");
        } finally {
          stale.destroy();
        }
      }
      await withDocumentConnection(artifact, async ({ connection, socket, synced }) => {
        const first = await socket(0);
        first.dispatchEvent(new Event("open"));
        expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1, editors: 0 });
        receive(first, authenticatedFrame(scope, artifact));
        receive(first, syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
        await waitFor(() => expect(synced()).toBe(true));

        expect(paragraphText(connection.doc).toString()).toBe(text);
        expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1 + scratchDocs, editors: 0 });
      });
    } finally {
      server.destroy();
    }
  }
);
