/** The trace of one document's editor frames that `e2e/capture-editor-frames.e2e.ts` writes and
 *  `TestEveryCapturedEditorFramePassesTheCheck` (packages/envoy/internal/dispatch/docs) replays.
 *
 *  A trace is lines: two `#` header lines naming the kind and the commit the server was built
 *  from, `document <id>`, and then one block per sequence: `sequence <name>`, `state <hex>`, the
 *  whole document before the sequence as the server held it, encoded as a Yjs update; then
 *  `sent <kind> <hex>` for each SyncStep2 or Update frame the page wrote and `received <kind> <hex>`
 *  for each the server sent the page, in the order the transport saw them; and `end`. Each frame is
 *  the whole Hocuspocus message as it crossed the socket.
 *
 *  The state is read from the server (`GET /api/v1/artifacts/{id}/_test/yjs-state`), never put
 *  together from the frames: a page admitted over HTTP holds the document before its socket
 *  syncs, and both sides of the handshake then send only what the other lacks. It is the live
 *  room's, read once the server has acknowledged every frame the page sent; before the page
 *  opens the document, where no room is resident, it is what a fresh load of the stored history
 *  decodes to. The frames the page sends as it opens the document, before the first sequence it
 *  is asked for, are the sequence `open`. */
import { Y } from "@legion/proof-editor/sync-wire";
import { baseUrl, userHeaders } from "./api";
import type { DocumentFrame } from "./document-frames";
import { type DocumentTransport, lastFrameIndex } from "./document-transport";
import { expect } from "./test";

/** One named stretch of the frames of a document, and the document before it. */
interface Sequence {
  readonly name: string;
  readonly state: Uint8Array;
  /** The index of the last frame the transport saw before the sequence began. */
  readonly after: number;
}

/** The document `artifactId` as the server holds it now: its live room's state, or where no room
 *  is resident, the state a fresh load of its history decodes to. */
async function documentState(artifactId: string): Promise<Uint8Array> {
  const response = await fetch(
    new URL(`/api/v1/artifacts/${artifactId}/_test/yjs-state`, baseUrl),
    {
      headers: await userHeaders("alice"),
    }
  );
  expect(response.status, "GET .../_test/yjs-state answered").toBe(200);
  const { live, stored } = (await response.json()) as {
    live: string | null;
    stored: string | null;
  };
  const state = live ?? stored;
  if (state === null) throw new Error(`the server holds no state of document ${artifactId}`);
  const bytes = Uint8Array.from(Buffer.from(state, "base64"));
  const doc = new Y.Doc();
  Y.applyUpdate(doc, bytes);
  expect(doc.getXmlFragment("prosemirror").length, "the state holds the document").toBeGreaterThan(
    0
  );
  return bytes;
}

/** Waits until the server has answered every SyncStep2 and Update the page sent on `artifactId`,
 *  and fails if it answered any with 0. A frame on a socket that closed before its answer is
 *  never answered, so a capture across a reconnect fails here. */
export async function acknowledgedEditorFrames(
  transport: DocumentTransport,
  artifactId: string
): Promise<void> {
  await expect
    .poll(() => {
      const sent = transport
        .clientFrames()
        .filter((frame) => frame.document === artifactId && frame.update !== undefined);
      const answers = transport
        .serverFrames()
        .filter((frame) => frame.document === artifactId && frame.status !== undefined)
        .map((frame) => frame.status);
      expect(answers, "the server applied every frame the page sent").not.toContain(0);
      return sent.length > 0 && answers.length === sent.length;
    })
    .toBe(true);
}

/** Records the sequences of one document's editor frames through `transport`. Call `open` before
 *  the page opens the document. */
export function editorFrameRecorder(transport: DocumentTransport, artifactId: string) {
  const sequences: Sequence[] = [];
  return {
    /** Marks the start of the sequence `open`: the stored document, before the page opens it. */
    async open(): Promise<void> {
      const after = lastFrameIndex(transport);
      sequences.push({ after, name: "open", state: await documentState(artifactId) });
    },

    /** Runs `act` as the sequence `name` once the server has acknowledged every frame before it,
     *  and answers the Update frames the page sent in it, once the server has acknowledged them
     *  too. It fails if the page sent no Update. */
    async capture(name: string, act: () => Promise<void>): Promise<DocumentFrame[]> {
      await acknowledgedEditorFrames(transport, artifactId);
      const after = lastFrameIndex(transport);
      sequences.push({ after, name, state: await documentState(artifactId) });
      await act();
      const sent = () =>
        transport
          .clientFrames()
          .filter(
            (frame) =>
              frame.document === artifactId && frame.index > after && frame.sync === "update"
          );
      await expect
        .poll(() => sent().length, { message: `${name} sent an Update` })
        .toBeGreaterThan(0);
      await acknowledgedEditorFrames(transport, artifactId);
      return sent();
    },

    /** The trace, once the last sequence is acknowledged. */
    async trace(kind: string, commit: string): Promise<string> {
      await acknowledgedEditorFrames(transport, artifactId);
      const frames = [...transport.clientFrames(), ...transport.serverFrames()]
        .filter((frame) => frame.document === artifactId && frame.update !== undefined)
        .sort((a, b) => a.index - b.index);
      const lines = [
        `# editor-frames trace ${kind}`,
        `# captured from a server built at ${commit} by packages/dispatch/e2e/capture-editor-frames.e2e.ts`,
        `document ${artifactId}`,
      ];
      for (const [at, sequence] of sequences.entries()) {
        const until = sequences[at + 1]?.after ?? Number.POSITIVE_INFINITY;
        lines.push(
          `sequence ${sequence.name}`,
          `state ${Buffer.from(sequence.state).toString("hex")}`
        );
        for (const frame of frames) {
          if (frame.index <= sequence.after || frame.index > until) continue;
          if (typeof frame.message === "string") throw new Error(`frame ${frame.index} is text`);
          const direction = frame.from === "page" ? "sent" : "received";
          lines.push(`${direction} ${frame.sync} ${frame.message.toString("hex")}`);
        }
        lines.push("end");
      }
      return `${lines.join("\n")}\n`;
    },
  };
}
