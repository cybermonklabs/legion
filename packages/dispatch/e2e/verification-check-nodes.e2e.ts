/** @stack real */
import { expect, test } from "@playwright/test";

import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  dashboardOrigin,
  deleteComment,
} from "./api";
import { resetDatabase } from "./reset";
import { asUser } from "./users";

test("a check node shows the requirement it serves and its newest result", async ({ browser }) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Verify the saved rows" });
  const source = await createComment(issue.key, { body: "Keep all ten saved rows." });
  const writer = await asUser(browser, "alice", { baseURL: dashboardOrigin });
  const reader = await asUser(browser, "bob", { baseURL: dashboardOrigin });
  const under = `dispatch://${issue.key}/comment/${source.id}`;
  const operations = `/api/v2/issues/${issue.key}/node-operations`;
  const resultsPath = `/api/v1/issues/${issue.key}/results`;
  const headers = { Origin: dashboardOrigin };
  try {
    const requirement = await writer.request.post(operations, {
      headers,
      data: { ops: [{ op: "create", kind: "requirement", text: "Keep all ten saved rows", under }] },
    });
    expect(requirement.status(), await requirement.text()).toBe(200);
    const requirementAddress = (await requirement.json()).nodes[0].address as string;
    await createIssueArtifact(
      issue.key,
      {
        name: "plan.md",
        content: `:::plan_task{#count-rows serves="${requirementAddress}"}
Check the saved rows.
:::

:::plan_task{#orphan-plan}
Measure another reload.
:::
`,
      },
      { as: "user" }
    );
    const check = await writer.request.post(operations, {
      headers,
      data: {
        ops: [{
          op: "create",
          kind: "check",
          text: "Count the saved rows after reload",
          under,
          serves: [requirementAddress],
          fields: { negative_control: "Seed an eleventh row" },
        }],
      },
    });
    expect(check.status(), await check.text()).toBe(200);
    const created = (await check.json()).nodes[0] as { address: string; revision: string };
    const checkAddress = created.address;
    const result = await writer.request.post(resultsPath, {
      headers,
      data: {
        check: checkAddress,
        verdict: "pass",
        role: "implementer",
        commit: "a".repeat(40),
        observed: "Ten rows after reload",
        negative_control: "An eleventh row made the assertion fail",
      },
    });
    expect(result.status(), await result.text()).toBe(201);

    const page = await reader.newPage();
    const response = page.waitForResponse((reply) => new URL(reply.url()).pathname === resultsPath);
    await page.goto(`/issues/${issue.key}/verification`);
    const read = await response;
    expect(read.status()).toBe(200);
    expect(await read.json()).toMatchObject({
      verification_artifact_id: "",
      checks: [{ ref: checkAddress, requirements: [{ ref: requirementAddress }], results: [{ observed: "Ten rows after reload" }] }],
    });
    const row = page.locator(`[data-projected-authored-id="${checkAddress.split("/").at(-1)}"]`);
    await expect(row).toContainText("Keep all ten saved rows");
    await expect(row).toContainText("Ten rows after reload");
    await expect(row.getByRole("link", { name: "Open source comment" })).toBeVisible();
    const revisedRequirement = await writer.request.post(operations, {
      headers,
      data: {
        ops: [{ op: "create", kind: "requirement", text: "Keep exactly ten saved rows", under }],
      },
    });
    expect(revisedRequirement.status(), await revisedRequirement.text()).toBe(200);
    const revisedAddress = (await revisedRequirement.json()).nodes[0].address as string;
    const changed = await writer.request.post(operations, {
      headers,
      data: {
        ops: [{
          op: "set",
          node: checkAddress,
          revision: created.revision,
          serves: [revisedAddress],
        }],
      },
    });
    expect(changed.status(), await changed.text()).toBe(200);
    const refreshed = page.waitForResponse((reply) => new URL(reply.url()).pathname === resultsPath);
    await page.reload();
    expect(await (await refreshed).json()).toMatchObject({
      checks: [{
        ref: checkAddress,
        serves: [revisedAddress],
        results: [{ observed: "Ten rows after reload", check_words_moved: true }],
      }],
    });
    await expect(row).toContainText("Keep exactly ten saved rows");
    await expect(row).not.toContainText("Keep all ten saved rows");
    const coverage = await reader.request.get(`/api/v1/issues/${issue.key}/coverage`);
    expect(coverage.status(), await coverage.text()).toBe(200);
    expect(await coverage.json()).toMatchObject({
      gaps: expect.arrayContaining([`${requirementAddress} has no check`, "orphan-plan serves no requirement"]),
    });

    const removed = await writer.request.post(operations, {
      headers,
      data: { ops: [{ op: "delete", node: revisedAddress }] },
    });
    expect(removed.status(), await removed.text()).toBe(200);
    await deleteComment(source.id);
    await page.reload();
    await expect(row).toContainText("(removed)");
    await expect(row).toContainText("Source removed");
    await expect(row).toContainText("Ten rows after reload");
  } finally {
    await reader.close();
    await writer.close();
  }
});
