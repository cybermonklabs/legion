import { execFile } from "node:child_process";
import { realpathSync, type Stats, statSync } from "node:fs";
import { isIP } from "node:net";
import { isAbsolute, join, normalize, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { stacksVariable, stackValue } from "./harness-ports";
import { databaseAddress } from "./pg-url";

export const selectedQuestionDatabaseVariable = "DISPATCH_E2E_SELECTED_QUESTION_DATABASE";

export interface SelectedQuestionDatabase {
  readonly host: string;
  readonly port: number;
  readonly database: string;
  readonly system_identifier: string;
  readonly data_directory: string;
}

type SelectedQuestionTarget = {
  readonly kind: "artifact" | "ask" | "comment";
  readonly id: string;
  readonly issue: string;
};

interface ReservationReceipt {
  readonly target: SelectedQuestionTarget;
  readonly graph_id: string;
  readonly project: string;
  readonly author: Readonly<Record<string, unknown>>;
  readonly made_at: string;
  readonly source_event: string;
  readonly visibility: "project";
}

interface WorkerDatabase {
  readonly url: string;
  readonly binding: SelectedQuestionDatabase;
}

interface Reservation {
  readonly database: WorkerDatabase;
  receipt: ReservationReceipt | undefined;
  busy: boolean;
}

const reservations = new Map<string, Reservation>();
const protocol = "dispatch-selected-question-reservation/v1";
const fixtureMarker = "DISPATCH_E2E_SELECTED_QUESTION_FIXTURE";
const fixtureBinaryVariable = "DISPATCH_E2E_SELECTED_QUESTION_FIXTURE_BIN";
const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function ownedDatabase(): WorkerDatabase {
  if (
    process.env.PLAYWRIGHT_BASE_URL !== undefined ||
    process.env.PLAYWRIGHT_DATABASE_URL !== undefined ||
    process.env.DISPATCH_E2E_REUSE_SERVERS !== undefined
  ) {
    throw new Error("selected-question reservation requires a stack started by this browser run");
  }
  if (process.env.PGHOSTADDR !== undefined) {
    throw new Error("selected-question reservation refuses PGHOSTADDR ambiguity");
  }
  const databaseURL = stackValue(process.env, "DATABASE_URL");
  const manifestOnly = { ...process.env };
  delete manifestOnly.DATABASE_URL;
  delete manifestOnly[selectedQuestionDatabaseVariable];
  const declared = stackValue(manifestOnly, selectedQuestionDatabaseVariable);
  if (
    !process.env[stacksVariable] ||
    !databaseURL ||
    databaseURL !== stackValue(manifestOnly, "DATABASE_URL") ||
    !declared
  ) {
    throw new Error(
      `selected-question reservation requires the worker's DATABASE_URL and ` +
        `${selectedQuestionDatabaseVariable} in the active harness stack manifest`
    );
  }
  let value: unknown;
  try {
    value = JSON.parse(declared);
  } catch {
    throw new Error("selected-question reservation received no valid harness database binding");
  }
  const binding = record(value);
  if (
    binding === undefined ||
    Object.keys(binding).sort().join(",") !==
      "data_directory,database,host,port,system_identifier" ||
    typeof binding.host !== "string" ||
    binding.host === "" ||
    typeof binding.port !== "number" ||
    !Number.isInteger(binding.port) ||
    binding.port < 1 ||
    binding.port > 65535 ||
    typeof binding.database !== "string" ||
    binding.database === "" ||
    ["postgres", "template0", "template1"].includes(binding.database) ||
    typeof binding.system_identifier !== "string" ||
    !/^[1-9][0-9]{0,19}$/u.test(binding.system_identifier) ||
    typeof binding.data_directory !== "string" ||
    !isAbsolute(binding.data_directory) ||
    normalize(binding.data_directory) !== binding.data_directory
  ) {
    throw new Error("selected-question reservation requires an exact harness cluster identity");
  }
  const host = binding.host;
  if (isAbsolute(host)) {
    if (normalize(host) !== host || host.includes(",")) {
      throw new Error("selected-question reservation requires the exact worker socket directory");
    }
  } else if (
    host !== "localhost" &&
    !(isIP(host) === 4 && host.startsWith("127.")) &&
    host !== "::1"
  ) {
    throw new Error("selected-question reservation requires the declared local cluster endpoint");
  }
  const address = databaseAddress(databaseURL);
  if (
    "path" in address
      ? address.path !== join(host, `.s.PGSQL.${binding.port}`)
      : address.host !== host || address.port !== binding.port
  ) {
    throw new Error("selected-question reservation database differs from its harness endpoint");
  }
  return { binding: binding as unknown as SelectedQuestionDatabase, url: databaseURL };
}

function fixtureBinary(): string {
  const given = process.env[fixtureBinaryVariable];
  if (!given || !isAbsolute(given)) {
    throw new Error(`${fixtureBinaryVariable} must name an absolute test-only fixture binary`);
  }
  let binary: string;
  try {
    binary = realpathSync(given);
    if (!statSync(binary).isFile()) throw new Error("not a file");
  } catch {
    throw new Error(`${fixtureBinaryVariable} must name an existing test-only fixture binary`);
  }
  const stat = statSync(binary);
  const servers = [
    join(envoyDirectory, "dispatch-e2e"),
    ...["DISPATCH_E2E_SERVER_BIN", "DISPATCH_E2E_BINARY_B"].flatMap((name) => {
      const server = stackValue(process.env, name);
      return server ? [resolve(envoyDirectory, server)] : [];
    }),
  ];
  for (const server of servers) {
    let other: Stats;
    try {
      other = statSync(server);
    } catch {
      continue;
    }
    if (stat.dev === other.dev && stat.ino === other.ino) {
      throw new Error(`${fixtureBinaryVariable} must not name a Dispatch serving binary`);
    }
  }
  return binary;
}

async function invokeFixture(input: unknown): Promise<unknown> {
  const binary = fixtureBinary();
  const { promise, resolve: accept, reject: refuse } = Promise.withResolvers<string>();
  const child = execFile(
    binary,
    [],
    {
      env: { [fixtureMarker]: "1", GO_TEST_WRAP: "0" },
      maxBuffer: 16 * 1024,
      timeout: 40_000,
      killSignal: "SIGKILL",
    },
    (error, output, diagnostics) => {
      if (error !== null) {
        refuse(
          new Error(
            `selected-question test fixture failed: ${diagnostics.trim().slice(0, 2048) || "no diagnostic"}`
          )
        );
      } else {
        accept(output);
      }
    }
  );
  child.stdin?.on("error", () => {
    refuse(new Error("selected-question test fixture did not accept its bounded input"));
  });
  child.stdin?.end(JSON.stringify(input));
  const stdout = await promise;
  try {
    return JSON.parse(stdout);
  } catch {
    throw new Error("selected-question test fixture returned no valid bounded JSON result");
  }
}

function resultReceipt(
  value: unknown,
  operation: "reserve" | "restore",
  target: SelectedQuestionTarget
): ReservationReceipt {
  const result = record(value);
  const prior = record(result?.prior);
  const selected = record(prior?.target);
  const author = record(prior?.author);
  if (
    result?.protocol !== protocol ||
    result.operation !== operation ||
    selected?.kind !== target.kind ||
    selected.id !== target.id ||
    selected.issue !== target.issue ||
    typeof prior?.graph_id !== "string" ||
    prior.graph_id === "" ||
    typeof prior.project !== "string" ||
    prior.project === "" ||
    author?.kind !== "user" ||
    author.id !== "alice" ||
    typeof prior.made_at !== "string" ||
    !Number.isFinite(Date.parse(prior.made_at)) ||
    typeof prior.source_event !== "string" ||
    !/^(0|[1-9][0-9]*)$/u.test(prior.source_event) ||
    BigInt(prior.source_event) > 9223372036854775807n ||
    prior.visibility !== "project"
  ) {
    throw new Error("selected-question fixture result does not bind the original target and author");
  }
  return prior as unknown as ReservationReceipt;
}

export async function setSelectedQuestionReserved(
  target: { readonly kind: "artifact" | "ask" | "comment"; readonly id: string; readonly issue: string },
  reserved: boolean
): Promise<void> {
  if (
    !target ||
    typeof target.id !== "string" ||
    typeof target.issue !== "string" ||
    !["artifact", "ask", "comment"].includes(target.kind) ||
    !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u.test(target.id) ||
    target.id === "00000000-0000-0000-0000-000000000000" ||
    target.issue.length > 128 ||
    !/^[A-Z][A-Z0-9_-]*-[1-9][0-9]*$/u.test(target.issue) ||
    typeof reserved !== "boolean"
  ) {
    throw new Error("selected-question reservation requires an exact supported fixture target");
  }
  const selected = { kind: target.kind, id: target.id, issue: target.issue };
  const key = JSON.stringify(selected);
  const database = ownedDatabase();
  const held = reservations.get(key);
  if (held?.busy || (reserved ? held !== undefined : held?.receipt === undefined)) {
    throw new Error("selected-question reservation requires one matched reserve/restore lifetime");
  }
  if (!reserved && JSON.stringify(held?.database) !== JSON.stringify(database)) {
    throw new Error("selected-question restoration must use the original worker database");
  }
  const state: Reservation = held ?? { busy: false, database, receipt: undefined };
  state.busy = true;
  reservations.set(key, state);
  try {
    const operation = reserved ? "reserve" : "restore";
    const value = await invokeFixture({
      database: database.binding,
      database_url: database.url,
      operation,
      ...(reserved ? {} : { prior: state.receipt }),
      target: selected,
    });
    const receipt = resultReceipt(value, operation, selected);
    if (reserved) {
      state.receipt = receipt;
    } else {
      if (JSON.stringify(receipt) !== JSON.stringify(state.receipt)) {
        throw new Error("selected-question restoration returned a different original receipt");
      }
      reservations.delete(key);
    }
  } catch (error) {
    if (reserved) reservations.delete(key);
    throw error;
  } finally {
    state.busy = false;
  }
}
