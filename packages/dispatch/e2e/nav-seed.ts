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
  const asked = await api.createAgentMessage(sessionIds.planner, {
    body: "Which build is live?",
    delivery: "aside",
  });
  for (const followUp of [false, true]) {
    await api.replyToMessageDelivery(
      asked.id,
      { attempt: 1, body: followUp ? "It is still live." : "Build 41 is live." },
      { id: sessionIds.planner, kind: "session" },
      { followUp }
    );
  }
  const projects = [
    { key: "CORE", name: "Project CORE" },
    { key: "OPS", name: "Project OPS" },
    { key: "WEB", name: "Public website" },
    { key: "DOCS", name: "Documentation" },
  ];
  for (const project of projects) await api.createProject(project);
  const issues: string[] = [];
  for (const status of ["todo", "backlog", "in_progress", "testing", "todo", "backlog"] as const) {
    const project = projects[issues.length % projects.length];
    if (!project) throw new Error("missing navigation project");
    const issue = await api.createIssue({
      project: project.key,
      title: `Pinned work ${issues.length + 1}`,
    });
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
  const planner =
    width < 1280 && path === "/"
      ? page.waitForResponse(`**/api/v1/agents/states?id=${sessionIds.planner}`)
      : undefined;
  await page.goto(path);
  if (planner) expect((await planner).ok()).toBe(true);
  if (width < 1280) {
    await expect(page.getByRole("navigation", { name: "Navigation" })).toHaveCount(0);
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
    await expect(page.getByRole("dialog", { name: "Navigation" }).locator(":focus")).toHaveCount(1);
  }
}
