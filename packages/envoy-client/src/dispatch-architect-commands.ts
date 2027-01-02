import { createHash, randomUUID } from "node:crypto";
import {
  PlanTaskArchiveSchema,
  PlanTaskCancellationSchema,
  PlanTaskTransferSchema,
  VerifiedCloseRecordSchema,
  type VerifiedCloseRequest,
  VerifiedCloseStateSchema,
} from "@legion/contracts/dispatch-api-v2";
import { STEP_TASK_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import {
  ARCHITECT_COMMANDS,
  ISSUE_CLOSE_COMMAND,
  PLAN_REGISTER_COMMAND,
  TASK_TAKE_COMMAND,
} from "./dispatch-architect-command-list";
import { resolveIssueDocumentId } from "./dispatch-commands/document-targets";
import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { dispatchAnswered, failedWrite, withAccount } from "./dispatch-commands/failures";
import type { DispatchClient, RouteAnswer } from "./dispatch-http";
import { messageFor } from "./errors";

const TRIES = 3;
const OID_NAMESPACE = "6ba7b812-9dad-11d1-80b4-00c04fd430c8";

type ArchitectCommand = (typeof ARCHITECT_COMMANDS)[number]["name"];
type Flags = Readonly<Record<string, string>>;
type Lists = Readonly<Record<string, unknown>>;

export interface ArchitectCommandIo {
  stdout(text: string): void;
  stderr(text: string): void;
  dispatch(): Promise<DispatchClient | { readonly problem: string }>;
}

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
};

const wholeId = /* @__PURE__ */ lazySchema("architectDocumentId", () => z.uuid());

const planLists = /* @__PURE__ */ lazySchema("architectPlanLists", () =>
  z.object({
    cancellations: z.array(PlanTaskCancellationSchema.strict()),
    transfers: z.array(PlanTaskTransferSchema.strict()),
    archives: z.array(PlanTaskArchiveSchema.strict()),
  })
);

const planRecord = /* @__PURE__ */ lazySchema("architectPlanRecord", () =>
  z.object({
    id: z.uuid(),
    generation: z.number().int().positive(),
    plan_group: z.string().optional(),
    artifact_id: z.string().nullable(),
    version: z.number().int().nullable(),
    tasks: z
      .array(
        z.object({
          id: z.string(),
          block_id: z.string().optional(),
          role: z.string().optional(),
          agent: z.string().optional(),
          model: z.string().optional(),
          needs: z.array(z.string()).nullable(),
        })
      )
      .nullable(),
  })
);

const workflow = /* @__PURE__ */ lazySchema("architectWorkflow", () =>
  z.object({ plan: planRecord.nullable() })
);

const taskGrant = /* @__PURE__ */ lazySchema("architectTaskGrant", () =>
  z.object({ task: z.string(), attempt: z.string() })
);

type PlanRecord = z.output<typeof planRecord>;

interface Accounts {
  readonly perhaps: string;
  readonly undone: string;
}

export function architectCommand(argv: readonly string[]): ArchitectCommand | undefined {
  return ARCHITECT_COMMANDS.find(({ name }) =>
    name.split(" ").every((word, index) => argv[index] === word)
  )?.name;
}

export async function runArchitectCommand(
  command: ArchitectCommand,
  argv: readonly string[],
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
  const lists = command === PLAN_REGISTER_COMMAND ? givenLists(flags, problems) : {};
  if (problems.length > 0) {
    io.stderr(
      `${problems.map((problem) => `dispatch ${command}: ${problem}\n`).join("")}Run dispatch ${command} --help.\n`
    );
    return USAGE;
  }
  if (dryRun) {
    io.stdout(`${JSON.stringify(requestOf(command, flags, lists), null, 2)}\n`);
    return OK;
  }
  try {
    const dispatch = await io.dispatch();
    if ("problem" in dispatch) {
      io.stderr(`${dispatch.problem}\n`);
      return REFUSED;
    }
    io.stdout(`${await done(command, dispatch, flags, lists)}\n`);
    return OK;
  } catch (error) {
    io.stderr(`dispatch ${command}: ${messageFor(error)}\n`);
    return REFUSED;
  }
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

function givenLists(flags: Flags, problems: string[]): Lists {
  if (flags["version"] !== undefined && !/^[1-9][0-9]*$/.test(flags["version"])) {
    problems.push("--version is a whole number from 1");
  }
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
    const parsed = planLists.shape[name].safeParse(given);
    if (parsed.success) lists[name] = parsed.data;
    else problems.push(`--${name}: ${z.prettifyError(parsed.error)}`);
  }
  return lists;
}

interface AnswerSchema<T> {
  safeParse(
    value: unknown
  ): { readonly success: true; readonly data: T } | { readonly success: false };
}

interface ArchitectRequest {
  readonly method: "POST" | "PUT";
  readonly path: string;
  readonly body: Readonly<Record<string, unknown>>;
}

function requestOf(command: ArchitectCommand, flags: Flags, lists: Lists): ArchitectRequest {
  const { issue = "", document = "", version, task = "", reason } = flags;
  switch (command) {
    case PLAN_REGISTER_COMMAND: {
      const named = wholeId.safeParse(document).success;
      return {
        method: "PUT",
        path: `${issuePath(issue)}/plans/<ID of the registered plan, or of the issue's first>`,
        body: {
          generation: "<that of the registered plan, or 1>",
          plan_group: '<that of the registered plan, or "owner">',
          ...planBody(named ? document : `<ID of ${document}>`, Number(version), lists),
        },
      };
    }
    case TASK_TAKE_COMMAND:
      return {
        method: "POST",
        path: takePath(issue, namesById(task) ? `<key of ${task}>` : encodeURIComponent(task)),
        body: { request_id: "<new UUID>" },
      };
    case ISSUE_CLOSE_COMMAND:
      return {
        method: "POST",
        path: `${issuePath(issue)}/close`,
        body: {
          request_id: "<new UUID>",
          expected_revision: `<revision of ${issue}>`,
          comment: reason,
        },
      };
  }
}

async function done(
  command: ArchitectCommand,
  dispatch: DispatchClient,
  flags: Flags,
  lists: Lists
): Promise<string> {
  const { issue = "", document = "", version, task = "", reason = "" } = flags;
  switch (command) {
    case PLAN_REGISTER_COMMAND:
      return await registerPlan(dispatch, issue, document, Number(version), lists);
    case TASK_TAKE_COMMAND:
      return await takeTask(dispatch, issue, task);
    case ISSUE_CLOSE_COMMAND:
      return await closeIssue(dispatch, issue, reason);
  }
}

async function registerPlan(
  dispatch: DispatchClient,
  issue: string,
  document: string,
  version: number,
  lists: Lists
): Promise<string> {
  const artifact = wholeId.safeParse(document).success
    ? document.toLowerCase()
    : await resolveIssueDocumentId(dispatch, issue, document);
  const named = `version ${version} of the plan of ${issue}`;
  const perhaps = `${named} may be registered. Run the command again: it changes nothing where the version is registered`;
  let held = await registeredPlan(dispatch, issue);
  for (let attempt = 1; attempt <= TRIES; attempt++) {
    const written = await writePlan(dispatch, issue, held, planBody(artifact, version, lists), {
      perhaps,
      undone: `${named} is not registered`,
    });
    if (written.artifact_id !== artifact || written.version !== version) {
      throw new Error(
        `${named} is not registered. Version ${written.version} of document ${written.artifact_id} stays the plan, because a plan takes only a higher version number, also from another document. Write the plan as a version above ${written.version} and register that one.`
      );
    }
    let selected: PlanRecord | null;
    try {
      selected = await registeredPlan(dispatch, issue);
    } catch (error) {
      throw withAccount(error, perhaps);
    }
    if (selected?.id === written.id) return registeredText(issue, written, held);
    held = selected;
  }
  throw new Error(
    `${named} is not registered: Dispatch selected another plan of ${issue} during each of ${TRIES} tries. Run the command again.`
  );
}

async function writePlan(
  dispatch: DispatchClient,
  issue: string,
  held: PlanRecord | null,
  body: ReturnType<typeof planBody>,
  told: Accounts
): Promise<PlanRecord> {
  const put = async (fields: object) => {
    const request: ArchitectRequest = {
      method: "PUT",
      path: `${issuePath(issue)}/plans/${held?.id ?? firstPlanId(issue)}`,
      body: {
        generation: held?.generation ?? 1,
        plan_group: held === null ? "owner" : held.plan_group,
        ...fields,
      },
    };
    return await write(dispatch, request, planRecord, told);
  };
  try {
    return await put(body);
  } catch (error) {
    const { source, artifact_id, version, tasks: _, tasks_from_document: __, ...lists } = body;
    if (!refusedInput(error) || held?.artifact_id !== artifact_id || Object.keys(lists).length > 0)
      throw error;
    if (held.version === version) return held;
    try {
      const previous_version = held.version;
      return await put({ source, artifact_id, version, tasks: [], previous_version });
    } catch (refused) {
      throw refusedInput(refused) ? error : refused;
    }
  }
}

function refusedInput(error: unknown): boolean {
  return dispatchAnswered(error, 400) && error.code === "PLAN_INPUT";
}

function registeredText(issue: string, written: PlanRecord, before: PlanRecord | null): string {
  const tasks = written.tasks ?? [];
  const had = new Set(
    before?.id === written.id ? (before.tasks ?? []).map((task) => task.block_id) : []
  );
  const plan = {
    version: written.version,
    added: tasks.filter((task) => !had.has(task.block_id)).map((task) => task.id),
    tasks: tasks.map(({ id, role, agent, model, needs }) => ({
      id,
      role,
      agent,
      model,
      needs: needs ?? [],
    })),
  };
  return `Version ${written.version} of the plan of ${issue} is registered.\n${JSON.stringify(plan, null, 2)}`;
}

async function registeredPlan(dispatch: DispatchClient, issue: string): Promise<PlanRecord | null> {
  const answer = await dispatch.readRoute(`${issuePath(issue)}/workflow`);
  return readAnswer(workflow, answer, `the registered plan of ${issue} is not known`).plan;
}

function namesById(task: string): boolean {
  return STEP_TASK_PATTERN.test(task);
}

async function taskKey(dispatch: DispatchClient, issue: string, task: string): Promise<string> {
  if (!namesById(task)) return task;
  const plan = await registeredPlan(dispatch, issue);
  return plan?.tasks?.find(({ id }) => id === task)?.block_id || task;
}

async function takeTask(dispatch: DispatchClient, issue: string, task: string): Promise<string> {
  const named = `the task ${task} of ${issue}`;
  const request: ArchitectRequest = {
    method: "POST",
    path: takePath(issue, encodeURIComponent(await taskKey(dispatch, issue, task))),
    body: { request_id: randomUUID() },
  };
  const taken = await write(dispatch, request, taskGrant, {
    perhaps: `your team may have ${named}. Run the command again: it changes nothing where your team has the task`,
    undone: `your team did not get ${named}`,
  });
  return `Your team has the task ${taken.task} of ${issue} now, in attempt ${taken.attempt}. The Legion daemon starts it. If it cannot, it gives the task back and sends you the reason as a message. The task and its result stay on ${issue}.`;
}

async function closeIssue(
  dispatch: DispatchClient,
  issue: string,
  comment: string
): Promise<string> {
  const path = `${issuePath(issue)}/close`;
  const undone = `${issue} was not closed`;
  const closedAlready = `${issue} was closed already. This command changed nothing and posted no comment.`;
  const perhaps = `${issue} may be closed. Run the command again: it changes nothing where the issue is closed`;
  for (let attempt = 1; ; attempt++) {
    const read = await dispatch.readRoute(path);
    const { state, revision } = readAnswer(VerifiedCloseStateSchema, read, undone);
    if (state === "closed") return closedAlready;
    const body = {
      request_id: randomUUID(),
      expected_revision: revision,
      comment,
    } satisfies VerifiedCloseRequest;
    try {
      const request: ArchitectRequest = { method: "POST", path, body };
      const closed = await write(dispatch, request, VerifiedCloseRecordSchema, { perhaps, undone });
      return closed.outcome === "already_closed"
        ? closedAlready
        : `${issue} is closed as verified. Your words are a comment on it.`;
    } catch (error) {
      const moved = dispatchAnswered(error, 409) && error.code === "CLOSE_REVISION_STALE";
      if (!moved || attempt === TRIES) throw error;
    }
  }
}

async function write<T>(
  dispatch: DispatchClient,
  request: ArchitectRequest,
  schema: AnswerSchema<T>,
  told: Accounts
): Promise<T> {
  let answer: RouteAnswer;
  try {
    answer = await dispatch.sendRoute(request.method, request.path, JSON.stringify(request.body));
  } catch (error) {
    throw failedWrite(error, told.perhaps, told.undone);
  }
  return readAnswer(schema, answer, told.perhaps);
}

function planBody(artifact: string, version: number, lists: Lists) {
  return {
    source: "owner",
    artifact_id: artifact,
    version,
    tasks: null,
    tasks_from_document: true,
    ...lists,
  };
}

function issuePath(issue: string): string {
  return `/api/v2/issues/${encodeURIComponent(issue)}`;
}

function takePath(issue: string, task: string): string {
  return `${issuePath(issue)}/tasks/${task}/take`;
}

function firstPlanId(issue: string): string {
  return nameId(nameId(OID_NAMESPACE, "legion-plan-record"), `${issue}/1`);
}

function nameId(namespace: string, name: string): string {
  const bytes = createHash("sha1")
    .update(Buffer.from(namespace.replaceAll("-", ""), "hex"))
    .update(name)
    .digest();
  bytes.writeUInt8((bytes.readUInt8(6) & 0x0f) | 0x50, 6);
  bytes.writeUInt8((bytes.readUInt8(8) & 0x3f) | 0x80, 8);
  const hex = bytes.toString("hex", 0, 16);
  return [
    hex.slice(0, 8),
    hex.slice(8, 12),
    hex.slice(12, 16),
    hex.slice(16, 20),
    hex.slice(20),
  ].join("-");
}

function readAnswer<T>(schema: AnswerSchema<T>, answer: RouteAnswer, account: string): T {
  const parsed = schema.safeParse("payload" in answer ? answer.payload : undefined);
  if (parsed.success) return parsed.data;
  throw new Error(`this command cannot read Dispatch's answer; ${account}.`);
}
