/** The frames of the live view's parts page: one fake session's conversation that holds a call of
 *  each kind in each status, the to-do list in each entry status, the subagents a call starts, and
 *  every other part a session draws, written against `packages/contracts/src/agent-stream.ts` and
 *  `agent-stream-tools.ts`.
 *
 *  The titles, the to-do entries and the subagents are those of a recorded Oh My Pi session that
 *  kept a to-do list and started two subagents with one `task` call (ChronicPerch and
 *  DefiniteSparrow), beside one Claude Code subagent (`general-purpose`, keyed by its agent id).
 *
 *  The conversation stands in two states. In the first the last turn runs: its calls are pending
 *  or in progress. In the second the turn has ended: its last snapshot sends each of its calls
 *  that has no result as incomplete, as every publisher sends a call with no result once its turn
 *  ended (`settledCallStatus`, `packages/pi-shared/src/call-status.ts`), and the person's later
 *  message and the `turn` frame that says no turn runs follow it.
 *
 *  Only types and the constants `main`'s contracts already export are imported, so a checkout of
 *  `main` can run the spec beside this file as the instrument's control. */
import {
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamPart,
  type AgentStreamPlan,
  type AgentStreamSubagent,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  agentStreamPiCardId,
  formatAgentStreamPiCardText,
} from "@legion/contracts";

type MessageFrame = Extract<AgentStreamFrame, { kind: "message" }>;
type ResultFrame = Extract<AgentStreamFrame, { kind: "tool-result" }>;
type TurnFrame = Extract<AgentStreamFrame, { kind: "turn" }>;
type PlanFrame = Extract<AgentStreamFrame, { kind: "plan" }>;
type SubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;
type ToolCallPart = Extract<AgentStreamPart, { type: "tool-call" }>;

/** The parts page's session, and the one beside it in the split view. */
export const PARTS_SESSION_ID = "01a0e2a6-0000-7000-8000-000000000601";
export const BESIDE_SESSION_ID = "01a0e2a6-0000-7000-8000-000000000602";

/** The kinds in the contract's order (`AGENT_STREAM_TOOL_KINDS`), spelt here for the reason the
 *  file's head gives. */
const PART_KINDS = [
  "read",
  "edit",
  "search",
  "execute",
  "fetch",
  "other",
  "plan",
  "subagent",
  "question",
] as const satisfies readonly AgentStreamToolKind[];

/** One call the page draws, and the status its header shows in each state of the conversation. */
export interface PartsCall {
  readonly id: string;
  readonly messageId: string;
  readonly kind: AgentStreamToolKind;
  readonly title: string;
  readonly argsText: string;
  /** While the last turn runs. */
  readonly running: AgentStreamToolStatus;
  /** Once the person's later message has ended that turn. */
  readonly ended: AgentStreamToolStatus;
}

const LONG_ENTRY =
  "Write the report: the file's name, its letter count with and without spaces, the date the " +
  "first subagent printed and the hostname the second printed, each on a line of its own, then " +
  "a closing line that says which numbers were checked twice and how, so that a reader who opens " +
  "report.md later can tell which figures came from a tool and which from the model's reading, " +
  "and nothing in the report needs the session's transcript to be understood.";

/** The session's to-do list: one entry in each status, a blocked one with its blocker, and a long
 *  one under `planEntryChars`. */
export const PARTS_PLAN: AgentStreamPlan = {
  entries: [
    { content: "Read a.txt", phase: "Tasks", status: "completed" },
    { content: "Count its letters", phase: "Tasks", status: "in_progress" },
    { content: LONG_ENTRY, phase: "Tasks", status: "pending" },
    {
      blocker: "Waiting for DefiniteSparrow to print the hostname",
      content: "Add the hostname to the report",
      phase: "Tasks",
      status: "blocked",
    },
    { content: "Print the date by hand", phase: "Tasks", status: "abandoned" },
  ],
};

/** A subagent's own list, pinned on its own page. */
const CHILD_PLAN: AgentStreamPlan = {
  entries: [
    { content: "Run date", status: "completed" },
    { content: "Report the date", status: "in_progress" },
  ],
};

/** The history cursor of ChronicPerch's own transcript, which the page answers with its rows
 *  (`seedParts`); DefiniteSparrow's runtime records none. */
export const CHILD_TRANSCRIPT = "c:ChronicPerch";

const READ_LINES = Array.from({ length: 30 }, (_, index) => `build step ${index + 1}: ok`);
const LONG_COMMAND =
  "grep -rn --include='*.ts' --include='*.md' -e countLetters -e letterCount -e 'letters(' " +
  "-e 'count_letters' src test scripts docs --exclude-dir=node_modules --exclude-dir=dist " +
  "--exclude-dir=.tsbuild --color=never --max-count=200 --with-filename --line-number";
const LONG_OUTPUT = Array.from(
  { length: 80 },
  (_, index) => `src/report-${index + 1}.ts:${index + 3}:  const letters = countLetters(text);`
).join("\n");

const REPORT_DIFF = {
  files: [
    {
      hunks: [
        {
          lines: [
            { kind: "context", text: "# Report" },
            { kind: "removed", text: "Letters: ?" },
            { kind: "added", text: "Letters: 10" },
          ],
          newStart: 1,
          oldStart: 1,
        },
        {
          lines: [
            { kind: "context", text: "## Machine" },
            { kind: "added", text: "Hostname: parts-host" },
          ],
          newStart: 8,
          oldStart: 7,
        },
      ],
      path: "report.md",
    },
  ],
} as const;

/** What one call says, by its kind and the status it ends in: its tool's name, title and
 *  arguments, the view of its arguments, and what its result holds. */
interface Sample {
  readonly toolName: string;
  readonly title: string;
  readonly args: Record<string, unknown>;
  readonly view?: AgentStreamToolCallView;
  readonly output: string;
  readonly resultView?: AgentStreamToolResultView;
}

function sample(kind: AgentStreamToolKind, outcome: "completed" | "failed" | "open"): Sample {
  const ok = outcome === "completed";
  switch (kind) {
    case "read": {
      const path = ok ? "a.txt" : outcome === "failed" ? "missing.txt" : "report.md";
      const title = `Reading ${path}`;
      return {
        args: { i: title, path },
        output: ok ? "hello world\n" : `ENOENT: no such file or directory, open '${path}'`,
        title,
        toolName: "read",
        view: { kind: "read", path },
      };
    }
    case "edit": {
      const title = "Editing report.md";
      return {
        args: { edits: [{ new: "Letters: 10", old: "Letters: ?" }], i: title, path: "report.md" },
        output: ok ? "Applied 2 hunks to report.md" : "The old text was not found in report.md",
        resultView: ok ? { diff: REPORT_DIFF, kind: "edit" } : undefined,
        title,
        toolName: "edit",
        view: { diff: REPORT_DIFF, kind: "edit", path: "report.md" },
      };
    }
    case "search": {
      const title = "Searching src for TODO";
      return {
        args: { i: title, path: "src", pattern: "TODO" },
        output: ok
          ? "src/report.ts:3: // TODO count the letters"
          : "grep: src: No such file or directory",
        title,
        toolName: "grep",
        view: { kind: "search", path: "src", query: "TODO" },
      };
    }
    case "execute": {
      const command = ok ? "hostname" : outcome === "failed" ? "date --iso=bogus" : "wc -c a.txt";
      const title = ok
        ? "Printing hostname"
        : outcome === "failed"
          ? "Printing current date"
          : "Counting the letters of a.txt";
      return {
        args: { command, cwd: "/workspaces/parts", i: title },
        output: ok ? "parts-host\n" : "date: invalid argument 'bogus' for '--iso-8601'",
        resultView: { exitCode: ok ? 0 : 1, kind: "execute" },
        title,
        toolName: "bash",
        view: { command, cwd: "/workspaces/parts", kind: "execute" },
      };
    }
    case "fetch": {
      const url = "https://agentclientprotocol.com/protocol/agent-plan";
      const title = "Fetching the plan schema";
      return {
        args: { i: title, url },
        output: ok
          ? "# Agent Plan\n\nPlans are execution strategies for complex tasks."
          : "fetch: 503 Service Unavailable",
        title,
        toolName: "fetch",
        view: { kind: "fetch", url },
      };
    }
    case "other": {
      const title = "Listing the symbols of report.ts";
      return {
        args: { action: "symbols", file: "src/report.ts", i: title },
        output: ok ? "countLetters (function)\nreport (constant)" : "lsp: no server for .ts files",
        title,
        toolName: "lsp",
      };
    }
    case "plan": {
      const title = "Updating the to-do list";
      return {
        args: { i: title, op: "update", task: "Count its letters" },
        output: ok ? "Updated 5 tasks" : "todo: no task 7",
        resultView: ok
          ? {
              changes: [
                { content: "Read a.txt", from: "in_progress", to: "completed" },
                { content: "Count its letters", from: "pending", to: "in_progress" },
              ],
              kind: "plan",
              plan: PARTS_PLAN,
            }
          : undefined,
        title,
        toolName: "todo",
        view: { kind: "plan" },
      };
    }
    case "subagent": {
      const title = "Starting subagents for the date and the hostname";
      const tasks = ["Print the current date using bash", "Print the hostname using bash"];
      return {
        args: {
          context: "The parent keeps the report; each subagent prints one fact.",
          i: title,
          tasks: tasks.map((task) => ({ solutionSpace: "One bash command.", task })),
        },
        output: ok ? "Spawned 2 background agents" : "task: the agent pool is full",
        resultView: ok
          ? {
              children: ["ChronicPerch", "DefiniteSparrow"],
              kind: "subagent",
              started: [
                {
                  agent: "task",
                  id: "ChronicPerch",
                  state: "running",
                  title: "Print the current date using bash",
                  transcript: CHILD_TRANSCRIPT,
                },
                {
                  agent: "task",
                  id: "DefiniteSparrow",
                  state: "running",
                  title: "Print the hostname using bash",
                },
              ],
            }
          : undefined,
        title,
        toolName: "task",
        view: { kind: "subagent", tasks: tasks.map((task) => ({ agent: "task", title: task })) },
      };
    }
    case "question": {
      const question = "Which format should the report use?";
      const choices = ["Markdown", "Plain text"];
      const title = "Asking which format the report uses";
      return {
        args: { i: title, options: choices.map((label) => ({ label })), question },
        output: ok ? "User selected: Markdown" : "ask: the form was closed",
        title,
        toolName: "ask",
        view: { kind: "question", question: { choices, question } },
      };
    }
  }
}

/** The Claude Code subagent's starting call, in the turn that runs: it overrides the in-progress
 *  subagent call's sample, so the session's subagents come from two calls. */
const CLAUDE_TASK: Sample = {
  args: {
    description: "Check the date format in the report",
    prompt: "Read report.md and say whether its date is ISO 8601.",
    run_in_background: true,
  },
  output: "",
  title: "Check the date format in the report",
  toolName: "Agent",
  view: {
    kind: "subagent",
    tasks: [{ agent: "general-purpose", title: "Check the date format in the report" }],
  },
};

/** The cut, empty and long cases, each a completed call of the first turn. */
const CASES: readonly (Sample & { readonly id: string; readonly kind: AgentStreamToolKind })[] = [
  {
    args: { i: "Reading build.log", path: "build.log" },
    id: "case-cut",
    kind: "read",
    output: `${READ_LINES.join("\n")}${AGENT_STREAM_TRUNCATION_SUFFIX}`,
    title: "Reading build.log",
    toolName: "read",
    view: { kind: "read", path: "build.log" },
  },
  {
    args: { command: "true", i: "Checking that the shell starts" },
    id: "case-empty",
    kind: "execute",
    output: "",
    resultView: { exitCode: 0, kind: "execute" },
    title: "Checking that the shell starts",
    toolName: "bash",
    view: { command: "true", kind: "execute" },
  },
  {
    args: { command: LONG_COMMAND, i: "Searching the repository for every letter counter" },
    id: "case-long",
    kind: "execute",
    output: LONG_OUTPUT,
    resultView: { exitCode: 0, kind: "execute" },
    title: "Searching the repository for every letter counter",
    toolName: "bash",
    view: { command: LONG_COMMAND, cwd: "/workspaces/parts", kind: "execute" },
  },
];

/** Each call's id, by the status it is drawn in while the last turn runs and the kind. */
function callId(status: AgentStreamToolStatus, kind: AgentStreamToolKind): string {
  return `${status}-${kind}`;
}

/** The call whose result holds the session's to-do list, and the two that start subagents. */
export const PLAN_CALL_ID = callId("completed", "plan");
export const TASK_CALL_ID = callId("completed", "subagent");
export const CLAUDE_TASK_CALL_ID = callId("in_progress", "subagent");

/** The message each group of calls is drawn in. */
export const MESSAGE_IDS = {
  completed: "a1",
  failed: "a2",
  running: "a3",
} as const;

function matrixCall(
  status: AgentStreamToolStatus,
  kind: AgentStreamToolKind
): PartsCall & { readonly sample: Sample } {
  const outcome = status === "completed" || status === "failed" ? status : "open";
  const sampled =
    status === "in_progress" && kind === "subagent" ? CLAUDE_TASK : sample(kind, outcome);
  const messageId =
    status === "completed"
      ? MESSAGE_IDS.completed
      : status === "failed"
        ? MESSAGE_IDS.failed
        : MESSAGE_IDS.running;
  return {
    argsText: JSON.stringify(sampled.args, null, 2),
    ended: outcome === "open" ? "incomplete" : status,
    id: callId(status, kind),
    kind,
    messageId,
    running: status,
    sample: sampled,
    title: sampled.title,
  };
}

const MATRIX = (["completed", "failed", "in_progress", "pending"] as const).flatMap((status) =>
  PART_KINDS.map((kind) => matrixCall(status, kind))
);

const CASE_CALLS = CASES.map((sampled) => ({
  argsText: JSON.stringify(sampled.args, null, 2),
  ended: "completed" as const,
  id: sampled.id,
  kind: sampled.kind,
  messageId: MESSAGE_IDS.completed,
  running: "completed" as const,
  sample: sampled,
  title: sampled.title,
}));

const ALL_CALLS = [...MATRIX, ...CASE_CALLS];

/** Every call the page draws, in the order of its turns. */
export const PARTS_CALLS: readonly PartsCall[] = ALL_CALLS.map(
  ({ sample: _sample, ...call }) => call
);

/** The subagents, keyed by the runtime's own ids. */
const SUBAGENT_IDS = {
  claude: "a03c15fd2674e562b",
  date: "ChronicPerch",
  hostname: "DefiniteSparrow",
} as const;

/** ChronicPerch's own rows, as a page of its transcript holds them. */
export const CHILD_ROWS: readonly AgentStreamFrame[] = [
  {
    kind: "message",
    message: {
      at: 1,
      id: "c1",
      parts: [{ text: "Print the current date using bash.", type: "text" }],
      role: "user",
      streaming: false,
    },
    seq: 1,
    v: AGENT_STREAM_PROTOCOL,
  },
  {
    kind: "message",
    message: {
      at: 2,
      id: "c2",
      parts: [{ text: "Thu Dec 18 08:47:01 UTC 2026", type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 2,
    v: AGENT_STREAM_PROTOCOL,
  },
];

/** Two earlier `task` calls, in a turn of their own, each of which started one subagent that has
 *  since ended and left the `subagents` frame: a run of subagent starts, which the notice of the
 *  second one's end, tied to it by id, folds into. */
export const RUN_CALL_IDS = ["run-task-1", "run-task-2"] as const;
export const RUN_CHILDREN = [
  { id: "QuietLark", state: "completed", title: "Count the words of a.txt" },
  { id: "BoldHeron", state: "completed", title: "Count the lines of a.txt" },
] as const;

/** The ids of the turn that holds the run, and of the notice that folds into it. */
export const RUN_MESSAGE_ID = "a1b";
export const RUN_NOTICE_ID = "e:async-result-1";

/** The conversation's place in time: a turn every minute or so, the last one about three minutes
 *  before `now`, which is the moment the page's clock reads. */
function timeline(now: number) {
  const start = now - 20 * 60_000;
  return (minutes: number, seconds = 0) => start + minutes * 60_000 + seconds * 1_000;
}

/** The part of `call`, saying `status` where one is given: a call whose result has come says
 *  none, since its result holds its status. */
function toolPart(
  call: (typeof ALL_CALLS)[number],
  status?: AgentStreamToolStatus,
  startedAt?: number
): ToolCallPart {
  const { sample: sampled } = call;
  return {
    argsText: call.argsText,
    kind: call.kind,
    ...(status === undefined ? {} : { status }),
    ...(startedAt === undefined ? {} : { startedAt }),
    title: sampled.title,
    toolCallId: call.id,
    toolName: sampled.toolName,
    type: "tool-call",
    ...(sampled.view === undefined ? {} : { view: sampled.view }),
  };
}

function message(
  seq: number,
  fields: Omit<AgentStreamMessage, "streaming"> & { readonly streaming?: boolean }
): MessageFrame {
  return {
    kind: "message",
    message: { streaming: false, ...fields },
    seq,
    v: AGENT_STREAM_PROTOCOL,
  };
}

function resultOf(seq: number, call: (typeof ALL_CALLS)[number], at: number): ResultFrame {
  const failed = call.running === "failed";
  const { sample: sampled } = call;
  return {
    kind: "tool-result",
    result: {
      at,
      endedAt: at,
      isError: failed,
      output: sampled.output,
      status: failed ? "failed" : "completed",
      toolCallId: call.id,
      toolName: sampled.toolName,
      ...(sampled.resultView === undefined ? {} : { view: sampled.resultView }),
    },
    seq,
    v: AGENT_STREAM_PROTOCOL,
  };
}

const REASONING = [
  "The person wants three things: the letters of a.txt counted, a report written, and two facts",
  "from subagents. I will keep a to-do list so the order is visible, read a.txt first, and start",
  "the two subagents with one task call so they run while I count.",
  "",
  "The report's date has to come from the subagent, not from my own clock, so the entry that",
  "prints the date by hand is no longer needed once ChronicPerch starts.",
].join("\n");

/** What the person typed with `!`, and the report the session publishes for it
 *  (`shellCommandReport` in `packages/pi-envoy/src/typed-shell.ts`). */
export const SHELL_LINE = "!date";
export const SHELL_REPORT = `${SHELL_LINE}\n\n\`\`\`\nThu Dec 18 08:47:00 UTC 2026\n\`\`\``;

/** The image the person's message holds: its bytes come back on a history request for `cursor`,
 *  one piece (`AgentStreamImagePiece`). 96 by 64 pixels, so the baselines show a picture a reader
 *  can see where a 1-pixel one draws nothing visible. */
export const PARTS_PICTURE =
  "iVBORw0KGgoAAAANSUhEUgAAAGAAAABACAIAAABqVuVZAAAAlUlEQVR42u3YsQ2AMAxFQS/BAgyGWI5R6DJRKibAUnCDkpPeBFfZP86rKykQAAIECBAgQH+ot+0tQJlOxShWoKkwAZodaEjng1GspjNqBAgQIECAAAECBMgl7RfzrAKyB1kUbdKAAAkQIECAAAECBEiAAFWB9vtQEiBAgAABAgQIECABAgQIECBAgAAJECBAgAABmqIHj2k1hDylrOkAAAAASUVORK5CYII=";
export const PARTS_IMAGE = {
  bytes: 206,
  cursor: "image:parts:u2:0",
  mimeType: "image/png",
} as const;

export interface PartsConversation {
  /** The frames of the first state, oldest first, as a replay holds them. */
  readonly running: readonly AgentStreamFrame[];
  /** The frames that end the last turn: its final snapshot, the person's later message and the
   *  `turn` frame that says no turn runs. */
  readonly ending: readonly AgentStreamFrame[];
  /** The `turn` frame of the first state. */
  readonly turn: TurnFrame;
  /** The session's to-do list, as a state frame. */
  readonly plan: PlanFrame;
  /** The subagents, with one of them running. */
  readonly oneRunning: SubagentsFrame;
  /** The subagents, with all three running. */
  readonly severalRunning: SubagentsFrame;
  /** The id of each row of the first state the page draws under its message's own id: every
   *  message but the `!` report, which the page can draw under the id of the Dispatch message
   *  that asked for it. */
  readonly rowIds: readonly string[];
}

/**
 * The conversation, its timestamps set from `now`, the moment the page's clock reads. The `!`
 * message carries `shellMessageId`, the id of the Dispatch message that asked for it, where the
 * row stored one.
 */
export function partsConversation(now: number, shellMessageId?: string): PartsConversation {
  const at = timeline(now);
  let seq = 0;
  const next = () => {
    seq += 1;
    return seq;
  };
  const group = (status: AgentStreamToolStatus) =>
    ALL_CALLS.filter((call) => call.running === status);
  const completed = group("completed");
  const failed = group("failed");
  const open = [...group("in_progress"), ...group("pending")];

  const person = message(next(), {
    at: at(0),
    id: "u1",
    parts: [
      {
        text:
          "Read a.txt, count its letters and write the report. Keep a to-do list, and start two " +
          "subagents: one prints the date, one the hostname.",
        type: "text",
      },
    ],
    role: "user",
  });
  const first = message(next(), {
    at: at(0, 10),
    id: MESSAGE_IDS.completed,
    model: "anthropic/claude-haiku-4-5",
    parts: [
      { text: REASONING, type: "reasoning" },
      { text: "I'll set up the to-do list first, then read the file.", type: "text" },
      ...completed.map((call, index) => toolPart(call, undefined, at(0, 11 + index))),
    ],
    role: "assistant",
  });
  const firstResults = completed.map((call, index) => resultOf(next(), call, at(0, 30 + index)));
  const run = message(next(), {
    at: at(1),
    id: RUN_MESSAGE_ID,
    model: "anthropic/claude-haiku-4-5",
    parts: RUN_CALL_IDS.map((toolCallId, index) => ({
      argsText: JSON.stringify({ tasks: [{ task: RUN_CHILDREN[index]?.title }] }, null, 2),
      kind: "subagent",
      title: "Starting a counter",
      toolCallId,
      toolName: "task",
      type: "tool-call",
    })),
    role: "assistant",
  });
  const runResults: ResultFrame[] = RUN_CALL_IDS.map((toolCallId, index) => {
    const started = RUN_CHILDREN[index];
    if (started === undefined) throw new Error(`no child for ${toolCallId}`);
    return {
      kind: "tool-result",
      result: {
        at: at(1, 5 + index),
        endedAt: at(1, 5 + index),
        isError: false,
        output: "Spawned 1 background agent",
        status: "completed",
        toolCallId,
        toolName: "task",
        view: { children: [started.id], kind: "subagent", started: [started] },
      },
      seq: next(),
      v: AGENT_STREAM_PROTOCOL,
    };
  });
  const runNotice = message(next(), {
    at: at(1, 30),
    id: RUN_NOTICE_ID,
    parts: [
      { text: "Oh My Pi background result:", type: "text" },
      { text: "BoldHeron finished: a.txt holds 1 line.", type: "text" },
    ],
    role: "user",
    subagentIds: [RUN_CHILDREN[1].id],
  });
  const hook = message(next(), {
    at: at(2),
    id: "e:hook-context-1",
    parts: [
      { text: "Oh My Pi hook context:", type: "text" },
      { text: "The workspace's formatter runs on save; report.md is formatted.", type: "text" },
    ],
    role: "user",
  });
  const second = message(next(), {
    at: at(3),
    id: MESSAGE_IDS.failed,
    model: "anthropic/claude-haiku-4-5",
    parts: [
      { text: "Retrying with the paths the person named.", type: "text" },
      ...failed.map((call, index) => toolPart(call, undefined, at(3, 1 + index))),
    ],
    role: "assistant",
  });
  const secondResults = failed.map((call, index) => resultOf(next(), call, at(3, 20 + index)));
  const compaction = message(next(), {
    at: at(5),
    id: "e:compaction-1",
    parts: [
      { text: "Oh My Pi compaction summary:", type: "text" },
      {
        text:
          "a.txt holds 10 letters. The to-do list has five entries; the date entry was dropped " +
          "for ChronicPerch. report.md has its letter count and is waiting for the hostname.",
        type: "text",
      },
    ],
    role: "user",
  });
  const cardAt = at(6);
  const card = message(next(), {
    at: cardAt,
    id: agentStreamPiCardId(cardAt, "card-1"),
    parts: [
      {
        text: formatAgentStreamPiCardText(
          "Reviewer",
          "Please put the hostname on its own line in the report."
        ),
        type: "text",
      },
    ],
    role: "user",
  });
  const shell = message(next(), {
    at: at(7),
    ...(shellMessageId === undefined ? {} : { dispatchMessageId: shellMessageId }),
    id: "u-shell",
    parts: [{ text: SHELL_REPORT, type: "text" }],
    role: "user",
  });
  const picture = message(next(), {
    at: at(8),
    id: "u2",
    images: [PARTS_IMAGE],
    parts: [
      { text: "Here is how the report looks now.", type: "text" },
      { text: "[image]", type: "text" },
    ],
    role: "user",
  });
  const runningParts = (streaming: boolean) =>
    message(next(), {
      at: at(9),
      id: MESSAGE_IDS.running,
      model: "anthropic/claude-haiku-4-5",
      parts: [
        { text: "Counting while the subagents run.", type: "text" },
        ...open.map((call, index) =>
          toolPart(
            call,
            streaming ? call.running : call.ended,
            call.running === "in_progress" ? at(9, 1 + index) : undefined
          )
        ),
      ],
      role: "assistant",
      streaming,
    });
  const running = runningParts(true);
  const turn: TurnFrame = {
    kind: "turn",
    running: true,
    seq: next(),
    stoppable: true,
    turnId: "turn-3",
    v: AGENT_STREAM_PROTOCOL,
  };
  const plan: PlanFrame = {
    kind: "plan",
    plan: PARTS_PLAN,
    seq: next(),
    toolCallId: PLAN_CALL_ID,
    v: AGENT_STREAM_PROTOCOL,
  };
  const child = (
    id: string,
    toolCallId: string,
    fields: Omit<AgentStreamSubagent, "id" | "toolCallId">
  ): AgentStreamSubagent => ({ id, toolCallId, ...fields });
  const date = (state: "running" | "completed") =>
    child(SUBAGENT_IDS.date, TASK_CALL_ID, {
      activity: "Printing current date",
      agent: "task",
      plan: CHILD_PLAN,
      startedAt: at(0, 40),
      state,
      title: "Print the current date using bash",
      toolCount: 3,
      transcript: CHILD_TRANSCRIPT,
      ...(state === "completed" ? { endedAt: at(1, 10) } : {}),
    });
  const hostname = child(SUBAGENT_IDS.hostname, TASK_CALL_ID, {
    activity: "Printing hostname",
    agent: "task",
    startedAt: at(0, 41),
    state: "running",
    title: "Print the hostname using bash",
    toolCount: 2,
  });
  const claude = (state: "running" | "completed") =>
    child(SUBAGENT_IDS.claude, CLAUDE_TASK_CALL_ID, {
      activity: "Reading report.md",
      agent: "general-purpose",
      startedAt: at(9, 30),
      state,
      title: "Check the date format in the report",
      toolCount: 1,
      ...(state === "completed" ? { endedAt: at(10) } : {}),
    });
  const severalRunning: SubagentsFrame = {
    kind: "subagents",
    seq: next(),
    subagents: [date("running"), hostname, claude("running")],
    v: AGENT_STREAM_PROTOCOL,
  };
  const oneRunning: SubagentsFrame = {
    kind: "subagents",
    seq: next(),
    subagents: [date("completed"), hostname, claude("completed")],
    v: AGENT_STREAM_PROTOCOL,
  };
  const ending: AgentStreamFrame[] = [
    runningParts(false),
    message(next(), {
      at: at(12),
      id: "u3",
      parts: [{ text: "Stop there; I'll finish the report myself.", type: "text" }],
      role: "user",
    }),
    {
      kind: "turn",
      reason: "No turn is running.",
      running: false,
      seq: next(),
      stoppable: false,
      v: AGENT_STREAM_PROTOCOL,
    },
  ];
  return {
    ending,
    oneRunning,
    plan,
    running: [
      person,
      first,
      ...firstResults,
      run,
      ...runResults,
      runNotice,
      hook,
      second,
      ...secondResults,
      compaction,
      card,
      shell,
      picture,
      running,
    ],
    rowIds: [person, first, run, runNotice, hook, second, compaction, card, picture, running].map(
      (frame) => frame.message.id
    ),
    severalRunning,
    turn,
  };
}
