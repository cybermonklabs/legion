import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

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
