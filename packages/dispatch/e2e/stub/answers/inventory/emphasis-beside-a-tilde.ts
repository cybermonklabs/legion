/** Inventory entries for `e2e/emphasis-beside-a-tilde.stub.e2e.ts`: a spec's first version, which
 *  holds asterisks beside tildes (`inventory/past-version.ts`). */
import { emphasisBesideATildeState } from "../states/emphasis-beside-a-tilde";
import type { InventoryEntry } from "../types";
import { pastVersionEntries } from "./past-version";

export const emphasisBesideATildeInventory: readonly InventoryEntry[] = pastVersionEntries(
  emphasisBesideATildeState,
  {
    family: "emphasis-beside-a-tilde",
    title: "Emphasis beside a tilde",
    session: "e2e-emphasis-beside-a-tilde",
    created: "2026-11-27T19:25:47.753512Z",
    specCreated: "2026-11-27T19:25:47.755199Z",
    size: 251,
    sha256: "feb4e81609cb6d57e3522035cc7779fb3c2c31343a08784eb1d7f7cb567d4131",
    token: "sha256:dba298e321ffe00d37f6f339950dd9390a520b220e0224f0c93747a60c9a4555",
    specText: "emphasis-beside-a-tilde-spec",
    versionText: "emphasis-beside-a-tilde-version",
  }
);
