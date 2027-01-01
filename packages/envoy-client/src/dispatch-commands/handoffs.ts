import type { Handoff, HandoffSummary } from "@legion/contracts";
import { actorText } from "../actor-text";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalNumber,
  stringArg,
  textWithStored,
} from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

export async function handoffWriteCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, issue, hostSession } = context;
  if (!hostSession) {
    throw new Error("host session id is required for dispatch handoff-write");
  }
  let recorded: HandoffSummary;
  try {
    recorded = await client.writeHandoff(issue(), stringArg(args, "phase"), {
      actor,
      body: stringArg(args, "body"),
    });
  } catch (error) {
    throw refusalWithCode(error);
  }
  return withWriteRecipients(
    {
      text: `Recorded the ${recorded.phase} handoff of ${recorded.issue_key}, version ${recorded.version} (id ${recorded.id})`,
      details: {
        issue: recorded.issue_key,
        phase: recorded.phase,
        version: recorded.version,
        handoff: recorded.id,
      },
    },
    recorded
  );
}

export async function handoffReadCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, issue } = context;
  const issueKey = issue();
  const phase = stringArg(args, "phase");
  const version = optionalNumber(args, "version");
  let handoff: Handoff;
  try {
    if (version === undefined) {
      const latest = await client.latestHandoff(issueKey, phase);
      if (latest === undefined) {
        throw new Error(`HANDOFF_NOT_FOUND: issue ${issueKey} has no ${phase} handoff`);
      }
      handoff = latest;
    } else {
      const listed = await client.listHandoffs(issueKey);
      const ofPhase = listed.filter((summary) => summary.phase === phase);
      const match = ofPhase.find((summary) => summary.version === version);
      if (match === undefined) {
        const newest = Math.max(0, ...ofPhase.map((summary) => summary.version));
        throw new Error(
          `HANDOFF_NOT_FOUND: issue ${issueKey} has no ${phase} handoff version ${version}; ${
            newest === 0
              ? `it has no ${phase} handoff at all`
              : `its newest ${phase} handoff is version ${newest}`
          }`
        );
      }
      handoff = await client.handoff(match.id);
    }
  } catch (error) {
    throw refusalWithCode(error);
  }
  const forStep = handoff.step_session === undefined ? "" : ` for session ${handoff.step_session}`;
  return {
    ...textWithStored(
      `${handoff.issue_key} ${handoff.phase} handoff, version ${handoff.version} (id ${handoff.id}), written by ${actorText(handoff.author)}${forStep} at ${handoff.created_at}\n`,
      handoff.body
    ),
    details: {
      issue: handoff.issue_key,
      phase: handoff.phase,
      version: handoff.version,
      handoff: handoff.id,
    },
  };
}
