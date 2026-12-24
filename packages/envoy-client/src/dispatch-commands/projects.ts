import type { ArchitectureSource, CreatedProject } from "@legion/contracts";
import type { DispatchClient } from "../dispatch-http";
import type { ProjectDefaultMode } from "../dispatch-write-rows";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalString,
  stringArg,
  type ToolArguments,
} from "./context";
import { refusalWithCode } from "./failures";
import { linkFor } from "./links";
import { namedPerson } from "./render-item";
import { withWriteRecipients } from "./results";

function architectureSyncLines(project: string, source: ArchitectureSource): string {
  if (source.last_error === null) {
    return `Synced ${project} architecture from ${source.repo}@${source.branch}: commit ${source.last_commit ?? "unknown"} (${source.last_sync_at ?? "unknown time"}).`;
  }
  let kept: string;
  if (source.last_commit !== null) {
    kept = `The previous model of ${source.repo} stays up (commit ${source.last_commit}).`;
  } else if (source.components > 0) {
    kept = `The previous model of ${source.repo} stays up (${source.components} ${source.components === 1 ? "component" : "components"}).`;
  } else {
    kept = `No model has ever imported from ${source.repo}.`;
  }
  return [
    `Sync failed for ${project} (${source.repo}@${source.branch}): ${source.last_error}`,
    kept,
  ].join("\n");
}

export async function projectCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, linkBase } = context;
  let project: CreatedProject;
  try {
    project = await client.createProject({
      key: stringArg(args, "key"),
      name: stringArg(args, "name"),
      ...defined("default_assignee", optionalString(args, "default_assignee")),
      actor,
    });
  } catch (error) {
    throw refusalWithCode(error);
  }
  const href = linkFor(`/projects/${encodeURIComponent(project.key)}`, linkBase);
  const projectDefault = namedPerson(project.default_assignee);
  return withWriteRecipients(
    {
      text:
        `Created project ${project.key} (${project.name}) at ${project.created_at}: ${href}` +
        (projectDefault === undefined
          ? ""
          : `\nIts unowned work lands on ${projectDefault}: a question without an explicit recipient on an issue nobody holds reaches them.`),
      details: {
        project: project.key,
        name: project.name,
        created_at: project.created_at,
        ...defined("default_assignee", projectDefault),
      },
    },
    project
  );
}

/** Runs `dispatch project-update`: it sets the workflow mode of the project's new issues. */
export async function projectUpdateCommand(
  args: ToolArguments,
  client: DispatchClient
): Promise<DispatchToolResult> {
  let updated: ProjectDefaultMode;
  try {
    updated = await client.setProjectDefaultMode(
      stringArg(args, "project"),
      stringArg(args, "default_mode") as ProjectDefaultMode["default_mode"]
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
  return withWriteRecipients(
    {
      text: `Project ${updated.key} (${updated.name}): new issues use ${updated.default_mode}.`,
      details: { project: updated.key, default_mode: updated.default_mode },
    },
    updated
  );
}

export async function projectsCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client } = context;
  const rows = await client.listProjects();
  const projects = rows.map(({ key, name }) => ({ key, name }));
  return {
    text:
      rows.length === 0
        ? "No projects."
        : rows
            .map(
              ({ key, name, proven_sessions }) =>
                `${key} ${name}${proven_sessions ? " proven sessions on" : ""}`
            )
            .join("\n"),
    details: { projects },
  };
}

export async function architectureSyncCommand(
  context: CommandContext
): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  const repo = optionalString(args, "repo");
  const answer =
    repo === undefined
      ? await client.syncArchitectureSources(project)
      : await client.syncArchitectureSource(project, repo);
  const sources = Array.isArray(answer) ? answer : "value" in answer ? answer.value : [answer];
  return withWriteRecipients(
    {
      text: sources.map((source) => architectureSyncLines(project, source)).join("\n"),
      details: {
        project,
        sources: sources.map((source) => ({
          repo: source.repo,
          branch: source.branch,
          commit: source.last_commit,
          error: source.last_error,
        })),
      },
    },
    answer
  );
}
