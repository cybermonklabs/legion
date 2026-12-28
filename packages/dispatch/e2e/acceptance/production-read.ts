import { spawnSync } from "node:child_process";
import { constants } from "node:fs";
import { link, lstat, open, readdir, rename, unlink, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import {
  handedConfigFile,
  sessionConfigFile,
  sessionEnvoySettings,
} from "@legion/envoy-client/session-settings";
import { createEnvoyClient, holderStateOf } from "@legion/envoy-client/transport";
import { databaseAddress, splitDatabaseUrl } from "../pg-url";
import {
  digest,
  maxEvidenceBytes,
  namesFor,
  privateDirectory,
  putJson,
  type Receipt,
  type RegistryEvidence,
  type RegistryPhase,
  type RegistryRead,
  type RegistryRequest,
  type Request,
  readOrigin,
  readPrivateFile,
  readReceipt,
  record,
  registryEvidenceFresh,
  registryPhase,
  registryRead,
  registryRequest,
  registrySql,
  requestFor,
  requestIn,
  requireEvidence,
  scenarioIn,
  schema,
  sqlFor,
  UnknownEvidence,
} from "./production-read-evidence";
import {
  controllerConnectionGuard,
  controllerReadRecipe,
  exportPsqlArgs,
  exportPsqlOptions,
} from "./production-read-fence";
import { productionReadIssue } from "./production-read-issue";
import { type ProductionRoute, productionRouteIn } from "./production-route";

const waitMs = 15 * 60_000;
const callMs = 25_000;
const lastAttempt = 4;
const connectionCooldownMs = 30_000;
const maxArtifactBytes = Math.ceil(maxEvidenceBytes / 3) * 4 + 16_384;

interface Captured {
  receipt: Receipt;
  raw: Buffer;
  artifactSha256: string | null;
  artifactBody?: Buffer;
}
interface Coordination {
  env: NodeJS.ProcessEnv;
  issue: string;
  route: ProductionRoute;
}

async function coordination(origin: string, issue: string): Promise<Coordination> {
  const route = await productionRouteIn(process.env);
  requireEvidence(
    origin === route.origin,
    "the recorded origin does not match the approved production route"
  );
  const env: NodeJS.ProcessEnv = { ...process.env, DISPATCH_URL: route.origin };
  for (const name of [
    "DISPATCH_CHECK_BEARER",
    "DISPATCH_TOKEN",
    "DISPATCH_TOKEN_FILE",
    "DISPATCH_CHECK_REGISTRY_DATABASE_URL",
    "DATABASE_URL",
  ]) {
    delete env[name];
  }
  return { issue, route, env };
}

function remaining(deadline: number) {
  return Math.floor(deadline - performance.now());
}

function callTimeout(deadline: number) {
  const timeout = Math.min(callMs, remaining(deadline));
  requireEvidence(timeout > 0, "the wait deadline left no time for the coordination command");
  return timeout;
}

async function controllerFor(config: Coordination, deadline = Infinity) {
  const env = config.env;
  const host = env.DISPATCH_HOST;
  requireEvidence(
    host === "omp" || host === "claude" || host === "codex",
    "run the production read from a Dispatch session"
  );
  const session =
    host === "claude"
      ? (env.ENVOY_SESSION_ID ?? env.CLAUDE_CODE_SESSION_ID)
      : host === "codex"
        ? env.CODEX_THREAD_ID
        : env.DISPATCH_SESSION_ID;
  requireEvidence(session, "run the production read from a named Dispatch session");
  const file = handedConfigFile(env) ?? sessionConfigFile(host, env);
  const settings = await sessionEnvoySettings(file, env, {
    cwd: process.cwd(),
    nats: false,
    session,
  });
  requireEvidence(
    settings.enabled && settings.credential,
    "the session has no Envoy credential for the production read"
  );
  const envoy = createEnvoyClient({
    baseUrl: settings.url,
    credential: settings.credential,
    fetch,
    retry: false,
    timeoutMs: callTimeout(deadline),
  });
  const roleName = config.route.controller.role;
  const role = await envoy.getRole(roleName).catch(() => {
    throw new UnknownEvidence("could not read the current holder of the approved controller role");
  });
  requireEvidence(
    role.role === roleName &&
      /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/u.test(role.holder) &&
      holderStateOf(role) !== "gone" &&
      role.handed_back !== true,
    "Envoy did not name a current holder of the approved controller role"
  );
  return role.holder;
}

function dispatch(config: Coordination, args: string[], deadline: number) {
  const child = spawnSync("dispatch", args, {
    env: config.env,
    stdio: ["ignore", "pipe", "pipe"],
    timeout: callTimeout(deadline),
    killSignal: "SIGKILL",
    maxBuffer: maxArtifactBytes,
  });
  requireEvidence(
    !child.error && child.status !== null,
    "could not complete the coordination Dispatch command"
  );
  return child;
}

async function send(
  config: Coordination,
  directory: string,
  request: Request | RegistryRequest,
  attempt: number,
  controller: string,
  deadline = Infinity
) {
  const { requestName, requestSlug, requestRef, outputName, outputRef } = namesFor(
    request,
    attempt
  );
  const {
    origin,
    controller: { podAccount },
    database,
  } = config.route;
  const registry = "phase" in request;
  const subject = registry
    ? `the live server registry for ${request.phase}`
    : "the stored safe-delete test documents";
  const query = registry
    ? "the fixed SELECT of live server_processes rows"
    : "the before bound, the unchanged export SELECT, and the after bound";
  const body = `${config.issue}: in the approved controller pod running as ${podAccount}, read ${subject} from the production Dispatch database serving ${request.readOrigin}. Never substitute another database, login or credential.

The query is ${requestRef} (${requestName}, slug ${requestSlug}), stored on ${origin}. Extract the exact SQL file bytes from version 1 into a private file and set read_sql to its absolute path. Use the Bash wrapper in agent-infra legion/references/reads.md, “Dispatch's database”. Run this guard at the top of the wrapper, before the guide's credential setup:

\`\`\`bash
${controllerConnectionGuard(database)}
\`\`\`

Keep the guide's password-file credential setup and cleanup for ${database.login}. Replace its final psql invocation and query here-document with the block below. It checks the whole SQL file's SHA-256 and runs that file once in a read-only psql invocation: ${query}. Save its complete stdout. ${registry ? "" : "Never reconstruct the bounds or reuse another invocation's results."}

\`\`\`bash
${controllerReadRecipe(request.sqlSha256)}
\`\`\`

Upload ${outputName} as a new file on ${config.issue} on ${origin} using dispatch artifact --issue ${config.issue} --name ${outputName} --path <receipt-file>. Do not force or replace a version. The JSON file must have these fields:

${JSON.stringify({ schema, runId: request.runId, readOrigin: request.readOrigin, requestRef, outputRef, sqlSha256: request.sqlSha256 }, null, 2)}

Add psqlStatus from psql_status. Use the complete $d/stdout for stdoutBytes (wc -c), stdoutSha256 (sha256sum), and stdoutBase64 (base64 -w0 into a separate file). Use jq --rawfile to load the base64 file, not a command-line argument. ${registry ? "Set retry to null." : "The decoder uses the same stdout parser as the test stack and reads all three results itself. Set retry to null unless a nonzero psql exit explicitly names the connection limit (connection_limit) or statement timeout (statement_timeout) in $d/stderr."} Upload before the wrapper removes its private directory. Never attach credentials or stderr. The output reference must be ${outputRef}.`;
  const message =
    "phase" in request ? `controller-${request.phase}.txt` : `controller-request-${attempt}.txt`;
  const path = join(directory, message);
  const held = await readPrivateFile(path).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
    return undefined;
  });
  if (held === undefined) await writeFile(path, body, { flag: "wx", mode: 0o600 });
  else
    requireEvidence(
      held.equals(Buffer.from(body)),
      "the saved controller message differs from this request"
    );
  const sent = dispatch(
    config,
    ["send-to-agent", "--session", controller, "--delivery", "btw", "--body-file", path],
    deadline
  );
  requireEvidence(
    sent.status === 0 && sent.stdout.toString("utf8").includes(`to session ${controller};`),
    "the controller message was not accepted for the named session"
  );
}

async function publishSql(
  config: Coordination,
  directory: string,
  request: Request | RegistryRequest,
  sql: string | Buffer,
  attempt: number,
  deadline = Infinity
) {
  const names = namesFor(request, attempt);
  const path = join(directory, names.requestName);
  await writeFile(path, sql, { flag: "wx", mode: 0o600 });
  const uploaded = dispatch(
    config,
    [
      "artifact",
      "--issue",
      config.issue,
      "--name",
      names.requestName,
      "--path",
      path,
      "--summary",
      `SHA-256 ${request.sqlSha256}; database origin ${request.readOrigin}`,
    ],
    deadline
  );
  const stdout = uploaded.stdout.toString("utf8");
  requireEvidence(
    uploaded.status === 0 &&
      stdout.startsWith(`Uploaded ${names.requestName} as version 1,`) &&
      stdout.includes(
        `artifact slug ${names.requestSlug}; ${names.requestRef.replace(/@v1$/u, "")})`
      ),
    "Dispatch did not confirm version 1 of the requested SQL artifact"
  );
}

async function readLocal(request: Request | RegistryRequest, sql: Buffer): Promise<Captured> {
  const url = process.env.DISPATCH_CHECK_DATABASE_URL ?? "";
  const parsed = /^postgres(?:ql)?:\/\/[^/?#]*\/[a-zA-Z0-9_]+(?:\?([^#]*))?$/u.exec(url);
  requireEvidence(parsed, "a local PostgreSQL URL with a database name is required");
  const seen = new Set<string>();
  for (const [key, value] of new URLSearchParams(parsed[1])) {
    requireEvidence(
      !seen.has(key) &&
        ["host", "port", "user", "password", "sslmode"].includes(key) &&
        (key !== "sslmode" || value === "disable"),
      "the test database URL has an unsupported connection parameter"
    );
    seen.add(key);
  }
  const address = databaseAddress(url);
  if ("path" in address) {
    requireEvidence(
      process.env.DATABASE_URL === url && (await lstat(address.path)).isSocket(),
      "the test Unix socket must be the socket in the harness-supplied DATABASE_URL"
    );
  } else {
    requireEvidence(
      address.host === "127.0.0.1" || address.host === "::1",
      "the test database must use a loopback address"
    );
  }
  const clean = splitDatabaseUrl(url);
  const env = Object.fromEntries(
    Object.entries(process.env).filter(
      ([key]) =>
        !key.startsWith("PG") &&
        ![
          "DATABASE_URL",
          "DISPATCH_CHECK_DATABASE_URL",
          "DISPATCH_CHECK_REGISTRY_DATABASE_URL",
          "DISPATCH_CHECK_BEARER",
          "DISPATCH_TOKEN",
          "DISPATCH_TOKEN_FILE",
        ].includes(key)
    )
  );
  const run = spawnSync("psql", [...exportPsqlArgs, "-d", clean.url], {
    env: {
      ...env,
      LC_ALL: "C",
      PGOPTIONS: exportPsqlOptions,
      PGPASSWORD: clean.password,
      PGCONNECT_TIMEOUT: "5",
    },
    stdio: ["pipe", "pipe", "pipe"],
    input: sql,
    timeout: 35_000,
    maxBuffer: maxEvidenceBytes + 4096,
  });
  requireEvidence(!run.error && run.status !== null, "the local PostgreSQL read did not complete");
  const raw = run.status === 0 ? run.stdout : Buffer.alloc(0);
  const { requestRef, outputRef } = namesFor(request, 1);
  return {
    raw,
    artifactSha256: null,
    receipt: {
      schema,
      runId: request.runId,
      readOrigin: request.readOrigin,
      requestRef,
      outputRef,
      sqlSha256: request.sqlSha256,
      psqlStatus: run.status,
      stdoutBytes: raw.length,
      stdoutSha256: digest(raw),
      retry: null,
    },
  };
}

function remoteOutput(
  config: Coordination,
  request: Request | RegistryRequest,
  attempt: number,
  deadline: number
): Captured | undefined {
  const { outputSlug, outputName } = namesFor(request, attempt);
  const response = dispatch(
    config,
    ["doc-read", "--issue", config.issue, "--artifact", outputSlug, "--version", "1"],
    deadline
  );
  if (response.status !== 0) {
    requireEvidence(
      response.stdout.toString("utf8").includes(`document "${outputSlug}" not found by slug`),
      "the coordination Dispatch could not read the specified output artifact"
    );
    return undefined;
  }

  const split = response.stdout.indexOf("\n\n");
  requireEvidence(split >= 0, "the output artifact header is missing or truncated");
  const [fileLine, contentLine, extra] = response.stdout
    .subarray(0, split)
    .toString("utf8")
    .split("\n");
  const prefix = `File ${outputName}: `;
  const length = fileLine?.startsWith(prefix)
    ? /^[^\n]+, version 1, ([0-9,]+) bytes\.$/u.exec(fileLine.slice(prefix.length))
    : null;
  const hash = contentLine?.match(/^Content: sha256:([0-9a-f]{64})$/u)?.[1];
  requireEvidence(
    fileLine?.startsWith(prefix) && length && hash && extra === undefined,
    "the output is not the requested file's verified first version"
  );
  const bytes = Number(length[1]?.replaceAll(",", ""));
  const body = response.stdout.subarray(split + 2, split + 2 + bytes);
  const suffix = response.stdout.subarray(split + 2 + bytes);
  requireEvidence(
    Number.isSafeInteger(bytes) &&
      bytes > 0 &&
      bytes <= maxArtifactBytes &&
      body.length === bytes &&
      (suffix.length === 0 || (suffix.length === 1 && suffix[0] === 10)) &&
      digest(body) === hash,
    "the downloaded output differs from its Dispatch artifact length or digest"
  );
  let envelope: unknown;
  try {
    envelope = JSON.parse(new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(body));
  } catch {
    throw new UnknownEvidence("the controller output is not a complete JSON receipt");
  }
  const receipt = readReceipt(envelope, request, attempt);
  requireEvidence(
    record(envelope) &&
      typeof envelope.stdoutBase64 === "string" &&
      envelope.stdoutBase64.length === Math.ceil(receipt.stdoutBytes / 3) * 4,
    "the controller output does not carry the announced stdout length"
  );
  const raw = Buffer.from(envelope.stdoutBase64, "base64");
  requireEvidence(
    raw.toString("base64") === envelope.stdoutBase64 &&
      raw.length === receipt.stdoutBytes &&
      digest(raw) === receipt.stdoutSha256,
    "the controller's stdout is truncated or does not match its digest"
  );
  return { receipt, raw, artifactSha256: hash, artifactBody: body };
}

interface ReadAttempt {
  id: number;
  send: "publishing" | "unconfirmed" | "confirmed";
  receipt: { evidence: Receipt; artifactSha256: string } | null;
  consumed: boolean;
}

interface Progress {
  binding: string;
  attempts: ReadAttempt[];
  unanswered: number | null;
  resent: boolean;
}

function pendingAttempt(id: number): ReadAttempt {
  return { id, send: "publishing", receipt: null, consumed: false };
}

async function lockProgress(directory: string) {
  const file = await open(
    join(directory, "read-progress.lock"),
    constants.O_RDWR | constants.O_CREAT | constants.O_NOFOLLOW | constants.O_NONBLOCK,
    0o600
  ).catch(() => {
    throw new UnknownEvidence("could not open the private read progress lock");
  });
  try {
    const stat = await file.stat();
    requireEvidence(
      stat.isFile() && (stat.mode & 0o077) === 0 && stat.uid === process.getuid?.(),
      "the read progress lock is not a private regular file owned by this user"
    );
    const conflictExit = 3;
    const result = spawnSync("flock", ["-n", "-E", String(conflictExit), "3"], {
      stdio: ["ignore", "ignore", "ignore", file.fd],
    });
    requireEvidence(result.status !== conflictExit, "another read command holds this request");
    requireEvidence(result.status === 0 && !result.error, "could not lock the read request");
    return file;
  } catch (error) {
    await file.close();
    throw error;
  }
}

async function saveProgress(directory: string, progress: Progress) {
  const pending = join(directory, `read-progress.${crypto.randomUUID()}.json`);
  await putJson(pending, progress);
  await rename(pending, join(directory, "read-progress.json"));
}

async function sendAttempt(
  config: Coordination,
  directory: string,
  request: Request,
  progress: Progress,
  attempt: ReadAttempt,
  controller: string,
  deadline = Infinity
) {
  attempt.send = "unconfirmed";
  await saveProgress(directory, progress);
  try {
    await send(config, directory, request, attempt.id, controller, deadline);
  } catch {
    throw new UnknownEvidence("controller delivery was not confirmed; run production-read-wait.sh");
  }
  attempt.send = "confirmed";
  await saveProgress(directory, progress);
}

async function publishAttempt(
  config: Coordination,
  directory: string,
  request: Request,
  sql: string | Buffer,
  progress: Progress,
  attempt: ReadAttempt,
  controller: string,
  deadline = Infinity
) {
  progress.attempts.push(attempt);
  progress.unanswered = null;
  await saveProgress(directory, progress);
  await publishSql(config, directory, request, sql, attempt.id, deadline);
  await sendAttempt(config, directory, request, progress, attempt, controller, deadline);
}

async function readProgress(
  directory: string,
  request: Request,
  binding: string
): Promise<Progress> {
  const value: unknown = JSON.parse(
    (await readPrivateFile(join(directory, "read-progress.json"))).toString("utf8")
  );
  requireEvidence(
    record(value) &&
      value.binding === binding &&
      Array.isArray(value.attempts) &&
      value.attempts.length > 0 &&
      value.attempts.length <= lastAttempt &&
      typeof value.resent === "boolean",
    "the saved wait state does not belong to this request"
  );
  const attemptCount = value.attempts.length;
  const attempts = value.attempts.map((attempt: unknown, index: number): ReadAttempt => {
    const id = index + 1;
    requireEvidence(
      record(attempt) &&
        attempt.id === id &&
        (attempt.send === "publishing" ||
          attempt.send === "unconfirmed" ||
          attempt.send === "confirmed") &&
        typeof attempt.consumed === "boolean",
      "the saved read attempt is invalid"
    );
    let receipt: ReadAttempt["receipt"] = null;
    if (attempt.receipt !== null) {
      requireEvidence(
        record(attempt.receipt) &&
          typeof attempt.receipt.artifactSha256 === "string" &&
          /^[a-f0-9]{64}$/u.test(attempt.receipt.artifactSha256) &&
          attempt.send !== "publishing",
        "the saved read attempt has an invalid receipt"
      );
      receipt = {
        evidence: readReceipt(attempt.receipt.evidence, request, id),
        artifactSha256: attempt.receipt.artifactSha256,
      };
    }
    requireEvidence(
      !attempt.consumed || (id < attemptCount && receipt && receipt.evidence.retry !== null),
      "a consumed receipt does not match a prior retry"
    );
    return { id, send: attempt.send, receipt, consumed: attempt.consumed };
  });
  const current = attempts[attempts.length - 1];
  requireEvidence(
    !current.consumed &&
      (value.unanswered === null ||
        (value.unanswered === current.id &&
          current.send !== "publishing" &&
          current.receipt === null)),
    "the saved unanswered wait does not match an outstanding attempt"
  );
  return { binding, attempts, unanswered: value.unanswered, resent: value.resent };
}

async function findReply(
  config: Coordination,
  directory: string,
  request: Request,
  progress: Progress,
  deadline = Infinity
) {
  for (const attempt of progress.attempts) {
    if (attempt.consumed || attempt.send === "publishing") continue;
    const output = remoteOutput(config, request, attempt.id, deadline);
    if (attempt.receipt !== null) {
      requireEvidence(
        output?.artifactSha256 === attempt.receipt.artifactSha256,
        "a previously verified controller receipt could not be read again"
      );
    }
    if (output !== undefined) {
      if (attempt.receipt === null) {
        requireEvidence(output.artifactSha256, "the controller receipt lacks an artifact digest");
        attempt.receipt = { evidence: output.receipt, artifactSha256: output.artifactSha256 };
        progress.unanswered = null;
        await saveProgress(directory, progress);
      }
      return { attempt, output };
    }
  }
}

async function waitRemote(
  config: Coordination,
  directory: string,
  request: Request,
  sql: Buffer,
  progress: Progress,
  deadline: number
) {
  const initialAttempt = progress.attempts.length;
  requireEvidence(
    progress.attempts.some((attempt) => !attempt.consumed && attempt.send !== "publishing"),
    "SQL publication was not confirmed; start a new run directory"
  );
  let sawMissing = false;
  while (remaining(deadline) > 0) {
    const reply = await findReply(config, directory, request, progress, deadline);
    if (reply !== undefined) {
      const { output, attempt } = reply;
      const { retry } = output.receipt;
      if (retry === null || progress.attempts.length === lastAttempt) return reply;
      const cooldown = retry === "connection_limit" ? connectionCooldownMs : 0;
      requireEvidence(
        remaining(deadline) > cooldown + 3 * callMs,
        `not enough time to retry ${retry}; run production-read-wait.sh again`
      );
      if (cooldown > 0) await Bun.sleep(cooldown);
      const controller = await controllerFor(config, deadline);
      requireEvidence(
        remaining(deadline) > 2 * callMs,
        `not enough time to retry ${retry}; run production-read-wait.sh again`
      );
      console.error(
        `psql reported ${retry}; requesting another read (${progress.attempts.length} of ${lastAttempt - 1} retries)`
      );
      attempt.consumed = true;
      const next = pendingAttempt(progress.attempts.length + 1);
      await publishAttempt(config, directory, request, sql, progress, next, controller, deadline);
      sawMissing = false;
      continue;
    }
    sawMissing = true;
    const delay = Math.min(5_000, remaining(deadline));
    if (delay > 0) await Bun.sleep(delay);
  }
  requireEvidence(
    progress.attempts.length === initialAttempt,
    "the retry has not had a full wait; run production-read-wait.sh again"
  );
  requireEvidence(sawMissing, "the wait expired without checking the current attempt's output");
  requireEvidence(
    progress.attempts[initialAttempt - 1].send !== "publishing",
    "SQL publication was not confirmed; start a new run directory"
  );
  progress.unanswered = initialAttempt;
  await saveProgress(directory, progress);
  throw new UnknownEvidence("the controller did not answer");
}

const captureTemporary =
  /^(?:stdout|receipt\.json)\.[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\.tmp$/u;

async function removeStaleCaptures(directory: string, outputSlug: string) {
  const prefix = `${outputSlug}.`;
  for (const name of await readdir(directory)) {
    if (!name.startsWith(prefix) || !captureTemporary.test(name.slice(prefix.length))) continue;
    const path = join(directory, name);
    try {
      const file = await lstat(path);
      if (file.isFile() && file.uid === process.getuid?.()) await unlink(path);
    } catch (error) {
      if (!record(error) || error.code !== "ENOENT") throw error;
    }
  }
}

async function saveCaptured(
  directory: string,
  outputSlug: string,
  request: Request,
  captured: Captured,
  attempt: number
) {
  const receipt = readReceipt(captured.receipt, request, attempt);
  const repair = captured.artifactSha256 !== null;
  await saveCapturedFile(directory, outputSlug, "stdout", captured.raw, repair);
  await saveCapturedFile(
    directory,
    outputSlug,
    "receipt.json",
    Buffer.from(
      `${JSON.stringify({ attempt, receipt, artifactSha256: captured.artifactSha256 }, null, 2)}\n`
    ),
    repair
  );
  return receipt;
}

async function saveCapturedFile(
  directory: string,
  outputSlug: string,
  suffix: "stdout" | "receipt.json",
  bytes: Buffer,
  repair: boolean
) {
  const path = join(directory, `${outputSlug}.${suffix}`);
  const saved = await readPrivateFile(path, bytes.length).catch(() => undefined);
  if (saved?.equals(bytes)) return;

  const temporary = `${path}.${crypto.randomUUID()}.tmp`;
  const file = await open(temporary, "wx", 0o600);
  try {
    try {
      await file.writeFile(bytes);
      await file.sync();
    } finally {
      await file.close();
    }
    if (repair) {
      await rename(temporary, path);
      await removeStaleCaptures(directory, outputSlug);
    } else {
      try {
        await link(temporary, path);
      } catch (error) {
        if (!record(error) || error.code !== "EEXIST") throw error;
        const existing = await readPrivateFile(path, bytes.length).catch(() => undefined);
        requireEvidence(existing?.equals(bytes), "the saved test result differs from the new read");
      }
      await unlink(temporary);
    }
  } catch (error) {
    await unlink(temporary).catch(() => undefined);
    throw error;
  }
}

async function collectBeforeResend(
  config: Coordination,
  directory: string,
  request: Request,
  outputSlug: string,
  progress: Progress
) {
  const reply = await findReply(config, directory, request, progress);
  if (reply === undefined) return false;
  const { attempt, output } = reply;
  requireEvidence(
    output.receipt.retry === null || progress.attempts.length === lastAttempt,
    "the controller answered with a retryable error; run production-read-wait.sh again"
  );
  const receipt = await saveCaptured(directory, outputSlug, request, output, attempt.id);
  requireEvidence(receipt.psqlStatus === 0, `psql did not succeed (exit ${receipt.psqlStatus})`);
  return true;
}

export async function readRegistryForPhase(
  runId: string,
  phase: RegistryPhase,
  served: RegistryRead["served"]
): Promise<RegistryEvidence> {
  const mode = process.env.DISPATCH_CHECK_MODE ?? "deployment";
  requireEvidence(
    (mode === "test" || mode === "deployment") &&
      process.env.DISPATCH_CHECK_KUBE_CONTEXT !== "none",
    "registry reads require the test stack or approved deployment mode"
  );
  requireEvidence(
    /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u.test(runId) &&
      registryPhase(phase),
    "the registry query needs a run ID and a known pre-socket phase"
  );
  requireEvidence(
    Number.isSafeInteger(served.version) &&
      Number.isSafeInteger(served.creatable) &&
      served.creatable >= 1 &&
      served.creatable <= served.version,
    "the served manifest pair is invalid"
  );
  const issue = mode === "test" ? null : productionReadIssue;
  const origin = readOrigin(process.env.DISPATCH_URL, mode);
  const directory = await privateDirectory();
  const sql = Buffer.from(registrySql);
  const request = registryRequest(runId, origin, issue, phase);
  let captured: Captured | undefined;
  let requestedAt: number;
  if (issue === null) {
    requestedAt = Date.now();
    captured = await readLocal(request, sql);
  } else {
    requireEvidence(
      process.env.DISPATCH_CHECK_READ_ISSUE === undefined ||
        process.env.DISPATCH_CHECK_READ_ISSUE === issue,
      `the production reader publishes only to ${productionReadIssue}`
    );
    const deadline = performance.now() + 60_000;
    const config = await coordination(origin, issue);
    const controller = await controllerFor(config, deadline);
    await publishSql(config, directory, request, sql, 1, deadline);
    requestedAt = Date.now();
    await send(config, directory, request, 1, controller, deadline);
    while (remaining(deadline) > 0) {
      captured = remoteOutput(config, request, 1, deadline);
      if (captured !== undefined) break;
      await Bun.sleep(Math.min(1_000, remaining(deadline)));
    }
  }
  const capturedAt = Date.now();
  requireEvidence(captured, `the registry read returned no receipt for ${phase}`);
  requireEvidence(
    captured.receipt.psqlStatus === 0,
    `the registry read failed for ${phase} (psql exit ${captured.receipt.psqlStatus})`
  );
  requireEvidence(
    registryEvidenceFresh({ requestedAt, capturedAt }),
    `the ${phase} registry evidence is too old or has invalid timing`
  );
  const snapshot = registryRead(phase, served, captured.raw);
  const { outputSlug } = namesFor(request, 1);
  const evidence = {
    requestedAt,
    capturedAt,
    snapshot,
    receipt: captured.receipt,
    stdoutBase64: captured.raw.toString("base64"),
    artifactSha256: captured.artifactSha256,
    artifactBase64: captured.artifactBody?.toString("base64") ?? null,
  };
  await putJson(join(directory, `${outputSlug}.json`), evidence);
  return evidence;
}

async function main() {
  const deadline = performance.now() + waitMs;
  const [command, ...argv] = process.argv.slice(2);
  if (command === "registry") {
    const [runId, phase, version, creatable, extra] = argv;
    requireEvidence(
      runId !== undefined && registryPhase(phase) && extra === undefined,
      "use production-read.ts registry <run-id> <surface-step> <version> <creatable>"
    );
    console.log(
      JSON.stringify(
        await readRegistryForPhase(runId, phase, {
          version: Number(version),
          creatable: Number(creatable),
        })
      )
    );
    return;
  }
  const resend = command === "request" && argv[0] === "--resend";
  const [arg, extra] = resend ? argv.slice(1) : argv;
  requireEvidence(
    extra === undefined && (command === "request" || command === "wait"),
    "use production-read-request.sh [--resend] [scenario.json] or production-read-wait.sh [output-slug]"
  );
  requireEvidence(
    process.env.DISPATCH_CHECK_KUBE_CONTEXT !== "none",
    "DISPATCH_CHECK_KUBE_CONTEXT=none selects staging; no database read is allowed"
  );
  const mode = process.env.DISPATCH_CHECK_MODE ?? "deployment";
  const issue = mode === "deployment" ? productionReadIssue : undefined;
  requireEvidence(
    issue === undefined ||
      process.env.DISPATCH_CHECK_READ_ISSUE === undefined ||
      process.env.DISPATCH_CHECK_READ_ISSUE === issue,
    `the production reader publishes only to ${productionReadIssue}`
  );
  const directory = await privateDirectory();
  requireEvidence(
    command !== "request" || arg === undefined || resolve(arg) === join(directory, "scenario.json"),
    "the scenario record must be DISPATCH_CHECK_DIR/scenario.json"
  );
  const { scenario, scenarioSha256 } = await scenarioIn(directory);
  requireEvidence(scenario.mode !== "staging", "staging smoke records do not have a database read");
  requireEvidence(
    scenario.mode === mode &&
      scenario.origin === readOrigin(process.env.DISPATCH_URL, scenario.mode),
    "the recorded scenario mode or origin differs from the read environment"
  );
  const config = issue === undefined ? undefined : await coordination(scenario.origin, issue);
  if (command === "request" && !resend) {
    const controller = config === undefined ? undefined : await controllerFor(config);
    const request = requestFor(scenario, scenarioSha256, config?.issue ?? null);
    const sql = sqlFor(scenario);
    const lock = config !== undefined ? await lockProgress(directory) : undefined;
    try {
      await writeFile(join(directory, "doc-updates-read.sql"), sql, { flag: "wx", mode: 0o600 });
      const coordinationOrigin = config?.route.origin ?? null;
      await putJson(join(directory, "read-request.json"), { ...request, coordinationOrigin });
      if (config !== undefined && controller !== undefined) {
        await publishAttempt(
          config,
          directory,
          request,
          sql,
          {
            binding: digest(JSON.stringify({ request, coordinationOrigin })),
            attempts: [],
            unanswered: null,
            resent: false,
          },
          pendingAttempt(1),
          controller
        );
      }
    } finally {
      await lock?.close();
    }
    console.log(namesFor(request, 1).outputSlug);
    return;
  }

  requireEvidence(
    !resend || config !== undefined,
    "only a production controller request can be resent"
  );
  const { request, coordinationOrigin, outputSlug, sql } = await requestIn(
    directory,
    scenario,
    scenarioSha256,
    command === "wait" ? arg : undefined
  );
  requireEvidence(
    request.issue === (config?.issue ?? null) &&
      coordinationOrigin === (config?.route.origin ?? null),
    "the coordination issue or origin changed after the read request"
  );
  const lock = await lockProgress(directory);
  try {
    if (!resend) await removeStaleCaptures(directory, outputSlug);
    if (config === undefined) {
      const receipt = await saveCaptured(
        directory,
        outputSlug,
        request,
        await readLocal(request, sql),
        1
      );
      requireEvidence(
        receipt.psqlStatus === 0,
        `psql did not succeed (exit ${receipt.psqlStatus})`
      );
      return;
    }
    const progress = await readProgress(
      directory,
      request,
      digest(JSON.stringify({ request, coordinationOrigin }))
    );
    if (resend) {
      requireEvidence(!progress.resent, "the controller resend has already been used");
      const attempt = progress.attempts[progress.attempts.length - 1];
      requireEvidence(
        progress.unanswered === attempt.id,
        "there is no unanswered wait for this request"
      );
      if (!(await collectBeforeResend(config, directory, request, outputSlug, progress))) {
        const controller = await controllerFor(config);
        if (!(await collectBeforeResend(config, directory, request, outputSlug, progress))) {
          progress.resent = true;
          progress.unanswered = null;
          await sendAttempt(config, directory, request, progress, attempt, controller);
        }
      }
      console.log(outputSlug);
      return;
    }
    const { output, attempt } = await waitRemote(
      config,
      directory,
      request,
      sql,
      progress,
      deadline
    );
    const receipt = await saveCaptured(directory, outputSlug, request, output, attempt.id);
    requireEvidence(receipt.psqlStatus === 0, `psql did not succeed (exit ${receipt.psqlStatus})`);
  } finally {
    await lock.close();
  }
}

if (import.meta.main) {
  try {
    await main();
  } catch (error) {
    console.error(
      `UNKNOWN: ${error instanceof UnknownEvidence ? error.message : "the read request or evidence could not be read or saved"}`
    );
    process.exitCode = 3;
  }
}
