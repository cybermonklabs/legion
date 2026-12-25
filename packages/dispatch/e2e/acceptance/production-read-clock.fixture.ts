import { once } from "node:events";
import { readFileSync, writeFileSync } from "node:fs";
import { fixtureRouteSha256 } from "./production-route.fixture";

Bun.plugin({
  name: "read command fixture settings",
  setup(build) {
    if (process.env.FIXTURE_USE_PRODUCTION_PIN !== "1") {
      build.onLoad({ filter: /\/production-route-pin\.ts$/u }, () => ({
        loader: "ts",
        contents: `export const productionRouteSha256 = ${JSON.stringify(fixtureRouteSha256)};`,
      }));
    }
    build.onLoad({ filter: /\/production-read-issue\.ts$/u }, () => ({
      loader: "ts",
      contents: 'export const productionReadIssue = "SDCHECK-3";',
    }));
  },
});

const path = process.env.FIXTURE_CLOCK_FILE;
if (!path) throw new Error("the read command fixture has no clock file");
const now = () => Number(readFileSync(path, "utf8"));
Object.defineProperty(performance, "now", { value: now });
Object.defineProperty(Bun, "sleep", {
  value: async (ms: number) => {
    writeFileSync(path, String(now() + ms));
    if (process.env.FIXTURE_PAUSE_WAIT === "1") {
      const ended = once(process.stdin, "end");
      process.stdin.resume();
      console.log("fixture wait paused");
      await ended;
    }
  },
});
