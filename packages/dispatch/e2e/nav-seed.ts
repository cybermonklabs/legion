import { expect, type Page } from "@playwright/test";
import type * as Api from "./api";
import { sessionIds } from "./session-ids";

export async function seedNavColumn(api: typeof Api) {
  const [{ setLiveSessions }, { workspaceSessions }] = await Promise.all([
    import("./agents"),
    import("./workspace"),
  ]);
  await setLiveSessions(
    workspaceSessions.filter((agent) => agent.session_id === sessionIds.planner)
  );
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
      await api.createAsk(
        issue.key,
        { question: `Can we ship ${issue.key}?` },
        {
          actor: { id: sessionIds.planner, kind: "session" },
          as: "agent",
        }
      );
    }
  }
  return { projects, issues };
}

export async function visitNavigation(page: Page, path: string, width: number) {
  // On the phone Inbox, Planner is drawn before the drawer adds the other pinned agent.
  const planner =
    width === 390 && path === "/"
      ? page.waitForResponse(`**/api/v1/agents/states?id=${sessionIds.planner}`)
      : undefined;
  await page.goto(path);
  if (planner) expect((await planner).ok()).toBe(true);
  if (width < 1280) {
    await expect(page.getByRole("navigation", { name: "Navigation" })).toHaveCount(0);
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
  }
}

if (import.meta.main) {
  const url = new URL(process.argv[2] ?? "");
  if (url.protocol !== "http:" || !["127.0.0.1", "localhost"].includes(url.hostname)) {
    throw new Error("Use the disposable local Dispatch harness");
  }
  process.env.PLAYWRIGHT_BASE_URL = url.origin;
  console.log(await seedNavColumn(await import("./api")));
}
