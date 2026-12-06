/** Document frame builder (`e2e/stub/answers/builders/doc.ts`) and `/ws/doc/{artifact}` socket
 *  answerer (`e2e/stub/answers/sockets.ts`) held against captured Hocuspocus / Yjs frames from the
 *  real server (plan D10, section 5 "Doc frames"). */
import { describe, expect, test } from "bun:test";
import { Y } from "@legion/proof-editor/sync-wire";
import * as decoding from "lib0/decoding";
import * as encoding from "lib0/encoding";
import { yXmlFragmentToProsemirrorJSON } from "y-prosemirror";
import * as syncProtocol from "y-protocols/sync";

import {
  applyDocSyncFrame,
  buildDocState,
  decodeHocuspocusFrame,
  decodeYjsUpdateToProseMirrorJson,
  docFrames,
  encodeSyncStep2Frame,
  extractBlockIds,
  getDocEngine,
  UNLISTED_BLOCK_NODE_TYPES,
} from "../stub/answers/builders/doc";
import { answerSocketFrame, createRowSocketAnswerer } from "../stub/answers/sockets";
import type { RegisteredState } from "../stub/answers/states";
import { defineDocEntry, defineState } from "../stub/answers/types";
import issueHeaderCapture from "./fixtures/doc-frames/issue-header-layout.frames.json";
import issueSpecCapture from "./fixtures/doc-frames/issue-spec.frames.json";

interface CapturedSocketFrame {
  readonly from: "page" | "server";
  readonly binary: boolean;
  readonly data: string;
}

interface CapturedDoc {
  readonly artifactId: string;
  readonly path: string;
  readonly blocks: {
    readonly request: { readonly method: string; readonly url: string };
    readonly response: {
      readonly status: number;
      readonly contentType: string;
      readonly text: string;
    };
  };
  readonly text: {
    readonly request: { readonly method: string; readonly url: string };
    readonly response: {
      readonly status: number;
      readonly contentType: string;
      readonly text: string;
    };
  };
  readonly frames: readonly CapturedSocketFrame[];
}

interface DocCaptureFixture {
  readonly header: {
    readonly base: string;
    readonly sources: readonly { readonly recording: string; readonly command: string }[];
    readonly taken: string;
  };
  readonly documents: readonly CapturedDoc[];
}

const fixtures: readonly [string, DocCaptureFixture][] = [
  ["issue-spec.frames.json", issueSpecCapture as unknown as DocCaptureFixture],
  ["issue-header-layout.frames.json", issueHeaderCapture as unknown as DocCaptureFixture],
];

/** Decodes every server sync frame into one Yjs document via `y-protocols/sync` (`readSyncMessage`)
 *  and returns the normalized ProseMirror JSON of its `prosemirror` XmlFragment. */
async function decodeServerFramesToProseMirror(
  frames: readonly Uint8Array[]
): Promise<Record<string, unknown>> {
  const ydoc = new Y.Doc();
  let syncApplied = 0;
  for (const frame of frames) {
    const dec = decoding.createDecoder(frame);
    decoding.readVarString(dec);
    const messageType = decoding.readVarUint(dec);
    if (messageType !== 0) continue;
    const reply = encoding.createEncoder();
    const syncType = syncProtocol.readSyncMessage(dec, reply, ydoc, "test");
    if (
      syncType === syncProtocol.messageYjsSyncStep2 ||
      syncType === syncProtocol.messageYjsUpdate
    ) {
      syncApplied += 1;
    }
  }
  expect(syncApplied).toBeGreaterThan(0);
  const engine = await getDocEngine();
  const raw = yXmlFragmentToProsemirrorJSON(ydoc.getXmlFragment("prosemirror"));
  return engine.schema.nodeFromJSON(raw).toJSON() as Record<string, unknown>;
}

/** Strips `blockId` solely on structural sub-block nodes (`list_item`, table rows/cells) that
 *  `GET /api/v1/artifacts/{id}/blocks` never lists, so every listed block's `blockId` and every
 *  other attribute/node/mark/text is compared strictly. */
function withoutUnlistedSubBlockIds(node: unknown): unknown {
  if (node === null || typeof node !== "object") return node;
  if (Array.isArray(node)) return node.map(withoutUnlistedSubBlockIds);
  const record = node as Record<string, unknown>;
  const out: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(record)) {
    if (
      key === "attrs" &&
      value !== null &&
      typeof value === "object" &&
      typeof record.type === "string" &&
      UNLISTED_BLOCK_NODE_TYPES[record.type] === true
    ) {
      const { blockId: _omitted, ...rest } = value as Record<string, unknown>;
      out[key] = rest;
    } else {
      out[key] = withoutUnlistedSubBlockIds(value);
    }
  }
  return out;
}

describe("doc frame builder and /ws/doc socket answerer (plan D10)", () => {
  test("an Update before an empty SyncStep2 remains in the client's document", async () => {
    const doc = fixtures[0]?.[1].documents[0];
    if (doc === undefined) throw new Error("the captured spec has no document");
    const frames = doc.frames
      .filter((frame) => frame.from === "server")
      .map((frame) => new Uint8Array(Buffer.from(frame.data, "base64")));
    const full = frames.map(decodeHocuspocusFrame).find((frame) => frame.kind === "sync-step-2");
    if (full === undefined) throw new Error("the captured spec has no server SyncStep2");
    const expected = await decodeServerFramesToProseMirror(frames);
    const ydoc = new Y.Doc();
    const empty = decodeHocuspocusFrame(encodeSyncStep2Frame(doc.artifactId, ydoc));
    // Both sync kinds contain the same Yjs update bytes. Deliver the captured payload as an
    // Update, followed by the empty SyncStep2 seen in the layout sweep's recordings.
    applyDocSyncFrame(ydoc, { ...full, kind: "sync-update" });
    applyDocSyncFrame(ydoc, empty);
    expect(await decodeYjsUpdateToProseMirrorJson(Y.encodeStateAsUpdate(ydoc))).toEqual(expected);

    // A server that sends the whole document in SyncStep2 alone remains supported.
    const step2 = decodeHocuspocusFrame(encodeSyncStep2Frame(doc.artifactId, ydoc));
    const fresh = new Y.Doc();
    applyDocSyncFrame(fresh, step2);
    expect(await decodeYjsUpdateToProseMirrorJson(Y.encodeStateAsUpdate(fresh))).toEqual(expected);
  });

  test("each captured doc-frame fixture carries its provenance header and /blocks + /text answers", () => {
    expect(fixtures[0]?.[1].documents).toHaveLength(1);
    expect(fixtures[1]?.[1].documents).toHaveLength(3);
    for (const [name, fixture] of fixtures) {
      expect(fixture.header.base, name).toBe("6fe28d84be4f");
      expect(fixture.header.sources.length, name).toBeGreaterThanOrEqual(2);
      for (const source of fixture.header.sources) {
        expect(source.recording, name).toContain("e2e/__recordings__/");
        expect(source.command, name).toContain("e2e:stub:record");
      }
      for (const doc of fixture.documents) {
        expect(doc.blocks.response.status, `${name} ${doc.artifactId}`).toBe(200);
        expect(doc.text.response.status, `${name} ${doc.artifactId}`).toBe(200);
        expect(doc.frames.length, `${name} ${doc.artifactId}`).toBeGreaterThan(0);
      }
    }
  });

  for (const [fixtureName, fixture] of fixtures) {
    for (const doc of fixture.documents) {
      test(`${fixtureName} (${doc.artifactId}): decoded server block ids match /blocks in order, and the doc builder produces the same document and frame places`, async () => {
        const blocksBody = JSON.parse(doc.blocks.response.text) as readonly { id: string }[];
        const listedBlockIds = blocksBody.map((block) => block.id);
        const textBody = JSON.parse(doc.text.response.text) as { markdown: string };

        // 1. Decode the captured server frames with yjs + y-protocols.
        const capturedServerBytes = doc.frames
          .filter((frame) => frame.from === "server")
          .map((frame) => new Uint8Array(Buffer.from(frame.data, "base64")));
        const capturedPm = await decodeServerFramesToProseMirror(capturedServerBytes);

        // The decoded server document's listed block ids equal /blocks in order.
        expect(extractBlockIds(capturedPm, true)).toEqual(listedBlockIds);

        // 2. Build a doc inventory entry from that markdown and block list, using an IdMap.
        const fixedIds: Record<string, string> = {
          person: "alice",
          artifactId: doc.artifactId,
          ...Object.fromEntries(listedBlockIds.map((id, i) => [`b${i}`, id])),
        };
        const state = defineState({
          id: `doc-${doc.artifactId}`,
          fixed: fixedIds,
          scene: (ids) => ({ person: ids.person, artifactId: ids.artifactId }),
          make: async () => fixedIds,
        });
        const docEntry = defineDocEntry(state, {
          id: `doc-entry-${doc.artifactId}`,
          answer: (ids) =>
            docFrames({
              artifactId: ids.artifactId,
              markdown: textBody.markdown,
              blockIds: listedBlockIds.map((_, i) => ids[`b${i}`] as string),
            }),
          compare: [{ kind: "value", pointer: "" }],
          minted: [],
          request: (ids) => ({
            artifactId: ids.artifactId,
            principal: { kind: "user", login: ids.person },
          }),
        });

        const states = new Map<string, RegisteredState>([[state.id, state]]);
        const answerer = await createRowSocketAnswerer({ entries: [docEntry] }, { states });

        // 3. Feed every captured page frame in order and collect the generated server frames.
        const pageFrames = doc.frames
          .filter((frame) => frame.from === "page")
          .map((frame) => new Uint8Array(Buffer.from(frame.data, "base64")));

        const builtServerBytes: Uint8Array[] = [];
        const repliesPerPageFrame: string[][] = [];
        for (const pageFrame of pageFrames) {
          const replies = answerer.answer(
            { kind: "doc", path: doc.path },
            pageFrame
          ) as Uint8Array[];
          builtServerBytes.push(...replies);
          repliesPerPageFrame.push(replies.map((reply) => decodeHocuspocusFrame(reply).kind));
        }

        // Decode the builder's server frames with yjs + y-protocols: same document and block ids!
        const builtPm = await decodeServerFramesToProseMirror(builtServerBytes);
        expect(extractBlockIds(builtPm, true)).toEqual(listedBlockIds);
        expect(withoutUnlistedSubBlockIds(builtPm)).toEqual(withoutUnlistedSubBlockIds(capturedPm));

        // Every structural sub-block node (such as list_item) still carries a non-empty blockId.
        const allBuiltBlockIds = extractBlockIds(builtPm, false);
        expect(allBuiltBlockIds.length).toBeGreaterThanOrEqual(listedBlockIds.length);

        // 4. Verify the builder's server frames come at the same places among the page's frames:
        //    - opening handshake (auth-token, sync-step-1, awareness) answers with
        //      [sync-step-1, authenticated], [sync-step-2], [awareness]
        //    - every subsequent sync-step-2 and sync-update from the page answers with [sync-status].
        const expectedPlaces = pageFrames.map((frame) => {
          const kind = decodeHocuspocusFrame(frame).kind;
          if (kind === "auth-token") return ["sync-step-1", "authenticated"];
          if (kind === "sync-step-1") return ["sync-step-2"];
          if (kind === "awareness") return ["awareness"];
          if (kind === "sync-step-2" || kind === "sync-update") return ["sync-status"];
          return [];
        });
        expect(repliesPerPageFrame).toEqual(expectedPlaces);

        // The total server frame sequence matches the captured server frames in count and kinds.
        const capturedServerKinds = capturedServerBytes.map(
          (frame) => decodeHocuspocusFrame(frame).kind
        );
        const builtServerKinds = builtServerBytes.map((frame) => decodeHocuspocusFrame(frame).kind);
        expect(builtServerKinds).toEqual(capturedServerKinds);

        // Verify the authenticated scope is "read-write" and every sync-status is applied=true.
        for (const frame of builtServerBytes) {
          const decoded = decodeHocuspocusFrame(frame);
          expect(decoded.docName).toBe(doc.artifactId);
          if (decoded.kind === "authenticated") {
            expect(decoded.scope).toBe("read-write");
          }
          if (decoded.kind === "sync-status") {
            expect(decoded.applied).toBe(true);
          }
        }
      });
    }
  }

  test("stateless answerSocketFrame works for /ws/doc, refuses mismatched blockIds counts, and ignores unknown paths", async () => {
    const doc = issueSpecCapture.documents[0] as CapturedDoc;
    const blocksBody = JSON.parse(doc.blocks.response.text) as readonly { id: string }[];
    const blockIds = blocksBody.map((b) => b.id);
    const textBody = JSON.parse(doc.text.response.text) as { markdown: string };
    const markdown = textBody.markdown;
    // Wrong blockIds count fails loudly instead of silently minting bogus ids.
    await expect(
      buildDocState(
        docFrames({
          artifactId: doc.artifactId,
          markdown,
          blockIds: blockIds.slice(0, -1),
        })
      )
    ).rejects.toThrow(/ran out of blockIds/);
    await expect(
      buildDocState(
        docFrames({
          artifactId: doc.artifactId,
          markdown,
          blockIds: [...blockIds, "extra-id"],
        })
      )
    ).rejects.toThrow(/received .* blockIds/);

    // Stateless answerSocketFrame returns empty for an unserved artifact path.
    const firstFrame = doc.frames[0];
    expect(firstFrame).toBeDefined();
    const firstPageFrame = new Uint8Array(Buffer.from(firstFrame?.data ?? "", "base64"));
    expect(
      await answerSocketFrame(
        { entries: [] },
        { kind: "doc", path: "/ws/doc/unknown-artifact" },
        firstPageFrame
      )
    ).toEqual([]);
  });
});
