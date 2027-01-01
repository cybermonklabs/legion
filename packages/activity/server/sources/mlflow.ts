import { z } from "zod";
import { pushMarks, recordMetrics, type StoredMetric } from "../../shared/experiment-record";

export interface RecordReading {
  at: number;
  step: number;
  /** The shown metrics and the push marks (`pushMarks`) recorded at this time and step. */
  values: Partial<Record<StoredMetric, number>>;
}
/** The run the search found, when it found exactly one. */
interface RunName {
  runId: string;
  runName: string;
  repository: string | null;
}
export type RunRecord =
  | ({ experiment: string; state: "read"; readings: RecordReading[] } & RunName)
  | {
      experiment: string;
      state: "unknown";
      /** These name the run when the search found exactly one, also on an unknown record. */
      runId: string | null;
      runName: string | null;
      repository: string | null;
      reason: string;
      /** `read`: the read failed, so what MLflow holds is not known. `answer`: what MLflow holds is the cause. */
      failure: "read" | "answer";
    };
export interface MlflowReader {
  readRecord(experiment: string, signal: AbortSignal): Promise<RunRecord>;
}

/** The experiment ID rule of the experiments' MLflow runs; it also keeps a quote out of the run search filter. */
const experimentId = /^[a-z][a-z0-9-]{1,29}$/;
const readModelPrefix = "linux-exp-";
const serviceAccount = /^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+$/;
const metadataAccount =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default";
const metadataInit: RequestInit = { headers: { "Metadata-Flavor": "Google" } };
/** RFC 6750's `b64token`. */
const bearerToken = /^[A-Za-z0-9._~+/-]+=*$/;
const githubRepository =
  /^https:\/\/github\.com\/([A-Za-z0-9-]+)\/([A-Za-z0-9._-]+?)(?:\.git)?\/?$/;
// These bound a request that hangs, so the read reads unknown instead of holding its step to the budget.
const credentialMs = 10_000;
/** A history page holds up to 25,000 readings. */
const mlflowMs = 60_000;
/** The milliseconds either side of 1970 that a `Date` can hold. */
const lastDate = 8_640_000_000_000_000;

const accessTokenAnswer = z.object({ access_token: z.string() });
const idTokenAnswer = z.object({ token: z.string() });
const experimentAnswer = z.object({ experiment: z.object({ experiment_id: z.string().min(1) }) });
const searchAnswer = z.object({
  runs: z
    .array(
      z.object({
        info: z.object({ run_id: z.string().min(1), run_name: z.string() }),
        data: z
          .object({ tags: z.array(z.object({ key: z.string(), value: z.string() })).optional() })
          .optional(),
      })
    )
    .optional(),
});
const historyAnswer = z.object({
  metrics: z
    .array(
      z.object({
        // MLflow sends NaN and the infinities as strings; zod's number refuses an infinity.
        value: z.custom<number | string>(
          (value) => typeof value === "number" || typeof value === "string"
        ),
        timestamp: z.number().int().min(-lastDate).max(lastDate),
        step: z.number().int(),
      })
    )
    .optional(),
  next_page_token: z.string().optional(),
});
type Point = NonNullable<z.infer<typeof historyAnswer>["metrics"]>[number];

type Request = (url: URL, init: RequestInit) => Promise<Response>;
type Identity =
  | { kind: "file"; path: string }
  | { kind: "metadata"; audience: string }
  | { kind: "impersonate"; audience: string; account: string };
interface Mlflow {
  base: URL;
  /** The MLflow experiment that holds one run per experiment ID. */
  experiment: string;
  bearer: string;
  request: Request;
  signal: AbortSignal;
}

class Unknown extends Error {
  constructor(
    readonly reason: string,
    readonly failure: "read" | "answer",
    readonly run?: RunName
  ) {
    super(reason);
  }
}

/** The reader's answers that name the experiment the read asked for, in the reader's own words. */
const notAnId = (experiment: string) =>
  `${JSON.stringify(experiment)} is not an experiment ID: 2 to 30 lower-case letters, digits and hyphens, a letter first`;
/** MLflow's answer when `mlflowExperiment` holds no active run for `experiment`. */
export const noActiveRun = (experiment: string, mlflowExperiment: string) =>
  `MLflow holds no active run for experiment ${experiment} in ${mlflowExperiment}`;
/** MLflow's answer when it holds more than one run for `experiment`. */
export const moreThanOneRun = (experiment: string) =>
  `MLflow holds more than one run for experiment ${experiment}, and the experiment launcher gives an ID one run`;

/**
 * Whether `reason` is one of this reader's answers for `experiment` that names it already, so a
 * caller that names each experiment before its reason need not name it twice. Only these answers
 * name it. Another reason of the reader can hold the ID as one of its words, as "MLflow refused
 * the read" holds `read`, and still does not name the experiment.
 */
export function answerNamesExperiment(reason: string, experiment: string): boolean {
  return (
    reason === notAnId(experiment) ||
    reason === moreThanOneRun(experiment) ||
    reason.startsWith(noActiveRun(experiment, ""))
  );
}

/**
 * Makes MLflow readers with the settings in `env`, which it checks once, here. A reader gets its
 * credential on its first read, and all its reads use it; when it gets none, each of its reads is
 * unknown with that reason. A read that starts while the credential request runs waits for it,
 * under the signal of the read that sent it. A read stopped during the request leaves the next
 * read to ask again. The record refresh takes a new reader for each refresh, so a credential, or
 * the failure to get one, lasts one refresh, well inside a token's hour. A reader keeps the MLflow
 * experiment's ID the same way, but only once MLflow gave it: a failed request is asked again.
 */
export function createMlflowReaders(
  env: NodeJS.ProcessEnv = process.env,
  request: Request = fetch
): () => MlflowReader {
  const base = mlflowUrl(env.ACTIVITY_MLFLOW_URL);
  const mlflowExperiment = env.ACTIVITY_MLFLOW_EXPERIMENT;
  const identity = identityOf(env);
  return () => {
    let bearer: Promise<string> | undefined;
    const bearerFor = (known: Identity, signal: AbortSignal) => {
      if (bearer) return bearer;
      const getting = credential(known, request, signal);
      bearer = getting;
      // A stop belongs to the read that sent the request; it says nothing about the credential.
      getting.catch((error) => {
        if (!(error instanceof Unknown) && bearer === getting) bearer = undefined;
      });
      return getting;
    };
    let found: Promise<string> | undefined;
    const experimentIdFor = (mlflow: Mlflow) => {
      if (found) return found;
      const asking = call(mlflow, "experiments/get-by-name", experimentAnswer, {
        experiment_name: mlflow.experiment,
      }).then((answer) => answer.experiment.experiment_id);
      found = asking;
      asking.catch(() => {
        if (found === asking) found = undefined;
      });
      return asking;
    };
    return {
      async readRecord(experiment, signal) {
        try {
          if (!base) throw new Unknown("MLflow is not configured: set ACTIVITY_MLFLOW_URL", "read");
          if (!mlflowExperiment)
            throw new Unknown("MLflow is not configured: set ACTIVITY_MLFLOW_EXPERIMENT", "read");
          if (!identity)
            throw new Unknown(
              "no credential for MLflow: set ACTIVITY_MLFLOW_AUDIENCE or ACTIVITY_MLFLOW_TOKEN_FILE",
              "read"
            );
          if (!experimentId.test(experiment)) throw new Unknown(notAnId(experiment), "answer");
          return await readRun(
            experiment,
            {
              base,
              experiment: mlflowExperiment,
              bearer: await bearerFor(identity, signal),
              request,
              signal,
            },
            experimentIdFor
          );
        } catch (error) {
          if (error instanceof Unknown)
            return {
              experiment,
              state: "unknown",
              runId: error.run?.runId ?? null,
              runName: error.run?.runName ?? null,
              repository: error.run?.repository ?? null,
              reason: error.reason,
              failure: error.failure,
            };
          throw error;
        }
      },
    };
  };
}

/** One reader of `createMlflowReaders`. */
export function createMlflowReader(
  env: NodeJS.ProcessEnv = process.env,
  request: Request = fetch
): MlflowReader {
  return createMlflowReaders(env, request)();
}

async function readRun(
  experiment: string,
  mlflow: Mlflow,
  experimentIdFor: (mlflow: Mlflow) => Promise<string>
): Promise<RunRecord> {
  const { runs = [] } = await call(
    mlflow,
    "runs/search",
    searchAnswer,
    {},
    {
      experiment_ids: [await experimentIdFor(mlflow)],
      filter: `tags.\`experiment.id\` = '${experiment}'`,
      run_view_type: "ACTIVE_ONLY",
      max_results: 2,
    }
  );
  const [run, second] = runs;
  if (!run) throw new Unknown(noActiveRun(experiment, mlflow.experiment), "answer");
  if (second) throw new Unknown(moreThanOneRun(experiment), "answer");
  const named: RunName = {
    runId: run.info.run_id,
    runName: run.info.run_name,
    repository: repositoryOf(run.data?.tags ?? []),
  };
  // The first history that fails decides the record, so it stops the others' requests.
  const stop = new AbortController();
  const histories = { ...mlflow, signal: AbortSignal.any([mlflow.signal, stop.signal]) };
  try {
    const read = await Promise.all(
      [...recordMetrics, ...pushMarks].map(async (key) => {
        try {
          return [key, await history(histories, named.runId, key)] as const;
        } catch (error) {
          stop.abort(error);
          throw error;
        }
      })
    );
    return { experiment, state: "read", ...named, readings: readingsOf(read) };
  } catch (error) {
    if (error instanceof Unknown) throw new Unknown(error.reason, error.failure, named);
    throw error;
  }
}

async function history(mlflow: Mlflow, runId: string, key: StoredMetric): Promise<Point[]> {
  const points: Point[] = [];
  let pageToken: string | undefined;
  do {
    const page = await call(mlflow, "metrics/get-history", historyAnswer, {
      run_id: runId,
      metric_key: key,
      max_results: "25000",
      ...(pageToken ? { page_token: pageToken } : {}),
    });
    for (const point of page.metrics ?? []) points.push(point);
    pageToken = page.next_page_token;
  } while (pageToken);
  return points;
}

function readingsOf(histories: ReadonlyArray<readonly [StoredMetric, Point[]]>): RecordReading[] {
  const readings = new Map<string, RecordReading>();
  for (const [key, points] of histories)
    for (const { value, timestamp, step } of points) {
      const where = `${key} at ${new Date(timestamp).toISOString()} step ${step}`;
      if (typeof value !== "number" || !Number.isFinite(value))
        throw new Unknown(
          `MLflow holds a value that is not a finite number: ${where} is ${value}`,
          "answer"
        );
      const slot = `${timestamp}/${step}`;
      let reading = readings.get(slot);
      if (!reading) {
        reading = { at: timestamp, step, values: {} };
        readings.set(slot, reading);
      }
      const recorded = reading.values[key];
      if (recorded !== undefined && recorded !== value)
        throw new Unknown(
          `MLflow holds conflicting readings: ${where} is both ${recorded} and ${value}`,
          "answer"
        );
      reading.values[key] = value;
    }
  return [...readings.values()].sort((a, b) => a.at - b.at || a.step - b.step);
}

function repositoryOf(tags: ReadonlyArray<{ key: string; value: string }>): string | null {
  const match = tags.find((tag) => tag.key === "experiment.repo")?.value.match(githubRepository);
  const [, owner, name] = match ?? [];
  return owner && name && name !== "." && name !== ".." ? `${owner}/${name}` : null;
}

async function call<T>(
  mlflow: Mlflow,
  method: string,
  answer: z.ZodType<T>,
  query: Record<string, string>,
  body?: unknown
): Promise<T> {
  const url = new URL(
    `${mlflow.base.pathname.replace(/\/+$/, "")}/api/2.0/mlflow/${method}`,
    mlflow.base
  );
  for (const [name, value] of Object.entries(query)) url.searchParams.set(name, value);
  const headers = new Headers({ Authorization: `Bearer ${mlflow.bearer}` });
  if (body !== undefined) headers.set("Content-Type", "application/json");
  let json: unknown;
  try {
    const response = await mlflow.request(url, {
      method: body === undefined ? "GET" : "POST",
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      // A proxy that checks identity sends a reader without a credential to a sign-in page,
      // and following that redirect would read the page instead of the answer.
      redirect: "manual",
      signal: AbortSignal.any([mlflow.signal, AbortSignal.timeout(mlflowMs)]),
    });
    const { status } = response;
    if (status === 401 || status === 403 || (status >= 300 && status < 400)) {
      await response.body?.cancel();
      throw new Unknown(`MLflow refused the read: HTTP ${status}`, "read");
    }
    if (!response.ok) {
      await response.body?.cancel();
      throw new Unknown(`MLflow failed the read: HTTP ${status}`, "read");
    }
    json = await response.json();
  } catch (error) {
    mlflow.signal.throwIfAborted();
    if (error instanceof Unknown) throw error;
    if (error instanceof SyntaxError)
      throw new Unknown(`MLflow's answer to ${method} is not JSON`, "read");
    throw new Unknown(
      `MLflow did not answer: ${error instanceof Error ? error.message : String(error)}`,
      "read"
    );
  }
  const parsed = answer.safeParse(json);
  if (!parsed.success)
    throw new Unknown(`MLflow's answer to ${method} is not of the expected shape`, "read");
  return parsed.data;
}

async function credential(
  identity: Identity,
  request: Request,
  signal: AbortSignal
): Promise<string> {
  if (identity.kind === "file") {
    const contents = await Bun.file(identity.path)
      .text()
      .catch(() => {
        throw new Unknown(
          "no credential for MLflow: cannot read ACTIVITY_MLFLOW_TOKEN_FILE",
          "read"
        );
      });
    return bearerOf(contents, "ACTIVITY_MLFLOW_TOKEN_FILE");
  }
  if (identity.kind === "metadata") {
    const url = new URL(`${metadataAccount}/identity`);
    url.searchParams.set("audience", identity.audience);
    url.searchParams.set("format", "full");
    return await tokenFrom(request, signal, "metadata identity", url, metadataInit, (response) =>
      response.text()
    );
  }
  const access = await tokenFrom(
    request,
    signal,
    "metadata access token",
    new URL(`${metadataAccount}/token`),
    metadataInit,
    async (response) => accessTokenAnswer.parse(await response.json()).access_token
  );
  return await tokenFrom(
    request,
    signal,
    "IAM Credentials generateIdToken",
    new URL(
      `https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/${identity.account}:generateIdToken`
    ),
    {
      method: "POST",
      headers: { Authorization: `Bearer ${access}`, "Content-Type": "application/json" },
      body: JSON.stringify({ audience: identity.audience, includeEmail: true }),
    },
    async (response) => idTokenAnswer.parse(await response.json()).token
  );
}

async function tokenFrom(
  request: Request,
  signal: AbortSignal,
  name: string,
  url: URL,
  init: RequestInit,
  pick: (response: Response) => Promise<string>
): Promise<string> {
  const source = `the ${name} request`;
  let response: Response;
  try {
    response = await request(url, {
      ...init,
      redirect: "error",
      signal: AbortSignal.any([signal, AbortSignal.timeout(credentialMs)]),
    });
  } catch (error) {
    signal.throwIfAborted();
    throw new Unknown(
      `no credential for MLflow: ${source} failed: ${error instanceof Error ? error.message : String(error)}`,
      "read"
    );
  }
  if (!response.ok) {
    await response.body?.cancel();
    throw new Unknown(
      `no credential for MLflow: ${source} answered HTTP ${response.status}`,
      "read"
    );
  }
  // A parse error can quote the answer, which holds the token, so the reason leaves it out.
  const answer = await pick(response).catch(() => {
    signal.throwIfAborted();
    return "";
  });
  return bearerOf(answer, source);
}

/** Keeps a token that would not survive an HTTP header out of one, and out of every reason. */
function bearerOf(value: string, source: string): string {
  const token = value.trim();
  if (!token) throw new Unknown(`no credential for MLflow: ${source} gave no token`, "read");
  if (!bearerToken.test(token))
    throw new Unknown(`no credential for MLflow: ${source} gave no bearer token`, "read");
  return token;
}

function mlflowUrl(address: string | undefined): URL | undefined {
  if (!address) return undefined;
  const url = URL.parse(address);
  if (url?.protocol !== "https:" || url.username || url.password)
    throw new Error("ACTIVITY_MLFLOW_URL must be an HTTPS URL without credentials in it.");
  return url;
}

function identityOf(env: NodeJS.ProcessEnv): Identity | undefined {
  const path = env.ACTIVITY_MLFLOW_TOKEN_FILE;
  const audience = env.ACTIVITY_MLFLOW_AUDIENCE;
  const account = env.ACTIVITY_MLFLOW_IMPERSONATE;
  if (path && (audience || account))
    throw new Error(
      "Configure one MLflow identity: ACTIVITY_MLFLOW_TOKEN_FILE, or ACTIVITY_MLFLOW_AUDIENCE with an optional ACTIVITY_MLFLOW_IMPERSONATE."
    );
  if (account && !audience)
    throw new Error("ACTIVITY_MLFLOW_IMPERSONATE needs ACTIVITY_MLFLOW_AUDIENCE.");
  if (account && !serviceAccount.test(account))
    throw new Error("ACTIVITY_MLFLOW_IMPERSONATE must be a service account email.");
  if (path) return { kind: "file", path };
  if (audience && account) return { kind: "impersonate", audience, account };
  if (audience) return { kind: "metadata", audience };
  return undefined;
}

export function recordInWindow(
  record: RunRecord,
  from: number,
  to: number
): { readings: RecordReading[]; reason: string | null; version: number | null } {
  if (record.state === "unknown") return { readings: [], reason: record.reason, version: null };
  const readings: RecordReading[] = [];
  let version: number | null = null;
  let before: number | null = null;
  for (const reading of record.readings) {
    if (reading.at >= to) continue;
    if (reading.at >= from) {
      readings.push(reading);
      if (version === null || reading.at > version) version = reading.at;
    } else if (before === null || reading.at > before) before = reading.at;
  }
  if (version !== null) return { readings, reason: null, version };
  return {
    readings,
    reason:
      before === null
        ? "MLflow's run holds no reading before the window's end"
        : `MLflow's run holds no reading in the window; its newest before it is at ${new Date(before).toISOString()}`,
    version,
  };
}

export function experimentOf(readModelExperiment: string): string | null {
  if (!readModelExperiment.startsWith(readModelPrefix)) return null;
  const id = readModelExperiment.slice(readModelPrefix.length);
  return experimentId.test(id) ? id : null;
}
