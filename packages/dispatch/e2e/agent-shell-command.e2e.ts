/** @stack real the view is built from the session's replay over the relay, and each turn is drawn
 *  under the id Dispatch minted for the message it answers, folded with the reply the server
 *  stored */
import { type FakeSession, setLiveSessions } from "./agents";
import { createAgentMessage, publishAgentStreamFrame, replyToMessageDelivery } from "./api";
import { frontLiveView } from "./live-views";
import { expect, test } from "./test";
import { asUser } from "./users";

const SHELL_ID = "01a0e812-0004-7000-8000-000000000001";

const COMMAND_LINE = "!cat missing.txt";

const OUTPUT = "cat: missing.txt: No such file or directory";

const REPORT = `${COMMAND_LINE}\n\n\`\`\`\n${OUTPUT}\n\`\`\`\n\nThe command ended with exit status 1.`;

const SPACED_LINE = "! ls";
const SPACED_OUTPUT = "one.txt";
const SPACED_REPORT = `${SPACED_LINE}\n\n\`\`\`\n${SPACED_OUTPUT}\n\`\`\``;

interface ShellExchange {
  readonly line: string;
  readonly report: string;
}

const FAILED: ShellExchange = { line: COMMAND_LINE, report: REPORT };
const SPACED: ShellExchange = { line: SPACED_LINE, report: SPACED_REPORT };

function livePath(sessionID: string): string {
  return `/agents/${sessionID}/live`;
}

function shellSession(): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/shell",
    last_seen: Date.now() - 5_000,
    machine_id: "shell-host",
    roles: [],
    session_id: SHELL_ID,
    title: "Shell",
  };
}

async function seedShellCommands(exchanges: readonly ShellExchange[]): Promise<readonly string[]> {
  await setLiveSessions([shellSession()]);
  const seeded: { readonly exchange: ShellExchange; readonly id: string }[] = [];
  for (const exchange of exchanges) {
    const asked = await createAgentMessage(SHELL_ID, { body: exchange.line, delivery: "steer" });
    seeded.push({ exchange, id: asked.id });
  }
  await publishAgentStreamFrame(
    SHELL_ID,
    {
      frames: seeded.map(({ exchange, id }, index) => ({
        kind: "message",
        message: {
          at: 1_000 * (index + 1),
          dispatchMessageId: id,
          id: `u${index + 1}000`,
          parts: [{ text: exchange.report, type: "text" }],
          role: "user",
          streaming: false,
        },
        seq: index + 1,
        v: 1,
      })),
      session_id: SHELL_ID,
      v: 1,
    },
    "replay"
  );
  for (const { exchange, id } of seeded) {
    await replyToMessageDelivery(
      id,
      { attempt: 1, body: exchange.report },
      { id: SHELL_ID, kind: "session" }
    );
  }
  return seeded.map(({ id }) => id);
}

// SLOW(>=2s): a live view opened on the session's replay, over a Dispatch message and a reply
test("the live view shows a person's shell command, its output and its exit status as their own message", async ({
  browser,
}) => {
  await seedShellCommands([FAILED]);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(SHELL_ID));
    const own = frontLiveView(page).getByTestId("agent-message-user");
    await expect(own).toContainText(COMMAND_LINE);
    const terminal = own.getByTestId("agent-terminal");
    await expect(terminal).toContainText("cat missing.txt");
    await expect(terminal.getByTestId("agent-terminal-output")).toHaveText(OUTPUT);
    await expect(terminal.getByTestId("agent-terminal-exit")).toHaveText("exit 1");
    await expect(own).not.toContainText("The command ended with exit status 1.");

    await expect(frontLiveView(page).getByTestId("agent-message-assistant")).toHaveCount(0);
    await expect(frontLiveView(page).getByTestId("agent-dispatch-reply")).toHaveCount(0);
    await expect(frontLiveView(page).getByTestId("agent-message-other")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, over two Dispatch messages and the
test("a shell command's frame and the Dispatch message it answers are one message, not two", async ({
  browser,
}) => {
  const [failedID = "", spacedID = ""] = await seedShellCommands([FAILED, SPACED]);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(SHELL_ID));
    const own = frontLiveView(page).getByTestId("agent-message-user");
    await expect(own).toHaveCount(2);
    await expect(own.first()).toContainText(OUTPUT);
    await expect(own.first()).toHaveAttribute("data-message-id", `dispatch:${failedID}`);
    await expect(own.last()).toContainText(SPACED_OUTPUT);
    await expect(own.last()).toHaveAttribute("data-message-id", `dispatch:${spacedID}`);
    await expect(frontLiveView(page).getByTestId("agent-dispatch-reply")).toHaveCount(0);

    const counts = await frontLiveView(page)
      .getByTestId("agent-thread")
      .evaluate(
        (thread, lines) => {
          const turns = [...thread.querySelectorAll<HTMLElement>("[data-message-id]")];
          return lines.map(
            (line) => turns.filter((turn) => (turn.textContent ?? "").includes(line)).length
          );
        },
        [COMMAND_LINE, SPACED_LINE]
      );
    expect(counts).toEqual([1, 1]);
  } finally {
    await context.close();
  }
});
