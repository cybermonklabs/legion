import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { recordMetrics } from "../../shared/experiment-record";
import {
  answerNamesExperiment,
  createMlflowReader,
  createMlflowReaders,
  experimentOf,
  type RunRecord,
  recordInWindow,
} from "./mlflow";
import caseFile from "./mlflow-record-cases.json";

const url = "https://mlflow.example.test";
const experimentName = "fixture-proof-runs";
const audience = "fixture-audience";
const account = "activity-preview@fixture-project.iam.gserviceaccount.com";
const never = new AbortController().signal;
const metadataEnv = {
  ACTIVITY_MLFLOW_URL: url,
  ACTIVITY_MLFLOW_EXPERIMENT: experimentName,
  ACTIVITY_MLFLOW_AUDIENCE: audience,
};
const idToken = "fixture.id-token_1";
const runId = "9f2c71d4e85b4a3f96c0b21e7d4a8e53";
const experiment = "bluebell-run";

// Four made-up reading times.
const t1 = 1992000000000; // 2033-02-14T13:20:00.000Z
const t2 = 1992003723000; // 2033-02-14T14:22:03.000Z
const t3 = 1992090061000; // 2033-02-15T14:21:01.000Z
const t4 = 1992176482000; // 2033-02-16T14:21:22.000Z

interface Point {
  key: string;
  value: number | string;
  timestamp: number;
  step: number;
}
function series(key: string, readings: Array<[at: number, value: number | string, step?: number]>) {
  return readings.map(
    ([at, value, step]): Point => ({ key, value, timestamp: at, step: step ?? at })
  );
}

/** Values at t1 to t4, less the links reading at t2 and the functions reading at t3. */
const histories: Record<string, Point[]> = {
  "checked.points": series("checked.points", [
    [t1, 0],
    [t2, 0],
    [t3, 0],
    [t4, 0],
  ]),
  "total.points": series("total.points", [
    [t1, 9],
    [t2, 9],
    [t3, 9],
    [t4, 9],
  ]),
  "checked.built.functions": series("checked.built.functions", [
    [t1, 0],
    [t2, 3],
    [t4, 42],
  ]),
  "checked.built.proofs": series("checked.built.proofs", [
    [t1, 0],
    [t2, 3],
    [t3, 42],
    [t4, 42],
  ]),
  "checked.built.links": series("checked.built.links", [
    [t1, 0],
    [t3, 42],
    [t4, 42],
  ]),
  "total.functions": series("total.functions", [
    [t1, 417],
    [t2, 417],
    [t3, 417],
    [t4, 417],
  ]),
};

/** An `experiments/get-by-name` answer, in MLflow's shape. */
const experimentAnswer = {
  experiment: {
    experiment_id: "512",
    name: experimentName,
    artifact_location: "mlflow-artifacts:/512",
    lifecycle_stage: "active",
    last_update_time: 1991900000000,
    creation_time: 1991900000000,
    workspace: "default",
  },
};

/** A run in MLflow's shape, cut to a few metrics, params and tags; `repo` replaces its `experiment.repo` tag. */
function mlflowRun(repo: string | null = "https://github.com/fixture-meadow/tally-lab") {
  const tags = [
    { key: "experiment.id", value: experiment },
    { key: "experiment.owner", value: "fixture-owner" },
    { key: "experiment.branch", value: "main" },
    { key: "mlflow.runName", value: "Bluebell baseline" },
  ];
  if (repo !== null) tags.splice(2, 0, { key: "experiment.repo", value: repo });
  return {
    info: {
      run_uuid: runId,
      experiment_id: "512",
      run_name: "Bluebell baseline",
      user_id: "",
      status: "RUNNING",
      start_time: 1991996400000,
      artifact_uri: `mlflow-artifacts:/512/${runId}/artifacts`,
      lifecycle_stage: "active",
      run_id: runId,
    },
    data: {
      metrics: [
        { key: "total.functions", value: 417, timestamp: t4, step: t4 },
        { key: "checked.points", value: 0, timestamp: t4, step: t4 },
        { key: "fn.0x1a2b3c4d.proof", value: 1, timestamp: t4, step: t4 },
      ],
      params: [
        { key: "start.commit", value: "1f0d8c7b6a594e3d2c1b0a9f8e7d6c5b4a392817" },
        { key: "config.harness.kind", value: "fixture" },
      ],
      tags,
    },
    inputs: {},
    outputs: {},
  };
}

interface Sent {
  url: URL;
  init: RequestInit;
}
type Answer = (url: URL, init: RequestInit) => Response | undefined | Promise<Response | undefined>;

/**
 * Answers as the metadata server and MLflow do. `answer` replaces an answer when it returns one.
 * MLflow answers `{}` for a search with no run and for a key with no history.
 */
function fakeMlflow(
  options: { runs?: unknown[]; histories?: Record<string, Point[]>; answer?: Answer } = {}
) {
  const sent: Sent[] = [];
  const runs = options.runs ?? [mlflowRun()];
  const known = options.histories ?? histories;
  const request = async (input: URL, init: RequestInit) => {
    sent.push({ url: input, init });
    const replaced = await options.answer?.(input, init);
    if (replaced) return replaced;
    if (input.hostname === "metadata.google.internal") return new Response(`${idToken}\n`);
    switch (input.pathname) {
      case "/api/2.0/mlflow/experiments/get-by-name":
        return Response.json(experimentAnswer);
      case "/api/2.0/mlflow/runs/search":
        return Response.json(runs.length ? { runs } : {});
      case "/api/2.0/mlflow/metrics/get-history": {
        const metrics = known[input.searchParams.get("metric_key") ?? ""];
        return Response.json(metrics ? { metrics } : {});
      }
    }
    return Response.json({ error_code: "ENDPOINT_NOT_FOUND" }, { status: 404 });
  };
  return { request, sent };
}

function read(
  answers: Parameters<typeof fakeMlflow>[0] = {},
  env: NodeJS.ProcessEnv = metadataEnv
) {
  const fake = fakeMlflow(answers);
  return {
    sent: fake.sent,
    record: createMlflowReader(env, fake.request).readRecord(experiment, never),
  };
}

/** A request function for reads that must send nothing. */
function noRequest() {
  const sent: URL[] = [];
  const request = async (input: URL) => {
    sent.push(input);
    return new Response("unexpected", { status: 599 });
  };
  return { request, sent };
}

interface Run {
  runId: string | null;
  runName: string | null;
  repository: string | null;
}
const noRun: Run = { runId: null, runName: null, repository: null };
const theRun = { runId, runName: "Bluebell baseline", repository: "fixture-meadow/tally-lab" };

/** The record when it is unknown; `run` is what the record names. */
function unknown(failure: "read" | "answer", reason: string, run: Run = noRun) {
  return { experiment, state: "unknown" as const, failure, reason, ...run };
}

test("maps a read-model experiment to its experiment ID, and anything else to null", () => {
  expect(experimentOf("linux-exp-bluebell-run")).toBe("bluebell-run");
  expect(experimentOf("linux-exp-ab")).toBe("ab");
  expect(experimentOf(`linux-exp-a${"b".repeat(29)}`)).toBe(`a${"b".repeat(29)}`);
  for (const other of [
    "bluebell-run",
    "linux-exp-",
    "linux-exp-a",
    "linux-exp-Bluebell-run",
    "linux-exp-2bluebell",
    "linux-exp-bluebell'run",
    `linux-exp-a${"b".repeat(30)}`,
    "exp-linux-exp-bluebell-run",
  ])
    expect(experimentOf(other)).toBeNull();
});

test("accepts one identity: a token file, an audience, or an audience with an account to impersonate", () => {
  const configured = { ACTIVITY_MLFLOW_URL: url, ACTIVITY_MLFLOW_EXPERIMENT: experimentName };
  for (const env of [
    {},
    configured,
    { ...configured, ACTIVITY_MLFLOW_TOKEN_FILE: "/run/secrets/mlflow" },
    { ...configured, ACTIVITY_MLFLOW_AUDIENCE: audience },
    {
      ...configured,
      ACTIVITY_MLFLOW_AUDIENCE: audience,
      ACTIVITY_MLFLOW_IMPERSONATE: account,
    },
  ])
    expect(() => createMlflowReader(env, noRequest().request)).not.toThrow();
});

test("refuses two identities, an account to impersonate without an audience, and a bad account", () => {
  const cases: Array<[NodeJS.ProcessEnv, string]> = [
    [
      { ACTIVITY_MLFLOW_AUDIENCE: audience, ACTIVITY_MLFLOW_TOKEN_FILE: "/run/secrets/mlflow" },
      "ACTIVITY_MLFLOW_TOKEN_FILE",
    ],
    [
      { ACTIVITY_MLFLOW_IMPERSONATE: account, ACTIVITY_MLFLOW_TOKEN_FILE: "/run/secrets/mlflow" },
      "ACTIVITY_MLFLOW_TOKEN_FILE",
    ],
    [
      {
        ACTIVITY_MLFLOW_AUDIENCE: audience,
        ACTIVITY_MLFLOW_IMPERSONATE: account,
        ACTIVITY_MLFLOW_TOKEN_FILE: "/run/secrets/mlflow",
      },
      "ACTIVITY_MLFLOW_TOKEN_FILE",
    ],
    [{ ACTIVITY_MLFLOW_IMPERSONATE: account }, "ACTIVITY_MLFLOW_AUDIENCE"],
    [
      { ACTIVITY_MLFLOW_AUDIENCE: audience, ACTIVITY_MLFLOW_IMPERSONATE: "x/../token" },
      "ACTIVITY_MLFLOW_IMPERSONATE",
    ],
  ];
  for (const [env, setting] of cases)
    expect(() => createMlflowReader({ ACTIVITY_MLFLOW_URL: url, ...env })).toThrow(setting);
});

test("refuses a URL that is not HTTPS or holds credentials, without repeating it", () => {
  for (const address of [
    "http://mlflow.example.test",
    "https://reader:hunter2@mlflow.example.test",
    "https://:hunter2@mlflow.example.test",
    "mlflow.example.test hunter2",
  ]) {
    const create = () =>
      createMlflowReader({ ACTIVITY_MLFLOW_URL: address, ACTIVITY_MLFLOW_AUDIENCE: audience });
    expect(create).toThrow(/ACTIVITY_MLFLOW_URL/);
    expect(create).not.toThrow(/hunter2/);
  }
});

test("without a URL, an experiment or an identity, a read is unknown, names the setting, and sends nothing", async () => {
  const { request, sent } = noRequest();
  const cases: Array<[NodeJS.ProcessEnv, RegExp]> = [
    [{ ACTIVITY_MLFLOW_AUDIENCE: audience }, /ACTIVITY_MLFLOW_URL/],
    [
      { ACTIVITY_MLFLOW_URL: url, ACTIVITY_MLFLOW_AUDIENCE: audience },
      /ACTIVITY_MLFLOW_EXPERIMENT/,
    ],
    [
      { ACTIVITY_MLFLOW_URL: url, ACTIVITY_MLFLOW_EXPERIMENT: experimentName },
      /ACTIVITY_MLFLOW_AUDIENCE.*ACTIVITY_MLFLOW_TOKEN_FILE/,
    ],
  ];
  for (const [env, reason] of cases)
    expect(await createMlflowReader(env, request).readRecord(experiment, never)).toEqual(
      unknown("read", expect.stringMatching(reason))
    );
  expect(sent).toEqual([]);
});

test("refuses an ID that breaks the launcher's rule, such as one with a quote, before any request", async () => {
  const { request, sent } = noRequest();
  const reader = createMlflowReader(metadataEnv, request);
  for (const id of [
    "bluebell' or '1' = '1",
    "bluebell-run'",
    "Bluebell-run",
    "b",
    "2bluebell",
    `a${"b".repeat(30)}`,
  ]) {
    const record = await reader.readRecord(id, never);
    expect(record).toEqual({
      ...unknown("answer", expect.stringContaining(id)),
      experiment: id,
    });
    // The answer names this ID and no other ID, not even `bluebell-run`, which one of these IDs
    // holds; a caller that names each experiment once can tell.
    const names = (other: string) =>
      record.state === "unknown" && answerNamesExperiment(record.reason, other);
    expect([names(id), names(experiment)]).toEqual([true, false]);
  }
  expect(sent).toEqual([]);
});

test("reads the run's eleven histories and its two push marks into readings by time, oldest first, values as recorded", async () => {
  const { record, sent } = read();
  expect(await record).toStrictEqual({
    experiment,
    state: "read",
    runId,
    runName: "Bluebell baseline",
    repository: "fixture-meadow/tally-lab",
    readings: [
      {
        at: t1,
        step: t1,
        values: {
          "checked.points": 0,
          "total.points": 9,
          "checked.built.functions": 0,
          "checked.built.proofs": 0,
          "checked.built.links": 0,
          "total.functions": 417,
        },
      },
      {
        at: t2,
        step: t2,
        values: {
          "checked.points": 0,
          "total.points": 9,
          "checked.built.functions": 3,
          "checked.built.proofs": 3,
          "total.functions": 417,
        },
      },
      {
        at: t3,
        step: t3,
        values: {
          "checked.points": 0,
          "total.points": 9,
          "checked.built.proofs": 42,
          "checked.built.links": 42,
          "total.functions": 417,
        },
      },
      {
        at: t4,
        step: t4,
        values: {
          "checked.points": 0,
          "total.points": 9,
          "checked.built.functions": 42,
          "checked.built.proofs": 42,
          "checked.built.links": 42,
          "total.functions": 417,
        },
      },
    ],
  });

  const [identity, ...mlflow] = sent;
  const [byName, search, ...history] = mlflow;
  expect(`${identity?.url.origin}${identity?.url.pathname}`).toBe(
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity"
  );
  expect(identity?.url.searchParams.get("audience")).toBe(audience);
  expect(identity?.url.searchParams.get("format")).toBe("full");
  expect(new Headers(identity?.init.headers).get("Metadata-Flavor")).toBe("Google");

  expect(byName?.url.pathname).toBe("/api/2.0/mlflow/experiments/get-by-name");
  expect(byName?.url.searchParams.get("experiment_name")).toBe(experimentName);
  expect(search?.url.pathname).toBe("/api/2.0/mlflow/runs/search");
  expect(search?.init.method).toBe("POST");
  expect(new Headers(search?.init.headers).get("Content-Type")).toBe("application/json");
  expect(JSON.parse(String(search?.init.body))).toEqual({
    experiment_ids: ["512"],
    filter: "tags.`experiment.id` = 'bluebell-run'",
    run_view_type: "ACTIVE_ONLY",
    max_results: 2,
  });
  expect(history.map(({ url: address }) => address.searchParams.get("metric_key"))).toEqual([
    ...recordMetrics,
    "sample.revision12",
    "ci.not_graded",
  ]);
  for (const { url: address } of history) {
    expect(address.pathname).toBe("/api/2.0/mlflow/metrics/get-history");
    expect(address.searchParams.get("run_id")).toBe(runId);
    expect(address.searchParams.get("max_results")).toBe("25000");
  }
  for (const { url: address, init } of mlflow) {
    expect(address.origin).toBe(url);
    expect(new Headers(init.headers).get("Authorization")).toBe(`Bearer ${idToken}`);
    expect(init.redirect).toBe("manual");
  }
});

test("a push is a reading of the recorder's revision or not-graded mark, also with no metric beside it", async () => {
  const t5 = t4 + 3_600_000;
  const t6 = t5 + 3_600_000;
  const { record } = read({
    histories: {
      ...histories,
      "sample.revision12": series("sample.revision12", [[t5, 0xabcdef012345]]),
      "ci.not_graded": series("ci.not_graded", [[t6, 1]]),
    },
  });
  const answer = await record;
  if (answer.state !== "read") throw new Error("Expected a read record.");
  expect(answer.readings.slice(-2)).toStrictEqual([
    { at: t5, step: t5, values: { "sample.revision12": 0xabcdef012345 } },
    { at: t6, step: t6, values: { "ci.not_graded": 1 } },
  ]);
  // Control: without the marks, the run holds no reading at t5 or t6.
  const control = await read().record;
  if (control.state !== "read") throw new Error("Expected a read record.");
  expect(control.readings.map(({ at }) => at)).toEqual([t1, t2, t3, t4]);
});

/** Runs `use` with a token file holding `contents`, or with a path to no file when it is null. */
async function withTokenFile(contents: string | null, use: (path: string) => Promise<void>) {
  const directory = mkdtempSync(join(tmpdir(), "mlflow-token-"));
  try {
    const path = join(directory, "token");
    if (contents !== null) writeFileSync(path, contents);
    await use(path);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

/** The configuration of a read whose credential is the token in `path`. */
function tokenFileEnv(path: string): NodeJS.ProcessEnv {
  return {
    ACTIVITY_MLFLOW_URL: url,
    ACTIVITY_MLFLOW_EXPERIMENT: experimentName,
    ACTIVITY_MLFLOW_TOKEN_FILE: path,
  };
}

test("reads with the token in ACTIVITY_MLFLOW_TOKEN_FILE and asks no metadata server", async () => {
  await withTokenFile("file.token-value\n", async (path) => {
    const { record, sent } = read({}, tokenFileEnv(path));
    expect(await record).toMatchObject({ state: "read", runId });
    expect(sent.length).toBeGreaterThan(0);
    for (const { url: address, init } of sent) {
      expect(address.origin).toBe(url);
      expect(new Headers(init.headers).get("Authorization")).toBe("Bearer file.token-value");
    }
  });
});

test("a token file that is missing, empty or no bearer token gives no credential and no request", async () => {
  for (const contents of [null, "\n", "two words\n"])
    await withTokenFile(contents, async (path) => {
      const { record, sent } = read({}, tokenFileEnv(path));
      const result = await record;
      expect(result).toEqual(unknown("read", expect.stringMatching(/^no credential for MLflow: /)));
      expect(JSON.stringify(result)).not.toContain("two words");
      expect(sent).toEqual([]);
    });
});

test("a metadata identity request that fails, is refused or gives an empty token gives no credential", async () => {
  // Each reason says that no credential was got, names the request, and gives the cause.
  const cases: Array<[() => Response | Promise<Response>, RegExp]> = [
    [
      () => Promise.reject(new TypeError("Unable to connect")),
      /credential.*metadata identity.*Unable to connect/,
    ],
    [() => new Response("forbidden", { status: 403 }), /credential.*metadata identity.*\b403\b/],
    [() => new Response("  \n"), /credential.*metadata identity.*no token/],
  ];
  for (const [identity, reason] of cases) {
    const { record, sent } = read({
      answer: (address) =>
        address.hostname === "metadata.google.internal" ? identity() : undefined,
    });
    expect(await record).toEqual(unknown("read", expect.stringMatching(reason)));
    expect(sent.map(({ url: address }) => address.hostname)).toEqual(["metadata.google.internal"]);
  }
});

const impersonateEnv = { ...metadataEnv, ACTIVITY_MLFLOW_IMPERSONATE: account };
const accessToken = "ya29.fixture-access";
const impersonatedToken = "fixture.impersonated-id";

/** Answers as the metadata server's access token and IAM Credentials' generateIdToken do. */
function impersonation(
  replace: { access?: () => Response; generate?: () => Response } = {}
): Answer {
  return (address) => {
    if (address.hostname === "metadata.google.internal" && address.pathname.endsWith("/token"))
      return (
        replace.access?.() ??
        Response.json({ access_token: accessToken, expires_in: 3599, token_type: "Bearer" })
      );
    if (address.hostname === "iamcredentials.googleapis.com")
      return replace.generate?.() ?? Response.json({ token: impersonatedToken });
    return undefined;
  };
}

test("impersonates ACTIVITY_MLFLOW_IMPERSONATE for an ID token of the audience", async () => {
  const { record, sent } = read({ answer: impersonation() }, impersonateEnv);
  expect(await record).toMatchObject({ state: "read", runId });
  const [access, generate, ...mlflow] = sent;
  expect(access?.url.href).toBe(
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
  );
  expect(new Headers(access?.init.headers).get("Metadata-Flavor")).toBe("Google");
  expect(generate?.url.href).toBe(
    `https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/${account}:generateIdToken`
  );
  expect(generate?.init.method).toBe("POST");
  const headers = new Headers(generate?.init.headers);
  expect(headers.get("Authorization")).toBe(`Bearer ${accessToken}`);
  expect(headers.get("Content-Type")).toBe("application/json");
  expect(JSON.parse(String(generate?.init.body))).toEqual({
    audience: "fixture-audience",
    includeEmail: true,
  });
  expect(mlflow.length).toBeGreaterThan(0);
  for (const { url: address, init } of mlflow) {
    expect(address.origin).toBe(url);
    expect(new Headers(init.headers).get("Authorization")).toBe(`Bearer ${impersonatedToken}`);
  }
});

test("a failed access token or ID token request gives no credential, naming the request", async () => {
  // Each reason says that no credential was got, names the request, and gives the cause.
  const cases: Array<[Parameters<typeof impersonation>[0], RegExp, string[]]> = [
    [
      { access: () => new Response("Not Found", { status: 404 }) },
      /credential.*metadata access token.*\b404\b/,
      ["metadata.google.internal"],
    ],
    [
      { access: () => Response.json({ expires_in: 3599, token_type: "Bearer" }) },
      /credential.*metadata access token.*no token/,
      ["metadata.google.internal"],
    ],
    [
      { generate: () => Response.json({ error: { code: 403 } }, { status: 403 }) },
      /credential.*generateIdToken.*\b403\b/,
      ["metadata.google.internal", "iamcredentials.googleapis.com"],
    ],
    [
      { generate: () => Response.json({ token: "" }) },
      /credential.*generateIdToken.*no token/,
      ["metadata.google.internal", "iamcredentials.googleapis.com"],
    ],
  ];
  for (const [replace, reason, hosts] of cases) {
    const { record, sent } = read({ answer: impersonation(replace) }, impersonateEnv);
    expect(await record).toEqual(unknown("read", expect.stringMatching(reason)));
    expect(sent.map(({ url: address }) => address.hostname)).toEqual(hosts);
  }
});

/** The hosts of the credential requests among `sent`: every request not to MLflow. */
const credentialHosts = (sent: readonly Sent[]) =>
  sent.flatMap(({ url: address }) => (address.origin === url ? [] : [address.hostname]));
const sixExperiments = ["ab-one", "cd-two", "ef-three", "gh-four", "ij-five", "kl-six"];

test("a reader gets its credential once, on its first read, and its reads share it", async () => {
  const cases: Array<[NodeJS.ProcessEnv, Parameters<typeof fakeMlflow>[0], string[]]> = [
    [metadataEnv, {}, ["metadata.google.internal"]],
    [
      impersonateEnv,
      { answer: impersonation() },
      ["metadata.google.internal", "iamcredentials.googleapis.com"],
    ],
  ];
  for (const [env, answers, hosts] of cases) {
    const fake = fakeMlflow(answers);
    const reader = createMlflowReader(env, fake.request);
    // Two reads start together, as the record refresh starts several at once; the rest follow.
    const records = await Promise.all(
      sixExperiments.slice(0, 2).map((id) => reader.readRecord(id, never))
    );
    for (const id of sixExperiments.slice(2)) records.push(await reader.readRecord(id, never));
    expect(records.map(({ state }) => state)).toEqual(sixExperiments.map(() => "read"));
    expect(credentialHosts(fake.sent)).toEqual(hosts);
  }
});

test("each reader gets a credential of its own", async () => {
  const fake = fakeMlflow();
  // The record refresh takes every reader from one maker, a new one for each refresh.
  const readers = createMlflowReaders(metadataEnv, fake.request);
  for (const reader of [readers(), readers()])
    expect(await reader.readRecord(experiment, never)).toMatchObject({ state: "read" });
  expect(credentialHosts(fake.sent)).toEqual([
    "metadata.google.internal",
    "metadata.google.internal",
  ]);
});

test("a reader asks for the MLflow experiment's ID once, and a reader that cannot keeps asking", async () => {
  const fake = fakeMlflow();
  const readers = createMlflowReaders(metadataEnv, fake.request);
  const reader = readers();
  for (const id of sixExperiments)
    expect(await reader.readRecord(id, never)).toMatchObject({ state: "read" });
  const byName = (sent: Sent[]) => sent.filter(({ url }) => url.pathname === byNamePath).length;

  expect(byName(fake.sent)).toBe(1);
  expect(byName(fake.sent.slice(0, 3))).toBe(1);
  // A reader of the next refresh asks again, so a renamed or moved experiment is seen.
  expect(await readers().readRecord(experiment, never)).toMatchObject({ state: "read" });
  expect(byName(fake.sent)).toBe(2);
  // Reads that start together share the one request.
  const together = fakeMlflow();
  const shared = createMlflowReaders(metadataEnv, together.request)();
  const records = await Promise.all(sixExperiments.map((id) => shared.readRecord(id, never)));
  expect(records).toEqual(sixExperiments.map(() => expect.objectContaining({ state: "read" })));
  expect(byName(together.sent)).toBe(1);

  let refuse = true;
  const refusing = fakeMlflow({
    answer: (address) =>
      refuse && address.pathname === byNamePath
        ? new Response("Service Unavailable", { status: 503 })
        : undefined,
  });
  const failing = createMlflowReaders(metadataEnv, refusing.request)();
  expect(await failing.readRecord(experiment, never)).toMatchObject({ state: "unknown" });
  refuse = false;
  expect(await failing.readRecord(experiment, never)).toMatchObject({ state: "read" });
  expect(byName(refusing.sent)).toBe(2);
});

test("a reader that gets no credential gives each of its reads the reason, and a later reader asks again", async () => {
  let refuse = true;
  const fake = fakeMlflow({
    answer: (address) =>
      refuse && address.hostname === "metadata.google.internal"
        ? new Response("unavailable", { status: 503 })
        : undefined,
  });
  const readers = createMlflowReaders(metadataEnv, fake.request);
  const failing = readers();
  const records = await Promise.all(sixExperiments.map((id) => failing.readRecord(id, never)));

  expect(records).toEqual(
    sixExperiments.map((id) => ({
      ...unknown("read", expect.stringMatching(/credential.*metadata identity.*\b503\b/)),
      experiment: id,
    }))
  );
  expect(fake.sent.map(({ url: address }) => address.hostname)).toEqual([
    "metadata.google.internal",
  ]);
  refuse = false;
  expect(await readers().readRecord(experiment, never)).toMatchObject({ state: "read" });
  expect(credentialHosts(fake.sent)).toEqual([
    "metadata.google.internal",
    "metadata.google.internal",
  ]);
});

test("a read stopped while it gets the credential leaves the reader's next read to ask again", async () => {
  let hold = true;
  const fake = fakeMlflow({
    answer: (address, init) => {
      if (!hold || address.hostname !== "metadata.google.internal") return undefined;
      hold = false;
      const { promise, reject } = Promise.withResolvers<Response>();
      init.signal?.addEventListener("abort", () => reject(init.signal?.reason), { once: true });
      return promise;
    },
  });
  const reader = createMlflowReader(metadataEnv, fake.request);
  const caller = new AbortController();
  const stopped = reader.readRecord(experiment, caller.signal);
  caller.abort(new Error("step budget spent"));

  await expect(stopped).rejects.toThrow("step budget spent");
  expect(await reader.readRecord(experiment, never)).toMatchObject({ state: "read" });
  expect(credentialHosts(fake.sent)).toEqual([
    "metadata.google.internal",
    "metadata.google.internal",
  ]);
});

test("no active run for the ID is unknown, names no run, and names the ID and the experiment", async () => {
  const { record, sent } = read({ runs: [] });
  const answer = await record;
  expect(answer).toEqual(
    unknown("answer", expect.stringMatching(new RegExp(`${experiment}.* ${experimentName}`)))
  );
  // A caller that names each experiment once can tell that this answer names this ID, and not an
  // ID that this one holds, such as its first word.
  const names = (id: string) =>
    answer.state === "unknown" && answerNamesExperiment(answer.reason, id);
  const firstWord = experiment.slice(0, experiment.indexOf("-"));
  expect([names(experiment), names(firstWord)]).toEqual([true, false]);
  expect(sent.filter(({ url: address }) => address.pathname.endsWith("/get-history"))).toEqual([]);
});

test("two runs for the ID are unknown and name no run, because the launcher gives an ID one run", async () => {
  const other = mlflowRun();
  const otherId = "2b7d50ac19e4426fa8c5de3317b06e90";
  const { record, sent } = read({
    runs: [mlflowRun(), { ...other, info: { ...other.info, run_id: otherId, run_uuid: otherId } }],
  });
  const answer = await record;
  expect(answer).toEqual(unknown("answer", expect.stringContaining(experiment)));
  // It is not the answer for no active run, so the two cases stay apart without the reader's words.
  expect(answer).not.toEqual(await read({ runs: [] }).record);
  // As for no active run: this answer names this ID, and not an ID that this one holds.
  const names = (id: string) =>
    answer.state === "unknown" && answerNamesExperiment(answer.reason, id);
  const firstWord = experiment.slice(0, experiment.indexOf("-"));
  expect([names(experiment), names(firstWord)]).toEqual([true, false]);
  expect(sent.filter(({ url: address }) => address.pathname.endsWith("/get-history"))).toEqual([]);
});

const byNamePath = "/api/2.0/mlflow/experiments/get-by-name";
const searchPath = "/api/2.0/mlflow/runs/search";
const historyPath = "/api/2.0/mlflow/metrics/get-history";

/** Replaces MLflow's answers at `path`. */
function at(path: string, answer: () => Response | Promise<Response>): Answer {
  return (address) => (address.pathname === path ? answer() : undefined);
}

test("MLflow's 401, 403 or redirect is unknown, because MLflow refused the read", async () => {
  const cases: Array<[string, () => Response, number, Run]> = [
    [byNamePath, () => new Response("Invalid credentials", { status: 401 }), 401, noRun],
    [searchPath, () => new Response("Forbidden", { status: 403 }), 403, noRun],
    [
      historyPath,
      () =>
        new Response(null, {
          status: 302,
          headers: { Location: "https://accounts.google.com/o/oauth2/v2/auth" },
        }),
      302,
      theRun,
    ],
  ];
  for (const [path, answer, status, run] of cases) {
    const { record } = read({ answer: at(path, answer) });
    // The reason says that MLflow refused, with the HTTP status it answered.
    expect(await record).toEqual(
      unknown("read", expect.stringMatching(new RegExp(`MLflow.*refused.*\\b${status}\\b`)), run)
    );
  }
});

test("MLflow's other failure status is unknown, naming the status", async () => {
  const { record } = read({
    answer: at(searchPath, () => Response.json({ error_code: "INTERNAL_ERROR" }, { status: 500 })),
  });
  expect(await record).toEqual(unknown("read", expect.stringMatching(/MLflow.*\b500\b/)));
});

test("a request or answer that fails on the way is unknown, because MLflow did not answer", async () => {
  // Each reason names MLflow and gives the cause.
  const cases: Array<[Answer, RegExp, Run]> = [
    [
      at(searchPath, () => Promise.reject(new TypeError("Unable to connect"))),
      /MLflow.*Unable to connect/,
      noRun,
    ],
    [
      at(
        historyPath,
        () =>
          new Response(
            new ReadableStream({
              start(controller) {
                controller.error(new Error("connection reset"));
              },
            })
          )
      ),
      /MLflow.*connection reset/,
      theRun,
    ],
  ];
  for (const [answer, reason, run] of cases) {
    const { record } = read({ answer });
    expect(await record).toEqual(unknown("read", expect.stringMatching(reason), run));
  }
});

test("an answer that is not JSON, or not of MLflow's shape, is unknown and not a partial record", async () => {
  const cases: Array<[Answer, RegExp, Run]> = [
    [
      at(
        byNamePath,
        () => new Response("<html>Sign in</html>", { headers: { "Content-Type": "text/html" } })
      ),
      /experiments\/get-by-name is not JSON/,
      noRun,
    ],
    [
      at(byNamePath, () => Response.json({ experiment: { name: experimentName } })),
      /experiments\/get-by-name is not of the expected shape/,
      noRun,
    ],
    [
      at(searchPath, () => Response.json({ runs: [{ info: { run_id: 7 } }] })),
      /runs\/search is not of the expected shape/,
      noRun,
    ],
    [
      at(historyPath, () =>
        Response.json({
          metrics: [{ key: "checked.points", value: 0, timestamp: "1992000000000", step: 1 }],
        })
      ),
      /metrics\/get-history is not of the expected shape/,
      theRun,
    ],
    [
      // A safe integer, but past the last date JavaScript can name.
      at(historyPath, () =>
        Response.json({
          metrics: [{ key: "checked.points", value: 0, timestamp: 8_700_000_000_000_000, step: 1 }],
        })
      ),
      /metrics\/get-history is not of the expected shape/,
      theRun,
    ],
  ];
  for (const [answer, reason, run] of cases) {
    const { record } = read({ answer });
    expect(await record).toEqual(unknown("read", expect.stringMatching(reason), run));
  }
});

test("an abort of the caller's signal throws and cancels the request in flight", async () => {
  for (const host of ["metadata.google.internal", "mlflow.example.test"]) {
    const caller = new AbortController();
    let inFlight: AbortSignal | null | undefined;
    const fake = fakeMlflow({
      answer: (address, init) => {
        if (address.hostname !== host) return undefined;
        inFlight = init.signal;
        caller.abort(new Error("step budget spent"));
        return Promise.reject(caller.signal.reason);
      },
    });
    await expect(
      createMlflowReader(metadataEnv, fake.request).readRecord(experiment, caller.signal)
    ).rejects.toThrow("step budget spent");
    expect(inFlight?.aborted).toBe(true);
  }
});

test("follows next_page_token through a history's pages", async () => {
  // MLflow's page tokens are base64 of an offset, such as {"offset": 2} and {"offset": 3}.
  const pages: Record<string, unknown> = {
    "": {
      metrics: series("checked.points", [
        [t1, 0],
        [t2, 0],
      ]),
      next_page_token: "eyJvZmZzZXQiOiAyfQ==",
    },
    "eyJvZmZzZXQiOiAyfQ==": {
      metrics: series("checked.points", [[t3, 0]]),
      next_page_token: "eyJvZmZzZXQiOiAzfQ==",
    },
    "eyJvZmZzZXQiOiAzfQ==": { metrics: series("checked.points", [[t4, 0]]) },
  };
  const { record, sent } = read({
    histories: {},
    answer: (address) =>
      address.searchParams.get("metric_key") === "checked.points"
        ? Response.json(pages[address.searchParams.get("page_token") ?? ""])
        : undefined,
  });
  expect(await record).toStrictEqual({
    experiment,
    state: "read",
    ...theRun,
    readings: [
      { at: t1, step: t1, values: { "checked.points": 0 } },
      { at: t2, step: t2, values: { "checked.points": 0 } },
      { at: t3, step: t3, values: { "checked.points": 0 } },
      { at: t4, step: t4, values: { "checked.points": 0 } },
    ],
  });
  expect(
    sent
      .filter(({ url: address }) => address.searchParams.get("metric_key") === "checked.points")
      .map(({ url: address }) => [
        address.searchParams.get("page_token"),
        address.searchParams.get("max_results"),
      ])
  ).toEqual([
    [null, "25000"],
    ["eyJvZmZzZXQiOiAyfQ==", "25000"],
    ["eyJvZmZzZXQiOiAzfQ==", "25000"],
  ]);
});

test("a key with no history never appears in a reading", async () => {
  const { "checked.built.links": _links, ...withoutLinks } = histories;
  const { record } = read({ histories: withoutLinks });
  const result = await record;
  expect(
    result.state === "read" && result.readings.map(({ at, values }) => [at, values])
  ).toStrictEqual([
    [
      t1,
      {
        "checked.points": 0,
        "total.points": 9,
        "checked.built.functions": 0,
        "checked.built.proofs": 0,
        "total.functions": 417,
      },
    ],
    [
      t2,
      {
        "checked.points": 0,
        "total.points": 9,
        "checked.built.functions": 3,
        "checked.built.proofs": 3,
        "total.functions": 417,
      },
    ],
    [
      t3,
      {
        "checked.points": 0,
        "total.points": 9,
        "checked.built.proofs": 42,
        "total.functions": 417,
      },
    ],
    [
      t4,
      {
        "checked.points": 0,
        "total.points": 9,
        "checked.built.functions": 42,
        "checked.built.proofs": 42,
        "total.functions": 417,
      },
    ],
  ]);
});

test("reads the thirteen histories in parallel", async () => {
  let open = 0;
  let most = 0;
  const { record } = read({
    answer: async (address) => {
      if (address.pathname !== historyPath) return undefined;
      open++;
      most = Math.max(most, open);
      // A read in parallel starts every history request before this turn ends.
      await Promise.resolve();
      open--;
      return undefined;
    },
  });
  expect(await record).toMatchObject({ state: "read" });
  expect(most).toBe(13);
});

test("when one history read fails, the read aborts the other twelve", async () => {
  const held: AbortSignal[] = [];
  const { record } = read({
    answer: (address, init) => {
      if (address.pathname !== historyPath) return undefined;
      if (address.searchParams.get("metric_key") === "total.points")
        return new Response(null, { status: 500 });
      // These answer only when their request is aborted.
      const signal = init.signal as AbortSignal;
      held.push(signal);
      const { promise, reject } = Promise.withResolvers<Response>();
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  });
  expect(await record).toEqual(unknown("read", expect.stringMatching(/\b500\b/), theRun));
  expect(held.map((signal) => signal.aborted)).toEqual(Array(12).fill(true));
});

test("a value that is not a finite number is unknown, not a reading, and names the run", async () => {
  const cases: Array<[Answer | undefined, Record<string, Point[]>, RegExp]> = [
    [
      undefined,
      {
        ...histories,
        "checked.built.proofs": series("checked.built.proofs", [
          [t1, 0],
          [t2, "NaN"],
        ]),
      },
      /checked\.built\.proofs at 2033-02-14T14:22:03\.000Z .*NaN/,
    ],
    [
      undefined,
      { ...histories, "total.points": series("total.points", [[t3, "-Infinity"]]) },
      /total\.points at 2033-02-15T14:21:01\.000Z .*-Infinity/,
    ],
    [
      // JSON has no infinity, but a number past a double's range parses as one.
      at(
        historyPath,
        () =>
          new Response(
            `{"metrics":[{"key":"checked.points","value":1e400,"timestamp":${t4},"step":${t4}}]}`,
            { headers: { "Content-Type": "application/json" } }
          )
      ),
      histories,
      /checked\.points at 2033-02-16T14:21:22\.000Z .*Infinity/,
    ],
  ];
  for (const [answer, known, reason] of cases) {
    const { record } = read({ histories: known, answer });
    expect(await record).toEqual(unknown("answer", expect.stringMatching(reason), theRun));
  }
});

test("two readings of a key at one time and step conflict when their values differ", async () => {
  const conflicting = read({
    histories: {
      "checked.built.proofs": series("checked.built.proofs", [
        [t1, 0],
        [t2, 3],
        [t2, 4],
      ]),
    },
  });
  expect(await conflicting.record).toEqual(
    unknown(
      "answer",
      expect.stringMatching(/conflicting .*checked\.built\.proofs at 2033-02-14T14:22:03\.000Z/),
      theRun
    )
  );
  const repeated = read({
    histories: {
      "checked.built.proofs": series("checked.built.proofs", [
        [t1, 0],
        [t2, 3],
        [t2, 3],
      ]),
    },
  });
  const result = await repeated.record;
  expect(result.state === "read" && result.readings).toStrictEqual([
    { at: t1, step: t1, values: { "checked.built.proofs": 0 } },
    { at: t2, step: t2, values: { "checked.built.proofs": 3 } },
  ]);
});

test("readings come oldest first, by time and then step, in whatever order MLflow lists them", async () => {
  const { record } = read({
    histories: {
      "checked.points": series("checked.points", [
        [t3, 0],
        [t1, 0, 2],
        [t1, 0, 1],
      ]),
      "total.points": series("total.points", [[t2, 9]]),
    },
  });
  const result = await record;
  expect(result.state === "read" && result.readings).toStrictEqual([
    { at: t1, step: 1, values: { "checked.points": 0 } },
    { at: t1, step: 2, values: { "checked.points": 0 } },
    { at: t2, step: t2, values: { "total.points": 9 } },
    { at: t3, step: t3, values: { "checked.points": 0 } },
  ]);
});

test("the run's experiment.repo tag gives owner/name only for a GitHub repository URL", async () => {
  const cases: Array<[string | null, string | null]> = [
    ["https://github.com/fixture-meadow/tally-lab.git", "fixture-meadow/tally-lab"],
    ["https://github.com/fixture-meadow/tally-lab/", "fixture-meadow/tally-lab"],
    ["https://github.com/fixture-meadow/tally-lab.git/", "fixture-meadow/tally-lab"],
    ["https://github.com/fixture-meadow/tally.lab_two", "fixture-meadow/tally.lab_two"],
    ["http://github.com/fixture-meadow/tally-lab", null],
    ["https://gitlab.com/fixture-meadow/tally-lab", null],
    ["https://github.com/fixture-meadow", null],
    ["https://github.com/fixture-meadow/tally-lab/tree/main", null],
    ["https://github.com/fixture-meadow/..", null],
    ["git@github.com:fixture-meadow/tally-lab.git", null],
    [null, null],
  ];
  for (const [repo, repository] of cases) {
    const { record } = read({ runs: [mlflowRun(repo)] });
    expect([repo, await record]).toMatchObject([repo, { state: "read", repository }]);
  }
});

const runRecord: RunRecord = {
  experiment,
  state: "read",
  ...theRun,
  readings: [
    { at: t1, step: t1, values: { "checked.points": 0, "total.points": 9 } },
    { at: t2, step: t2, values: { "checked.built.proofs": 3 } },
    { at: t3, step: t3, values: { "checked.built.proofs": 42 } },
    { at: t4, step: t4, values: { "checked.built.proofs": 42 } },
  ],
};

test("a window holds the readings at or after its start and before its end, and its newest time", () => {
  expect(recordInWindow(runRecord, t2, t4)).toStrictEqual({
    readings: [
      { at: t2, step: t2, values: { "checked.built.proofs": 3 } },
      { at: t3, step: t3, values: { "checked.built.proofs": 42 } },
    ],
    reason: null,
    version: t3,
  });
});

test("a window with no reading names the newest reading before it", () => {
  expect(recordInWindow(runRecord, t3 + 1, t4)).toEqual({
    readings: [],
    reason: expect.stringContaining("2033-02-15T14:21:01.000Z"),
    version: null,
  });
  expect(
    recordInWindow(
      runRecord,
      Date.parse("2033-02-16T15:21:22Z"),
      Date.parse("2033-02-16T16:21:22Z")
    )
  ).toEqual({
    readings: [],
    reason: expect.stringContaining("2033-02-16T14:21:22.000Z"),
    version: null,
  });
});

test("a window before the run's first reading says the run holds none before its end", () => {
  for (const run of [runRecord, { ...runRecord, readings: [] }])
    expect(
      recordInWindow(run, Date.parse("2033-02-14T10:00:00Z"), Date.parse("2033-02-14T12:00:00Z"))
    ).toEqual({
      readings: [],
      reason: expect.stringContaining("no reading before the window's end"),
      version: null,
    });
});

test("an unknown record gives no readings, no version and its own reason", () => {
  const record: RunRecord = {
    experiment,
    state: "unknown",
    ...noRun,
    failure: "read",
    reason: "MLflow refused the read: HTTP 401",
  };
  expect(recordInWindow(record, t1, t4)).toStrictEqual({
    readings: [],
    reason: "MLflow refused the read: HTTP 401",
    version: null,
  });
});

interface RecordCase {
  name: string;
  search: { answer?: unknown; status?: number };
  history?: Record<string, Array<{ metrics?: unknown[]; next_page_token?: string }> | undefined>;
  record: {
    metrics: string[];
    run_id: string | null;
    run_name: string | null;
    repository: string | null;
    readings: Array<{ at: string; step: number; values: Record<string, number | undefined> }>;
    reason: string | null;
  };
  version: string | null;
}

/** The MLflow experiment ID of the cases' runs, from the file's own search answers. */
function caseExperimentId(cases: RecordCase[]): string {
  for (const recordCase of cases) {
    const answer = recordCase.search.answer as
      | { runs?: Array<{ info?: { experiment_id?: string } }> }
      | undefined;
    const found = answer?.runs?.[0]?.info?.experiment_id;
    if (found) return found;
  }
  throw new Error("The shared cases name no MLflow experiment ID.");
}

/** Serves a shared case's MLflow answers as the case file's `answers` says. */
function caseRequest(recordCase: RecordCase, experimentId: string) {
  return async (input: URL, init: RequestInit): Promise<Response> => {
    if (input.hostname === "metadata.google.internal") return new Response(idToken);
    switch (input.pathname) {
      case byNamePath:
        return input.searchParams.get("experiment_name") === experimentName
          ? Response.json({
              experiment: {
                experiment_id: experimentId,
                name: experimentName,
                lifecycle_stage: "active",
              },
            })
          : Response.json({}, { status: 404 });
      case searchPath: {
        const asked = JSON.parse(String(init.body)) as { experiment_ids: string[] };
        if (asked.experiment_ids.join() !== experimentId) return Response.json({}, { status: 404 });
        return recordCase.search.status === undefined
          ? Response.json(recordCase.search.answer)
          : new Response(null, { status: recordCase.search.status });
      }
      case historyPath: {
        const pages = recordCase.history?.[input.searchParams.get("metric_key") ?? ""];
        if (!pages) return Response.json({});
        const token = input.searchParams.get("page_token");
        const page =
          pages[token === null ? 0 : pages.findIndex((p) => p.next_page_token === token) + 1];
        return page ? Response.json(page) : Response.json({}, { status: 404 });
      }
    }
    return Response.json({}, { status: 404 });
  };
}

test("every shared case of the record gives the case's record and version", async () => {
  const cases: RecordCase[] = caseFile.cases;
  const experimentId = caseExperimentId(cases);
  const from = Date.parse(caseFile.from);
  const to = Date.parse(caseFile.to);
  expect(cases.length).toBeGreaterThan(0);
  for (const recordCase of cases) {
    const record = await createMlflowReader(
      metadataEnv,
      caseRequest(recordCase, experimentId)
    ).readRecord(caseFile.experiment, never);
    const windowed = recordInWindow(record, from, to);
    const expected = recordCase.record;
    const actual: unknown = {
      name: recordCase.name,
      record: {
        metrics: [...recordMetrics],
        run_id: record.runId,
        run_name: record.runName,
        repository: record.repository,
        readings: windowed.readings,
        reason: windowed.reason,
      },
      version: windowed.version,
    };
    expect(actual).toEqual({
      name: recordCase.name,
      record: {
        ...expected,
        readings: expected.readings.map((reading) => ({ ...reading, at: Date.parse(reading.at) })),
        reason: expected.reason === "*" ? expect.any(String) : expected.reason,
      },
      version: recordCase.version === null ? null : Date.parse(recordCase.version),
    });
  }
});
