import { expect, test } from "bun:test";
import {
  type ExperimentMembership,
  experimentMembershipQuery,
  labelMembershipQuery,
  parseLegacyExperimentConfig,
  readExperimentMemberships,
  readLabelMemberships,
} from "./experiments";
import { createReader } from "./store";
import { storeAnswer } from "./store.fixture";

const cut = {
  from: 1_900_000_000_000,
  to: 1_900_000_060_000,
  previous: null,
  observedAt: 1_900_000_120_000,
};
const legacy = { host: "fixture'host", root: "/fixture/trials[old]" };
const modernRow: ExperimentMembership = {
  experimentId: "a1-demo",
  host: "linux-experiments",
  sessionId: "same-session",
  title: null,
  role: "worker",
  startedAt: cut.from,
  endedAt: null,
  evidence: "experiment_path",
};
const legacyRow: ExperimentMembership = {
  experimentId: "Trial-A",
  host: legacy.host,
  sessionId: "same-session",
  title: "Fixture",
  role: null,
  startedAt: cut.from,
  endedAt: cut.from + 1,
  evidence: "trial_folder",
};

async function* collectHttp(raw: unknown[], requests: FormData[]) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      requests.push(await request.formData());
      return storeAnswer(raw.map((row) => JSON.stringify(row)).join("\n"));
    },
  });
  try {
    const store = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
    yield* readExperimentMemberships(store, cut, legacy, new AbortController().signal);
  } finally {
    await server.stop(true);
  }
}

test("streams separate host-qualified rows and binds the legacy and observation inputs", async () => {
  const requests: FormData[] = [];
  const actual = await Array.fromAsync(
    collectHttp(
      [
        { ...modernRow, startedAt: String(modernRow.startedAt), ignored: true },
        { ...legacyRow, endedAt: String(legacyRow.endedAt) },
      ],
      requests
    )
  );
  expect(actual).toEqual([modernRow, legacyRow]);
  expect(requests).toHaveLength(1);
  const form = requests[0];
  if (form === undefined) throw new Error("No experiment query reached the store.");
  const sql = String(form.get("query"));
  expect(sql).toContain("{legacyHost:String}");
  expect(sql).toContain("{legacyRoot:String}");
  expect(sql).not.toContain(legacy.host);
  expect(sql).not.toContain(legacy.root);
  expect(form.get("param_legacyHost")).toBe("fixture\\'host");
  expect(form.get("param_legacyRoot")).toBe(legacy.root);
  expect(form.get("param_from")).toBe(String(cut.from));
  expect(form.get("param_to")).toBe(String(cut.to));
  expect(form.get("param_observedAt")).toBe(String(cut.observedAt));
});

test("rejects an invalid membership row without returning its fields in the error", async () => {
  await expect(
    Array.fromAsync(collectHttp([{ ...modernRow, evidence: "title" }], []))
  ).rejects.toThrow("The activity store returned an invalid experiment membership row.");
});

test("returns the first membership before the HTTP response ends", async () => {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      return new Response(
        new ReadableStream({
          start(stream) {
            stream.enqueue(new TextEncoder().encode(`${JSON.stringify(modernRow)}\n`));
          },
        }),
        { headers: { "X-ClickHouse-Summary": '{"result_rows":"2"}' } }
      );
    },
  });
  const reader = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
  const signal = AbortSignal.timeout(1_000);
  const rows = readExperimentMemberships(reader, cut, undefined, signal)[Symbol.asyncIterator]();
  try {
    expect(await rows.next()).toEqual({ value: modernRow, done: false });
  } finally {
    await rows.return?.();
    await server.stop(true);
  }
});

test("omits the legacy branch and parameters when no legacy source is configured", () => {
  const query = experimentMembershipQuery(cut, undefined);
  expect(query.sql).not.toContain("{legacyHost:String}");
  expect(query.sql).not.toContain("{legacyRoot:String}");
  expect(query.params).toEqual({ from: cut.from, to: cut.to, observedAt: cut.observedAt });
});

test("rejects a reversed event window or a fractional observation", () => {
  expect(() => experimentMembershipQuery({ ...cut, from: cut.to }, undefined)).toThrow(RangeError);
  expect(() => experimentMembershipQuery({ ...cut, observedAt: 0.5 }, undefined)).toThrow(
    RangeError
  );
});

test("streams a label's membership rows and binds only the window, the observation and every issue", async () => {
  const labelRow: ExperimentMembership = {
    experimentId: "ACME/experiment:exp-a",
    host: "box-1",
    sessionId: "tied-session",
    title: "Worker · ACME-1",
    role: "worker",
    startedAt: cut.from,
    endedAt: null,
    evidence: "issue_label",
  };
  const requests: FormData[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      requests.push(await request.formData());
      return storeAnswer(JSON.stringify({ ...labelRow, startedAt: String(labelRow.startedAt) }));
    },
  });
  try {
    const store = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
    expect(
      await Array.fromAsync(readLabelMemberships(store, cut, AbortSignal.timeout(5_000)))
    ).toEqual([labelRow]);
  } finally {
    await server.stop(true);
  }
  const form = requests[0];
  if (form === undefined) throw new Error("No label query reached the store.");
  expect([...form.keys()].filter((key) => key.startsWith("param_")).sort()).toEqual([
    "param_from",
    "param_issueKeys",
    "param_observedAt",
    "param_to",
  ]);
  expect(form.get("param_from")).toBe(String(cut.from));
  expect(form.get("param_to")).toBe(String(cut.to));
  expect(form.get("param_observedAt")).toBe(String(cut.observedAt));
  expect(form.get("param_issueKeys")).toBe("[]");
});

test("rejects a reversed window or a fractional observation for the label read", () => {
  expect(() => labelMembershipQuery({ ...cut, from: cut.to })).toThrow(RangeError);
  expect(() => labelMembershipQuery({ ...cut, observedAt: 0.5 })).toThrow(RangeError);
});

test("reads both legacy values or neither and rejects incomplete or invalid configuration", () => {
  expect(parseLegacyExperimentConfig({})).toBeUndefined();
  expect(
    parseLegacyExperimentConfig({
      ACTIVITY_LEGACY_EXPERIMENT_HOST: legacy.host,
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: legacy.root,
    })
  ).toEqual(legacy);
  expect(() =>
    parseLegacyExperimentConfig({ ACTIVITY_LEGACY_EXPERIMENT_HOST: legacy.host })
  ).toThrow();
  expect(() =>
    parseLegacyExperimentConfig({ ACTIVITY_LEGACY_EXPERIMENT_ROOT: legacy.root })
  ).toThrow();
  expect(() =>
    parseLegacyExperimentConfig({
      ACTIVITY_LEGACY_EXPERIMENT_HOST: "",
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: legacy.root,
    })
  ).toThrow();
  expect(() =>
    parseLegacyExperimentConfig({
      ACTIVITY_LEGACY_EXPERIMENT_HOST: legacy.host,
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: "relative/trials",
    })
  ).toThrow();
});
