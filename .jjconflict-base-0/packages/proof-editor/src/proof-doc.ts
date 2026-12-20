import { Doc } from "yjs";

/** A standalone Yjs document for an editor with no live connection: a historical version, or a
 *  document a host saves as markdown (a priority's description). The editor (`./lib.ts`) binds it
 *  as it binds a connection's `doc` (`./transport.ts`). */
export function createProofDoc(): Doc {
  return new Doc();
}
