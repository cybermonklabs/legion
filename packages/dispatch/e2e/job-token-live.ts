import { randomUUID } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { baseUrl, createProject } from "./api";
import { dispatchEntry } from "./dispatch-cli";
import { harnessPorts } from "./harness-ports";

const project = "EXAMPLE";
const otherProject = "OPS";
const jobAccount = "system:serviceaccount:example-ns:example-job";
const jobSession = "example-job-session";
const workflowService =
  "example-org/example-repo/.github/workflows/example-job.yaml@refs/heads/main";
const workflowAudience = "legion-broker-github";
const person = "ada@example.com";
const personSession = "example-worker-session";
const RUN_DEADLINE_MS = 60_000;

function required(name: string, from: string): string {
  const value = (process.env[name] ?? "").trim();
  if (value === "") throw new Error(`${name} is required: ${from}`);
  return value;
}

function actionsRequestUrl(issuerLog: string, tokenFile: string): string {
  const prefix = `dev-oidc-issuer: ${tokenFile} holds the request token of `;
  for (const line of readFileSync(issuerLog, "utf-8").split("\n")) {
    const url = line.startsWith(prefix) ? /\(request URL (\S+)\)$/.exec(line)?.[1] : undefined;
    if (url !== undefined) return url;
  }
  throw new Error(`${issuerLog} names no request URL for ${tokenFile}`);
}

interface Ran {
  readonly exit: number;
  readonly body: string;
  readonly code: string;
}

async function dispatchApi(
  brokerUrl: string,
  identity: Readonly<Record<string, string>>,
  args: readonly string[],
  stdin?: string
): Promise<Ran> {
  const kept: Record<string, string> = {};
  for (const name of ["PATH", "HOME", "TMPDIR"]) {
    const value = process.env[name];
    if (value !== undefined) kept[name] = value;
  }
  const child = Bun.spawn([process.execPath, dispatchEntry, "api", ...args], {
    env: {
      ...kept,
      DISPATCH_URL: baseUrl,
      AGENT_SECRETS_URL: brokerUrl,
      PERSON_SIGNIN_TRADE: "off",
      ...identity,
    },
    stdin: stdin === undefined ? "ignore" : Buffer.from(stdin),
    stdout: "pipe",
    stderr: "pipe",
    timeout: RUN_DEADLINE_MS,
  });
  const [body, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const refused = /^([A-Z][A-Z0-9_]*): /.exec(body)?.[1];
  const said = (body.trim() || stderr.trim()).split("\n").at(-1) ?? "";
  return { body, code: exit === 0 ? "-" : (refused ?? `(${said})`), exit };
}

let mismatches = 0;

function report(what: string, ok: boolean, got: string, wanted: string): void {
  if (!ok) mismatches++;
  console.log(`${ok ? "ok  " : "FAIL"} ${what}: ${got} (want ${wanted})`);
}

function parsed(text: string): Record<string, unknown> {
  try {
    const value: unknown = JSON.parse(text);
    return typeof value === "object" && value !== null && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : {};
  } catch {
    return {};
  }
}

function whoami(
  what: string,
  ran: Ran,
  want: { owner: string | null; service?: string | null; session?: string; project?: string }
): void {
  const answer = parsed(ran.body);
  const fields = ["owner", "service", "session", "project"] as const;
  const ok =
    ran.exit === 0 &&
    answer.kind === "agent" &&
    fields.every((field) => want[field] === undefined || answer[field] === want[field]);
  report(
    `${what} GET /api/v1/whoami`,
    ok,
    `exit ${ran.exit} ${ran.code}, ${fields.map((field) => `${field} ${String(answer[field])}`).join(", ")}`,
    `exit 0 -, ${fields
      .filter((field) => want[field] !== undefined)
      .map((field) => `${field} ${String(want[field])}`)
      .join(", ")}`
  );
}

async function main(work: string): Promise<void> {
  if (process.env.PLAYWRIGHT_BASE_URL) {
    throw new Error(
      "unset PLAYWRIGHT_BASE_URL: this script drives the harness `bun run dispatch:local` started"
    );
  }
  const { dispatch } = harnessPorts();
  if (dispatch.port === 0) {
    throw new Error(
      `${dispatch.variable} is required: the port \`bun run dispatch:local\` prints for it`
    );
  }
  const brokerUrl = required("AGENT_SECRETS_URL", "the broker dev-broker.sh's banner exports");
  const brokerDir = required("DEV_BROKER_DIR", "the workdir dev-broker.sh's banner exports");
  const requestTokenFile = join(brokerDir, "actions-request-token");
  const requestUrl = actionsRequestUrl(join(brokerDir, "issuer.log"), requestTokenFile);
  const requestToken = readFileSync(requestTokenFile, "utf-8").trim();

  await createProject({ key: project, name: "Example" });
  console.log(`seeded ${project}`);

  const control = {
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: join(brokerDir, "exchange-token"),
    DISPATCH_SESSION_ID: personSession,
  };

  const pod = {
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: join(brokerDir, "job-token"),
  };
  whoami("[job pod]", await dispatchApi(brokerUrl, pod, ["--path", "/api/v1/whoami"]), {
    owner: null,
    service: jobAccount,
    session: jobSession,
    project,
  });
  const spec = "# Spec\n\nFiled by job-token-live.ts.";
  const created = await dispatchApi(
    brokerUrl,
    pod,
    ["--method", "POST", "--path", "/api/v1/issues", "--body-file", "-"],
    JSON.stringify({ project, spec, title: `Filed by a job pod in ${project}` })
  );
  const key = parsed(created.body).key;
  report(
    `[job pod] POST /api/v1/issues (${project}, body on standard input)`,
    created.exit === 0 && typeof key === "string",
    `exit ${created.exit} ${created.code}, key ${String(key)}`,
    "exit 0 -, a key"
  );
  if (typeof key !== "string") throw new Error(`the job pod created no issue: ${created.body}`);

  const listed = await dispatchApi(brokerUrl, pod, ["--path", `/api/v2/issues/${key}/events`]);
  let events: unknown;
  try {
    events = (JSON.parse(listed.body) as { items?: unknown } | null)?.items;
  } catch {
    events = undefined;
  }
  const creation = (Array.isArray(events) ? events : [])
    .map((event) => event as { type?: unknown; actor?: Record<string, unknown> })
    .find((event) => event.type === "issue.created");
  const actor = creation?.actor ?? {};
  report(
    `[job pod] GET /api/v2/issues/${key}/events`,
    listed.exit === 0 &&
      actor.kind === "session" &&
      actor.id === jobSession &&
      actor.service === jobAccount &&
      actor.owner === undefined,
    `exit ${listed.exit} ${listed.code}, issue.created by ${String(actor.kind)}:${String(actor.id)}, service ${String(actor.service)}, owner ${actor.owner === undefined ? "none" : String(actor.owner)}`,
    `exit 0 -, issue.created by session:${jobSession}, service ${jobAccount}, owner none`
  );

  const elsewhere = await dispatchApi(
    brokerUrl,
    pod,
    ["--method", "POST", "--path", "/api/v1/issues", "--body-file", "-"],
    JSON.stringify({ project: otherProject, spec, title: `Filed by a job pod in ${otherProject}` })
  );
  const personElsewhere = await dispatchApi(
    brokerUrl,
    control,
    ["--method", "POST", "--path", "/api/v1/issues", "--body-file", "-"],
    JSON.stringify({
      project: otherProject,
      spec,
      title: `Filed by the example entry in ${otherProject}`,
    })
  );
  report(
    `[job pod] POST /api/v1/issues (${otherProject}, body on standard input)`,
    elsewhere.exit === personElsewhere.exit && elsewhere.code === personElsewhere.code,
    `exit ${elsewhere.exit} ${elsewhere.code}`,
    `the person entry's: exit ${personElsewhere.exit} ${personElsewhere.code}`
  );

  const workflow = {
    AGENT_SECRETS_MACHINE_IDENTITY: "github-actions",
    ACTIONS_ID_TOKEN_REQUEST_URL: requestUrl,
    ACTIONS_ID_TOKEN_REQUEST_TOKEN: requestToken,
    AGENT_SECRETS_MACHINE_AUDIENCE: workflowAudience,
  };
  const commentFile = join(work, "comment.json");
  writeFileSync(
    commentFile,
    JSON.stringify({ body: `Written by job-token-live.ts, run ${randomUUID()}.` })
  );
  const commented = await dispatchApi(brokerUrl, workflow, [
    "--method",
    "POST",
    "--path",
    `/api/v1/issues/${key}/comments`,
    "--body-file",
    commentFile,
  ]);
  report(
    `[job workflow] POST /api/v1/issues/${key}/comments (body from a file)`,
    commented.exit === 0,
    `exit ${commented.exit} ${commented.code}`,
    "exit 0 -"
  );
  whoami("[job workflow]", await dispatchApi(brokerUrl, workflow, ["--path", "/api/v1/whoami"]), {
    owner: null,
    service: workflowService,
  });

  whoami("[person entry]", await dispatchApi(brokerUrl, control, ["--path", "/api/v1/whoami"]), {
    owner: person,
  });
}

let exitCode = 0;
const work = mkdtempSync(join(tmpdir(), "job-token-live-"));
try {
  await main(work);
  if (mismatches > 0) {
    console.error(`job-token-live: ${mismatches} answer(s) were not the ones wanted`);
    exitCode = 1;
  }
} catch (error) {
  console.error(`job-token-live failed: ${error instanceof Error ? error.message : String(error)}`);
  exitCode = 1;
} finally {
  rmSync(work, { force: true, recursive: true });
}
process.exit(exitCode);
