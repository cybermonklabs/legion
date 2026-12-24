/** @stack real page A and page B edit through separate pinned Dispatch processes while a document lock holds storage. */

import { baseUrl } from "./api";
import {
  dispatchProcesses,
  entryChunkOf,
  harnessProcessCount,
  webDistOf,
} from "./harness-processes";
import { expect, test } from "./test";
import { witnessSourceCommit } from "./witness/revision";
import { runStackControl, storeGateControl } from "./witness/stack-controls";
import { servingBuild } from "./witness/surfaces";

function declaredSourceCommit(): string {
  const sourceCommit = witnessSourceCommit();
  if (sourceCommit === null) {
    throw new Error("DISPATCH_E2E_WITNESS_SOURCE_COMMIT must name the built source commit");
  }
  return sourceCommit;
}

test("witness build:declared-revision", async () => {
  expect(harnessProcessCount).toBe(2);
  const source = declaredSourceCommit();
  const builds = await Promise.all(
    dispatchProcesses.map(async (process) => ({
      process,
      expectedEntry: entryChunkOf(webDistOf(process)),
      ...(await servingBuild(process)),
    }))
  );
  await test.info().attach("witness-builds.json", {
    body: JSON.stringify({ source, builds }),
    contentType: "application/json",
  });
  for (const build of builds) {
    expect(build.healthStatus, `${build.process} health status`).toBe(200);
    expect(build.healthUpstream, `${build.process} health upstream`).toBe(build.process);
    expect(build.dashboardStatus, `${build.process} dashboard build status`).toBe(200);
    expect(build.dashboardUpstream, `${build.process} dashboard build upstream`).toBe(
      build.process
    );
    expect(
      build.dashboardEntry,
      `the declared dashboard entry served by process ${build.process}`
    ).toBe(build.expectedEntry);
  }
  console.log(`witness declared source commit: ${source}`);
});

// SLOW(>=2s): two editors write under the document lock; fresh readers load the stored edits.
test("witness control:store-gate", async ({ browser }, testInfo) => {
  const sourceCommit = declaredSourceCommit();
  expect(harnessProcessCount).toBe(2);
  const answer = await fetch(new URL("/_proxy/reset", baseUrl), {
    method: "POST",
  });
  expect(answer.status).toBe(204);
  await runStackControl({ browser, sourceCommit, testInfo }, storeGateControl, 2);
});
