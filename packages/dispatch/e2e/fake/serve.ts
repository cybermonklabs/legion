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
    agentFrames: scenario.agentFrames,
    endpoints: scenario.endpoints,
    port: Number(values.port),
    scenario: values.scenario,
    token: process.env[FAKE_TOKEN_ENV],
    world: scenario.world,
  });
} catch (error) {
  const reason = error instanceof Error ? error.message : String(error);
  process.stderr.write(`fake: could not listen on port ${values.port}: ${reason}\n`);
  process.exit(1);
}
process.stdout.write(
  `fake: scenario ${values.scenario} (${scenario.description}) answers on ${fake.url}\n`
);
