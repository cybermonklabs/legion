import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

// `e2e/acceptance/model-aid-timing.sh` on a machine that lacks a reader it needs: exit 2 prints
// UNKNOWN and what it could not read, as every read it cannot make does
// (e2e/__tests__/model-aid-timing.test.ts holds the others). `pup` is in neither directory of the
// PATH below.
const script = fileURLToPath(new URL("../acceptance/model-aid-timing.sh", import.meta.url));

test("MT6: a reader the machine lacks exits 2 and prints UNKNOWN with what it could not read", () => {
  const run = Bun.spawnSync(["bash", script, "visible"], {
    env: {
      AFTER_BUILD: "/assets/index-AFTER111.js",
      AID: "rewrite",
      BEFORE_BUILD: "none",
      PATH: "/usr/bin:/bin",
      RUM_ENV: "prod",
    },
  });
  expect(run.exitCode).toBe(2);
  expect(run.stdout.toString()).toStartWith("UNKNOWN: ");
});
