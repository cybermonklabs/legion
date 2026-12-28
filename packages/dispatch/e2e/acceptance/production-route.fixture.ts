import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import type { ProductionRoute } from "./production-route";

export const fixtureRoute = {
  origin: "https://production.example",
  kube: {
    host: "fixture-read-box",
    identity: "fixture-kube-reader@example.invalid",
    context: "fixture-production",
    namespace: "dispatch",
    deployment: "dispatch",
    selector: "app=dispatch",
    container: "envoy-dispatch",
  },
  controller: {
    role: "legion-example-controller",
    podAccount: "fixture-controller-worker",
  },
  database: {
    host: "guide-db.example",
    port: 5432,
    name: "dispatch",
    login: "fixture-db-reader@example.invalid",
  },
} satisfies ProductionRoute;

export const fixtureRouteBytes = `${JSON.stringify({ version: 1, ...fixtureRoute })}\n`;
export const fixtureRouteSha256 = createHash("sha256").update(fixtureRouteBytes).digest("hex");

export function writeS2MergeFixture(directory: string, mergeCommit: string): void {
  if (!/^[0-9a-f]{40}$/u.test(mergeCommit)) throw new Error("the merge fixture needs a full SHA");
  const response = JSON.stringify({ state: "MERGED", mergeCommit: { oid: mergeCommit } });
  writeFileSync(
    join(directory, "gh"),
    `#!/bin/sh
[ "$*" = 'pr view 14311 --repo cybermonklabs/legion --json state,mergeCommit' ] || exit 99
printf '%s\\n' '${response}'
`,
    { mode: 0o700 }
  );
}
