import { randomUUID } from "node:crypto";
import { setTimeout as wait } from "node:timers/promises";
import { type ParseArgsConfig, parseArgs } from "node:util";
import { IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts";
import { codegraphReleaseTag, resolveCodegraphRelease } from "./dispatch-codegraph-release";
import { REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { unhostedDispatch } from "./dispatch-commands/host-session";
import { DispatchClient, DispatchUnreachableError } from "./dispatch-http";
import { messageFor } from "./errors";

export const CODEGRAPH_SOURCE_COMMAND = "codegraph-source";
export const CODEGRAPH_ENGINE_COMMAND = "codegraph-engine";

type Command = typeof CODEGRAPH_SOURCE_COMMAND | typeof CODEGRAPH_ENGINE_COMMAND;
type FlagValues = Readonly<Record<string, string | boolean | (string | boolean)[] | undefined>>;
type Body = Record<string, unknown>;

interface OperatorAction {
  readonly route: string | ((values: FlagValues) => string);
  readonly usage: string;
  readonly flags?: ParseArgsConfig["options"];
  readonly body?: (values: FlagValues, positional?: string) => Body;
  readonly query?: (values: FlagValues) => URLSearchParams;
  readonly positional?: boolean;
}

const flag = { type: "string" } as const;
const switchFlag = { type: "boolean" } as const;
const FAULTS = ["invariant", "hold-publish", "hold-publish-until", "fail-upload"];
const PROBE_WAIT_MS = (2_700 + 300) * 1_000;
const PROBE_POLL_MS = 2_000;

export const CODEGRAPH_SOURCE_SENTENCE =
  "Manage the repositories that receive shared CodeGraph bases.";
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
  const settings = new Map<string, string>();
  for (const assignment of Array.isArray(value) ? value : []) {
    const separator = typeof assignment === "string" ? assignment.indexOf("=") : -1;
    if (typeof assignment !== "string" || separator <= 0)
      throw new Error("use --setting NAME=VALUE");
    const name = assignment.slice(0, separator);
    if (settings.has(name)) throw new Error(`--setting repeats ${name}`);
    settings.set(name, assignment.slice(separator + 1));
  }
  return Object.fromEntries(settings);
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

const replacement = "hold-replacement";
const retirement = "hold-retirement";
type HoldKind = typeof replacement | typeof retirement;

function positiveInteger(values: FlagValues, key: string): number {
  const value = required(values, key);
  const number = Number(value);
  if (!/^[0-9]+$/.test(value) || !Number.isSafeInteger(number) || number <= 0) {
    throw new Error(`--${key} must be a positive integer within JavaScript's safe integer range`);
  }
  return number;
}

function holdSelection(kind: HoldKind, values: FlagValues) {
  if (values.test !== true) throw new Error(`${kind} requires --test`);
  const engine_hash = required(values, "hash");
  if (!/^[0-9a-f]{64}$/.test(engine_hash)) throw new Error("--hash must be a lowercase SHA-256");
  const scope = { kind, test: true, engine_hash };
  return kind === replacement
    ? { ...scope, repository_id: positiveInteger(values, "repository-id") }
    : scope;
}

function holdStatus(kind: HoldKind): OperatorAction {
  return {
    route: "codegraph-test-hold-status",
    usage: `fault-status --test --hash SHA256${kind === replacement ? " --repository-id ID" : ""}`,
    flags: kind === replacement ? { hash: flag, "repository-id": flag } : { hash: flag },
    query(values) {
      const query = new URLSearchParams();
      for (const [key, value] of Object.entries(holdSelection(kind, values))) {
        query.set(key, String(value));
      }
      return query;
    },
  };
}

function clearHold(kind: HoldKind): OperatorAction {
  return {
    route: "codegraph-test-hold-clears",
    usage: `fault-clear --test --hash SHA256${kind === replacement ? " --repository-id ID" : ""}`,
    flags: kind === replacement ? { hash: flag, "repository-id": flag } : { hash: flag },
    body: (values) => holdSelection(kind, values),
  };
}

const actions: Record<Command, Readonly<Record<string, OperatorAction>>> = {
  "codegraph-source": {
    add: {
      route: "codegraph-sources",
      usage: "add REPO [--branch BRANCH] [--test] [--authorization-only --repository-id ID]",
      positional: true,
      flags: { repo: flag, branch: flag, "authorization-only": switchFlag, "repository-id": flag },
      body(values, positional) {
        const id = values["repository-id"];
        const repositoryId = id === undefined ? undefined : Number(id);
        if (
          repositoryId !== undefined &&
          (typeof id !== "string" ||
            !/^[0-9]+$/.test(id) ||
            !Number.isSafeInteger(repositoryId) ||
            repositoryId <= 0)
        ) {
          throw new Error(
            "--repository-id must be a positive integer within JavaScript's safe integer range"
          );
        }
        const test = values.test === true;
        const authorization_only = values["authorization-only"];
        if (authorization_only && (!test || repositoryId === undefined)) {
          throw new Error("--authorization-only requires --test and --repository-id");
        }
        return {
          repo: repository(values, positional),
          branch: values.branch,
          test,
          repositoryId,
          authorization_only,
        };
      },
    },
    remove: {
      route: "codegraph-source-removals",
      usage: "remove REPO [--test]",
      positional: true,
      flags: { repo: flag },
      body: (values, positional) => ({
        repo: repository(values, positional),
        test: values.test === true,
      }),
    },
    list: { route: "codegraph-sources", usage: "list [--test]" },
    withdraw: {
      route: "codegraph-withdrawals",
      usage: "withdraw --generation UUID [--test]",
      flags: { generation: flag },
      body: (values) => ({
        generation: required(values, "generation"),
        test: values.test === true,
      }),
    },
    "fault-status": holdStatus(replacement),
    "fault-clear": clearHold(replacement),
    fault: {
      route: (values) =>
        values.kind === replacement ? "codegraph-test-holds" : "codegraph-source-faults",
      usage:
        "fault --repo REPO --kind KIND [--bucket REGION] [--seconds N] [--every-attempt]\n      dispatch codegraph-source fault --test --kind hold-replacement --repository-id ID --hash SHA256 --seconds N",
      flags: {
        repo: flag,
        kind: flag,
        bucket: flag,
        seconds: flag,
        "every-attempt": switchFlag,
        hash: flag,
        "repository-id": flag,
      },
      body(values) {
        const kind = required(values, "kind");
        if (kind === replacement) {
          if (
            values.repo !== undefined ||
            values.bucket !== undefined ||
            values["every-attempt"] !== undefined
          ) {
            throw new Error(
              "hold-replacement requires --repository-id and accepts neither --repo, --bucket nor --every-attempt"
            );
          }
          return { ...holdSelection(kind, values), seconds: positiveInteger(values, "seconds") };
        }
        if (values.hash !== undefined || values["repository-id"] !== undefined) {
          throw new Error("--hash and --repository-id require --kind hold-replacement");
        }
        if (!FAULTS.includes(kind)) throw new Error(`--kind must be ${FAULTS.join(", ")}`);
        const { bucket } = values;
        if (bucket !== undefined && bucket !== "us-west1" && bucket !== "us-central1") {
          throw new Error("--bucket must be us-west1 or us-central1");
        }
        const seconds = values.seconds === undefined ? undefined : Number(values.seconds);
        if (
          seconds !== undefined &&
          (!/^[0-9]+$/.test(String(values.seconds)) ||
            !Number.isSafeInteger(seconds) ||
            seconds === 0)
        ) {
          throw new Error("--seconds must be a positive integer");
        }
        return {
          repo: repository(values),
          kind,
          bucket,
          seconds,
          every_attempt: values["every-attempt"],
        };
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
    fault: {
      route: "codegraph-test-holds",
      usage: "fault --test --kind hold-retirement --hash SHA256 --seconds N --disposable",
      flags: { hash: flag, kind: flag, seconds: flag, disposable: switchFlag },
      body(values) {
        if (required(values, "kind") !== retirement)
          throw new Error("--kind must be hold-retirement");
        if (values.disposable !== true) throw new Error("hold-retirement requires --disposable");
        return {
          ...holdSelection(retirement, values),
          seconds: positiveInteger(values, "seconds"),
          disposable: true,
        };
      },
    },
    "fault-status": holdStatus(retirement),
    "fault-clear": clearHold(retirement),
    add: {
      route: "codegraph-engines",
      usage: "add --release TAG [--setting NAME=VALUE ...] [--test]",
      flags: { release: flag, setting: { ...flag, multiple: true } },
      body(values) {
        const release = required(values, "release");
        if (!codegraphReleaseTag.test(release))
          throw new Error("use a release tag such as v1.2.3-fork.1");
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
    ...Object.values(actions[command]).map(
      ({ usage }, index) => `${index === 0 ? "Usage:" : "      "} dispatch ${command} ${usage}`
    ),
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

async function waitForProbe(
  client: DispatchClient,
  path: string,
  receipt: unknown,
  signal: AbortSignal,
  io: OperatorIO
): Promise<number> {
  if (
    receipt === null ||
    typeof receipt !== "object" ||
    !("job" in receipt) ||
    typeof receipt.job !== "string" ||
    !/^[a-z0-9][a-z0-9-]*$/.test(receipt.job)
  ) {
    throw new Error("Dispatch returned an invalid fetch probe receipt");
  }
  const job = receipt.job;
  try {
    for (;;) {
      signal.throwIfAborted();
      const answer = await client.readRoute(`${path}/${job}`);
      const status = "payload" in answer ? answer.payload : undefined;
      if (
        status === null ||
        typeof status !== "object" ||
        !("job" in status) ||
        status.job !== job ||
        !("state" in status) ||
        (status.state !== "open" && status.state !== "done" && status.state !== "failed")
      ) {
        throw new Error("Dispatch returned an invalid fetch probe status");
      }
      if (status.state !== "open") {
        io.stdout(`${JSON.stringify(status, null, 2)}\n`);
        const { state } = status;
        const succeeded =
          state === "done" &&
          "outcome" in status &&
          status.outcome === "ok" &&
          "result" in status &&
          status.result !== null &&
          typeof status.result === "object";
        return succeeded ? 0 : REFUSED;
      }
      await (io.sleep ?? ((ms, stop) => wait(ms, undefined, { signal: stop })))(
        PROBE_POLL_MS,
        signal
      );
    }
  } catch (error) {
    throw new Error(`fetch probe ${job}: ${messageFor(signal.aborted ? signal.reason : error)}`);
  }
}

export async function runCodegraphCommand(
  command: Command,
  args: readonly string[],
  env: Readonly<Record<string, string>>,
  io: OperatorIO
): Promise<number> {
  const [verb, ...rest] = args;
  if (verb === "--help" || rest.includes("--help")) {
    io.stdout(`${codegraphHelp(command)}\n`);
    return 0;
  }
  const spec =
    verb === undefined || !Object.hasOwn(actions[command], verb)
      ? undefined
      : actions[command][verb];
  const commandText = `dispatch ${command}${verb === undefined ? "" : ` ${verb}`}`;
  let body: Body | undefined;
  let path: string;
  let key: string | undefined;
  try {
    if (spec === undefined) throw new Error(`choose an action from dispatch ${command} --help`);
    const { values, positionals } = parseArgs({
      args: rest,
      allowPositionals: spec.positional === true,
      options: {
        ...spec.flags,
        test: switchFlag,
        ...(spec.body === undefined ? {} : { "request-key": flag }),
      },
    });
    if (positionals.length > 1) throw new Error("name one repository");
    body = spec.body?.(values, positionals[0]);
    const route = typeof spec.route === "string" ? spec.route : spec.route(values);
    const query = spec.query?.(values).toString();
    path = `/api/v2/${route}${query ? `?${query}` : body === undefined && values.test === true ? "?test=true" : ""}`;
    if (body !== undefined) {
      key = typeof values["request-key"] === "string" ? values["request-key"] : randomUUID();
      if (!IDEMPOTENCY_KEY_PATTERN.test(key))
        throw new Error("--request-key must be a valid Dispatch Idempotency-Key");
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
      const metadata = await resolveCodegraphRelease(
        body.release as string,
        body.settings as Record<string, string>,
        fetchImpl
      );
      body = { ...body, ...metadata };
    }
    const probe = command === CODEGRAPH_SOURCE_COMMAND && verb === "probe";
    const callerSignals = io.signal === undefined ? [] : [io.signal];
    const probeSignal = probe
      ? AbortSignal.any([AbortSignal.timeout(PROBE_WAIT_MS), ...callerSignals])
      : undefined;
    const client = new DispatchClient(url, credential, fetchImpl, {
      userAgent: io.userAgent,
      signal: probeSignal ?? io.signal,
      deadlineMs: probe ? PROBE_WAIT_MS : undefined,
    });
    const answer =
      body === undefined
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
