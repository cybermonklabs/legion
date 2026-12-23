import type { ArchitectureSource, CreatedProject, Project } from "@legion/contracts";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalString,
  stringArg,
} from "./context";
import { refusalWithCode } from "./failures";
import { linkFor } from "./links";
import { namedPerson } from "./render-item";
import { withWriteRecipients } from "./results";

/** One source's answer to `dispatch architecture-sync`: its imported commit, or the recorded
 *  failure and what of that source's model stays up. A source re-saved on another branch has no
 *  recorded commit yet but keeps its earlier components until an import replaces them. */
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

/** `dispatch project`: open a project. */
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
    // PROJECT_EXISTS and INVALID_PROJECT ask for different things, and the description names
    // both by code. The INVALID_PROJECT that names default_assignee says what the call must
    // carry, so the server's own words reach the agent unchanged.
    throw refusalWithCode(error);
  }
  const href = linkFor(`/projects/${encodeURIComponent(project.key)}`, linkBase);
  // Every project names a default assignee and the create answers it, so it is absent only from
  // a Dispatch older than that answer, and the output then names nobody rather than a person it
  // was not given.
  const projectDefault = namedPerson(project.default_assignee);
  return withWriteRecipients(
    {
      // The default is returned with the project. It receives questions without an explicit
      // recipient on an issue nobody holds.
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

/** `dispatch projects`: every project Dispatch holds, by key. A project whose proven-sessions
 *  setting is on says so on its line. */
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

/** `dispatch project-update` sets the requested project settings. */
export async function projectUpdateCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor } = context;
  const key = stringArg(args, "project");
  let project: Project;
  try {
    const mode = optionalString(args, "default_mode");
    if (mode === "a1" || mode === "a2") {
      const proven = optionalString(args, "proven_sessions");
      const updated = await client.updateProjectDefaultMode(
        key,
        mode,
        proven === undefined ? undefined : proven === "on"
      );
      const setting = updated.proven_sessions ? "on" : "off";
      const sessions = proven === undefined ? "" : ` Proven sessions: ${setting}.`;
      return withWriteRecipients(
        {
          text: `Project ${updated.key} (${updated.name}): new issues use ${updated.default_mode}.${sessions}`,
          details: {
            project: updated.key,
            default_mode: updated.default_mode,
            ...(proven === undefined ? {} : { proven_sessions: updated.proven_sessions }),
          },
        },
        updated
      );
    }
    project =
      stringArg(args, "proven_sessions") === "on"
        ? await client.turnOnProvenSessions(key, { actor })
        : await client.turnOffProvenSessions(key);
  } catch (error) {
    // OAUTH_SCOPE_REQUIRED (an off without the person scope) and PROJECT_SCOPE (a token scoped
    // to one project, for a project that does not exist or a private project that it does not
    // name) ask for different things, and the description names both by code.
    throw refusalWithCode(error);
  }
  const setting = project.proven_sessions ? "on" : "off";
  return withWriteRecipients(
    {
      text: `Project ${project.key} (${project.name}): proven sessions ${setting}.`,
      details: { project: project.key, proven_sessions: project.proven_sessions },
    },
    project
  );
}

/** `dispatch architecture-sync`: import one project's architecture model from its sources. */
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
