import { caseHookTimeout } from "../../../bazel/bun/case-hook";
const caseHookBudget1 = caseHookTimeout({
  "//packages/claude-envoy:bun_test": 150000,
  "//packages/claude-envoy:bun_test_alone": 150000,
  "//packages/claude-envoy:bun_test_stall": 730000,
  "//packages/envoy-client:bun_test_long": 120000,
  "//packages/envoy-client:bun_test_nats_stall": 320000,
  "//packages/envoy-client:bun_test_newer_subject_delivery": 320000,
  "//packages/envoy-client:bun_test_session_stall": 390000,
  "//packages/pi-envoy:bun_test": 266000,
  "//packages/pi-envoy:bun_test_answers_omp": 266000,
  "//packages/pi-envoy:bun_test_delivery_omp": 266000,
  "//packages/pi-envoy:bun_test_role_topics": 266000,
  "//packages/pi-envoy:bun_test_stall": 310000,
  "//packages/pi-legion:bun_test_score": 1000000
});

// A test preload for every package whose tests run code that holds secrets: each test starts with
// none held, so a value one test holds (a token a stub broker minted, a command's output used as a
// bearer) never scrubs a line another test pins. `bunfig.toml` in each such package names it.
import { afterEach, beforeEach } from "bun:test";
import { forgetHeldSecrets } from "./held-secrets";

// On Bun 1.4.4 an afterEach that throws skips the afterEach hooks after it, this one among them:
// the next test's beforeEach then forgets what that test held. A beforeEach that always forgot
// would also forget what a file's beforeAll holds for its first test.
let forgotten = true;
beforeEach(() => {
  if (!forgotten) forgetHeldSecrets();
  forgotten = false;
}, caseHookBudget1);
afterEach(() => {
  forgetHeldSecrets();
  forgotten = true;
}, caseHookBudget1);
