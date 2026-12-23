#!/usr/bin/env bun
/**
 * The check of the end of an owner-cases owner's planning part, which owner-cases.sh's
 * owner_cases_session hands launch_rpc (rpc.sh rpc_part_done) while the owner's notice-started turn
 * runs. It reads the records the replay and the daemon stand-in append to as the turn goes on.
 *
 *   bun acts-made.ts <replay run dir> <case> [<stand-in log>]
 *     Exits 0 when each planned issue of the case <case> (its entry's `plans`, run-names.ts
 *     OWNER_CASES) has made its act, 1 when one has not, and 2 on an error, a usage error among
 *     them, with its reason on stderr (actsMade). The act is a plan write of the issue in the
 *     replay's write record, <replay run dir>/dispatch-writes.jsonl, or, with <stand-in log>, the
 *     daemon stand-in's daemon.log, a 2xx register_plan of it there. At an exit of 0 or 1 it prints
 *     where the planning part ends as JSON (run-files.ts PartEnd), which rpc.sh rpc_part keeps in
 *     part-end.json from the look that ended the part.
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { LegionPlanRegisterRequest } from "@legion/contracts/legion-api";
import { planWrites } from "./owner-cases";
import { DispatchWritesLine, type OwnerCase } from "./owner-cases-contracts";
import { type PartEnd, type RegisteredPlan, registeredPlans } from "./run-files";
import { OWNER_CASES } from "./run-names";

/** The text of `file`, a record a stand-in appends a line to at each request while the run goes
 * on, up to its last line break: a line still being written is read at the next look. */
function writtenLines(file: string): string {
  const text = readFileSync(file, "utf8");
  return text.slice(0, text.lastIndexOf("\n") + 1);
}

/**
 * Whether each planned issue of `kase` (its entry's `plans`) has made its act, read while the
 * owner's session runs from the records the replay and the daemon stand-in append to as it goes,
 * and where the planning part ends (run-files.ts PartEnd). Where every act is made, the part ends
 * at the last act: the records as they stood when it was made, so a write the owner made after it
 * is past the part's end whichever poll the look that saw the acts fell at. Where one is not, it is
 * the records as they stand at this look, the part's end once the turn has ended (rpc_part's look
 * at the turn's end).
 *
 * Without `log` the act is a plan write of the issue in the replay's write record,
 * `<replayRun>/dispatch-writes.jsonl` (owner-cases.ts planWrites), so a write the replay refused,
 * answered as not captured or answered otherwise than 2xx is none, and the part's writes end at the
 * line of the write that made the last act: of each planned issue's first plan write, the latest.
 *
 * With `log`, the stand-in's daemon.log, which the owner's session gives where the run starts
 * sub-owners (owner-cases-run.ts names the act `register-plan`), the act is a 2xx `register_plan`
 * of the issue there (run-files.ts registeredPlans), since the sub-owners start from the plans that
 * route took, and a plan write is none. The part's registrations end at the line of the last act,
 * of each planned issue's first such call the latest. The stand-in records the write count before
 * returning each successful registration, so later writes cannot move the boundary, even when
 * their timestamps equal the registration's.
 *
 * A line of the write record that names a fault of the replay's stand-in (StandInFault) counts
 * among its lines and is no write: the replay stops the run at such a fault and names it
 * (rebuild.ts runStagedCase), which a failure of this check would stand in place of.
 */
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
    // A plan write's line counts the writes it was read among, which leave the faults out.
    end = Math.max(end, kept[first.line - 1]?.line ?? 0);
  }
  return { made: true, writes: end };
}

const USAGE = "usage: acts-made.ts <replay run dir> <case> [<stand-in log>]";

/** The case `name` names in the case list, or a refusal that names the list's cases. */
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
    // 1 answers that an act is not made yet, so each failure of the check's own exits 2.
    console.error(`acts-made.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(2);
  }
  const { made, ...end } = look;
  await Bun.write(Bun.stdout, `${JSON.stringify(end)}\n`);
  process.exit(made ? 0 : 1);
}
