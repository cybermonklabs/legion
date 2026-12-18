import type { Deploy } from "@legion/contracts/dispatch-api";
import { actorText } from "../actor-text";
import { printsJson } from "./as-of";
import type { CommandContext, DispatchToolResult } from "./context";
import { defined, optionalString, stringArg } from "./context";
import { withWriteRecipients } from "./results";

function deployText(deploy: Deploy): string {
  const link = deploy.url === "" ? "" : ` ${deploy.url}`;
  return `${deploy.program}: ${deploy.commit} since ${deploy.deployed_at} (source: ${deploy.source}, recorded by ${actorText(deploy.recorded_by)}).${link}`;
}

/** The CLI's shared dry-run path checks this command's schema and never calls this writer. */
export async function deployCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const input = {
    repo: stringArg(args, "repo"),
    program: stringArg(args, "program"),
    commit: stringArg(args, "commit"),
    ...defined("deployed_at", optionalString(args, "deployed_at")),
    ...defined("url", optionalString(args, "url")),
  };
  const result = await client.recordDeploy(input);
  const json = printsJson(args);
  return withWriteRecipients(
    {
      text: json ? JSON.stringify(result, null, 2) : deployText(result.deploy),
      details: { repo: input.repo, deploy: result.deploy },
    },
    result,
    { json }
  );
}

export async function deploysCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const result = await client.deploys(stringArg(args, "repo"));
  const deploys = result.deploys ?? [];
  return {
    text: printsJson(args)
      ? JSON.stringify(result, null, 2)
      : deploys.length === 0
        ? `Dispatch holds no deploys for ${result.repo}.`
        : deploys.map(deployText).join("\n"),
    details: { repo: result.repo, deploys },
  };
}
