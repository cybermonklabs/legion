import type { DpopKey } from "@legion/cipher-client/dpop";
import { processKey } from "@legion/cipher-client/environment";
import {
  LegionEmptyResponse,
  LegionErrorResponse,
  LegionPlanRegisterRequest,
  LegionPlanRegisterResponse,
  LegionTaskTakeResponse,
} from "@legion/contracts/legion-api";
import { z } from "zod";
import {
  ARCHITECT_COMMANDS,
  GOAL_COMMAND,
  ISSUE_CLOSE_COMMAND,
  PLAN_REGISTER_COMMAND,
  TASK_TAKE_COMMAND,
} from "./dispatch-architect-command-list";
import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { GOAL_PATH, GOAL_QUERY, goalText } from "./dispatch-goal-command";
import type { RouteAnswer } from "./dispatch-http";
import { messageFor } from "./errors";
import { OMITTED_PARTS } from "./goal-context";

const DAEMON_URL = "LEGION_DAEMON_URL";
const ISSUE = "LEGION_ISSUE";
const ANSWER_MS = 45_000;
const RESTART_MS = 50_000;
const RETRY_MS = 2_000;

type ArchitectCommand = (typeof ARCHITECT_COMMANDS)[number]["name"];
type Environment = Readonly<Record<string, string | undefined>>;
type Flags = Readonly<Record<string, string>>;

export interface ArchitectCommandIo {
  stdout(text: string): void;
  stderr(text: string): void;
  documentId(issue: string, reference: string): Promise<string>;
  dispatch(): Promise<{ readRoute(path: string): Promise<RouteAnswer> }>;
  readonly fetchImpl?:
    | ((...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>)
    | undefined;
  readonly sleep?: (ms: number) => Promise<void>;
  readonly now?: () => number;
}

interface DaemonRequest {
  readonly method: "GET" | "POST";
  readonly path: string;
  readonly body?: Readonly<Record<string, unknown>>;
}

class NotDone extends Error {}

const FLAGS: Readonly<
  Record<
    ArchitectCommand,
    { readonly required: readonly string[]; readonly optional: readonly string[] }
  >
> = {
  [PLAN_REGISTER_COMMAND]: {
    required: ["issue", "document", "version"],
    optional: ["cancellations", "transfers", "archives"],
  },
  [TASK_TAKE_COMMAND]: { required: ["issue", "task"], optional: [] },
  [ISSUE_CLOSE_COMMAND]: { required: ["issue", "reason"], optional: [] },
  [GOAL_COMMAND]: { required: [], optional: ["part", "after"] },
};

export function architectCommand(argv: readonly string[]): ArchitectCommand | undefined {
  return ARCHITECT_COMMANDS.find(({ name }) =>
    name.split(" ").every((word, index) => argv[index] === word)
  )?.name;
}

export async function runArchitectCommand(
  command: ArchitectCommand,
  argv: readonly string[],
  env: Environment,
  io: ArchitectCommandIo
): Promise<number> {
  const rest = argv.slice(command.split(" ").length);
  if (rest.includes("--help")) {
    io.stdout(`${ARCHITECT_COMMANDS.find(({ name }) => name === command)?.help()}\n`);
    return OK;
  }
  const dryRun = rest.includes("--dry-run");
  const { flags, problems } = readFlags(
    command,
    rest.filter((arg) => arg !== "--dry-run")
  );
  const lists = command === PLAN_REGISTER_COMMAND ? planLists(flags, problems) : {};
  const part = OMITTED_PARTS.find((known) => known === flags["part"]);
  if ("part" in flags && part === undefined) {
    problems.push(`--part is ${OMITTED_PARTS.slice(0, -1).join(", ")} or ${OMITTED_PARTS.at(-1)}`);
  }
  if ("after" in flags && !("part" in flags)) problems.push("--after needs --part");
  if (problems.length > 0) {
    io.stderr(
      `${problems.map((problem) => `dispatch ${command}: ${problem}\n`).join("")}Run dispatch ${command} --help.\n`
    );
    return USAGE;
  }
  try {
    if (dryRun) {
      io.stdout(
        `${JSON.stringify(requestOf(command, flags, flags["document"] ?? "", lists), null, 2)}\n`
      );
      return OK;
    }
    const signer = await daemonSigner(env);
    if (command === GOAL_COMMAND) {
      const root = env[ISSUE]?.trim() ?? "";
      if (root === "")
        throw new NotDone(
          `${ISSUE} is not set. Only an agent that Legion started can run this command.`
        );
      const text = await goalText({
        root,
        part,
        after: flags["after"],
        daemon: signer,
        dispatch: () => io.dispatch(),
        fetchImpl: io.fetchImpl ?? fetch,
        sleep: io.sleep ?? pause,
        now: io.now ?? Date.now,
      });
      if (text !== "") io.stdout(`${text}\n`);
      return OK;
    }
    const documentId = await documentIdOf(flags, io);
    const answer = await askDaemon(signer, requestOf(command, flags, documentId, lists), flags, io);
    io.stdout(`${answerText(command, flags, answer)}\n`);
    return OK;
  } catch (error) {
    io.stderr(`dispatch ${command}: ${messageFor(error)}\n`);
    return REFUSED;
  }
}

async function documentIdOf(flags: Flags, io: ArchitectCommandIo): Promise<string> {
  const { issue = "", document = "" } = flags;
  if (document === "" || LegionPlanRegisterRequest.shape.artifactId.safeParse(document).success) {
    return document;
  }
  return await io.documentId(issue, document);
}

function readFlags(
  command: ArchitectCommand,
  argv: readonly string[]
): { readonly flags: Flags; readonly problems: string[] } {
  const { required, optional } = FLAGS[command];
  const flags: Record<string, string> = {};
  const problems: string[] = [];
  for (let index = 0; index < argv.length; index++) {
    const arg = argv[index] ?? "";
    const [, name, , inline] = /^--([a-z]+)(=([\s\S]*))?$/.exec(arg) ?? [];
    if (name === undefined || !(required.includes(name) || optional.includes(name))) {
      problems.push(
        arg.startsWith("--") ? `unknown flag ${arg.split("=")[0]}` : `unexpected argument ${arg}`
      );
      continue;
    }
    const next = argv[index + 1];
    const separate = inline === undefined && next !== undefined && !next.startsWith("--");
    if (separate) index++;
    const value = separate ? next : inline;
    if (name in flags) problems.push(`--${name} is given twice`);
    else if (value === undefined || value.trim() === "") problems.push(`--${name} needs a value`);
    else flags[name] = value;
  }
  for (const name of required) {
    if (!(name in flags) && !problems.some((problem) => problem.startsWith(`--${name} `))) {
      problems.push(`--${name} is required`);
    }
  }
  return { flags, problems };
}

function planLists(flags: Flags, problems: string[]): Readonly<Record<string, unknown>> {
  if (flags["version"] !== undefined && !/^[1-9][0-9]*$/.test(flags["version"])) {
    problems.push("--version is a whole number from 1");
  }
  const shape = LegionPlanRegisterRequest.shape;
  const lists: Record<string, unknown> = {};
  for (const name of ["cancellations", "transfers", "archives"] as const) {
    const text = flags[name];
    if (text === undefined) continue;
    let given: unknown;
    try {
      given = JSON.parse(text);
    } catch {
      problems.push(`--${name} is not JSON`);
      continue;
    }
    const parsed = shape[name].safeParse(given);
    if (parsed.success) lists[name] = parsed.data;
    else problems.push(`--${name}: ${z.prettifyError(parsed.error)}`);
  }
  return lists;
}

function requestOf(
  command: ArchitectCommand,
  flags: Flags,
  documentId: string,
  lists: Readonly<Record<string, unknown>>
): DaemonRequest {
  const { issue } = flags;
  switch (command) {
    case PLAN_REGISTER_COMMAND:
      return {
        method: "POST",
        path: "/legion/v1/plans/register",
        body: { issue, artifactId: documentId, version: Number(flags["version"]), ...lists },
      };
    case TASK_TAKE_COMMAND:
      return {
        method: "POST",
        path: "/legion/v1/tasks/take",
        body: { issue, task: flags["task"] },
      };
    case ISSUE_CLOSE_COMMAND:
      return {
        method: "POST",
        path: "/legion/v1/roots/close",
        body: { issue, reason: flags["reason"] },
      };
    case GOAL_COMMAND:
      return { method: "GET", path: `${GOAL_PATH}${GOAL_QUERY}` };
  }
}

interface DaemonSigner {
  readonly base: string;
  readonly key: DpopKey;
}

async function daemonSigner(env: Environment): Promise<DaemonSigner> {
  const base = env[DAEMON_URL]?.trim() ?? "";
  if (base === "") {
    throw new NotDone(
      `${DAEMON_URL} is not set. Only an agent that Legion started can run this command.`
    );
  }
  if (!/^https?:\/\//.test(base) || !URL.canParse(base)) {
    throw new NotDone(`${DAEMON_URL} is not an http or https URL.`);
  }
  try {
    return { base, key: await processKey(env) };
  } catch (error) {
    throw new NotDone(
      `no key signs the request: ${messageFor(error)}. Only an agent that Legion started can run this command.`
    );
  }
}

async function askDaemon(
  { base, key }: DaemonSigner,
  request: DaemonRequest,
  flags: Flags,
  io: ArchitectCommandIo
): Promise<unknown> {
  const fetchImpl = io.fetchImpl ?? fetch;
  const now = io.now ?? Date.now;
  const sleep = io.sleep ?? pause;
  const url = new URL(request.path, base).href;
  const deadline = now() + RESTART_MS;
  const uncertain = (error: unknown) =>
    new NotDone(
      `the Legion daemon gave no answer: ${messageFor(error)}. It may have done it. Read ${flags["issue"]} in Dispatch before you run the command again.`
    );
  let nonce: string | undefined;
  let late = "did not answer in time";
  for (;;) {
    const proof = await key.proof({ method: request.method, url, ...(nonce && { nonce }) });
    if (now() >= deadline) {
      throw new NotDone(
        `the Legion daemon ${late}. Nothing was done. Run the command again later.`
      );
    }
    let response: Response;
    try {
      response = await fetchImpl(url, {
        method: request.method,
        redirect: "error",
        signal: AbortSignal.timeout(ANSWER_MS),
        headers: {
          DPoP: proof,
          "Content-Type": "application/json",
        },
        body: JSON.stringify(request.body),
      });
    } catch (error) {
      if (!neverSent(error)) throw uncertain(error);
      await sleep(Math.max(0, Math.min(RETRY_MS, deadline - now())));
      late = `takes no connection: ${messageFor(error)}`;
      continue;
    }
    let text: string;
    try {
      text = await response.text();
    } catch (error) {
      throw uncertain(error);
    }
    if (response.status === 200) return jsonOf(text);
    const refusal = LegionErrorResponse.safeParse(jsonOf(text));
    const code = refusal.success ? refusal.data.code : undefined;
    if (response.status === 401 && code === "USE_DPOP_NONCE") {
      const given = response.headers.get("DPoP-Nonce");
      if (given && nonce === undefined) {
        nonce = given;
        continue;
      }
      throw new NotDone(
        "the Legion daemon started again during this command. Nothing was done. Run the command again."
      );
    }
    throw new NotDone(
      refusal.success
        ? `${refusal.data.error}${code === undefined ? "" : ` (${code})`}`
        : `the Legion daemon answered ${response.status} without a reason`
    );
  }
}

function pause(ms: number): Promise<void> {
  return new Promise((done) => setTimeout(done, ms));
}

function neverSent(error: unknown): boolean {
  const codes = [error, error instanceof Error ? error.cause : undefined].map((at) =>
    typeof at === "object" && at !== null && "code" in at ? at.code : undefined
  );
  return codes.some((code) =>
    ["ConnectionRefused", "FailedToOpenSocket", "ECONNREFUSED", "ENOTFOUND", "EAI_AGAIN"].includes(
      String(code)
    )
  );
}

function jsonOf(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

function answerText(command: ArchitectCommand, flags: Flags, answer: unknown): string {
  const issue = flags["issue"] ?? "";
  switch (command) {
    case PLAN_REGISTER_COMMAND: {
      const { plan } = read(LegionPlanRegisterResponse, answer, issue);
      const registered = `Version ${flags["version"]} of the plan of ${issue} is registered.`;
      return plan === undefined ? registered : `${registered}\n${JSON.stringify(plan, null, 2)}`;
    }
    case TASK_TAKE_COMMAND: {
      const taken = read(LegionTaskTakeResponse, answer, issue);
      return `Your team has the task ${taken.task} of ${taken.issue} now, in attempt ${taken.attempt}. The task and its result stay on ${taken.issue}.`;
    }
    case ISSUE_CLOSE_COMMAND:
      read(LegionEmptyResponse, answer, issue);
      return `The request to close ${issue} is saved. Dispatch closes the issue if nothing holds it open. Otherwise you get the reason as a message.`;
  }
}

function read<T>(
  schema: { safeParse(value: unknown): { success: true; data: T } | { success: false } },
  answer: unknown,
  issue: string
): T {
  const parsed = schema.safeParse(answer);
  if (parsed.success) return parsed.data;
  throw new NotDone(
    `the Legion daemon took the request, but this command cannot read its answer. Read ${issue} in Dispatch before you run the command again.`
  );
}
