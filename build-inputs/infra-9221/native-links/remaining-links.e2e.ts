/** @stack real real messages and asks, and the actual agent frame relay. */
import { setLiveSessions, type FakeSession } from "./agents";
import { createAsk, createIssue, createMessage, createProject, publishAgentStreamFrame } from "./api";
import { expect, test } from "./test";

for (const surface of ["message", "ask", "agent conversation"] as const) {
  test(`pointer navigation in a ${surface} @firefox`, async ({ context, page }) => {
    const session: FakeSession = {
      capabilities: ["aside", "btw", "steer"], dir: "/workspaces/planner",
      last_seen: Date.now() - 5000, machine_id: "planner-host", roles: [],
      session_id: "01a0e090-4848-7473-acc5-fc96e6a646d3", title: "Planner",
    };
    await setLiveSessions([session]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Read the decision" });
    const target = await createIssue({ project: "CORE", title: "Go directly to the destination" });
    const actor = { as: "agent" as const, actor: { kind: "session" as const, id: session.session_id } };
    const away = "https://external.example.test/decision?doc=exact";
    await context.route("https://external.example.test/**", route => route.fulfill({ contentType: "text/html", body: "<title>Decision</title>" }));
    const body = `Read [outside decision](${away}) and [local decision](dispatch://${target.key}/conversation).`;
    let card;
    if (surface === "agent conversation") {
      await publishAgentStreamFrame(session.session_id, {
        frames: [{kind: "message", message: {at: 2000, id: "a2000", parts: [{ text: body, type: "text" }], role: "assistant", streaming: false}, seq: 1, v: 1}],
        session_id: session.session_id, v: 1,
      }, "replay");
      await page.goto(`/agents/${session.session_id}/live`);
      card = page.getByTestId("agent-message-assistant");
    } else {
      const item = surface === "message" ? await createMessage(issue.key, { body }, actor) : await createAsk(issue.key, { question: body }, actor);
      await page.goto(`/issues/${issue.key}/conversation`);
      card = page.locator(`[data-turn="${surface}:${item.id}"]`);
    }
    await expect(card).toBeVisible();
    const source = page.url();
    const destination = new URL(`/issues/${target.key}/conversation`, source).href;
    const local = card.locator(`a[href="/issues/${target.key}/conversation"]`);
    const external = card.getByRole("link", { name: "outside decision", exact: true });
    await expect(local).toBeVisible();
    await expect(local).toHaveAccessibleName("Triage local decision");
    await expect(external).toBeVisible();
    await page.evaluate(() => { document.documentElement.dataset.witness = "original"; });
    for (const gesture of ["external", "modified", "middle"] as const) {
      const popup = context.waitForEvent("page", { timeout: 15000 });
      const [child] = await Promise.all([popup, gesture === "external" ? external.click() : gesture === "modified" ? local.click({modifiers:["ControlOrMeta"]}) : local.click({button:"middle"})]);
      await expect(child).toHaveURL(gesture === "external" ? away : destination);
      await child.close();
      await expect(page).toHaveURL(source);
      await expect(page.locator("html")).toHaveAttribute("data-witness", "original");
    }
    await local.click();
    await expect(page).toHaveURL(destination);
    await expect(page.locator("html")).toHaveAttribute("data-witness", "original");
    await expect(page.getByTestId("issue-header").getByRole("heading", {level:1, name:target.title,exact:true})).toBeVisible();
    expect(context.pages()).toHaveLength(1);
    expect(context.pages()[0]).toBe(page);
  });
}
