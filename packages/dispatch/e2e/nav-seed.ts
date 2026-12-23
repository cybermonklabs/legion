import * as api from "./api";
import { listedSession, setLiveSessions } from "./agents";

export const navProjects = [
  { key: "NAV", name: "Navigation" },
  { key: "BLD", name: "Builds" },
  { key: "OPS", name: "Operations" },
  { key: "DOC", name: "Documentation" },
] as const;

export async function seedNavColumn(
  { createAsk, createIssue, createProject, putAgentState, putIssueState }: Pick<
    typeof api,
    "createAsk" | "createIssue" | "createProject" | "putAgentState" | "putIssueState"
  > = api,
  baseUrl?: string
) {
  const user = { baseUrl, login: "alice" };
  await Promise.all(navProjects.map((project) => createProject(project, user)));
  const statuses = ["backlog", "todo", "in_progress", "done", "todo", "in_progress"] as const;
  const issues = [];
  for (const [index, status] of statuses.entries()) {
    const project = navProjects[index % navProjects.length].key;
    const issue = await createIssue({ project, status, title: `Navigation sample ${index + 1}` }, user);
    await putIssueState(issue.key, { pinned: true }, user);
    issues.push(issue.key);
    if (index < 3) {
      await createAsk(issue.key, { question: `Navigation ask ${index + 1}` }, {
        actor: { id: "nav-seed", kind: "session" }, as: "agent", baseUrl,
      });
    }
  }
  const running = "nav-running-session";
  const stopped = "nav-stopped-session";
  if (baseUrl === undefined) await setLiveSessions([listedSession(running, "Navigation runner")]);
  await putAgentState(running, { pinned: true }, user);
  await putAgentState(stopped, { pinned: true }, user);
  return { issues, running, stopped };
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
