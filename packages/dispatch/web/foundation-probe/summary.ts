import { execFileSync } from "node:child_process";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [out, prefix, status] = process.argv.slice(2);
if (!process.env.FOUNDATION_RESULT_BUCKET) throw new Error("Set FOUNDATION_RESULT_BUCKET");
const variants = ["today", "radix", "base-ui", "react-aria", "mantine"].map((name) => {
  const path = join(out, `${name}.json`);
  const probe = join(out, `${name}.probe.json`);
  return { name, build: existsSync(path) ? JSON.parse(readFileSync(path, "utf8")) : null, probe: existsSync(probe) ? JSON.parse(readFileSync(probe, "utf8")) : null };
});
const today = variants[0].build;
const complete = variants.every((variant) => variant.build && variant.probe);
const commit = execFileSync("git", ["rev-parse", "HEAD"], { encoding: "utf8" }).trim();
const result = {
  commit,
  baseline: "f6e969538d9747d457ad3cf40e39593b7e7e07c6",
  jobPod: process.env.POD_NAME,
  objectPrefix: `gs://${process.env.FOUNDATION_RESULT_BUCKET}/${prefix}/`,
  complete,
  runExit: Number(status),
  variants,
  deltaAgainstToday: today === null ? null : variants.map(({ name, build }) => build === null ? { name, unavailable: true } : {
    name,
    entryRaw: build.entry.raw - today.entry.raw,
    entryGzip9: build.entry.gzip9 - today.entry.gzip9,
    allJsCssRaw: build.allJsCss.raw - today.allJsCss.raw,
    allJsCssGzip9: build.allJsCss.gzip9 - today.allJsCss.gzip9,
    routes: build.routes.map((route) => {
      const baseline = today.routes.find((candidate) => candidate.id === route.id);
      return { id: route.id, raw: route.js.raw - baseline.js.raw, gzip9: route.js.gzip9 - baseline.js.gzip9 };
    }),
  }),
};
writeFileSync(join(out, "measurement.json"), `${JSON.stringify(result, null, 2)}\n`);
console.log("FOUNDATION_MEASUREMENT_BEGIN");
console.log(JSON.stringify(result, null, 2));
console.log("FOUNDATION_MEASUREMENT_END");
for (const { name, build, probe } of variants) console.log(`FOUNDATION_SUMMARY ${JSON.stringify({ variant: name, entry: build?.entry, allJsCss: build ? { raw: build.allJsCss.raw, gzip9: build.allJsCss.gzip9 } : null, probeFailures: probe?.failures, pageErrors: probe?.pageErrors })}`);
if (!complete) process.exitCode = 1;
