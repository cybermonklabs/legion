import type { SpecSource } from "@legion/contracts/dispatch-api-v2";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";
import { refusalWithCode } from "./failures";

function sourceLine(source: SpecSource): string {
  return `${source.repo}@${source.branch}`;
}

export async function specSourceCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  try {
    const sources = await client.listSpecSources(project);
    return {
      text:
        sources.length === 0
          ? `${project} names no spec source.`
          : [
              `Spec sources of ${project}:`,
              ...sources.map((source) => `- ${sourceLine(source)}`),
            ].join("\n"),
      details: {
        project,
        sources: sources.map(({ repo, branch, enabled }) => ({ repo, branch, enabled })),
      },
    };
  } catch (error) {
    throw refusalWithCode(error);
  }
}
