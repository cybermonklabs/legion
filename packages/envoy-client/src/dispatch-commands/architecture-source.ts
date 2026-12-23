import type { ArchitectureSource } from "@legion/contracts";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";
import { refusalWithCode } from "./failures";

function sourceLine(source: ArchitectureSource): string {
  const commit =
    source.last_commit === null ? "no commit imported" : `commit ${source.last_commit}`;
  const components = `${source.components} ${source.components === 1 ? "component" : "components"}`;
  const error = source.last_error === null ? "" : `, last error: ${source.last_error}`;
  return `${source.repo}@${source.branch}: ${commit}, ${components}${error}`;
}

/** `dispatch architecture-source`: list the repositories whose `.dispatch/architecture/` files
 *  make a project's component model; `dispatch config` adds and removes them. */
export async function architectureSourceCommand(
  context: CommandContext
): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  try {
    const sources = await client.listArchitectureSources(project);
    return {
      text:
        sources.length === 0
          ? `${project} has no architecture source.`
          : [
              `Architecture sources of ${project}:`,
              ...sources.map((source) => `- ${sourceLine(source)}`),
            ].join("\n"),
      details: {
        project,
        sources: sources.map((source) => ({
          repo: source.repo,
          branch: source.branch,
          commit: source.last_commit,
          error: source.last_error,
          components: source.components,
        })),
      },
    };
  } catch (error) {
    throw refusalWithCode(error);
  }
}
