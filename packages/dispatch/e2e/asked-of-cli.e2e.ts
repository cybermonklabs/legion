/** @stack real runs the real `dispatch open-asks` against the server and reads the person it names,
 *  which the server's own expression answers, before and after a hand-on made in a browser */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { createIssue, createProject, createProjectDocument, getAsk } from "./api";
import { runDispatch } from "./dispatch-cli";
import { handTo } from "./hand-on";
import { viewPanel } from "./issue-views";
import { expect, test } from "./test";
import { asUser } from "./users";

function printedRows(stdout: string): string[] {
  return stdout.split("\n").filter((line) => line.startsWith("- "));
}

function rowFor(stdout: string, askId: string): string {
  const rows = printedRows(stdout);
  const row = rows.find((line) => (line.split(" · ").at(-1) ?? "").includes(askId));
  expect(row, `no open-asks row names ${askId}: ${rows.join(" | ")}`).toBeDefined();
  return row ?? "";
}

function printedCounts(stdout: string): { agent: number; human: number; total: number } {
  const number = (pattern: RegExp): number => {
    const found = pattern.exec(stdout);
    expect(found, `${pattern.source} is not in: ${stdout}`).not.toBeNull();
    return Number(found?.[1] ?? -1);
  };
  return {
    agent: number(/^Waiting on agent \((\d+)\):$/m),
    human: number(/^Waiting on person \((\d+)\):$/m),
    total: number(/^(\d+) unanswered asks? (?:you authored|on the [A-Z][A-Z0-9]* project's)/m),
  };
}

function askedId(stdout: string): string {
  const id = /^Asked ([0-9a-f-]{36}) on /m.exec(stdout)?.[1];
  expect(id, `dispatch ask printed no ask id: ${stdout}`).toBeDefined();
  return id ?? "";
}

// SLOW(>=2s): five `bun` starts of the real `dispatch` command, each its own process,
test("open-asks names the person each ask waits on, before and after a hand-on", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the command runs outside the browser");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const issue = await createIssue(
    { project: "CORE", title: "Ship the rollout flag" },
    { login: "alice" }
  );
  expect(issue.assignee).toBe("alice");
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen.\n",
    name: "Runbook",
  });

  const home = mkdtempSync(join(tmpdir(), "dispatch-asked-of-open-asks-"));
  const bob = await asUser(browser, "bob");
  try {
    const opened = await runDispatch(
      [
        "ask",
        "--issue",
        issue.key,
        "--question",
        "The rollout reads one flag name and the runbook names another. Which one ships?",
      ],
      home
    );
    expect(opened.code, `${opened.stdout}${opened.stderr}`).toBe(0);
    const issueAsk = askedId(opened.stdout);

    const onDocument = await runDispatch(
      [
        "ask",
        "--project",
        "CORE",
        "--artifact",
        runbook.artifact.slug,
        "--question",
        "The runbook is the only copy of the restart steps. Keep it in the repository?",
      ],
      home
    );
    expect(onDocument.code, `${onDocument.stdout}${onDocument.stderr}`).toBe(0);
    const documentAsk = askedId(onDocument.stdout);

    const own = await runDispatch(["open-asks"], home);
    expect(own.code, `${own.stdout}${own.stderr}`).toBe(0);
    expect(rowFor(own.stdout, issueAsk)).toContain(" · asked of alice · ");
    expect(rowFor(own.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(own.stdout)).toEqual({ agent: 0, human: 2, total: 2 });

    const project = await runDispatch(["open-asks", "--project", "CORE"], home);
    expect(project.code, `${project.stdout}${project.stderr}`).toBe(0);
    expect(project.stdout).toContain(
      "2 unanswered asks on the CORE project's active issues and documents, whoever authored them.\n"
    );
    expect(rowFor(project.stdout, issueAsk)).toContain(" · asked of alice · ");
    expect(rowFor(project.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(project.stdout)).toEqual({ agent: 0, human: 2, total: 2 });

    const page = await bob.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Conversation" }).click();
    const card = viewPanel(page, "Conversation").getByTestId(`ask-${issueAsk}`);
    const turn = card.getByTestId(`turn-${issueAsk}`);
    await expect(turn).toContainText("Waiting on alice");
    await handTo(card, "bob");
    await expect(card.locator("[data-ask-handed-on]")).toContainText("handed on by bob");
    await expect(turn).toHaveCount(0);
    await expect
      .poll(async () => (await getAsk(issueAsk, { login: "bob" })).ask.asked_of)
      .toBe("bob");

    const after = await runDispatch(["open-asks"], home);
    expect(after.code, `${after.stdout}${after.stderr}`).toBe(0);
    expect(rowFor(after.stdout, issueAsk)).toContain(" · asked of bob · ");
    expect(rowFor(after.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(after.stdout)).toEqual({ agent: 0, human: 2, total: 2 });
  } finally {
    await bob.close();
    rmSync(home, { force: true, recursive: true });
  }
});
