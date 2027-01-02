import type { VerificationAnswer } from "../dispatch-http";
import {
  type CommandContext,
  type DispatchToolResult,
  numberArg,
  optionalBoolean,
  optionalNumber,
  stringArg,
} from "./context";
import { refusalWithCode } from "./failures";

function short(commit: string): string {
  return commit.slice(0, 10);
}

function countedLine(item: VerificationAnswer["counted"][number]): string {
  const id = item.id === "" ? "" : ` ${item.id}`;
  const source = item.source === "" ? "" : ` by ${item.source}`;
  const detail = item.detail === "" ? "" : `: ${item.detail}`;
  const answer = item.carried?.answer === undefined ? "" : `: ${item.carried.answer}`;
  const carried =
    item.carried == null ? "" : ` (carried from ${short(item.carried.from)}${answer})`;
  return `counted ${item.kind}${id} at ${short(item.commit)}${source}${detail}${carried}`;
}

function verificationText(answer: VerificationAnswer): string {
  const verdict = answer.pass ? "pass" : "fail";
  const issue = answer.issue ?? "issue hidden";
  const legion = answer.legion_pr ? "Legion" : "not Legion";
  return [
    `revision ${answer.revision}`,
    `${answer.repo}#${answer.number} at ${short(answer.head)}: ${verdict} (${issue}, ${legion})`,
    ...answer.counted.map(countedLine),
    ...answer.missing.map(
      (item) => `missing ${item.kind}${item.detail === "" ? "" : `: ${item.detail}`}`
    ),
  ].join("\n");
}

export async function verificationCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const repo = stringArg(args, "repo");
  const pr = numberArg(args, "pr");
  const revision = optionalNumber(args, "revision");
  const live = optionalBoolean(args, "live");
  let answer: VerificationAnswer;
  try {
    answer = await client.verification(repo, pr, {
      ...(revision === undefined ? {} : { revision }),
      ...(live === undefined ? {} : { live }),
    });
  } catch (error) {
    throw refusalWithCode(error);
  }
  return {
    text: verificationText(answer),
    details: {
      repo: answer.repo,
      number: answer.number,
      head: answer.head,
      revision: answer.revision,
      pass: answer.pass,
      counted: answer.counted.length,
      missing: answer.missing.length,
    },
  };
}
