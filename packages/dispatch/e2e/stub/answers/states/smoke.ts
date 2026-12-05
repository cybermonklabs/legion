/** State of `e2e/smoke.stub.e2e.ts`: an empty database with the signed-in reader `alice`. */
import { defineState } from "../types";

export interface SmokeScene {
  readonly person: string;
}

export const smokeState = defineState({
  id: "smoke",
  fixed: { person: "alice" },
  scene: (ids): SmokeScene => ({ person: ids.person }),
  make: async (_harness) => ({ person: "alice" }),
});
