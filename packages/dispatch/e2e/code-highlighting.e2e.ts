import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getArtifactText,
  publishAgentStreamFrame,
} from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { frontLiveView } from "./live-views";
import {
  conversationTurn,
  expandedComment,
  referenceSession,
  SESSION_ID,
} from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const samples = [
  ["lean", "def answer : Nat := 42\n#check answer"],
  ["c", "int main(void) { return 42; } // answer"],
  ["cpp", 'constexpr auto answer = "hello"; // value'],
  ["rust", 'fn main() { let answer = "hello"; }'],
  ["go", 'package main\nfunc main() { println("hello") }'],
  ["python", 'def answer():\n    return "hello" # value'],
  ["typescript", 'const answer: string = "hello";'],
  ["javascript", 'const answer = "hello"; // value'],
  ["json", '{"answer": 42, "ready": true}'],
  ["yaml", "answer: 42\nready: true # value"],
  ["toml", '[answer]\nvalue = "hello" # value'],
  ["bash", 'echo "hello" # value'],
  ["diff", "-old value\n+new value\n unchanged"],
  ["sql", "SELECT 'hello' FROM answers WHERE id = 42;"],
  ["markdown", "# Heading\n**strong** and `code`"],
  ["coq", "Definition answer : nat := 42. (* value *)"],
] as const;
const plain = 'literal <tag> & "quoted"\n  indented 😀 é';
const markdown = [
  "First `inline-one` paragraph.",
  "Second `inline-two` paragraph.",
  ...samples.map(([language, text]) => `\`\`\`${language}\n${text}\n\`\`\``),
  `\`\`\`nosuchlanguage\n${plain}\n\`\`\``,
  `\`\`\`\n${plain}\n\`\`\``,
  "```mermaid\ngraph TD\n  Start --> Finish\n```",
].join("\n\n");

async function checkCode(page: Page, scope: Locator): Promise<void> {
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    for (const [language, text] of samples) {
      const code = scope.locator(`pre[data-language="${language}"] > code`);
      await expect
        .poll(
          () =>
            code
              .locator(".proof-code-token")
              .evaluateAll(
                (spans) => new Set(spans.map((span) => getComputedStyle(span).color)).size
              ),
          `${language} in ${scheme}`
        )
        .toBeGreaterThan(1);
      expect(await code.textContent()).toBe(text);
    }
  }
  for (const selector of [
    'pre[data-language="nosuchlanguage"] > code',
    'pre:not([data-language]) > code, pre[data-language=""] > code',
  ]) {
    const code = scope.locator(selector);
    expect(await code.textContent()).toBe(plain);
    await expect(code.locator("span")).toHaveCount(0);
  }
  await expect(scope.locator("p > code").filter({ hasText: "inline-one" })).toHaveCount(1);
  await expect(scope.locator("p > code").filter({ hasText: "inline-two" })).toHaveCount(1);
  await expect(
    scope.getByRole("img", { name: "Rendered Mermaid diagram", exact: true })
  ).toBeVisible();
  // The browser copies each actual rendered block, not a reconstructed token string.
  for (const [language, text] of [...samples, ["nosuchlanguage", plain], ["", plain]] as const) {
    const selector =
      language === ""
        ? 'pre:not([data-language]) > code, pre[data-language=""] > code'
        : `pre[data-language="${language}"] > code`;
    const code = scope.locator(selector);
    await code.evaluate((element) => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      const selection = window.getSelection();
      const range = document.createRange();
      range.selectNodeContents(element);
      selection?.removeAllRanges();
      selection?.addRange(range);
    });
    await page.keyboard.press("Control+c");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(text);
  }
}

for (const surface of ["document", "version", "comment", "ask", "message", "agent"] as const) {
  // SLOW(>=2s): draws sixteen grammars in two themes and copies each rendered block.
  test(`code keeps its text and language colours in a ${surface}`, async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await createProject({ key: "CORE", name: "Core" });
    await setLiveSessions([referenceSession]);
    const issue = await createIssue({ project: "CORE", title: "Code languages", spec: markdown });
    let scope: Locator;
    if (surface === "document") {
      await openSpec(page, issue.key, "inline-one");
      scope = documentEditor(page);
    } else if (surface === "version") {
      await page.goto(`/issues/${issue.key}/artifact/spec?v=1`);
      scope = page.getByRole("region", { name: "Document version 1" });
    } else if (surface === "comment") {
      const comment = await createComment(issue.key, { body: markdown });
      await page.goto(`/issues/${issue.key}/conversation`);
      scope = await expandedComment(page, comment.id);
    } else if (surface === "ask") {
      const ask = await createAsk(issue.key, { question: markdown });
      await page.goto(`/issues/${issue.key}/asks/${ask.id}`);
      scope = page.getByTestId("main-content").getByTestId(`ask-${ask.id}`);
    } else if (surface === "message") {
      const message = await createMessage(issue.key, { body: markdown });
      await page.goto(`/issues/${issue.key}/conversation`);
      scope = conversationTurn(page, "message", message.id);
    } else {
      await publishAgentStreamFrame(
        SESSION_ID,
        {
          frames: [
            {
              kind: "message",
              message: {
                at: 1000,
                id: "code-turn",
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
      await page.goto(`/agents/${SESSION_ID}/live`);
      scope = frontLiveView(page);
    }
    await checkCode(page, scope);
    expect((await getArtifactText(issue.primary_artifact_id)).markdown).toContain(samples[0][1]);
  });
}

// SLOW(>=2s): two document readers synchronize a typed edit and its saved version.
test("typing highlighted code saves only the edit and sends it to another reader", async ({
  browser,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Shared highlighted code",
    spec: markdown,
  });
  const bob = await asUser(browser, "bob");
  try {
    const reader = await bob.newPage();
    await openSpec(page, issue.key, "inline-one");
    await openSpec(reader, issue.key, "inline-one");
    const before = (await getArtifactText(issue.primary_artifact_id)).markdown;
    await placeCaret(page, "after", "#check answer");
    await page.keyboard.type(" + 1");
    await expect(documentEditor(reader).locator('pre[data-language="lean"]')).toContainText(
      "#check answer + 1"
    );
    await expect(
      documentEditor(page).locator('pre[data-language="lean"] .proof-code-token').last()
    ).toContainText("1");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(before.replace("#check answer", "#check answer + 1"));
  } finally {
    await bob.close();
  }
});
