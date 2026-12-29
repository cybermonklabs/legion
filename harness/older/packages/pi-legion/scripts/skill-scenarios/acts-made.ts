#!/usr/bin/env bun
import { readFileSync } from "node:fs";
import path from "node:path";
import { LegionPlanRegisterRequest } from "@legion/contracts/legion-api";
import { planWrites } from "./owner-cases";
import { DispatchWritesLine, type OwnerCase } from "./owner-cases-contracts";
import { type PartEnd, type RegisteredPlan, registeredPlans } from "./run-files";
import { OWNER_CASES } from "./run-names/run-names";

function writtenLines(file: string): string {
  const text = readFileSync(file, "utf8");
  return text.slice(0, text.lastIndexOf("\n") + 1);
}

export function actsMade(
  replayRun: string,
  kase: OwnerCase,
  log?: string
): PartEnd & { made: boolean } {
  const records = writtenLines(path.join(replayRun, "dispatch-writes.jsonl"))
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => DispatchWritesLine.parse(JSON.parse(line)));
  if (log !== undefined) {
    const logText = writtenLines(log);
    const calls = registeredPlans(logText, LegionPlanRegisterRequest);
    let last: RegisteredPlan | undefined;
    for (const issue of kase.plans) {
      const first = calls.find((call) => call.issue === issue);
      if (first === undefined)
        return {
          made: false,
          writes: records.length,
          registrations: logText.split("\n").length - 1,
        };
      if (last === undefined || first.line > last.line) last = first;
    }
    if (last?.dispatchWrites === undefined)
      throw new Error(
        `${log} holds a successful register_plan with no dispatchWrites: the planning part's write boundary is unknown`
      );
    return {
      made: true,
      writes: last.dispatchWrites,
      registrations: last.line,
    };
  }
  const kept = records.flatMap((record, index) =>
    "fault" in record ? [] : [{ line: index + 1, write: record }]
  );
  const writes = planWrites({ case: kase, writes: kept.map(({ write }) => write) });
  let end = 0;
  for (const issue of kase.plans) {
    const first = writes.find((write) => write.issue === issue);
    if (first === undefined) return { made: false, writes: records.length };
    end = Math.max(end, kept[first.line - 1]?.line ?? 0);
  }
  return { made: true, writes: end };
}

const USAGE = "usage: acts-made.ts <replay run dir> <case> [<stand-in log>]";

function caseOf(name: string): OwnerCase {
  const kase = OWNER_CASES.find((each) => each.case === name);
  if (kase === undefined)
    throw new Error(
      `${JSON.stringify(name)} is no case of the case list: ${OWNER_CASES.map((each) => each.case).join(", ")}`
    );
  return kase;
}

if (import.meta.main) {
  let look: PartEnd & { made: boolean };
  try {
    const [replayRun, name, log, ...extra] = Bun.argv.slice(2);
    if (replayRun === undefined || name === undefined || extra.length > 0) throw new Error(USAGE);
    look = actsMade(replayRun, caseOf(name), log);
  } catch (error) {
    console.error(`acts-made.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(2);
  }
  const { made, ...end } = look;
  await Bun.write(Bun.stdout, `${JSON.stringify(end)}\n`);
  process.exit(made ? 0 : 1);
}
