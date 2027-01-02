// c-r12's settings arm on the fake engine: each engine-affecting setting, changed alone, changes the hash, and the gate
// computes the pod step's hash.
import { test } from "node:test";
import { ENGINE_SETTINGS } from "../lib/engine.mjs";
import { settingsArms } from "./gate-helpers.mjs";
import { FAKE_ENGINE } from "./helpers.mjs";

test("each engine-affecting setting, changed alone, changes the hash the same way in the gate and the pod step", () => {
  settingsArms(FAKE_ENGINE, ENGINE_SETTINGS);
});
