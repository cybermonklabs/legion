/** `bun e2e/__tests__/restricted-sweep-stack.ts`, from packages/dispatch: one stack of the e2e
 *  harness (`e2e/harness-pool.ts`, whose Dispatch server `e2e/run-server.sh` starts) on the
 *  prebuilt server DISPATCH_E2E_SERVER_BIN names, seeded with the fixture the sight gate's tests
 *  build (`sightFixtureOn`, packages/envoy/internal/dispatch/api/sight_test.go), and
 *  `e2e/acceptance/restricted-sweep.sh` and `e2e/acceptance/anonymous-census.sh` run against it.
 *  It prints one JSON line, what each run answered (`StackRuns`), and stops the stack however it
 *  ends. `restricted-sweep.test.ts` runs it and judges each run.
 *
 *  The fixture: SEEN, public, whose access list names `restricted`, a restricted member; HIDDEN,
 *  private, owned by alice, whose list names `control`, a full member; EMPTY, which holds nothing;
 *  and `outsider`, a full member neither list names. Each of SEEN and HIDDEN holds an issue with a
 *  spec, a project document, an ask, a comment and a message on its issue; HIDDEN's issue holds a
 *  check result and a plan; HIDDEN holds a child of SEEN's issue and SEEN an issue HIDDEN's blocks.
 *  HIDDEN's session acted in HIDDEN alone, for alice: alice's direct message to it, a broadcast
 *  naming it, its reply to that message, a file of its conversation and a comment on that file.
 *  Each viewer the sweep runs as has a session of their own in SEEN, which their live control
 *  writes to. `control` is the sweep's full member: its cookie, and a personal token it mints.
 *
 *  Every write goes through the server's routes as a person or an agent makes it, before HIDDEN
 *  turns private, as the sight fixture writes it, but those no route on this tree writes, each
 *  written as its writer writes it: HIDDEN's owner, by the server's own `project-owner`
 *  (access.SetOwner); a person's member kind, a project's visibility and access list
 *  (access.SetVisibility, access.AddPrincipal) and a comment on a conversation's file
 *  (ARTIFACT_AGENT_OWNED), by SQL; and a session's projects and its person
 *  (events.queueSessionProject, access.TieSession), which the server records only for a session
 *  a broker-issued token proved, where this stack's agents hold the shared bearer. The SQL writes
 *  the rows the gate reads and the notice those writers send (store.AnnounceAccessChange), and no
 *  project.access_changed event: no run reads one.
 *
 *  The runs: the sweep of HIDDEN in one process as `restricted` and as `outsider`; the sweep of
 *  EMPTY as `restricted`; the sweep of HIDDEN split, as the outside acceptance runs it, into
 *  fills, a writer and a runner with `restricted`'s cookie alone; and the census of the stack's
 *  mounts (`mounted-paths` of the same server) and public rows. */

import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { startStacks, stopStacks } from "../harness-pool";
import { sqlAt } from "../psql";

export const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** The projects of the fixture, as `sightFixtureOn` names them. */
const seen = "SEEN";
const hidden = "HIDDEN";
export const empty = "EMPTY";

const alice = "alice@example.com";
const control = "control@example.com";
const outsider = "outsider@example.com";
const restricted = "restricted@example.com";

/** The agent bearer `e2e/run-server.sh` pins. */
const sharedToken = "e2e-token";

/** Session ids as Envoy names a session. */
const hiddenSession = "5e55107a-0c0a-4f00-8b2c-7a26e7000001";
const restrictedSession = "5e55107a-0c0a-4f00-8b2c-7a26e7000002";
const outsiderSession = "5e55107a-0c0a-4f00-8b2c-7a26e7000003";

/** The shortest live window a runner reads: the sweep refuses a shorter one, naming its floor. */
const runnerLiveSeconds = 45;

/** What one run of a script answered. */
export interface ScriptRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

/** The split, as the outside acceptance runs it: fills as the full member, then a runner with the
 *  viewer's cookie alone beside a writer, which is stopped once the runner ends. A runner and a
 *  writer run only where the fills were written. */
export interface SplitRuns {
  readonly fills: ScriptRun;
  readonly runner?: ScriptRun;
  readonly writer?: ScriptRun;
}

/** What the child prints: each GET row the stack's own route indexes list (`GET <path>`), and
 *  each run. */
export interface StackRuns {
  readonly getRows: readonly string[];
  readonly restricted: ScriptRun;
  readonly outsiderFull: ScriptRun;
  readonly empty: ScriptRun;
  readonly split: SplitRuns;
  readonly census: ScriptRun;
}

function isScriptRun(value: unknown): value is ScriptRun {
  return (
    typeof value === "object" &&
    value !== null &&
    "code" in value &&
    typeof value.code === "number" &&
    "stdout" in value &&
    typeof value.stdout === "string" &&
    "stderr" in value &&
    typeof value.stderr === "string"
  );
}

function isSplitRuns(value: unknown): value is SplitRuns {
  if (typeof value !== "object" || value === null) return false;
  if (!("fills" in value) || !isScriptRun(value.fills)) return false;
  return (
    (!("runner" in value) || isScriptRun(value.runner)) &&
    (!("writer" in value) || isScriptRun(value.writer))
  );
}

/** `line`, the last line the child printed, read back as `StackRuns`, or undefined where it is
 *  not that: no JSON, or JSON of another shape. */
export function printedRuns(line: string): StackRuns | undefined {
  let read: unknown;
  try {
    read = JSON.parse(line);
  } catch {
    return undefined;
  }
  if (typeof read !== "object" || read === null) return undefined;
  const runs = read as Record<string, unknown>;
  const { getRows } = runs;
  return Array.isArray(getRows) &&
    getRows.every((row) => typeof row === "string") &&
    ["restricted", "outsiderFull", "empty", "census"].every((name) => isScriptRun(runs[name])) &&
    isSplitRuns(runs.split)
    ? (read as StackRuns)
    : undefined;
}

/** A UTC instant to the whole second, as the writer stamps a write and the runner its window. */
const utcSecond = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$/;

/** The writer's delivered writes, of what it printed (`writerOut`), that fall strictly inside a
 *  runner's live window `w0 w1`, as the acceptance's tailnet leg joins them: each a whole line
 *  whose two times are UTC seconds with W0 < began <= ended < W1. Those times compare as text only
 *  in that one shape, so a line or a window of another counts nothing, and a write that ended
 *  before it began, which only a clock stepped back prints, counts for no window. */
export function writesInside(writerOut: string, w0: string, w1: string): string[] {
  if (!utcSecond.test(w0) || !utcSecond.test(w1)) return [];
  return writerOut
    .split("\n")
    .filter((line) => /^write \S+ \S+ [0-9a-f-]{36} [0-9a-f-]{36} delivered$/.test(line))
    .filter((line) => {
      const [, began = "", ended = ""] = line.split(" ");
      return (
        utcSecond.test(began) && utcSecond.test(ended) && w0 < began && began <= ended && ended < w1
      );
    });
}

type Credential = { readonly cookie: string } | { readonly bearer: string };

/** One request to `origin` as `credential`: a person's cookie with the origin's Origin, as the
 *  dashboard sends it, or a bearer. It refuses any status but `want`, naming what was sent. */
async function send(
  origin: string,
  credential: Credential,
  method: string,
  path: string,
  want: number,
  body?: unknown
): Promise<unknown> {
  const headers: Record<string, string> =
    "cookie" in credential
      ? { Cookie: credential.cookie, Origin: origin }
      : { Authorization: `Bearer ${credential.bearer}` };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(`${origin}${path}`, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers,
    method,
  });
  const text = await response.text();
  if (response.status !== want) {
    throw new Error(`${method} ${path} answered ${response.status}, want ${want}: ${text}`);
  }
  return text === "" ? undefined : JSON.parse(text);
}

/** The string `answer` holds at `path`, a chain of member names, or a throw naming what answered:
 *  a seed that reads an id from an answer of another shape would write against nothing. */
function field(answer: unknown, what: string, ...path: string[]): string {
  let value: unknown = answer;
  for (const name of path) {
    value =
      typeof value === "object" && value !== null && name in value
        ? (value as Record<string, unknown>)[name]
        : undefined;
  }
  if (typeof value !== "string" || value === "") {
    throw new Error(`${what} answered no ${path.join(".")}: ${JSON.stringify(answer)}`);
  }
  return value;
}

/** Puts `body` at a fake's fixture route, as its own tests seed it. */
async function fixture(port: string, path: string, body: unknown): Promise<void> {
  const response = await fetch(`http://127.0.0.1:${port}${path}`, {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!response.ok) {
    throw new Error(`PUT ${path} of the fake on ${port} answered ${response.status}`);
  }
}

/** The session cookie the dev sign-in route mints for `login`. */
async function signIn(origin: string, login: string): Promise<string> {
  const response = await fetch(`${origin}/auth/_dev/signin?login=${encodeURIComponent(login)}`, {
    redirect: "manual",
  });
  const cookie = response.headers
    .getSetCookie()
    .map((line) => line.split(";")[0] ?? "")
    .find((pair) => pair.startsWith("dsession="));
  if (cookie === undefined) {
    throw new Error(
      `the dev sign-in of ${login} answered ${response.status} with no session cookie`
    );
  }
  return cookie;
}

/** The variable `name` of `env`; it throws, naming it, where `env` carries none, rather than
 *  address a port, a database or a binary nobody named. */
function variable(env: Readonly<Record<string, string | undefined>>, name: string): string {
  const value = env[name];
  if (value === undefined || value === "") throw new Error(`no ${name} is set`);
  return value;
}

/** Runs `argv` to its end in `env` alone, and answers its stdout, or throws naming it and its
 *  output unless it exits 0. */
function run(argv: readonly string[], env: Record<string, string>, what: string): string {
  const done = Bun.spawnSync([...argv], { env, stderr: "pipe", stdout: "pipe" });
  if (done.exitCode !== 0) {
    throw new Error(
      `${what}: ${argv.join(" ")} exited ${done.exitCode}: ${done.stderr.toString()}${done.stdout.toString()}`
    );
  }
  return done.stdout.toString();
}

/** One project of the fixture with an object of each kind the gate resolves a project from, as
 *  `seedProject` writes them. */
interface SeededProject {
  readonly issue: string;
  readonly document: string;
}

async function seedProject(
  origin: string,
  asAlice: Credential,
  key: string,
  name: string
): Promise<SeededProject> {
  await send(origin, asAlice, "POST", "/api/v1/projects", 201, { key, name });
  const issue = field(
    await send(origin, asAlice, "POST", "/api/v1/issues", 201, {
      project: key,
      title: `${name} work`,
      spec: "# Spec\n\nA passage.",
    }),
    `the issue of ${key}`,
    "key"
  );
  const document = field(
    await send(origin, asAlice, "POST", `/api/v1/projects/${key}/artifacts`, 201, {
      name: "notes.md",
      content: "# Notes\n\nA project document.",
    }),
    `the document of ${key}`,
    "artifact",
    "id"
  );
  await send(origin, asAlice, "POST", `/api/v1/issues/${issue}/asks`, 201, {
    question: `Which way for ${key}?`,
  });
  await send(origin, asAlice, "POST", `/api/v1/issues/${issue}/comments`, 201, {
    body: `A remark on ${key}.`,
  });
  await send(origin, asAlice, "POST", `/api/v1/issues/${issue}/messages`, 201, {
    body: `A note on ${key}.`,
  });
  return { document, issue };
}

/** What a sweep is run with: each viewer's cookie, `control`'s cookie and personal token, and
 *  HIDDEN's session's conversation file as `<session id>/<slug>`. */
interface Credentials {
  readonly restricted: string;
  readonly outsider: string;
  readonly fullCookie: string;
  readonly fullToken: string;
  readonly conversationFile: string;
  readonly hiddenIssue: string;
}

/** Writes the fixture through the stack's server at `origin` and into its database, and makes
 *  HIDDEN private last, as `sightFixtureOn` does, so every agent's write is made while the shared
 *  bearer may make it. `server` is the stack's own `envoy-dispatch`. */
async function seed(
  origin: string,
  env: Readonly<Record<string, string | undefined>>,
  server: string
): Promise<Credentials> {
  const database = variable(env, "DATABASE_URL");
  const envoy = variable(env, "FAKE_ENVOY_PORT");
  await sqlAt(database, [
    `insert into people (email, member_kind) values ('${restricted}', 'restricted')
      on conflict (email) do update set member_kind = excluded.member_kind`,
  ]);
  const asAlice = { cookie: await signIn(origin, alice) };
  const fullCookie = await signIn(origin, control);
  const outsiderCookie = await signIn(origin, outsider);
  const restrictedCookie = await signIn(origin, restricted);
  const agent = { bearer: sharedToken };
  const asSession = (id: string) => ({ kind: "session", id });

  const seenProject = await seedProject(origin, asAlice, seen, "Seen");
  const hiddenProject = await seedProject(origin, asAlice, hidden, "Hidden");
  await send(origin, asAlice, "POST", "/api/v1/projects", 201, { key: empty, name: "Empty" });
  const hiddenIssue = hiddenProject.issue;

  await send(origin, asAlice, "POST", `/api/v1/issues/${hiddenIssue}/artifacts`, 201, {
    name: "verification.md",
    content:
      ':::check{#k1 surface="cli" run="go test ./..." negative_control="Break it and watch it fail."}\n' +
      "The server records a result against a check.\n:::\n",
  });
  await send(origin, agent, "POST", `/api/v1/issues/${hiddenIssue}/results`, 201, {
    check: "k1",
    role: "implementer",
    verdict: "pass",
    commit: "1111111111111111111111111111111111111111",
    negative_control: "Broke what the check proves and the run failed.",
    actor: asSession(hiddenSession),
  });
  await send(origin, agent, "POST", `/api/v1/issues/${hiddenIssue}/handoffs/plan`, 201, {
    body: JSON.stringify({ plan: "the hidden reef" }),
    actor: asSession(hiddenSession),
  });
  await send(origin, asAlice, "POST", "/api/v1/issues", 201, {
    project: hidden,
    title: "A HIDDEN child",
    parent: seenProject.issue,
    force: true,
  });
  await send(origin, asAlice, "POST", "/api/v1/issues", 201, {
    project: seen,
    title: "Waiting on another",
    blocked_by: [hiddenIssue],
    force: true,
  });
  // What the sweep's lookup reads of HIDDEN beyond the sight fixture, so that each route whose
  // path names such an object is filled: a session of HIDDEN's among its authors, a repository
  // only HIDDEN's issue resolves to, a priority the issue advances, a delivery run of that
  // repository, a lens on the issue, and a definition `control` asked for in HIDDEN's document.
  await send(origin, agent, "POST", `/api/v1/issues/${hiddenIssue}/comments`, 201, {
    body: "A remark of HIDDEN's session.",
    actor: asSession(hiddenSession),
  });
  const repository = "acme/hidden-repo";
  await fixture(variable(env, "FAKE_GITHUB_PORT"), "/__fixture/repos", {
    [repository]: {
      contents: "read",
      installation_id: 71,
      pulls: {
        "1": {
          head_sha: "1111111111111111111111111111111111111111",
          state: "open",
          title: `The change of ${hiddenIssue}`,
        },
      },
    },
  });
  await send(origin, asAlice, "PATCH", `/api/v1/issues/${hiddenIssue}`, 200, { repo: repository });
  await send(origin, asAlice, "POST", "/api/v1/priorities", 201, {
    id: "hidden-work",
    title: "The hidden work",
  });
  await send(origin, asAlice, "PATCH", `/api/v1/issues/${hiddenIssue}`, 200, {
    advances: ["hidden-work"],
  });
  await send(origin, asAlice, "PUT", "/api/v1/settings/delivery", 200, {
    deploy_repo: repository,
    deploy_workflow_path: ".github/workflows/deploy.yml",
    production_job_names: ["release"],
    pr_checks_workflow_path: ".github/workflows/ci.yml",
    population_authors: ["octocat"],
  });
  // The delivery reconcile writes these from GitHub, which this stack never reaches.
  await sqlAt(database, [
    "insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key) " +
      `values ('${repository}', 7, 'The change of ${hiddenIssue}', 'https://github.com/${repository}/pull/7', ` +
      `'octocat', now() - interval '3 hours', now() - interval '1 hour', '${hiddenIssue}')`,
    "insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, " +
      `completed_at, conclusion, url, head_branch, event) values ('${repository}', 900, 'deploy', ` +
      "'1111111111111111111111111111111111111111', now() - interval '50 minutes', now() - interval '50 minutes', " +
      "now() - interval '50 minutes', now() - interval '45 minutes', 'success', " +
      `'https://github.com/${repository}/actions/runs/900', 'main', 'push')`,
    "insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion) values " +
      `('${repository}', 900, 'release', now() - interval '50 minutes', now() - interval '46 minutes', 'success')`,
  ]);
  await send(origin, asAlice, "POST", `/api/v1/issues/${hiddenIssue}/lenses`, 201, {
    on: `dispatch://${hiddenIssue}`,
    kind: "trade-off",
    findings: ["One store is the boring choice."],
  });
  await send(origin, { cookie: fullCookie }, "POST", "/api/v1/definitions", 201, {
    document: hiddenProject.document,
    words: ["project document"],
  });

  // The sessions as the Envoy listener lists them, live, so a direct message and a broadcast to
  // one are delivered and a viewer's live control reaches their own.
  const capabilities = ["aside", "btw", "steer"];
  await fixture(envoy, "/__fixture/sessions", [
    { session_id: hiddenSession, title: "Works on HIDDEN", capabilities },
    { session_id: restrictedSession, title: "Works on SEEN for restricted", capabilities },
    { session_id: outsiderSession, title: "Works on SEEN for outsider", capabilities },
  ]);
  const direct = field(
    await send(origin, asAlice, "POST", `/api/v1/agents/${hiddenSession}/messages`, 201, {
      body: "A direct message from alice to HIDDEN's session.",
      delivery: "btw",
    }),
    "alice's direct message",
    "id"
  );
  await send(origin, asAlice, "POST", "/api/v1/broadcasts", 201, {
    body: "A broadcast to HIDDEN's session.",
    delivery: "btw",
    session_ids: [hiddenSession],
  });
  await send(origin, agent, "POST", `/api/v1/messages/${direct}/reply`, 201, {
    attempt: 1,
    body: "HIDDEN's session answers alice.",
    actor: asSession(hiddenSession),
  });
  const form = new FormData();
  form.append("name", "hidden-shot.png");
  form.append("actor", JSON.stringify(asSession(hiddenSession)));
  form.append(
    "file",
    new Blob([Buffer.from("\x89PNG\r\n\x1a\nrestricted-sweep")], { type: "image/png" }),
    "hidden-shot.png"
  );
  const uploaded = await fetch(`${origin}/api/v1/agents/${hiddenSession}/artifacts`, {
    body: form,
    headers: { Authorization: `Bearer ${sharedToken}` },
    method: "POST",
  });
  const file: unknown = await uploaded.json();
  if (uploaded.status !== 201) {
    throw new Error(`the conversation file answered ${uploaded.status}: ${JSON.stringify(file)}`);
  }
  const fileId = field(file, "the conversation file", "artifact", "id");
  const slug = field(file, "the conversation file", "artifact", "slug");
  // Each viewer's own session wrote in SEEN, so the viewer sees it and their live control's direct
  // message to it reaches their feed.
  for (const session of [restrictedSession, outsiderSession]) {
    await send(origin, agent, "POST", `/api/v1/issues/${seenProject.issue}/comments`, 201, {
      body: "A remark of a viewer's own session.",
      actor: asSession(session),
    });
  }
  const minted = await send(
    origin,
    { cookie: fullCookie },
    "POST",
    "/api/v1/me/agent-tokens",
    201,
    {
      name: "restricted-sweep",
    }
  );
  const fullToken = field(minted, "control's token mint", "token");

  await sqlAt(database, [
    `insert into comments (id, artifact_id, author, body) values (gen_random_uuid(), '${fileId}',
      '{"kind":"user","id":"${alice}"}', 'A remark on HIDDEN''s session''s file.')`,
    `insert into session_projects (session_id, project_key) values
      ('${hiddenSession}', '${hidden}'), ('${restrictedSession}', '${seen}'),
      ('${outsiderSession}', '${seen}')`,
    "insert into session_projects_filled default values",
    `insert into session_owners (session_id, login) values ('${hiddenSession}', '${alice}'),
      ('${restrictedSession}', '${restricted}'), ('${outsiderSession}', '${outsider}')`,
  ]);
  run(
    [server, "project-owner", hidden, alice],
    { DATABASE_URL: database, HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
    "HIDDEN's owner"
  );
  const by = JSON.stringify({ kind: "user", id: alice });
  // One transaction, as each of the access package's writes is one, whose notice its listeners
  // hear once it commits.
  await sqlAt(database, [
    `update projects set visibility = 'private' where key = '${hidden}';
     insert into project_access (project_key, principal_kind, principal, added_by) values
       ('${seen}', 'person', '${restricted}', '${by}'), ('${hidden}', 'person', '${control}', '${by}');
     select pg_notify('dispatch_access_changed', '')`,
  ]);
  return {
    conversationFile: `${hiddenSession}/${slug}`,
    fullCookie,
    fullToken,
    hiddenIssue,
    outsider: outsiderCookie,
    restricted: restrictedCookie,
  };
}

/** Copies what `stream` carries into `chunks` and on to this process's stderr, each line under
 *  `label`: a run the test's bound stops mid-way leaves its last lines in the failure. */
async function tee(
  stream: ReadableStream<Uint8Array>,
  label: string,
  chunks: string[]
): Promise<void> {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let partial = "";
  for (let read = await reader.read(); !read.done; read = await reader.read()) {
    const text = decoder.decode(read.value, { stream: true });
    chunks.push(text);
    const lines = (partial + text).split("\n");
    partial = lines.pop() ?? "";
    for (const line of lines) process.stderr.write(`${label}: ${line}\n`);
  }
  const rest = decoder.decode();
  chunks.push(rest);
  if (partial + rest !== "") process.stderr.write(`${label}: ${partial}${rest}\n`);
}

/** One run of `script` from packages/dispatch, in an environment of `inputs` alone beside PATH,
 *  HOME and TMPDIR; an input set undefined is left out. `stop`, once it resolves, stops the run as
 *  a driver stops a writer: SIGTERM to its exact process. */
async function runScript(
  label: string,
  argv: readonly string[],
  inputs: Readonly<Record<string, string | undefined>>,
  stop?: Promise<void>
): Promise<ScriptRun> {
  const env: Record<string, string> = {
    HOME: process.env.HOME ?? "",
    PATH: process.env.PATH ?? "",
    TMPDIR: tmpdir(),
  };
  for (const [name, value] of Object.entries(inputs)) if (value !== undefined) env[name] = value;
  const child = Bun.spawn([...argv], {
    cwd: dispatchPackage,
    env,
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
  });
  void stop?.then(() => child.kill("SIGTERM"));
  const out: string[] = [];
  const err: string[] = [];
  const [code] = await Promise.all([
    child.exited,
    tee(child.stdout, `${label} stdout`, out),
    tee(child.stderr, `${label} stderr`, err),
  ]);
  return { code, stderr: err.join(""), stdout: out.join("") };
}

const sweep = ["bash", "e2e/acceptance/restricted-sweep.sh"] as const;

/** One run of the sweep of `project` as the viewer `cookie` signs in, with `session` their own,
 *  in one process, unpaced, with a 5 s live window. */
function oneRun(
  label: string,
  origin: string,
  project: string,
  writeIssue: string,
  viewer: { readonly cookie: string; readonly session: string },
  credentials: Credentials
): Promise<ScriptRun> {
  return runScript(label, sweep, {
    SWEEP_ORIGIN: origin,
    SWEEP_PROJECT: project,
    SWEEP_WRITE_ISSUE: writeIssue,
    SWEEP_FULL_TOKEN: credentials.fullToken,
    SWEEP_FULL_COOKIE: credentials.fullCookie,
    SWEEP_VIEWER_COOKIE: viewer.cookie,
    SWEEP_VIEWER_SESSION: viewer.session,
    SWEEP_CONVERSATION_FILE: credentials.conversationFile,
    SWEEP_LIVE_SECONDS: "5",
    SWEEP_PACE_SECONDS: "0",
  });
}

/** The split of HIDDEN as `restricted`, as `SplitRuns` says: the fills, written under `scratch`,
 *  then the writer, writing every second from the fills, and the runner, which holds no full
 *  member's credential; the writer is stopped once the runner ends. */
async function split(
  origin: string,
  credentials: Credentials,
  scratch: string
): Promise<SplitRuns> {
  const file = join(scratch, "fills.tsv");
  const fills = await runScript("split fills", sweep, {
    SWEEP_MODE: "fills",
    SWEEP_ORIGIN: origin,
    SWEEP_PROJECT: hidden,
    SWEEP_VIEWER: restricted,
    SWEEP_FULL_TOKEN: credentials.fullToken,
    SWEEP_FULL_COOKIE: credentials.fullCookie,
    SWEEP_CONVERSATION_FILE: credentials.conversationFile,
    SWEEP_FILLS_FILE: file,
    SWEEP_PACE_SECONDS: "0",
  });
  if (fills.code !== 0) return { fills };
  const runnerDone = Promise.withResolvers<void>();
  const writer = runScript(
    "split writer",
    sweep,
    {
      SWEEP_MODE: "writer",
      SWEEP_ORIGIN: origin,
      SWEEP_PROJECT: hidden,
      SWEEP_WRITE_ISSUE: credentials.hiddenIssue,
      SWEEP_FULL_TOKEN: credentials.fullToken,
      SWEEP_FULL_COOKIE: credentials.fullCookie,
      SWEEP_FILLS_FILE: file,
      SWEEP_WRITE_SECONDS: "600",
      SWEEP_WRITE_EVERY: "1",
      SWEEP_PACE_SECONDS: "0",
    },
    runnerDone.promise
  );
  try {
    const runner = await runScript("split runner", sweep, {
      SWEEP_ORIGIN: origin,
      SWEEP_PROJECT: hidden,
      SWEEP_VIEWER_COOKIE: credentials.restricted,
      SWEEP_VIEWER_SESSION: restrictedSession,
      SWEEP_FILLS_FILE: file,
      SWEEP_LIVE_SECONDS: String(runnerLiveSeconds),
      SWEEP_PACE_SECONDS: "0",
    });
    runnerDone.resolve();
    return { fills, runner, writer: await writer };
  } finally {
    runnerDone.resolve();
  }
}

/** `GET <path>` of each GET row the stack's route indexes list: GET /api/v1's `routes` and GET
 *  /api/v2's `items`, which answer every row unasked for a page. */
async function indexGetRows(origin: string): Promise<string[]> {
  const rows: string[] = [];
  for (const [path, member] of [
    ["/api/v1", "routes"],
    ["/api/v2", "items"],
  ] as const) {
    const answer = await send(origin, { bearer: sharedToken }, "GET", path, 200);
    const listed =
      typeof answer === "object" && answer !== null && member in answer
        ? (answer as Record<string, unknown>)[member]
        : undefined;
    if (!Array.isArray(listed) || listed.length === 0) {
      throw new Error(`GET ${path} answered no ${member}: ${JSON.stringify(answer).slice(0, 300)}`);
    }
    for (const row of listed) {
      const method = typeof row === "object" && row !== null ? row.method : undefined;
      const routePath = typeof row === "object" && row !== null ? row.path : undefined;
      if (typeof method !== "string" || typeof routePath !== "string") {
        throw new Error(`GET ${path} lists a row of another shape: ${JSON.stringify(row)}`);
      }
      if (method === "GET") rows.push(`GET ${routePath}`);
    }
  }
  return rows;
}

if (import.meta.main) {
  const server = variable(process.env, "DISPATCH_E2E_SERVER_BIN");
  const scratch = mkdtempSync(join(tmpdir(), "restricted-sweep-stack-"));
  try {
    const [stack] = await startStacks(1);
    try {
      if (stack === undefined) throw new Error("the harness started no stack");
      const origin = `http://127.0.0.1:${variable(stack.env, "DISPATCH_E2E_PORT")}`;
      const credentials = await seed(origin, stack.env, server);
      const mounted = join(scratch, "mounted-paths.json");
      writeFileSync(
        mounted,
        run(
          [server, "mounted-paths"],
          { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
          "the server's mounted paths"
        )
      );
      const runs: StackRuns = {
        getRows: await indexGetRows(origin),
        restricted: await oneRun(
          "restricted",
          origin,
          hidden,
          credentials.hiddenIssue,
          { cookie: credentials.restricted, session: restrictedSession },
          credentials
        ),
        outsiderFull: await oneRun(
          "outsider-full",
          origin,
          hidden,
          credentials.hiddenIssue,
          { cookie: credentials.outsider, session: outsiderSession },
          credentials
        ),
        empty: await oneRun(
          "empty",
          origin,
          empty,
          `${empty}-1`,
          { cookie: credentials.restricted, session: restrictedSession },
          credentials
        ),
        split: await split(origin, credentials, scratch),
        census: await runScript("census", ["bash", "e2e/acceptance/anonymous-census.sh", origin], {
          CENSUS_MOUNTED_PATHS: mounted,
        }),
      };
      console.log(JSON.stringify(runs));
    } finally {
      await stopStacks(false);
    }
  } finally {
    rmSync(scratch, { force: true, recursive: true });
  }
}
