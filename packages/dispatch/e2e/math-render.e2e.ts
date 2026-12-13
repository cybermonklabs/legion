/** @stack real The staged server parses and stores math on every real host; recordings cannot prove that
 *  the editor, immutable version and streamed turn read the same source or retain previews. */
import type { ElementHandle } from "@playwright/test";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  publishAgentStreamFrame,
} from "./api";
import { documentEditor, indexedBlockAsk, openSpec } from "./editor";
import { drawer, peekTrigger } from "./inbox-drawer";
import { askCard } from "./inbox-pane";
import { frontLiveView } from "./live-views";
import {
  conversationTurn,
  referenceAgent,
  referenceSession,
  SESSION_ID,
} from "./reference-surfaces";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const forms = fixture("math-release");
const markdown = `${forms.markdown}\n[about $y_2$](dispatch://CORE-1) end.\n`;

async function expectMath(scope: Locator): Promise<void> {
  await expect(scope.locator('[data-math-state="ready"] math')).toHaveCount(4);
  await expect(scope.locator('[data-math-state="error"]')).toHaveCount(1);
  const error = scope.locator('[data-math-state="error"]');
  await expect(error.locator("[data-math-source]")).toBeVisible();
  await expect(error.locator("[data-math-source]")).toHaveText("\\frac{1}{2");
  await expect(error.locator("[data-math-error]")).not.toBeEmpty();
  await expect(scope).toContainText("It costs $110 a month and $20 more.");
  await expect(scope).toContainText("Escaped $5 is a price.");
  await expect(scope).toContainText("Math forms end.");
  // The exact four ready formulas above have settled before this snapshot enumerates their sources.
  for (const source of await scope.locator('[data-math-state="ready"] [data-math-source]').all()) {
    await expect(source).toBeHidden();
  }
  await expect(scope.locator("code").filter({ hasText: "$x_y$" }).first()).toBeVisible();
  await expect(scope.locator("script, iframe")).toHaveCount(0);
  const linked = scope.locator(
    'a:is([href="/issues/CORE-1"], [data-dispatch-href="dispatch://CORE-1"])'
  );
  await expect(linked.locator('[data-math-state="ready"] annotation')).toHaveText("y_2");
  await expect(linked.getByRole("math")).toHaveCount(1);
  await expect(linked).toContainText("about ");
}

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math harness");

// One row covers the editor, its immutable version and the common body renderer's real hosts.
// The shared corpus supplies the good forms, invalid source, code and prose dollars.
test("math draws in documents, comments, asks, messages and live turns", async ({ browser }) => {
  const creates = process.env.DISPATCH_MATH_PAGE_CREATES === "1";
  await createProject({ key: "CORE", name: "Core" });
  await setLiveSessions([referenceSession]);
  const issue = await createIssue({ project: "CORE", title: "Math reading", spec: markdown });
  const comment = await createComment(issue.key, { body: markdown }, referenceAgent);
  const message = await createMessage(issue.key, { body: markdown }, referenceAgent);
  const ask = await createAsk(issue.key, { question: markdown }, referenceAgent);
  const blockQuestion = forms.markdown.split("\n").find((line) => line.startsWith("Inline $"));
  expect(blockQuestion).toMatch(/^Inline \$[^$]+\$ remains between prose\.$/);
  const blockIssue = await createIssue(
    {
      assignee: "alice",
      project: "CORE",
      spec: fixture("ask").markdown.replace(
        "Which transport should we expose?",
        blockQuestion ?? ""
      ),
      title: "Document-backed math ask",
    },
    referenceAgent
  );
  const blockAsk = await indexedBlockAsk(blockIssue.key, "ask-1");
  expect(blockAsk).toMatchObject({
    block_artifact: { id: blockIssue.primary_artifact_id },
    block_id: "ask-1",
  });
  const referenced = await createComment(
    issue.key,
    { body: "Valid $\\text{CORE-1}$ and invalid $\\text{CORE-1$.\n\nCORE-1\n" },
    referenceAgent
  );
  await publishAgentStreamFrame(
    SESSION_ID,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1000,
            id: "math-turn",
            parts: [{ type: "text", text: markdown }],
            role: "assistant",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
      ],
      session_id: SESSION_ID,
      v: 1,
    },
    "replay"
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Math forms begin.");
    await expectMath(documentEditor(page));
    await page.goto(`/issues/${issue.key}/artifact/spec?v=1`);
    await expectMath(page.getByRole("region", { name: "Document version 1" }));
    await page.goto(`/issues/${issue.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    const thread = turns.locator(conversationTurn(page, "comment", comment.id));
    await thread.getByRole("button", { name: /Expand thread/ }).click();
    await expectMath(thread);
    await expectMath(turns.locator(conversationTurn(page, "message", message.id)));
    const referenceThread = turns.locator(conversationTurn(page, "comment", referenced.id));
    await referenceThread.getByRole("button", { name: /Expand thread/ }).click();
    await expect(referenceThread.locator("annotation")).toHaveText("\\text{CORE-1}");
    await expect(
      referenceThread.locator('[data-math-state="error"] [data-math-source]')
    ).toHaveText("\\text{CORE-1");
    await expect(referenceThread.locator("[data-math] a")).toHaveCount(0);
    await expect(referenceThread.getByRole("link", { name: /CORE-1/ })).toBeVisible();
    await page.goto("/");
    await expectMath(await askCard(page, ask.id));
    // A document-backed ask's question is drawn on the drawer's card; the reading pane's decision
    // footer leaves it out.
    await page.goto("/agents");
    await peekTrigger(page).click();
    const blockCardQuestion = drawer(page).locator(
      `[data-inbox-row="${blockAsk.id}"] [data-ask-card="${blockAsk.id}"] [data-ask-question]`
    );
    await expect(blockCardQuestion.locator('[data-math-state="ready"] math')).toHaveCount(1);
    await expect(blockCardQuestion.locator("annotation")).toHaveText("e^{i\\pi} + 1 = 0");
    await expect(blockCardQuestion).not.toContainText("$");
    await page.goto(`/agents/${SESSION_ID}/live`);
    const live = frontLiveView(page).getByTestId("agent-message-assistant");
    let drawn: ElementHandle<HTMLElement | SVGElement> | null = null;
    if (creates) {
      await expectMath(live);
      // The previews have settled above; retain this exact node to detect a redraw.
      drawn = await live.locator("[data-math-preview] math").first().elementHandle();
      expect(drawn).not.toBeNull();
    } else {
      // Live turns carry Markdown, not a stored tree: the ordinary page must not create math.
      await expect(live).toContainText("Inline $e^{i\\pi} + 1 = 0$ remains between prose.");
      await expect(live.locator("[data-math]")).toHaveCount(0);
      await expect(live.locator("pre code")).toHaveText("\\int_0^1 x^2 \\, dx\n");
      await expect(live).toContainText("Math forms end.");
    }
    await publishAgentStreamFrame(SESSION_ID, {
      kind: "message",
      message: {
        at: 1000,
        id: "math-turn",
        parts: [{ type: "text", text: `${markdown}\nStreaming prose grows.\n` }],
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    });
    await expect(live).toContainText("Streaming prose grows.");
    if (creates) {
      await expectMath(live);
      expect(await drawn?.evaluate((node) => node.isConnected)).toBe(true);
    } else {
      await expect(live.locator("[data-math]")).toHaveCount(0);
      await expect(live).toContainText("Inline $e^{i\\pi} + 1 = 0$ remains between prose.");
    }
    await live.locator('a[href="/issues/CORE-1"]').filter({ hasText: "about " }).click();
    await expect(page).toHaveURL(/\/issues\/CORE-1(?:\?|$)/);
  } finally {
    await alice.close();
  }
});
