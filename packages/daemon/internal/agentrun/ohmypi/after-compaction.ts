interface Message {
  role: string;
  timestamp: number;
}

interface Context {
  cwd: string;
  agent?: { kind: string };
}

type Changed = { messages: unknown[] } | undefined;

interface OhMyPi {
  on(event: "session_compact", handler: (event: unknown, context: Context) => void): void;
  on(
    event: "context",
    handler: (event: { messages: Message[] }, context: Context) => Promise<Changed>
  ): void;
  exec(
    command: string,
    args: string[],
    options: { cwd: string; timeout: number }
  ): Promise<{ stdout: string; code: number; killed: boolean }>;
}

const MILLISECONDS = 25_000;

export default function afterCompaction(pi: OhMyPi): void {
  const command = process.env.LEGION_AFTER_COMPACTION;
  let text: Promise<string> | undefined;
  if (!command) return;
  pi.on("session_compact", (_event, context) => {
    if (context.agent?.kind === "sub") return;
    text = pi
      .exec("sh", ["-c", command], { cwd: context.cwd, timeout: MILLISECONDS })
      .then((run) => {
        const said = run.stdout.trim();
        if (run.code === 0 && !run.killed) return said;
        return `${said}\nLegion runtime: this command did not end well after the compaction. Run it before you go on: ${command}`;
      });
  });
  pi.on("context", async (event, context) => {
    if (!text || context.agent?.kind === "sub") return;
    const content = await text;
    const summary = event.messages.findLastIndex((each) => each.role === "compactionSummary");
    const at = event.messages[summary]?.timestamp;
    if (!content || at === undefined) return;
    const block = {
      role: "custom",
      customType: "after-compaction",
      content,
      display: false,
      attribution: "agent",
      timestamp: at,
    };
    return { messages: event.messages.toSpliced(summary + 1, 0, block) };
  });
}
