import { spawnSync } from "node:child_process";
import { lstat, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { databaseAddress, splitDatabaseUrl } from "../pg-url";
import {
  digest,
  issueKey,
  maxEvidenceBytes,
  namesFor,
  privateDirectory,
  putJson,
  type Receipt,
  type Request,
  readOrigin,
  readPrivateFile,
  readReceipt,
  record,
  requestFor,
  requireEvidence,
  requireRequest,
  type Scenario,
  scenarioIn,
  schema,
  sqlFor,
  UnknownEvidence,
} from "./production-read-evidence";

const waitMs = 15 * 60_000;
const callMs = 25_000;
const maxArtifactBytes = Math.ceil(maxEvidenceBytes / 3) * 4 + 16_384;
const psqlFlags = ["-A", "-F", "\t", "-P", "footer=on", "-P", "null=NULL", "-P", "pager=off"];

interface Captured {
  receipt: Receipt;
  raw: Buffer;
  artifactSha256: string | null;
}
interface Coordination {
  env: NodeJS.ProcessEnv;
  controller: string;
  issue: string;
  origin: string;
}

function coordination(scenario: Scenario): Coordination {
  const { DISPATCH_CHECK_READ_ISSUE: issue, DISPATCH_CHECK_READ_CONTROLLER: controller } =
    process.env;
  requireEvidence(
    issue && issueKey.test(issue),
    "DISPATCH_CHECK_READ_ISSUE must name the coordination issue"
  );
  requireEvidence(
    controller && /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$/u.test(controller),
    "DISPATCH_CHECK_READ_CONTROLLER must name one controller session"
  );
  requireEvidence(
    readOrigin(process.env.DISPATCH_CHECK_READ_ORIGIN, "deployment") === scenario.origin,
    "DISPATCH_CHECK_READ_ORIGIN does not match the deployment whose documents were edited"
  );
  requireEvidence(
    process.env.DISPATCH_CHECK_DATABASE_URL === undefined,
    "DISPATCH_CHECK_DATABASE_URL is allowed only in test mode"
  );
  const coordinationUrl =
    process.env.DISPATCH_CHECK_COORDINATION_URL ?? process.env.DISPATCH_PUBLIC_URL;
  requireEvidence(
    coordinationUrl,
    "set DISPATCH_CHECK_COORDINATION_URL for the coordination Dispatch"
  );
  const origin = readOrigin(coordinationUrl, "deployment");
  const env: NodeJS.ProcessEnv = { ...process.env, DISPATCH_URL: origin };
  for (const name of [
    "DISPATCH_CHECK_BEARER",
    "DISPATCH_TOKEN",
    "DISPATCH_TOKEN_FILE",
    "DATABASE_URL",
  ]) {
    delete env[name];
  }
  return { controller, issue, origin, env };
}

function dispatch(config: Coordination, args: string[], timeout = callMs) {
  const child = spawnSync("dispatch", args, {
    env: config.env,
    stdio: ["ignore", "pipe", "pipe"],
    timeout,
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
  request: Request,
  attempt: number,
  timeout = callMs
) {
  const { requestName, requestSlug, requestRef, outputName, outputRef } = namesFor(
    request,
    attempt
  );
  const body = `${config.issue}: read the stored safe-delete test documents from the database serving ${request.readOrigin}, not the database serving the coordination issue unless it is also the database for this origin.

The query is ${requestRef} (${requestName}, slug ${requestSlug}), stored on ${config.origin}. Its SHA-256 is ${request.sqlSha256}. Read version 1, extract the SQL file bytes, and confirm this digest before running it. Use the read-only wrapper in agent-infra legion/references/reads.md, “Dispatch's database”, with the verified database connection serving ${request.readOrigin}; if no approved connection serves that origin, do not run the query against another database. Execute the file's one SELECT verbatim. Add these psql output flags to the guide's invocation: -A -F $'\\t' -P footer=on -P null=NULL -P pager=off. Set LC_ALL=C. Save standard output and standard error separately, without piping or trimming the psql output, and capture the wrapper exit status immediately.

Upload ${outputName} as a new file on ${config.issue} on ${config.origin} using dispatch artifact --issue ${config.issue} --name ${outputName} --path <receipt-file>. Do not force or replace a version. The JSON file must have these fields:

${JSON.stringify({ schema, runId: request.runId, readOrigin: request.readOrigin, requestRef, outputRef, sqlSha256: request.sqlSha256 }, null, 2)}

Add psqlStatus (integer from the read wrapper), stdoutBytes (byte count from wc -c), stdoutSha256 (SHA-256 of the unmodified stdout), stdoutBase64 (base64 -w0 of the unmodified stdout), and retry (null, or connection_limit / statement_timeout only when a nonzero psql exit explicitly names that cause). Use jq --rawfile to put the base64 file in stdoutBase64; do not put large base64 on the command line. Never attach credentials or stderr. An absent or wrong database is not a successful read. The output reference must be ${outputRef}.`;
  const path = join(directory, `controller-request-${attempt}.txt`);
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
    ["send-to-agent", "--session", config.controller, "--delivery", "btw", "--body-file", path],
    timeout
  );
  requireEvidence(
    sent.status === 0 && sent.stdout.toString("utf8").includes(`to session ${config.controller};`),
    "the controller message was not accepted for the named session"
  );
}

async function publish(
  config: Coordination,
  directory: string,
  request: Request,
  sql: string,
  attempt: number,
  timeout = callMs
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
    timeout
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
  await send(config, directory, request, attempt, timeout);
}

async function readLocal(request: Request, sql: string): Promise<Captured> {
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
          "DISPATCH_CHECK_BEARER",
          "DISPATCH_TOKEN",
          "DISPATCH_TOKEN_FILE",
        ].includes(key)
    )
  );
  const run = spawnSync(
    "psql",
    ["-X", "-q", "-w", "-v", "ON_ERROR_STOP=1", ...psqlFlags, "-f", "-", "-d", clean.url],
    {
      env: { ...env, LC_ALL: "C", PGPASSWORD: clean.password, PGCONNECT_TIMEOUT: "5" },
      stdio: ["pipe", "pipe", "pipe"],
      input: sql,
      timeout: 35_000,
      maxBuffer: maxEvidenceBytes,
    }
  );
  requireEvidence(!run.error && run.status !== null, "the local PostgreSQL read did not complete");
  const { requestRef, outputRef } = namesFor(request, 1);
  return {
    raw: run.stdout,
    artifactSha256: null,
    receipt: {
      schema,
      runId: request.runId,
      readOrigin: request.readOrigin,
      requestRef,
      outputRef,
      sqlSha256: request.sqlSha256,
      psqlStatus: run.status,
      stdoutBytes: run.stdout.length,
      stdoutSha256: digest(run.stdout),
      retry: null,
    },
  };
}

function remoteOutput(
  config: Coordination,
  request: Request,
  attempt: number,
  timeout: number
): Captured | undefined {
  const { outputSlug, outputName } = namesFor(request, attempt);
  const response = dispatch(
    config,
    ["doc-read", "--issue", config.issue, "--artifact", outputSlug, "--version", "1"],
    timeout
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
  return { receipt, raw, artifactSha256: hash };
}

async function waitRemote(config: Coordination, directory: string, request: Request, sql: string) {
  const start = performance.now();
  let resent = false;
  let attempt = 1;
  while (performance.now() - start < waitMs) {
    const remaining = waitMs - (performance.now() - start);
    const captured = remoteOutput(config, request, attempt, Math.min(callMs, Math.ceil(remaining)));
    if (captured !== undefined) {
      if (captured.receipt.retry === null || attempt === 4) return { captured, attempt };
      if (remaining < 2 * callMs) break;
      console.error(
        `psql reported ${captured.receipt.retry}; requesting another read (${attempt} of 3 retries)`
      );
      await publish(config, directory, request, sql, ++attempt);
    } else if (!resent && remaining <= waitMs / 2 && remaining > callMs) {
      await send(config, directory, request, attempt);
      resent = true;
    }
    const delay = Math.min(5_000, waitMs - (performance.now() - start));
    if (delay > 0) await Bun.sleep(delay);
  }
  throw new UnknownEvidence("the controller did not answer with a usable read within 15 minutes");
}

async function main() {
  const [command, arg, extra] = process.argv.slice(2);
  requireEvidence(
    extra === undefined && (command === "request" || (command === "wait" && arg)),
    "use production-read-request.sh [scenario.json] or production-read-wait.sh <output-slug>"
  );
  const directory = await privateDirectory();
  requireEvidence(
    command !== "request" || arg === undefined || resolve(arg) === join(directory, "scenario.json"),
    "the scenario record must be DISPATCH_CHECK_DIR/scenario.json"
  );
  const { scenario, scenarioSha256 } = await scenarioIn(directory);
  requireEvidence(
    scenario.mode === (process.env.DISPATCH_CHECK_MODE ?? "deployment") &&
      scenario.origin === readOrigin(process.env.DISPATCH_URL, scenario.mode),
    "the recorded scenario mode or origin differs from the read environment"
  );
  const config = scenario.mode === "deployment" ? coordination(scenario) : undefined;
  const request = requestFor(scenario, scenarioSha256, config?.issue ?? null);
  const { outputSlug } = namesFor(request, 1);
  const sql = sqlFor(scenario);
  const requestPath = join(directory, "read-request.json");
  const sqlPath = join(directory, "doc-updates-read.sql");
  if (command === "request") {
    await writeFile(sqlPath, sql, { flag: "wx", mode: 0o600 });
    if (config !== undefined) await publish(config, directory, request, sql, 1);
    await putJson(requestPath, { ...request, coordinationOrigin: config?.origin ?? null });
    console.log(outputSlug);
    return;
  }

  requireEvidence(arg === outputSlug, "the output slug does not belong to this scenario");
  const held: unknown = JSON.parse((await readPrivateFile(requestPath)).toString("utf8"));
  requireRequest(held, request);
  requireEvidence(
    record(held) && held.coordinationOrigin === (config?.origin ?? null),
    "the coordination origin changed after the read request"
  );
  requireEvidence(
    (await readPrivateFile(sqlPath)).equals(Buffer.from(sql)),
    "the SQL file differs from the approved query"
  );
  const { captured, attempt } =
    config === undefined
      ? { captured: await readLocal(request, sql), attempt: 1 }
      : await waitRemote(config, directory, request, sql);
  const receipt = readReceipt(captured.receipt, request, attempt);
  await writeFile(join(directory, `${outputSlug}.stdout`), captured.raw, {
    flag: "wx",
    mode: 0o600,
  });
  await putJson(join(directory, `${outputSlug}.receipt.json`), {
    attempt,
    receipt,
    artifactSha256: captured.artifactSha256,
  });
  requireEvidence(receipt.psqlStatus === 0, `psql did not succeed (exit ${receipt.psqlStatus})`);
}

try {
  await main();
} catch (error) {
  console.error(
    `UNKNOWN: ${error instanceof UnknownEvidence ? error.message : "the read request or evidence could not be read or saved"}`
  );
  process.exitCode = 3;
}
