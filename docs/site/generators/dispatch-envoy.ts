#!/usr/bin/env bun
import { spawnSync } from "node:child_process";
import { mkdirSync, readdirSync, rmSync } from "node:fs";
import { join } from "node:path";
import { repoPaths } from "../repo-paths.ts";

const contentDir = process.argv[2];
if (!contentDir) {
  console.error("usage: dispatch-envoy.ts <content dir>");
  process.exit(2);
}
const out = join(contentDir, "dispatch/reference/envoy");
rmSync(out, { recursive: true, force: true });
mkdirSync(out, { recursive: true });
const refgen = spawnSync(
  "envoy-refgen",
  [out, `${repoPaths.docs_base}/dispatch/reference/envoy/`],
  {
    stdio: "inherit",
  }
);
if (refgen.error) {
  console.error(`dispatch-envoy.ts: could not run envoy-refgen: ${refgen.error.message}`);
  process.exit(1);
}
if (refgen.status !== 0) {
  console.error(`dispatch-envoy.ts: envoy-refgen exited ${refgen.status ?? refgen.signal}`);
  process.exit(1);
}
if (!readdirSync(out).some((name) => /^envoy_.*\.md$/.test(name))) {
  console.error(`dispatch-envoy.ts: envoy-refgen wrote no envoy_*.md page into ${out}`);
  process.exit(1);
}
