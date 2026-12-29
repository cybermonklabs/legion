import { randomUUID } from "node:crypto";
import { setTimeout as wait } from "node:timers/promises";
import { type ParseArgsConfig, parseArgs } from "node:util";
import { IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts";
import { REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { unhostedDispatch } from "./dispatch-commands/host-session";
import { codegraphReleaseTag, resolveCodegraphRelease } from "./dispatch-codegraph-release";
import { DispatchClient, DispatchUnreachableError } from "./dispatch-http";
import { messageFor } from "./errors";

export const CODEGRAPH_SOURCE_COMMAND = "codegraph-source";
export const CODEGRAPH_ENGINE_COMMAND = "codegraph-engine";

type Command = typeof CODEGRAPH_SOURCE_COMMAND | typeof CODEGRAPH_ENGINE_COMMAND;
type FlagValues = Readonly<Record<string, string | boolean | (string | boolean)[] | undefined>>;
type Body = Record<string, unknown>;

interface OperatorAction {
  readonly route: string;
  readonly usage: string;
  readonly flags?: ParseArgsConfig["options"];
  readonly body?: (values: FlagValues, positional?: string) => Body;
  readonly positional?: boolean;
}

const flag = { type: "string" } as const;
const switchFlag = { type: "boolean" } as const;
const FAULTS = ["invariant", "hold-publish", "hold-publish-until", "fail-upload"];
const ENGINE_SETTINGS = ["CODEGRAPH_PARSE_TIMEOUT_MS", "CODEGRAPH_VALUE_REFS"];
const PROBE_WAIT_MS = (2_700 + 300) * 1_000;
const PROBE_POLL_MS = 2_000;

export const CODEGRAPH_SOURCE_SENTENCE = "Manage the repositories that receive shared CodeGraph bases.";
export const CODEGRAPH_ENGINE_SENTENCE = "Manage the engines that build shared CodeGraph bases.";

function required(values: FlagValues, key: string): string {
  const value = values[key];
  if (typeof value !== "string" || value.trim() === "") throw new Error(`--${key} is required`);
  return value;
}

function repository(values: FlagValues, positional?: string): string {
  if (positional !== undefined && values.repo !== undefined) throw new Error("name one repository");
  const name = positional ?? required(values, "repo");
  if (!/^github\.com\/[A-Za-z0-9-]+\/[A-Za-z0-9_.-]+$/.test(name)) {
    throw new Error("use github.com/owner/repository for the source");
  }
  return name;
}

function settingsOf(value: FlagValues[string]): Record<string, string> {
  const settings: Record<string, string> = {};
  for (const assignment of Array.isArray(value) ? value : []) {
    if (typeof assignment !== "string") throw new Error("use --setting NAME=VALUE");
    const separator = assignment.indexOf("=");
    const name = assignment.slice(0, separator);
    if (separator < 0 || !ENGINE_SETTINGS.includes(name)) {
      throw new Error(`--setting must name ${ENGINE_SETTINGS.join(" or ")}`);
    }
    if (Object.hasOwn(settings, name)) throw new Error(`--setting repeats ${name}`);
    settings[name] = assignment.slice(separator + 1);
  }
  return settings;
}

function engineChange(route: string, action: string): OperatorAction {
  return {
    route,
    usage: `${action} --hash SHA256 [--test]`,
    flags: { hash: flag },
    body(values) {
      const hash = required(values, "hash");
      if (!/^[0-9a-f]{64}$/.test(hash)) throw new Error("--hash must be a lowercase SHA-256");
      return { hash, test: values.test === true };
    },
  };
}

const actions: Record<Command, Readonly<Record<string, OperatorAction>>> = {
  "codegraph-source": {
    add: {
      route: "codegraph-sources",
      usage: "add REPO [--branch BRANCH] [--test]",
      positional: true,
      flags: { repo: flag, branch: flag },
      body: (values, positional) => ({ repo: repository(values, positional), branch: values.branch, test: values.test === true }),
    },
    remove: {
      route: "codegraph-source-removals",
      usage: "remove REPO [--test]",
      positional: true,
      flags: { repo: flag },
      body: (values, positional) => ({ repo: repository(values, positional), test: values.test === true }),
    },
    list: { route: "codegraph-sources", usage: "list [--test]" },
    withdraw: {
      route: "codegraph-withdrawals",
      usage: "withdraw --generation UUID [--test]",
      flags: { generation: flag },
      body: (values) => ({ generation: required(values, "generation"), test: values.test === true }),
    },
    fault: {
      route: "codegraph-source-faults",
      usage: "fault --repo REPO --kind KIND [--bucket REGION] [--seconds N] [--every-attempt]",
      flags: { repo: flag, kind: flag, bucket: flag, seconds: flag, "every-attempt": switchFlag },
      body(values) {
        const kind = required(values, "kind");
        if (!FAULTS.includes(kind)) throw new Error(`--kind must be ${FAULTS.join(", ")}`);
        const { bucket } = values;
        if (bucket !== undefined && bucket !== "us-west1" && bucket !== "us-central1") {
          throw new Error("--bucket must be us-west1 or us-central1");
        }
        const seconds = values.seconds === undefined ? undefined : Number(values.seconds);
        if (seconds !== undefined && (!/^[0-9]+$/.test(String(values.seconds)) || !Number.isSafeInteger(seconds) || seconds === 0)) {
          throw new Error("--seconds must be a positive integer");
        }
        return { repo: repository(values), kind, bucket, seconds, every_attempt: values["every-attempt"] };
      },
    },
    probe: {
      route: "codegraph-fetch-probes",
      usage: "probe --test --repo REPO --worker WORKER",
      flags: { repo: flag, worker: flag },
      body(values) {
        if (values.test !== true) throw new Error("probe requires --test");
        return { repo: repository(values), worker: required(values, "worker"), test: true };
      },
    },
  },
  "codegraph-engine": {
    add: {
      route: "codegraph-engines",
      usage: "add --release TAG [--setting NAME=VALUE ...] [--test]",
      flags: { release: flag, setting: { ...flag, multiple: true } },
      body(values) {
        const release = required(values, "release");
        if (!codegraphReleaseTag.test(release)) throw new Error("use a release tag such as v1.2.3-fork.1");
        return { release, settings: settingsOf(values.setting), test: values.test === true };
      },
    },
    activate: engineChange("codegraph-engine-activations", "activate"),
    retry: engineChange("codegraph-engine-retries", "retry"),
    retire: engineChange("codegraph-engine-retirements", "retire"),
    list: { route: "codegraph-engines", usage: "list [--test]" },
  },
};

export function isCodegraphCommand(name: string | undefined): name is Command {
  return name === CODEGRAPH_SOURCE_COMMAND || name === CODEGRAPH_ENGINE_COMMAND;
}

export function codegraphHelp(command: Command): string {
  return [
    ...Object.values(actions[command]).map(({ usage }, index) => `${index === 0 ? "Usage:" : "      "} dispatch ${command} ${usage}`),
    "",
    command === CODEGRAPH_SOURCE_COMMAND ? CODEGRAPH_SOURCE_SENTENCE : CODEGRAPH_ENGINE_SENTENCE,
    "",
    "Use --test to select the test scope. Faults always apply to the test scope.",
    "For a write, --request-key KEY reuses the Idempotency-Key from an earlier attempt.",
    "Use Dispatch credentials for an administrator scoped to the configured CodeGraph owner project.",
  ].join("\n");
}

interface OperatorIO {
  readonly fetchImpl?: typeof fetch;
  readonly userAgent?: string;
  readonly signal?: AbortSignal | undefined;
  readonly sleep?: ((ms: number, signal?: AbortSignal) => Promise<void>) | undefined;
  stdout(text: string): void;
  stderr(text: string): void;
}

async function waitForProbe(client: DispatchClient, path: string, receipt: unknown, signal: AbortSignal, io: OperatorIO): Promise<number> {
  if (receipt === null || typeof receipt !== "object" || !("job" in receipt) || typeof receipt.job !== "string" ||
      !/^[a-z0-9][a-z0-9-]*$/.test(receipt.job)) {
    throw new Error("Dispatch returned an invalid fetch probe receipt");
  }
  const job = receipt.job;
  try {
    for (;;) {
      signal.throwIfAborted();
      const answer = await client.readRoute(`${path}/${job}`);
      const status = "payload" in answer ? answer.payload : undefined;
      if (status === null || typeof status !== "object" || !("job" in status) || status.job !== job ||
          !("state" in status) || (status.state !== "open" && status.state !== "done" && status.state !== "failed")) {
        throw new Error("Dispatch returned an invalid fetch probe status");
      }
      if (status.state !== "open") {
        io.stdout(`${JSON.stringify(status, null, 2)}\n`);
        const { state } = status;
        const succeeded = state === "done" && "outcome" in status && status.outcome === "ok" &&
          "result" in status && status.result !== null && typeof status.result === "object";
        return succeeded ? 0 : REFUSED;
      }
      await (io.sleep ?? ((ms, stop) => wait(ms, undefined, { signal: stop })))(PROBE_POLL_MS, signal);
    }
  } catch (error) {
    throw new Error(`fetch probe ${job}: ${messageFor(signal.aborted ? signal.reason : error)}`);
  }
}

export async function runCodegraphCommand(command: Command, args: readonly string[], env: Readonly<Record<string, string>>, io: OperatorIO): Promise<number> {
  const [verb, ...rest] = args;
  if (verb === "--help" || rest.includes("--help")) {
    io.stdout(`${codegraphHelp(command)}\n`);
    return 0;
  }
  const spec = verb === undefined || !Object.hasOwn(actions[command], verb) ? undefined : actions[command][verb];
  const commandText = `dispatch ${command}${verb === undefined ? "" : ` ${verb}`}`;
  let body: Body | undefined;
  let test: boolean;
  let key: string | undefined;
  try {
    if (spec === undefined) throw new Error(`choose an action from dispatch ${command} --help`);
    const { values, positionals } = parseArgs({
      args: rest,
      allowPositionals: spec.positional === true,
      options: { ...spec.flags, test: switchFlag, ...(spec.body === undefined ? {} : { "request-key": flag }) },
    });
    if (positionals.length > 1) throw new Error("name one repository");
    body = spec.body?.(values, positionals[0]);
    test = values.test === true;
    if (body !== undefined) {
      key = typeof values["request-key"] === "string" ? values["request-key"] : randomUUID();
      if (!IDEMPOTENCY_KEY_PATTERN.test(key)) throw new Error("--request-key must be a valid Dispatch Idempotency-Key");
    }
  } catch (error) {
    io.stderr(`${commandText} was not called: ${messageFor(error)}\n`);
    return USAGE;
  }
  const resolved = await unhostedDispatch(env, `${command} ${verb}`);
  if ("problem" in resolved) {
    io.stderr(`${resolved.problem}\n`);
    return USAGE;
  }
  const { url, credential } = resolved.config;
  try {
    const fetchImpl = io.fetchImpl ?? fetch;
    if (command === CODEGRAPH_ENGINE_COMMAND && verb === "add" && body !== undefined) {
      const metadata = await resolveCodegraphRelease(body.release as string, body.settings as Record<string, string>, fetchImpl);
      body = { ...body, ...metadata };
    }
    const path = `/api/v2/${spec.route}${body === undefined && test ? "?test=true" : ""}`;
    const probe = command === CODEGRAPH_SOURCE_COMMAND && verb === "probe";
    const callerSignals = io.signal === undefined ? [] : [io.signal];
    const probeSignal = probe ? AbortSignal.any([AbortSignal.timeout(PROBE_WAIT_MS), ...callerSignals]) : undefined;
    const client = new DispatchClient(url, credential, fetchImpl, {
      userAgent: io.userAgent,
      signal: probeSignal ?? io.signal,
      deadlineMs: probe ? PROBE_WAIT_MS : undefined,
    });
    const answer = body === undefined
      ? await client.readRoute(path)
      : await client.sendRoute("POST", path, JSON.stringify(body), key);
    if (probeSignal !== undefined) {
      if (answer.status !== 202 || !("payload" in answer)) {
        throw new Error("Dispatch returned an invalid fetch probe receipt");
      }
      return await waitForProbe(client, path, answer.payload, probeSignal, io);
    }
    if (answer.status === 204) return 0;
    if (!("payload" in answer)) throw new Error("Dispatch returned no JSON result");
    io.stdout(`${JSON.stringify(answer.payload, null, 2)}\n`);
    return 0;
  } catch (error) {
    io.stderr(`${commandText}: ${messageFor(error)}\n`);
    if (key !== undefined && error instanceof DispatchUnreachableError) {
      io.stderr(`Retry with --request-key ${key}\n`);
    }
    return REFUSED;
  }
}
