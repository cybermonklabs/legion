import { caseHookTimeout } from "../../../bazel/bun/case-hook";

const hookTimeout = caseHookTimeout({
  "//packages/claude-envoy:bun_test_alone": 150_000,
  "//packages/claude-envoy:bun_test_build_inputs": 150_000,
  "//packages/claude-envoy:bun_test_stall": 300_000,
});

import { afterEach, beforeEach } from "bun:test";
import { forgetHeldSecrets } from "./held-secrets";

let forgotten = true;
beforeEach(() => {
  if (!forgotten) forgetHeldSecrets();
  forgotten = false;
}, hookTimeout);
afterEach(() => {
  forgetHeldSecrets();
  forgotten = true;
}, hookTimeout);
