import { Y } from "@legion/proof-editor/sync-wire";
import { baseUrl, userHeaders } from "./api";
import type { DocumentFrame } from "./document-frames";
import { type DocumentTransport, lastFrameIndex } from "./editor";
import { expect } from "./test";

interface Sequence {
  readonly name: string;
  readonly state: Uint8Array;
  readonly after: number;
}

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

export function editorFrameRecorder(transport: DocumentTransport, artifactId: string) {
  const sequences: Sequence[] = [];
  return {
    async open(): Promise<void> {
      const after = lastFrameIndex(transport);
      sequences.push({ after, name: "open", state: await documentState(artifactId) });
    },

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
