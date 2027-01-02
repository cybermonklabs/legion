import { spawn } from "node:child_process";
import { ASK_COMPARISON_WAIT_MS } from "@legion/contracts";
import {
  commandAt,
  commandLine,
  MULTI_WORD_COMMANDS,
  retiredCommand,
  retiredCommandRefusal,
} from "./dispatch-command";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DISPATCH_WRITE_RETRY,
} from "./dispatch-http";

export function dispatchToolDefinition() {
  return {
    description:
      "Run allowed Dispatch commands as this session, outside Codex's sandbox. Read the command output and exit code. " +
      'Use `args: ["--help"]` to list CLI commands, including some this tool refuses. ' +
      "Use `dispatch proxy` and `dispatch login` only in a terminal outside this tool. " +
      "This tool refuses commands that start a process you name, change shared sign-in, write to a host path you name or print a credential. " +
      "`dispatch api` accepts only GET here. Omit `--method` and `--method-file`. " +
      "`dispatch result` records this session's issue check, not a project job. Omit `--project` and `--project-file`. " +
      "Dispatch exits 0 on success, 1 on refusal or failure, and 2 for invalid usage, session or configuration. " +
      "The wrapper also reports 2 if it rejects the call, cannot start Dispatch, or the process stops by signal. " +
      "Read the diagnostic. If it says `stopped by`, check whether any write took effect before retrying. " +
      "Retry a read that returns `ANSWER_NOT_KEPT`. " +
      "If `dispatch issue blocker add` or `dispatch issue blocker remove` exits 1, check the issue before retrying. The write may have succeeded.",
    inputSchema: {
      properties: {
        args: {
          description:
            'Pass each argument after `dispatch` as one item. For example, use `["search", "--query", "merge queue"]`.',
          items: { type: "string" },
          type: "array",
        },
        stdin: {
          description:
            "Pass text on standard input when a flag reads `-`, for example `--body-file -`.",
          type: "string",
        },
      },
      required: ["args"],
      type: "object",
    },
    name: "dispatch",
  };
}

export const DISPATCH_TOOL_TIMEOUT_MS =
  2 * DISPATCH_TOOL_DEADLINE_MS +
  ASK_COMPARISON_WAIT_MS +
  DISPATCH_WRITE_RETRY.runWithinMs +
  DISPATCH_WRITE_RETRY.silenceMs;

export interface DispatchToolCommand {
  readonly process: string | null;
  readonly signIn: string | null;
  readonly hostFile: string | null;
  readonly secret: string | null;
  readonly refusedOptions?: Readonly<Record<string, string>>;
  readonly noExtraArgs?: true;
}

const SESSION_COMMAND: DispatchToolCommand = {
  hostFile: null,
  process: null,
  secret: null,
  signIn: null,
};

const LEGION_AGENT_COMMAND: DispatchToolCommand = {
  ...SESSION_COMMAND,
  signIn:
    "signs its request to the Legion daemon with the key of a process that Legion started, and an agent that Legion started runs it in its shell",
};

const API_WRITE_REASON =
  "it can send a write whose body names another session as actor; use the named dispatch command for writes, or omit --method to send a GET";
const JOB_RESULT_REASON =
  "it records a CI job result outside the calling session; omit --project to record an issue check result as this session";

export const DISPATCH_TOOL_COMMANDS: Readonly<Record<string, DispatchToolCommand>> = {
  "accept-suggestion": SESSION_COMMAND,
  agent: SESSION_COMMAND,
  answer: SESSION_COMMAND,
  answers: SESSION_COMMAND,
  api: {
    ...SESSION_COMMAND,
    refusedOptions: {
      "--method": API_WRITE_REASON,
      "--method-file": API_WRITE_REASON,
    },
  },
  "architecture-source": SESSION_COMMAND,
  "architecture-sync": SESSION_COMMAND,
  artifact: SESSION_COMMAND,
  "artifact-delete": SESSION_COMMAND,
  "artifact-rename": SESSION_COMMAND,
  "artifact-restore": SESSION_COMMAND,
  ask: SESSION_COMMAND,
  check: SESSION_COMMAND,
  claim: SESSION_COMMAND,
  comment: SESSION_COMMAND,
  config: SESSION_COMMAND,
  "declare-wait": SESSION_COMMAND,
  "delete-comment": SESSION_COMMAND,
  "delete-message": SESSION_COMMAND,
  "delivery-rank": SESSION_COMMAND,
  deploy: SESSION_COMMAND,
  deploys: SESSION_COMMAND,
  "doc-edit": SESSION_COMMAND,
  "doc-read": SESSION_COMMAND,
  "edit-ask": SESSION_COMMAND,
  "edit-comment": SESSION_COMMAND,
  "edit-message": SESSION_COMMAND,
  "envoy-credential": {
    hostFile: null,
    process: null,
    secret:
      "prints this machine's live Envoy credential, which the tool's answer would carry into the model's context",
    signIn: null,
  },
  follow: SESSION_COMMAND,
  followers: SESSION_COMMAND,
  "handoff-read": SESSION_COMMAND,
  "handoff-write": SESSION_COMMAND,
  inbox: SESSION_COMMAND,
  issue: SESSION_COMMAND,
  "issue blocker add": SESSION_COMMAND,
  "issue blocker remove": SESSION_COMMAND,
  "issue close": LEGION_AGENT_COMMAND,
  "issue-update": SESSION_COMMAND,
  issues: SESSION_COMMAND,
  limits: SESSION_COMMAND,
  login: {
    hostFile:
      "replaces the shared device-login file (AGENT_SECRETS_DEVICE_LOGIN_FILE or ~/.config/legion/device-login.json) with a new sign-in",
    process: null,
    secret: null,
    signIn:
      "replaces the machine's shared device sign-in at the secrets broker for every session on this host",
  },
  "merge-bot-shadow": SESSION_COMMAND,
  "merge-bot-staging": SESSION_COMMAND,
  message: SESSION_COMMAND,
  milestone: SESSION_COMMAND,
  "next-issue": SESSION_COMMAND,
  "open-asks": SESSION_COMMAND,
  "parent-approve": SESSION_COMMAND,
  "plan-approve": SESSION_COMMAND,
  "plan register": LEGION_AGENT_COMMAND,
  plans: SESSION_COMMAND,
  priorities: SESSION_COMMAND,
  project: SESSION_COMMAND,
  projects: SESSION_COMMAND,
  proxy: {
    hostFile: "creates a unix socket on the host at the caller-named --socket path",
    process: "starts the caller-named command as a host process outside Codex's sandbox",
    secret: null,
    signIn: null,
  },
  read: SESSION_COMMAND,
  "reject-suggestion": SESSION_COMMAND,
  related: SESSION_COMMAND,
  "reopen-comment": SESSION_COMMAND,
  report: SESSION_COMMAND,
  "request-approval": SESSION_COMMAND,
  requirement: SESSION_COMMAND,
  "resolve-ask": SESSION_COMMAND,
  "resolve-comment": SESSION_COMMAND,
  result: {
    ...SESSION_COMMAND,
    refusedOptions: {
      "--project": JOB_RESULT_REASON,
      "--project-file": JOB_RESULT_REASON,
    },
  },
  results: SESSION_COMMAND,
  review: SESSION_COMMAND,
  search: SESSION_COMMAND,
  "send-to-agent": SESSION_COMMAND,
  "spec-form": SESSION_COMMAND,
  "spec-source": SESSION_COMMAND,
  "task start": {
    ...SESSION_COMMAND,
    noExtraArgs: true,
  },
  "task take": LEGION_AGENT_COMMAND,
  steps: SESSION_COMMAND,
  suggest: SESSION_COMMAND,
  unfollow: SESSION_COMMAND,
  whoami: SESSION_COMMAND,
};

export function dispatchCommandAllowed(entry: DispatchToolCommand): boolean {
  return (
    entry.process === null &&
    entry.signIn === null &&
    entry.hostFile === null &&
    entry.secret === null
  );
}

function toolSubcommand(args: readonly string[]): {
  readonly subcommand: string;
  readonly rest: readonly string[];
} {
  const named = commandAt(args);
  if (named !== undefined && named.words > 1) {
    return { subcommand: named.command, rest: args.slice(named.words) };
  }
  const names = Object.values(MULTI_WORD_COMMANDS).map((name) => name.split(" "));
  const group = names.find(
    (words) => words.length > 2 && words.slice(0, -1).every((word, index) => args[index] === word)
  );
  if (group !== undefined) {
    const length = Math.min(group.length, args.length);
    return { subcommand: args.slice(0, length).join(" "), rest: args.slice(length) };
  }
  const pair = Object.keys(DISPATCH_TOOL_COMMANDS).find((name) => {
    const words = name.split(" ");
    return words.length === 2 && words.every((word, index) => args[index] === word);
  });
  if (pair !== undefined) return { subcommand: pair, rest: args.slice(2) };
  return { subcommand: args.slice(0, 1).join(" "), rest: args.slice(1) };
}

function retiredToolRefusal(name: string): string | undefined {
  const command = retiredCommand(name);
  if (command === undefined) return undefined;
  if (command.method === undefined) return retiredCommandRefusal(command, { sessionId: undefined });
  const refusal = `dispatch ${name} was not called: this command is gone, and a Codex session cannot do its job.`;
  if (command.comment === undefined) return refusal;
  const comment = commandLine("dispatch_comment", { body: command.comment, issue: "DSP-1" });
  return `${refusal} With your own values in it, this comment leaves the text for a reader: ${comment}`;
}

export function dispatchToolRefusal(args: readonly string[]): string | undefined {
  const [first] = args;
  if (first === undefined || first === "--help") return undefined;
  if (first.includes(" ")) {
    return `dispatch: pass each word of the subcommand as a separate element instead of ${JSON.stringify(first)}`;
  }
  const retired = retiredToolRefusal(first);
  if (retired !== undefined) return retired;
  const { subcommand, rest } = toolSubcommand(args);
  const entry = Object.hasOwn(DISPATCH_TOOL_COMMANDS, subcommand)
    ? DISPATCH_TOOL_COMMANDS[subcommand]
    : undefined;
  if (entry === undefined) {
    if (subcommand === "start-task") {
      return "dispatch: start-task is no longer available; use dispatch task start";
    }
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not supported by Codex's dispatch tool. dispatch --help lists CLI commands, not this tool's allowed list; proxy and login require a terminal`;
  }
  const reasons = [entry.process, entry.signIn, entry.hostFile, entry.secret].filter(
    (reason): reason is string => reason !== null
  );
  if (reasons.length > 0) {
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not allowed through Codex's dispatch tool because it ${reasons.join("; and it ")}`;
  }
  if (entry.noExtraArgs === true && rest.length > 0) {
    return `dispatch: ${subcommand} does not accept extra arguments`;
  }
  if (entry.refusedOptions !== undefined) {
    for (const token of rest) {
      if (!token.startsWith("--")) continue;
      const eq = token.indexOf("=");
      const flag = eq === -1 ? token : token.slice(0, eq);
      const reason = Object.hasOwn(entry.refusedOptions, flag)
        ? entry.refusedOptions[flag]
        : undefined;
      if (reason !== undefined) {
        return `dispatch: ${subcommand} ${flag} is not allowed through Codex's dispatch tool because ${reason}`;
      }
    }
  }
  return undefined;
}

export function runDispatchCommand(
  script: string,
  args: readonly string[],
  stdin: string,
  options: { readonly cwd: string; readonly env: Record<string, string> }
): Promise<{ readonly code: number; readonly output: string }> {
  return new Promise((done) => {
    const child = spawn(
      process.execPath,
      ["--no-env-file", "--config=/dev/null", script, ...args],
      {
        cwd: options.cwd,
        env: options.env,
        stdio: ["pipe", "pipe", "pipe"],
      }
    );
    let output = "";
    const take = (chunk: Buffer): void => {
      output += chunk.toString();
    };
    child.stdout.on("data", take);
    child.stderr.on("data", take);
    const timer = setTimeout(() => child.kill("SIGKILL"), DISPATCH_TOOL_TIMEOUT_MS);
    child.on("error", (error) => {
      clearTimeout(timer);
      done({ code: 2, output: `dispatch: could not run ${script}: ${error.message}\n` });
    });
    child.on("close", (code, signal) => {
      clearTimeout(timer);
      done({
        code: code ?? 2,
        output: signal === null ? output : `${output}dispatch: stopped by ${signal}\n`,
      });
    });
    child.stdin.on("error", () => undefined);
    child.stdin.end(stdin);
  });
}
