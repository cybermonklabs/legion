import * as api from "./api";
import { listedSession, setLiveSessions } from "./agents";

export const navProjects = [
  { key: "NAV", name: "Navigation" },
  { key: "BLD", name: "Builds" },
  { key: "OPS", name: "Operations" },
  { key: "DOC", name: "Documentation" },
] as const;

export interface NavScene {
  issues: readonly [string, ...string[]];
  running: string;
  stopped: string;
}

export async function seedNavColumn(
  { createAsk, createIssue, createProject, listAgents, patchIssue, putAgentState, putIssueState }: Pick<
    typeof api,
    "createAsk" | "createIssue" | "createProject" | "listAgents" | "patchIssue" | "putAgentState" | "putIssueState"
  > = api,
  baseUrl?: string
): Promise<NavScene> {
  const user = { baseUrl, login: "alice" };
  const running = baseUrl === undefined
    ? "nav-running-session"
    : (await listAgents(user)).find((agent) => agent.state === "running")?.session_id;
  if (running === undefined) throw new Error("The local Dispatch stack has no running agent to pin");
  await Promise.all(navProjects.map((project) => createProject(project, user)));
  const rows = [
    ["NAV", "backlog"], ["BLD", "todo"], ["OPS", "in_progress"],
    ["DOC", "done"], ["NAV", "todo"], ["BLD", "in_progress"],
  ] as const;
  const issues: string[] = [];
  for (const [index, [project, status]] of rows.entries()) {
    const issue = await createIssue({ project, title: `Navigation sample ${index + 1}` }, user);
    await patchIssue(issue.key, { status }, user);
    await putIssueState(issue.key, { pinned: true }, user);
    issues.push(issue.key);
    if (index < 3) {
      await createAsk(issue.key, { question: `Navigation ask ${index + 1}` }, {
        actor: { id: "nav-seed", kind: "session" }, as: "agent", baseUrl,
      });
    }
  }
  const stopped = "nav-stopped-session";
  if (baseUrl === undefined) await setLiveSessions([listedSession(running, "Navigation runner")]);
  await putAgentState(running, { pinned: true }, user);
  await putAgentState(stopped, { pinned: true }, user);
  const [first, ...rest] = issues;
  if (first === undefined) throw new Error("Navigation fixture created no pinned issue");
  return { issues: [first, ...rest], running, stopped };
}

if (import.meta.main) {
  const base = process.argv[2];
  if (base === undefined) throw new Error("Usage: bun e2e/nav-seed.ts <local-stack-base-url>");
  const url = new URL(base);
  if (!["localhost", "127.0.0.1", "[::1]"].includes(url.hostname)) {
    throw new Error("Navigation fixtures may only be seeded on a local stack");
  }
  console.log(await seedNavColumn(api, url.origin));
}
