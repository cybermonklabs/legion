/** Inventory entries for `e2e/leaf-marks.stub.e2e.ts`: a spec's first version, which holds inline
 *  leaves beside marks (`inventory/past-version.ts`). */
import { leafMarksState } from "../states/leaf-marks";
import type { InventoryEntry } from "../types";
import { pastVersionEntries } from "./past-version";

export const leafMarksInventory: readonly InventoryEntry[] = pastVersionEntries(leafMarksState, {
  family: "leaf-marks",
  title: "Inline leaves",
  session: "e2e-leaf-marks",
  created: "2026-11-27T19:51:24.646477Z",
  specCreated: "2026-11-27T19:51:24.647461Z",
  size: 266,
  sha256: "5ed72e306aba4302f2e22f1c73ad405241d34098374947916163e0adf0c987ba",
  token: "sha256:6ef8e903c1382563774e5d3b512cd0d7a59767169c662d2570d560dc88b01692",
  specText: "leaf-marks-spec",
  versionText: "leaf-marks-version",
});
