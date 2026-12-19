import { expect, test } from "bun:test";
import { DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-limits";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import { type DocumentFrame, documentFrame, refusalMessages } from "../document-frames";

// The server can head each answer to a page's SyncStep1 with a Stateless message of its own, as it
// sends a refused update's refusal message as one. A row that reads refusal messages
// (`refusalMessages`) reads past a payload it does not know: it reads the refusal and nothing
// else, and no refusal on a socket the server refused nothing on.

/** The frames the server sent on one socket, each as `documentFrame` reads it off the wire. */
function serverFrames(...bodies: ((encoder: Encoder) => void)[]): DocumentFrame[] {
  return bodies.map((body, index) => {
    const encoder = createEncoder();
    writeVarString(encoder, "the-document");
    body(encoder);
    return documentFrame(Buffer.from(toUint8Array(encoder)), "server", index, 0);
  });
}

const stateless = (payload: string) => (encoder: Encoder) => {
  writeVarUint(encoder, MessageType.Stateless);
  writeVarString(encoder, payload);
};
const syncStep2 = (encoder: Encoder) => {
  writeVarUint(encoder, MessageType.Sync);
  writeVarUint(encoder, 1);
  writeVarUint8Array(encoder, Y.encodeStateAsUpdate(new Y.Doc()));
};
const syncStatus = (flag: number) => (encoder: Encoder) => {
  writeVarUint(encoder, MessageType.SyncStatus);
  writeVarUint(encoder, flag);
};

const unknown = "a payload this reader does not know";
const refusal = `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}[[7,3]]`;

test("an answer headed by a Stateless message the reader does not know holds no refusal", () => {
  const frames = serverFrames(stateless(unknown), syncStep2, syncStatus(1));
  expect(frames[0]?.stateless).toBe(unknown);
  expect(refusalMessages(frames)).toEqual([]);
});

test("a refused update after such an answer reads as its one refusal message", () => {
  const frames = serverFrames(
    stateless(unknown),
    syncStep2,
    syncStatus(1),
    stateless(refusal),
    syncStatus(0)
  );
  expect(frames[0]?.stateless).toBe(unknown);
  expect(refusalMessages(frames)).toEqual([refusal]);
});
