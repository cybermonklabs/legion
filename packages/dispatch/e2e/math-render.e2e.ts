/** The staged server parses and stores math on every real host; recordings cannot prove that
 *  the editor, immutable version and streamed turn read the same source or retain previews. */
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
import { documentEditor, openSpec } from "./editor";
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

async function expectMath(scope: Locator): Promise<void> {
  await expect(scope.locator('[data-math-state="ready"] math')).toHaveCount(3);
  await expect(scope.locator('[data-math-state="error"]')).toHaveCount(1);
  const error = scope.locator('[data-math-state="error"]');
  await expect(error.locator("[data-math-source]")).toBeVisible();
  await expect(error.locator("[data-math-source]")).toHaveText("\\frac{1}{2");
  await expect(error.locator("[data-math-error]")).not.toBeEmpty();
  await expect(scope).toContainText("It costs $110 a month and $20 more.");
  await expect(scope).toContainText("Escaped $5 is a price.");
  await expect(scope).toContainText("Math forms end.");
  // The exact three ready formulas above have settled before this snapshot enumerates their sources.
  for (const source of await scope.locator('[data-math-state="ready"] [data-math-source]').all()) {
    await expect(source).toBeHidden();
  }
  await expect(scope.locator("code").filter({ hasText: "$x_y$" }).first()).toBeVisible();
  await expect(scope.locator("script, iframe")).toHaveCount(0);
}

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math harness");

// One row covers the editor, its immutable version and the common body renderer's real hosts.
// The shared corpus supplies the good forms, invalid source, code and prose dollars.
test("math draws in documents, comments, asks, messages and live turns", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await setLiveSessions([referenceSession]);
  const issue = await createIssue({ project: "CORE", title: "Math reading", spec: forms.markdown });
  const comment = await createComment(issue.key, { body: forms.markdown }, referenceAgent);
  const message = await createMessage(issue.key, { body: forms.markdown }, referenceAgent);
  const ask = await createAsk(issue.key, { question: forms.markdown }, referenceAgent);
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
            parts: [{ type: "text", text: forms.markdown }],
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
    await page.goto(`/agents/${SESSION_ID}/live`);
    await expectMath(frontLiveView(page).getByTestId("agent-message-assistant"));
    const live = frontLiveView(page).getByTestId("agent-message-assistant");
    // expectMath above awaited these previews; retain this exact DOM node to detect a redraw.
    const drawn = await live.locator("[data-math-preview] math").first().elementHandle();
    expect(drawn).not.toBeNull();
    await publishAgentStreamFrame(SESSION_ID, {
      kind: "message",
      message: {
        at: 1000,
        id: "math-turn",
        parts: [{ type: "text", text: `${forms.markdown}\nStreaming prose grows.\n` }],
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    });
    await expect(live).toContainText("Streaming prose grows.");
    await expectMath(live);
    expect(await drawn?.evaluate((node) => node.isConnected)).toBe(true);
  } finally {
    await alice.close();
  }
});
