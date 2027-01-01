/**
 * Start the fake Dispatch API for one scenario: `bun e2e/fake/serve.ts --scenario shell --port 0`.
 * `bun run ui` starts it under `bun --watch`, so an edit to a scenario or an endpoint restarts it.
 */

import { parseArgs } from "node:util";

import { DEFAULT_SCENARIO, scenarios } from "./scenarios";
import { startFake } from "./server";

const { values } = parseArgs({
  options: {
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
const scenario = make();
const fake = startFake({
  endpoints: scenario.endpoints,
  port: Number(values.port),
  world: scenario.world,
});
process.stdout.write(
  `fake: scenario ${values.scenario} (${scenario.description}) answers on ${fake.url}\n`
);
