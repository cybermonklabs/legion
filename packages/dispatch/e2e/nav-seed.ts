import { setLiveSessions } from "./agents";
import type * as Api from "./api";
import { sessionIds } from "./session-ids";
import { workspaceSessions } from "./workspace";

export async function seedNavColumn(api: typeof Api) {
  await setLiveSessions(workspaceSessions.filter((agent) => agent.session_id === sessionIds.planner));
  for (const session of [sessionIds.planner, sessionIds.tester]) {
    await api.putAgentState(session, { pinned: true });
  }
  const projects = ["CORE", "OPS", "WEB", "DOCS"];
  for (const key of projects) await api.createProject({ key, name: `Project ${key}` });
  const issues: string[] = [];
  for (const status of ["todo", "backlog", "in_progress", "testing", "todo", "backlog"] as const) {
    const project = projects[issues.length % projects.length];
    if (!project) throw new Error("missing navigation project");
    const issue = await api.createIssue({ project, title: `Pinned work ${issues.length + 1}` });
    await api.patchIssue(issue.key, { status });
    await api.putIssueState(issue.key, { pinned: true });
    issues.push(issue.key);
    if (issues.length <= 3) {
      await api.createAsk(issue.key, { question: `Can we ship ${issue.key}?` }, {
        actor: { id: sessionIds.planner, kind: "session" }, as: "agent",
      });
    }
  }
  return { projects, issues };
}

if (import.meta.main) {
  const url = new URL(process.argv[2] ?? "");
  if (url.protocol !== "http:" || !["127.0.0.1", "localhost"].includes(url.hostname)) {
    throw new Error("Use the disposable local Dispatch harness");
  }
  process.env.PLAYWRIGHT_BASE_URL = url.origin;
  console.log(await seedNavColumn(await import("./api")));
}
