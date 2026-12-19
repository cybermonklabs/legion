import type { SpecSource } from "@legion/contracts/dispatch-api";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

/** One spec source as `dispatch spec-source` prints it. A source stays on until it is removed,
 *  so the line names no state. */
function sourceLine(source: SpecSource): string {
  return `${source.repo}@${source.branch}`;
}

/** `dispatch spec-source`: name, list or remove the repositories whose approved spec a project
 *  holds. */
export async function specSourceCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor } = context;
  const project = stringArg(args, "project");
  const action = stringArg(args, "action");
  try {
    if (action === "list") {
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
    }
    const repo = stringArg(args, "repo");
    if (action === "remove") {
      const answer = await client.deleteSpecSource(project, repo);
      return withWriteRecipients(
        {
          text: `Removed ${repo} from the spec sources of ${project}.`,
          details: { project, repo, removed: true },
        },
        answer
      );
    }
    const source = await client.putSpecSource(project, repo, stringArg(args, "branch"), actor);
    return withWriteRecipients(
      {
        text: `${project} names ${sourceLine(source)} a spec source: a repository whose approved spec it holds.`,
        details: { project, repo: source.repo, branch: source.branch, enabled: source.enabled },
      },
      source
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}
