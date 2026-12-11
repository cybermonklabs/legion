/** The three rollback observations, over the record's raw evidence. SyncStep2 carries historical
 *  delete ranges as part of the state transfer; an outgoing update frame is a new page edit. */
import { Y } from "@legion/proof-editor/sync-wire";

import { DOCUMENT_CLOSE_CODES, type WireClose, type WireFrame } from "./doc-wire";

export interface RollbackEvidence {
  readonly before: string;
  readonly after: string;
  readonly closes: readonly WireClose[];
  readonly frames: readonly WireFrame[];
}

/** The stored state vector, not the update bytes or the stored head: re-encoding an unchanged
 *  state can change update bytes, and a deletion-only repair need not advance this vector (the
 *  outgoing-delete observation catches it). */
export function storedVector(state: string): string {
  const vector = Y.encodeStateVectorFromUpdate(new Uint8Array(Buffer.from(state, "base64")));
  return JSON.stringify([...Y.decodeStateVector(vector)].sort(([a], [b]) => a - b));
}

/** Each violation of rollback's three observations: no schema/admission refusal, no outgoing
 *  update frame with deletes, and an unchanged stored state vector across the reload. */
export function rollbackFindings(evidence: RollbackEvidence): string[] {
  const findings: string[] = [];
  for (const close of evidence.closes) {
    if (close.code !== undefined && DOCUMENT_CLOSE_CODES[close.code] !== undefined) {
      findings.push(
        `${close.page}: schema close ${close.code} (${DOCUMENT_CLOSE_CODES[close.code]})`
      );
    }
  }
  for (const entry of evidence.frames) {
    const { frame } = entry;
    if (
      entry.direction === "out" &&
      frame.kind === "sync" &&
      frame.step === "update" &&
      frame.payload.deletes.length > 0
    ) {
      findings.push(`${entry.page}: outgoing update at ${entry.at} has non-empty deletes`);
    }
  }
  if (storedVector(evidence.before) !== storedVector(evidence.after)) {
    findings.push("the stored state vector changed across the rollback reload");
  }
  return findings;
}
