import type { SpecSource } from "@legion/contracts";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";
import { refusalWithCode } from "./failures";

/** One spec source as `dispatch spec-source` prints it. A source stays on until it is removed,
 *  so the line names no state. */
function sourceLine(source: SpecSource): string {
  return `${source.repo}@${source.branch}`;
}

/** `dispatch spec-source`: list the repositories whose approved spec a project holds;
 *  `dispatch config` names and removes them. */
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
