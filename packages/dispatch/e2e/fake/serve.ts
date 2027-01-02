/**
 * Start the fake Dispatch API for one scenario: `bun e2e/fake/serve.ts --scenario shell --port 0`.
 * `bun run ui` starts it under `bun --watch`, so an edit to a scenario or an endpoint restarts it,
 * with `--exit-with-stdin`, so it ends when `bun run ui` ends, however that happens.
 */

import { parseArgs } from "node:util";

import { exitWhenStdinCloses, FAKE_TOKEN_ENV } from "./launch";
import { DEFAULT_SCENARIO, scenarios } from "./scenarios";
import { type Fake, startFake } from "./server";

const { values } = parseArgs({
  options: {
    "exit-with-stdin": { default: false, type: "boolean" },
    port: { default: "0", type: "string" },
    scenario: { default: DEFAULT_SCENARIO, type: "string" },
  },
  strict: true,
});

const make = scenarios[values.scenario];
if (make === undefined) {
  process.stderr.write(
    `fake: no scenario ${values.scenario}; the scenarios are ${Object.keys(scenarios).join(", ")}\n`
  );
  process.exit(2);
}
if (values["exit-with-stdin"]) exitWhenStdinCloses(0);
const scenario = make();
let fake: Fake;
try {
  fake = startFake({
    endpoints: scenario.endpoints,
    port: Number(values.port),
    token: process.env[FAKE_TOKEN_ENV],
    world: scenario.world,
  });
} catch (error) {
  // An exit, not a throw: `bun --watch` keeps a process that threw alive and waits for an edit.
  const reason = error instanceof Error ? error.message : String(error);
  process.stderr.write(`fake: could not listen on port ${values.port}: ${reason}\n`);
  process.exit(1);
}
process.stdout.write(
  `fake: scenario ${values.scenario} (${scenario.description}) answers on ${fake.url}\n`
);
