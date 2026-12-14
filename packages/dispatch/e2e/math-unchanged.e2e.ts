/** @stack real The actual CLI writes and reads all four object kinds against ordinary base/head servers.
 *  Recorded responses cannot prove stored bytes or the real document upload disposition. */
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, type Locator, test } from "@playwright/test";
import { z } from "zod";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  answerAsk,
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  editArtifact,
  getAsk,
  getComment,
  getMessage,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import { documentEditor, indexedBlockAsk } from "./editor";
import { askCard } from "./inbox-pane";
import { conversationTurn } from "./reference-surfaces";
import { asUser } from "./users";

// No e2e/test reset: it calls test-only routes. Each variant gets a fresh harness database.
test.skip(
  process.env.DISPATCH_E2E_TEST_HOOKS !== "0",
  "requires an ordinary server without test hooks"
);

test("ordinary release preserves CLI writes, document disposition and drawing from the base", async ({
  browser,
}, testInfo) => {
  const text = fixture("math-release").markdown;
  const baseline = process.env.DISPATCH_MATH_BASELINE;
  const blockSchema = z
    .object({ version: z.number() })
    .parse(
      JSON.parse(
        readFileSync(
          new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
          "utf8"
        )
      )
    );
  if (!baseline) throw new Error("run this row through e2e/math-acceptance.ts ordinary");
  const home = mkdtempSync(join(tmpdir(), "math-unchanged-cli-"));
  const transcript: string[] = [];
  const requests: string[] = [];
  const run = async (args: string[], stdin?: string, allowRefusal = false) => {
    const answer = await runDispatch(
      args,
      home,
      stdin === undefined ? {} : { stdin: Buffer.from(stdin) }
    );
    transcript.push(
      `dispatch ${args.join(" ")}\n${answer.stdout}${answer.stderr}\nexit ${answer.code}\n`
    );
    if (!allowRefusal) expect(answer.code, answer.stdout + answer.stderr).toBe(0);
    return answer;
  };
  const alice = await asUser(browser, "alice");
  try {
    const hook = await fetch(`${baseUrl}/api/v1/artifacts/_test/quiesce`, {
      method: "POST",
      headers: { Authorization: `Bearer ${e2eAgentToken}` },
    });
    expect(hook.status).toBe(404);
    const schema = await alice.request.get(`${baseUrl}/api/v1/schema/blocks`);
    expect(schema.status()).toBe(200);
    expect(z.object({ version: z.number() }).parse(await schema.json()).version).toBe(
      process.env.DISPATCH_MATH_BASELINE_MODE === "base"
        ? blockSchema.version - 1
        : blockSchema.version
    );
    await createProject({ key: "MATH", name: "Math release" });
    const issue = await createIssue({ project: "MATH", title: "Ordinary math writes" });
    const ids: Record<string, string> = {};
    for (const [kind, field] of [
      ["comment", "body"],
      ["ask", "question"],
      ["message", "body"],
    ]) {
      const written = await run([kind, "--issue", issue.key, `--${field}-file`, "-"], text);
      const id = written.stdout.match(/[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}/)?.[0];
      expect(id, written.stdout).toBeDefined();
      ids[kind] = id ?? "";
      const read = await run(["read", "--ref", `dispatch://${issue.key}/${kind}/${id}`]);
      const stored =
        kind === "comment"
          ? (await getComment(ids[kind])).comment.body
          : kind === "ask"
            ? (await getAsk(ids[kind])).ask.question
            : (await getMessage(issue.key, ids[kind])).message.body;
      expect(stored).toBe(text);
      expect(read.stdout).toContain(text.trimEnd());
    }
    const roundTrip = await alice.request.post(`${baseUrl}/api/v1/markdown/round-trip`, {
      data: { markdown: text },
      headers: { Origin: baseUrl },
    });
    const body = await roundTrip.text();
    expect(roundTrip.status(), body).toBe(200);
    const answer = z.object({ markdown: z.string() }).parse(JSON.parse(body));
    const canonical = answer.markdown;
    expect(typeof canonical).toBe("string");
    // Spec v2 / verification v3: the unmodified base refuses this noncanonical upload.
    // Compare that actual refusal, then upload the accepted spelling to exercise its drawing.
    const args = ["artifact", "--issue", issue.key, "--name", "math.md", "--content-file", "-"];
    const upload = await run(args, text, true);
    if (upload.code !== 0) await run(args, canonical);
    const read = await run(["doc-read", "--issue", issue.key, "--artifact", "math-md"]);
    expect(read.stdout.startsWith(canonical)).toBe(true);
    const drawings: { tag: string; text: string | null }[][] = [];
    alice.on("request", (request) => requests.push(request.url()));
    const page = await alice.newPage();
    const unchanged = async (scope: Locator) => {
      await expect(scope).toContainText("Math forms end.");
      await expect(scope).toContainText("It costs $110 a month and $20 more.");
      await expect(scope.locator("[data-math], math")).toHaveCount(0);
      await expect(scope.locator("code").filter({ hasText: "\\int_0^1" })).toBeVisible();
      drawings.push(
        await scope.evaluate((root) =>
          Array.from(root.querySelectorAll("p, pre, code"), (node) => ({
            tag: node.tagName,
            text: node.textContent,
          }))
        )
      );
    };
    await page.goto(`/issues/${issue.key}/artifact/math-md`);
    await unchanged(documentEditor(page));
    await page.goto(`/issues/${issue.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    const comment = turns.locator(conversationTurn(page, "comment", ids.comment));
    await comment.getByRole("button", { name: /Expand thread/ }).click();
    await unchanged(comment);
    await unchanged(turns.locator(conversationTurn(page, "message", ids.message)));
    await page.goto("/");
    await unchanged(await askCard(page, ids.ask));
    // A block ask whose options hold no formula, open and then answered twice in the live
    // document, draws its option rows, the answered card's chosen rows and the earlier answer's
    // labels as the base draws them: the same characters, marks and links.
    const asked = await createIssue({
      project: "MATH",
      spec: "Context.\n",
      title: "Ordinary block ask",
    });
    await editArtifact(
      asked.primary_artifact_id,
      {
        ops: [{ after: "end", markdown: fixture("math-unchanged-options").markdown, op: "insert" }],
      },
      { as: "agent" }
    );
    const blockAsk = await indexedBlockAsk(asked.key, "options");
    const block = documentEditor(page).locator('[data-dispatch-ask-block="options"]');
    const optionDrawing = (scope: Locator) =>
      scope.evaluate((root) => {
        const drawn = (node: Element) => ({
          marks: Array.from(node.querySelectorAll("strong, em, a"), (mark) =>
            [mark.tagName, mark.textContent, mark.getAttribute("href")].join(" ")
          ),
          text: node.textContent,
        });
        return {
          choices: Array.from(root.querySelectorAll("label"))
            .filter((label) => label.querySelector("input") !== null)
            .map(drawn),
          earlier: Array.from(root.querySelectorAll("details > div > div > p:first-child"), drawn),
          rows: Array.from(root.querySelectorAll('ul[aria-label="Options"] > li'), (row) => ({
            ...drawn(row),
            selected: row.getAttribute("data-selected"),
          })),
        };
      });
    await page.goto(`/issues/${asked.key}`);
    await expect(block.locator("label").filter({ hasText: "second reason" })).toBeVisible();
    const open = await optionDrawing(block);
    const first = await answerAsk(
      blockAsk.id,
      { expected_edited_at: null, selected: ["Pick now"] },
      { login: "alice" }
    );
    if (first.answer === null)
      throw new Error("the first answer is missing from the write response");
    await answerAsk(
      blockAsk.id,
      { expected_answer_at: first.answer.at, expected_edited_at: null, selected: ["Same"] },
      { login: "alice" }
    );
    await page.reload();
    await expect(block.locator('ul[aria-label="Options"] > li')).toHaveCount(3);
    await expect(block.locator("details > div > div")).toHaveCount(1);
    const answered = await optionDrawing(block);
    await page.waitForLoadState("networkidle");
    expect(
      requests.filter((url) => /(?:math-katex|katex|KaTeX)[^/]*\.(?:js|css|woff2?|ttf)/i.test(url))
    ).toEqual([]);
    const observed = {
      roundTrip: { status: roundTrip.status(), body },
      upload: {
        code: upload.code,
        refusal: upload.code === 0 ? null : upload.stdout + upload.stderr,
      },
      stored: read.stdout.slice(0, canonical.length),
      drawings,
      blockAsk: { answered, open },
    };
    const json = JSON.stringify(observed, null, 2);
    await testInfo.attach("ordinary-document-and-drawing.json", {
      body: json,
      contentType: "application/json",
    });
    if (process.env.DISPATCH_MATH_BASELINE_MODE === "base") writeFileSync(baseline, json);
    else expect(observed).toEqual(JSON.parse(readFileSync(baseline, "utf8")));
  } finally {
    await testInfo.attach("ordinary-cli-writes-and-reads.txt", {
      body: transcript.join("\n"),
      contentType: "text/plain",
    });
    await testInfo.attach("ordinary-browser-requests.json", {
      body: JSON.stringify(requests, null, 2),
      contentType: "application/json",
    });
    await testInfo.attach("ordinary-input.json", {
      body: JSON.stringify({ markdown: text }),
      contentType: "application/json",
    });
    await alice.close();
    rmSync(home, { recursive: true, force: true });
  }
});
