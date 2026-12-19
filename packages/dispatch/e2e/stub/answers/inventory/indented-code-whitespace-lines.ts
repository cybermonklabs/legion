/** Inventory entries for `e2e/indented-code-whitespace-lines.stub.e2e.ts`: a spec's first version,
 *  which holds code blocks ending in whitespace-only lines, in lists (`inventory/past-version.ts`). */
import { indentedCodeWhitespaceLinesState } from "../states/indented-code-whitespace-lines";
import type { InventoryEntry } from "../types";
import { pastVersionEntries } from "./past-version";

export const indentedCodeWhitespaceLinesInventory: readonly InventoryEntry[] = pastVersionEntries(
  indentedCodeWhitespaceLinesState,
  {
    family: "indented-code-whitespace-lines",
    title: "Indented code whitespace lines",
    session: "e2e-indented-code-whitespace-lines",
    created: "2026-11-27T19:27:50.916212Z",
    specCreated: "2026-11-27T19:27:50.916815Z",
    size: 441,
    sha256: "01336f9f66be2925c61b419f5ebce255ee33d71242320b87e323f077b9a0cfac",
    token: "sha256:865494c3baac517ccf31822cd094c0780dc68a137f5172ff2b6ca8e7a13c1464",
    specText: "indented-code-whitespace-lines-spec",
    versionText: "indented-code-whitespace-lines-version",
  }
);
