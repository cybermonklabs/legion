import { randomUUID } from "node:crypto";
import { readdir } from "node:fs/promises";
import { connect } from "node:net";
import { hostname } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { tokenIn } from "../src/file-token-credential";
import {
  ANSWER_MS,
  consumeTranscript,
  FrontDoorClient,
  FrontDoorConfigError,
  FrontDoorTransportError,
  filesFrom,
  isFixtureOrigin,
  originFrom,
} from "./client";
import { commandFailure, transportCode } from "./command-config";
import { newHolder } from "./leases";

const usage =
  "Usage: omp-session-store-canary --session <id> [--refuse-dial <host:port>]... [--disposable] | --unauthenticated";
const credentialName =
  /^(?:\.pgpass|pg_service\.conf|pgpass(?:file)?|pgpassword|pguser|(?:omp[-_])?session[-_]sql[-_]dsn(?:[-_]file)?|(?:database|postgres|postgresql|pg)[-_](?:password|url|dsn|credentials?|service)(?:[-_]file)?)$/i;

async function databaseCredentialFound(env: NodeJS.ProcessEnv): Promise<boolean> {
  for (const [name, value] of Object.entries(env)) {
    if (value && (credentialName.test(name) || /^postgres(?:ql)?:\/\//i.test(value))) return true;
  }
  const pending = ["/run", "/var/run"];
  if (env.HOME) pending.push(env.HOME);
  while (pending.length) {
    const directory = pending.pop();
    if (!directory) break;
    const entries = await readdir(directory, { withFileTypes: true }).catch(() => []);
    for (const entry of entries) {
      if (credentialName.test(entry.name)) return true;
      if (entry.isDirectory()) pending.push(join(directory, entry.name));
    }
  }
  return false;
}

function parseDial(address: string): { host: string; port: number } {
  const match = /^(?:\[([^\]]+)\]|([^:\s]+)):(\d+)$/.exec(address);
  const port = Number(match?.[3]);
  if (!match || !Number.isInteger(port) || port < 1 || port > 65535)
    throw new FrontDoorConfigError("Use host:port with --refuse-dial.");
  return { host: match[1] ?? match[2], port };
}

function refused(address: { host: string; port: number }): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const socket = connect({ ...address, timeout: 3000 });
  socket.once("connect", () => {
    resolve(false);
    socket.destroy();
  });
  socket.once("error", () => {
    resolve(true);
    socket.destroy();
  });
  socket.once("timeout", () => {
    resolve(true);
    socket.destroy();
  });
  return promise;
}

type ReadAnswer = { found: boolean; content: string };

async function main(): Promise<number> {
  const { values } = parseArgs({
    options: {
      session: { type: "string" },
      "refuse-dial": { type: "string", multiple: true },
      disposable: { type: "boolean" },
      unauthenticated: { type: "boolean" },
      help: { type: "boolean" },
    },
  });
  if (values.help) {
    console.log(usage);
    return 0;
  }
  if (
    values.unauthenticated
      ? values.session || values.disposable || values["refuse-dial"]
      : !values.session
  ) {
    throw new FrontDoorConfigError(usage);
  }
  const origin = originFrom(process.env);
  if (values.disposable && !isFixtureOrigin(origin))
    throw new FrontDoorConfigError(
      "Use --disposable only with the staging store or a local fixture."
    );
  if (values.unauthenticated) {
    try {
      const { status, code } = await new FrontDoorClient(origin).reply("read", "{}", {
        credential: {},
        signal: AbortSignal.timeout(ANSWER_MS),
        allowNonJson: true,
      });
      console.log(JSON.stringify({ status, code }));
      return 0;
    } catch (error) {
      console.log(JSON.stringify({ status: 0, code: transportCode(error) }));
      return 1;
    }
  }
  const files = filesFrom(process.env);
  const client = new FrontDoorClient(origin, files);
  const addresses = (values["refuse-dial"] ?? []).map(parseDial);
  const send = async <T>(
    op: string,
    body: object,
    credential?: Readonly<Record<string, string>>
  ) => {
    try {
      return await client.reply<T>(op, JSON.stringify(body), {
        credential,
        signal: AbortSignal.timeout(ANSWER_MS),
      });
    } catch (error) {
      if (!(error instanceof FrontDoorTransportError)) throw error;
      return { status: 0, code: transportCode(error), body: undefined, peer: null };
    }
  };
  const assigned = await send<{ entries: { path: string; mtimeMs: number }[] }>("find-by-id", {
    id: values.session,
  });
  const entries = assigned.status === 200 ? (assigned.body?.entries ?? []) : [];
  const newest = entries.reduce<(typeof entries)[number] | undefined>(
    (current, entry) =>
      entry.path.endsWith(".jsonl") && (!current || entry.mtimeMs > current.mtimeMs)
        ? entry
        : current,
    undefined
  );
  const result = {
    assignedPaths: entries.length,
    readOK: false,
    noProofRefused: false,
    afterReadOK: false,
    dialsRefused: (await Promise.all(addresses.map(refused))).every(Boolean),
    databaseCredentialFound: await databaseCredentialFound(process.env),
    frontendCert: assigned.peer,
  };
  let disposableOK = !values.disposable;
  if (newest) {
    const body = { path: newest.path };
    const first = await send<Record<string, unknown>>("read", body);
    const from = (body: object) => send<Record<string, unknown>>("from", body);
    result.frontendCert = first.peer;
    result.readOK = (await consumeTranscript(newest.path, first, from)).complete;
    const noProof = await send("read", body, { Authorization: `DPoP ${tokenIn(files.tokenFile)}` });
    result.noProofRefused = noProof.status === 401 && noProof.code === "PROOF_REQUIRED";
    const after = await send<Record<string, unknown>>("read", body);
    result.afterReadOK = (await consumeTranscript(newest.path, after, from)).complete;
    if (values.disposable && result.readOK && result.noProofRefused && result.afterReadOK) {
      const wire = { sessionId: values.session, holder: newHolder() };
      const path = `${newest.path.slice(0, -6)}/e2e-canary-${randomUUID()}.jsonl`;
      const content = `${JSON.stringify({ type: "session", id: randomUUID() })}\n`;
      const claim = await send("claim", {
        ...wire,
        host: hostname(),
        pid: process.pid,
        clientTimeMs: Date.now(),
      });
      if (claim.status === 200) {
        try {
          if ((await send("reserve", { ...wire, path })).status === 200) {
            try {
              const written = await send("write", { ...wire, path, content, mtimeMs: Date.now() });
              const reopened = await send<ReadAnswer>("read", { path });
              disposableOK =
                written.status === 200 &&
                reopened.status === 200 &&
                reopened.body?.content === content;
            } finally {
              const removed = await send("remove", { ...wire, paths: [path] });
              disposableOK &&= removed.status === 200;
            }
          }
        } finally {
          const released = await send("release", wire);
          disposableOK &&= released.status === 200;
        }
      }
    }
  }
  console.log(JSON.stringify(result));
  return result.assignedPaths > 0 &&
    result.frontendCert &&
    result.readOK &&
    result.noProofRefused &&
    result.afterReadOK &&
    result.dialsRefused &&
    !result.databaseCredentialFound &&
    disposableOK
    ? 0
    : 1;
}

if (import.meta.main)
  process.exitCode = await main().catch((error: unknown) =>
    error instanceof TypeError
      ? commandFailure(new FrontDoorConfigError(usage))
      : commandFailure(error)
  );
