import { issueDecisionsQuery } from "../doc/spec-marks";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-kind";
import { resumesOnItsOwn } from "../writes/write-storage";
import { type Keep, sendKeep } from "./keep-send";

interface EarlierKeep extends Keep {
  readonly pressedAt: number;
}

const EARLIER_KEEP = /^\/api\/v1\/artifacts\/([^/]+)\/blocks\/([^/]+)\/keep$/u;

const keepBody = shape.record({ text_sha256: shape.string });

/**
 * The server holds a key to the address that it came with, so an earlier Keep that arrived without its answer would be
 * refused under its own key at the new address. It takes a new key: a second Keep of the same text changes nothing.
 */
defineWriteKind<EarlierKeep>({
  adopts: (kept) => {
    const { issue, pressedAt, request } = kept;
    if (request?.method !== "POST" || !("body" in request) || !keepBody(request.body)) {
      return undefined;
    }
    const [, document, block] = EARLIER_KEEP.exec(request.path) ?? [];
    if (document === undefined || block === undefined || typeof issue !== "string") {
      return undefined;
    }
    return {
      ...kept,
      carried: null,
      detail: {
        blockId: decodeURIComponent(block),
        documentId: decodeURIComponent(document),
        issueKey: issue,
        pressedAt,
        textSha256: request.body.text_sha256,
      },
      kind: "earlier-keep",
      request: null,
      ...(kept.sent && !resumesOnItsOwn(pressedAt) ? { unseen: "elsewhere" } : {}),
    };
  },
  checksOnTakeUp: ({ pressedAt }) => resumesOnItsOwn(pressedAt),
  kept: shape.record({
    blockId: shape.string,
    documentId: shape.string,
    issueKey: shape.string,
    pressedAt: shape.number,
    textSha256: shape.string,
  }) satisfies Shape<EarlierKeep>,
  name: "earlier-keep",
  resume: (keep) => async (bounds) => {
    const read = await issueDecisionsQuery(keep.issueKey, true).queryFn();
    const own = read.entries?.find(
      ({ document }) =>
        document?.artifact_id === keep.documentId && document.block_id === keep.blockId
    );
    return own?.waiting_review === false ? null : sendKeep(read, keep, bounds);
  },
});
