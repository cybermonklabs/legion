import { existsSync } from "node:fs";
import * as path from "node:path";

type PrebuiltVariable =
  | "LEGION_TEST_DISPATCH_SERVER"
  | "LEGION_TEST_LEGION"
  | "SKILL_SCENARIOS_DAEMON_PANE"
  | "SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM"
  | "SKILL_SCENARIOS_REPOSITORY_PARSERS"
  | "SKILL_SCENARIOS_SERVED_PARSERS";

export function prebuiltProgram(name: PrebuiltVariable): string | undefined {
  const given = process.env[name];
  if (given === undefined || given === "") return undefined;
  let program = given;
  if (!path.isAbsolute(given)) {
    const runfiles = process.env.TEST_SRCDIR;
    if (runfiles === undefined || runfiles === "") {
      throw new Error(
        `${name} is the runfiles path ${JSON.stringify(given)}, and TEST_SRCDIR, which it is read under, is unset`
      );
    }
    program = path.join(runfiles, given);
  }
  if (!existsSync(program)) {
    throw new Error(`${name} names ${JSON.stringify(program)}, which does not exist`);
  }
  return program;
}
