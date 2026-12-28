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
    if (process.env.FIXTURE_PAUSE_CAPTURE_RENAME === "1") {
      build.onLoad({ filter: /\/production-read\.ts$/u }, ({ path: source }) => {
        const contents = readFileSync(source, "utf8");
        const rename = "await rename(temporary, path);";
        if (contents.split(rename).length !== 2) throw new Error("no unique capture rename");
        const pause = `const { promise: ended, resolve: release } = Promise.withResolvers<void>();
process.stdin.once("end", release);
process.stdin.resume();
console.log("fixture capture synced");
await ended;`;
        return { loader: "ts", contents: contents.replace(rename, `${pause}\n${rename}`) };
      });
    }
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
