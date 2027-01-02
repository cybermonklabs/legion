import { parseCanonicalBlockReference } from "@legion/contracts/dispatch-block-ref";
import { z } from "zod";
import { defaultExec } from "../dispatch-cwd";
import type { CommandContext } from "./context";

export async function jointPassInput(
  { client, input: execution }: CommandContext,
  source: string | undefined,
  check: string,
  commit: string
) {
  if (source === undefined) return {};
  if (execution.dryRun) throw new Error("--joint-run requires a real test run and result write.");
  let input: unknown;
  try {
    input = JSON.parse(source);
  } catch {
    throw new Error(
      "--joint-run needs JSON containing the pinned check, tested commit and claimed deliveries."
    );
  }
  const receipt = z
    .strictObject({
      check: z.string(),
      commit: z.string(),
      deliveries: z
        .array(
          z.object({
            repository: z.string().min(1),
            pull_request: z.number().int().positive(),
            merge_commit: z.string().min(1),
          })
        )
        .min(1),
    })
    .safeParse(input);
  if (!receipt.success) {
    throw new Error("--joint-run needs a pinned check, tested commit and claimed deliveries.");
  }
  const { deliveries } = receipt.data;
  const reference = parseCanonicalBlockReference(check);
  if (
    receipt.data.check !== check ||
    reference?.pin === undefined ||
    reference.issue === undefined
  ) {
    throw new Error("The joint run must name the same pinned Verification check as --check.");
  }
  if (receipt.data.commit !== commit) throw new Error("The joint run names a different commit.");

  const current = await client.issueResults(reference.issue);
  const unpinned = check.slice(0, check.lastIndexOf("@v"));
  const required = current.checks?.find(({ ref }) => ref === unpinned)?.joint_cases;
  if (required === undefined || required.length === 0) {
    throw new Error("The approved Verification check names no joint delivery cases.");
  }
  const deliveryByPull = new Map(
    deliveries.map((delivery) => [
      `${delivery.repository.toLowerCase()}#${delivery.pull_request}`,
      delivery,
    ])
  );
  const used = new Set<string>();
  const covered = new Set<string>();
  const cases = required.flatMap((entry) => {
    const [pull, name, extra] = entry.trim().split(/\s+/);
    const separator = name?.indexOf(":") ?? -1;
    if (pull === undefined || name === undefined || extra !== undefined || separator <= 0) {
      throw new Error(
        `The approved Verification check has an invalid joint delivery case: ${entry}.`
      );
    }
    const delivery = deliveryByPull.get(pull.toLowerCase());
    if (delivery === undefined && deliveries.length === 1) return [];
    if (delivery === undefined) throw new Error(`The joint run must include delivery ${pull}.`);
    if (used.has(name)) throw new Error(`The approved Verification check requires ${name} twice.`);
    const packageName = name.slice(0, separator);
    const test = name.slice(separator + 1).split("/")[0];
    if (
      !/^[a-zA-Z0-9][a-zA-Z0-9._~/-]*$/.test(packageName) ||
      packageName.includes("...") ||
      !test?.startsWith("Test")
    ) {
      throw new Error(`The approved Verification check has an invalid Go case: ${name}.`);
    }
    used.add(name);
    covered.add(pull.toLowerCase());
    return [{ delivery, name, packageName, test }];
  });
  if (covered.size !== deliveries.length) {
    throw new Error(
      "Each claimed delivery needs a distinct matching subject in the approved check."
    );
  }
  const packages = [...new Set(cases.map(({ packageName }) => packageName))];
  const tests = [...new Set(cases.map(({ test }) => test.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")))];
  const exec = execution.exec ?? defaultExec;
  const options = { cwd: execution.cwd, signal: execution.signal ?? new AbortController().signal };
  const verifyCheckout = async () => {
    const head = await exec("git", ["rev-parse", "--verify", "HEAD"], options);
    if (head.stdout.trim() !== commit) throw new Error(`The joint run needs checkout ${commit}.`);
    const status = await exec(
      "git",
      ["status", "--porcelain=v1", "--untracked-files=all"],
      options
    );
    if (status.stdout.trim() !== "") throw new Error("The joint run needs a clean checkout.");
  };
  await verifyCheckout();
  const observed = await exec(
    "go",
    ["test", "-json", "-count=1", "-run", `^(${tests.join("|")})$`, ...packages],
    options
  );
  await verifyCheckout();
  const event = z.object({ Action: z.string(), Package: z.string(), Test: z.string().optional() });
  const verdicts = new Map<string, string>();
  const passed = new Set<string>();
  for (const line of observed.stdout.trim().split("\n")) {
    const { Package, Test, Action } = event.parse(JSON.parse(line));
    if (passed.has(Package)) {
      throw new Error(`The joint run contains events after the package finished for ${Package}.`);
    }
    if (Test === undefined) {
      if (Action === "fail" || Action === "skip" || Action === "build-fail") {
        throw new Error(`The joint run did not pass package ${Package}.`);
      }
      if (Action === "pass") passed.add(Package);
      continue;
    }
    const key = `${Package}:${Test}`;
    if (Action === "run" && !verdicts.has(key)) {
      verdicts.set(key, "running");
    } else if (Action === "pass" || Action === "fail" || Action === "skip" || Action === "run") {
      verdicts.set(key, verdicts.get(key) === "running" && Action === "pass" ? "pass" : "invalid");
    }
  }
  const caseReceipts = cases.map(({ name, packageName, delivery }) => {
    if (verdicts.get(name) !== "pass" || !passed.has(packageName)) {
      throw new Error(`The joint run has no passing receipt for ${name}.`);
    }
    return { delivery, case: name, commit, verdict: "pass" as const };
  });
  return { deliveries, case_receipts: caseReceipts };
}
