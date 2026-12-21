import type { DispatchToolResult, SessionContext } from "./context";
import { stringArg } from "./context";
import { refusalWithCode } from "./failures";

export async function ciTargetsCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args, newClient } = context;
  const project = stringArg(args, "project");
  const commit = stringArg(args, "commit");
  const target = stringArg(args, "target");
  if (!/^[0-9a-f]{40}$/.test(commit)) {
    throw new Error("commit must be 40 lowercase hexadecimal characters");
  }
  try {
    const report = await newClient().ciTargetReports(project, commit, target);
    return { text: JSON.stringify(report, null, 2), details: report };
  } catch (error) {
    throw refusalWithCode(error);
  }
}
