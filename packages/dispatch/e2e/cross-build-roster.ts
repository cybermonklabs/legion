import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type Listing, rowsOfListing } from "./configurations";

type Selection = readonly [label: string, titles: readonly string[]];

export function assertCasePartition(
  declared: readonly string[],
  selections: readonly Selection[]
): void {
  if (declared.length === 0) throw new Error("Playwright listed no cross-build cases");
  const owners = new Map<string, string[]>();
  for (const [label, titles] of selections) {
    if (titles.length === 0) throw new Error(`${label} selected no cases`);
    for (const title of titles) {
      const labels = owners.get(title) ?? [];
      labels.push(label);
      owners.set(title, labels);
    }
  }

  const remaining = new Set(declared);
  const problems: string[] = [];
  if (remaining.size !== declared.length) problems.push("Playwright listed repeated case titles");
  for (const [title, labels] of owners) {
    if (!remaining.delete(title)) problems.push(`Undeclared: ${title}`);
    if (labels.length > 1)
      problems.push(`Selected more than once: ${title} (${labels.join(", ")})`);
  }
  for (const title of remaining) problems.push(`Unselected: ${title}`);
  if (problems.length > 0) throw new Error(problems.join("\n"));
}

type Phase = readonly [label: string, flag: "--grep" | "--grep-invert", pattern: string];

const spec = "e2e/cross-build.multiprocess.e2e.ts";

async function list(
  label: string,
  filters: readonly string[],
  listingBinaryB = ""
): Promise<readonly string[]> {
  const subprocess = Bun.spawn(
    [
      "bunx",
      "--no-install",
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
      "--project=chromium",
      "--list",
      "--reporter=json",
      spec,
      ...filters,
    ],
    {
      env: {
        ...process.env,
        DISPATCH_E2E_PROCESSES: "2",
        DISPATCH_E2E_BINARY_B: listingBinaryB,
        DISPATCH_E2E_WEB_DIST_B: "",
      },
      stderr: "pipe",
      stdout: "pipe",
    }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(subprocess.stdout).text(),
    new Response(subprocess.stderr).text(),
    subprocess.exited,
  ]);
  if (code !== 0)
    throw new Error(`${label}: Playwright listing exited ${code}\n${stderr}\n${stdout}`);
  return rowsOfListing(JSON.parse(stdout) as Listing).map(({ title }) => title);
}

if (import.meta.main) {
  const phases = JSON.parse(process.env.DISPATCH_E2E_CROSS_BUILD_PHASES ?? "null") as
    | readonly Phase[]
    | null;
  const dashboardPattern = process.env.DISPATCH_E2E_DASHBOARD_ONLY;
  const dashboardLabel = process.env.DISPATCH_E2E_DASHBOARD_TARGET;
  if (!phases || !dashboardPattern || !dashboardLabel)
    throw new Error("Bazel must supply the cross-build selectors and the dashboard target");

  const fixture = await mkdtemp(join(tmpdir(), "dispatch-cross-build-roster-"));
  try {
    await mkdir(join(fixture, "web", "assets"), { recursive: true });
    const listingBinaryB = join(fixture, "envoy-dispatch");
    const declared = await list("unfiltered cross-build spec", [], listingBinaryB);
    const dashboard = await list(dashboardLabel, ["--grep", dashboardPattern]);
    if (dashboard.length !== 1) throw new Error("the dashboard must select the newer-content case");

    const release = await Promise.all(
      phases.map(
        async ([label, flag, pattern]): Promise<Selection> => [
          label,
          await list(label, [flag, pattern], listingBinaryB),
        ]
      )
    );
    const selections: Selection[] = [...release, [dashboardLabel, dashboard]];
    assertCasePartition(declared, selections);
    for (const [label, titles] of selections) console.log(`${label}: ${titles.length}`);
    console.log(
      `${declared.length} cases each selected once across ${release.length} release labels and the dashboard`
    );
  } finally {
    await rm(fixture, { recursive: true, force: true });
  }
}
