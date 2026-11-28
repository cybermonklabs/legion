/** The Evals tab's declared charts, check row k21 (dispatch://INFRA-2918/artifact/plan-md, D10,
 *  D21, T28), on readings of this file's own: what the eval register stores of each eval's
 *  declared charts and answer, version by version, and refuses of a spec the eval platform's rules
 *  refuse or of a credential of another project; and a declared chart of every kind the tab draws
 *  from synthetic readings, read after the first paint. The row that draws the four evals' charts
 *  from their own documents, which only a build-farm Job stages, is
 *  e2e/evals-declared-k21.e2e.ts, in a project of its own (`k21SpecNames`,
 *  e2e/configurations.ts). */
import { randomUUID } from "node:crypto";

import type { EvalDetailResponse } from "../web/src/api/types";
import { baseUrl, createProject, registerEval, userHeaders } from "./api";
import {
  chartFigure,
  evalsViews,
  getJson,
  logReadings,
  NO_DAEMON,
  openTab,
  postReadings,
  type ReadingInput,
  readEvalDetail,
  recordLive,
  snapshotsOf,
  subscribedViews,
  windowQuery,
} from "./evals-seed";
import { paintedSection } from "./evals-tab";
import { fakeBrokerToken } from "./fake-broker-token";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";

/** The project every declared eval of these rows is written to. */
const DECLARED = "EVALK";

// ---------------------------------------------------------------------------------------------
// The other kinds, from synthetic fixtures of this file's own.

/** An eval that declares one chart of every kind the validator accepts (the base specs of
 *  internal/dispatch/evals/charts/testdata/corpus.json), `pending` twice, as a mock-up and as a
 *  placeholder, and `network` and `architecture` with no `graph`. */
const EVERY_KIND = {
  charts: [
    { id: "xy-chart", kind: "xy", title: "Wait over time", y: { series: "wait" } },
    { id: "band-chart", kind: "band", title: "Wait spread", y: { series: "wait-band" } },
    { id: "bar-chart", kind: "bar", title: "Counts", y: { series: "count" } },
    { id: "stacked-chart", kind: "stacked-bar", title: "Stacked counts", y: { series: "stack" } },
    { id: "grid-chart", kind: "grid", title: "Cells", y: { series: "cells" } },
    { id: "interval-chart", kind: "interval", title: "Shares", y: { series: "share" } },
    {
      id: "lanes-chart",
      kind: "lanes",
      title: "States",
      value_states: [{ label: "Done", state: "proved" }],
      y: { series: "state" },
    },
    {
      id: "number-chart",
      kind: "number",
      series: ["total"],
      title: "Total",
      approved: "dispatch://ACME-1/ask/1",
    },
    { id: "prose-chart", kind: "prose", paragraphs: ["One paragraph."], title: "Notes" },
    {
      columns: [],
      id: "runs-chart",
      kind: "runs",
      name: "loss",
      step_label: "Step",
      title: "Runs",
    },
    {
      columns: [{ col: "a", label: "A" }],
      id: "text-chart",
      kind: "text",
      series: "grid",
      title: "Text",
    },
    { color: "status", id: "network-chart", kind: "network", size: "weight", title: "Network" },
    {
      bins: [1, 2, 3],
      id: "architecture-chart",
      kind: "architecture",
      title: "Architecture",
      value_series: "risk",
    },
    {
      approved: "dispatch://ACME-1/ask/1",
      builder: "dispatch://ACME-9",
      id: "pending-mockup",
      kind: "pending",
      mockup: {
        points: [{ series: "a", x: 1, y: 2 }],
        shape: "line",
        submitted_at: "2026-11-11T09:00:00Z",
        submitted_by: "Ann",
        x: { label: "Day", unit: "" },
        y: { label: "Count", unit: "tasks" },
      },
      title: "Coming next",
    },
    {
      approved: "dispatch://ACME-1/ask/1",
      builder: "dispatch://ACME-9",
      id: "pending-placeholder",
      kind: "pending",
      title: "Coming later",
    },
  ],
  slug: "e2e-every-kind",
} as const;

/** The readings EVERY_KIND's charts read, in 2026-11-0x. */
const EVERY_KIND_READINGS: readonly ReadingInput[] = [
  ...[3, 5, 4].map((value, day) => ({
    measured_at: `2026-11-0${day + 1}T12:00:00Z`,
    row_kind: "point",
    series: "wait",
    value,
  })),
  ...[3, 5].map((value, day) => ({
    ci_high: value + 1,
    ci_low: value - 1,
    measured_at: `2026-11-0${day + 1}T12:00:00Z`,
    row_kind: "point",
    series: "wait-band",
    value,
  })),
  ...["a", "b"].flatMap((row, index) => [
    {
      measured_at: "2026-11-02T12:00:00Z",
      row_key: row,
      row_kind: "row",
      series: "count",
      value: index + 2,
    },
    {
      col: "x",
      measured_at: "2026-11-02T12:00:00Z",
      row_key: row,
      row_kind: "row",
      series: "stack",
      value: index + 1,
    },
    {
      col: "c1",
      measured_at: "2026-11-02T12:00:00Z",
      row_key: row,
      row_kind: "row",
      series: "cells",
      value: index + 4,
    },
    {
      ci_high: 0.6,
      ci_low: 0.2,
      measured_at: "2026-11-02T12:00:00Z",
      row_key: row,
      row_kind: "row",
      series: "share",
      value: 0.4,
    },
  ]),
  {
    measured_at: "2026-11-02T12:00:00Z",
    row_key: "lane-1",
    row_kind: "row",
    series: "state",
    value: 1,
  },
  { measured_at: "2026-11-03T12:00:00Z", row_kind: "point", series: "total", value: 7 },
  {
    col: "1",
    measured_at: "2026-11-02T12:00:00Z",
    row_key: "run-1",
    row_kind: "row",
    series: "loss",
    value: 0.9,
  },
  {
    col: "2",
    measured_at: "2026-11-02T13:00:00Z",
    row_key: "run-1",
    row_kind: "row",
    series: "loss",
    value: 0.5,
  },
  {
    col: "a",
    measured_at: "2026-11-02T12:00:00Z",
    row_key: "r1",
    row_kind: "row",
    series: "grid",
    value: 3,
  },
  {
    attributes: { status: "ok", weight: 3 },
    measured_at: "2026-11-02T12:00:00Z",
    row_key: "n1",
    row_kind: "node",
    series: "network",
    value: 1,
  },
  {
    attributes: { column: 0, label: "Part one", row: 0 },
    measured_at: "2026-11-02T12:00:00Z",
    row_key: "p1",
    row_kind: "part",
    series: "risk",
    value: 2,
  },
];

/** EVERY_KIND's window. */
const EVERY_KIND_WINDOW = { from: "2026-11-01T00:00:00Z", to: "2026-11-04T00:00:00Z" } as const;

// SLOW(>=2s): writes an eval of every kind and opens its tab, recording the first paint.
test("every other declared kind draws from synthetic readings, read after the first paint @evals k21", async ({
  page,
}) => {
  await createProject({ key: DECLARED, name: "Evals declared charts" });
  await logReadings(DECLARED, EVERY_KIND.slug, EVERY_KIND_READINGS);
  await registerEval(DECLARED, {
    charts: EVERY_KIND.charts.map((chart) => ({ ...chart })),
    slug: EVERY_KIND.slug,
  });
  const record = recordLive(page);
  await openTab(page, DECLARED, `${windowQuery(EVERY_KIND_WINDOW)}&compare=off`);
  const logged = await paintedSection(page, "logged");
  const declared = logged.locator(`[data-declared="${EVERY_KIND.slug}"]`);

  for (const chart of EVERY_KIND.charts) {
    const section = declared.locator(`section[data-declared-chart="${chart.id}"]`);
    await expect(section, chart.id).toHaveAttribute("data-declared-kind", chart.kind);
    const figure = section.locator("figure[data-chart]").first();
    await expect(figure, chart.id).toBeVisible();
    await expect(
      figure.getByRole("button", { exact: true, name: "Table" }),
      chart.id
    ).toBeVisible();
  }
  // A pending chart takes no compare range (spec R20); its mock-up and its placeholder both draw.
  for (const id of ["pending-mockup", "pending-placeholder"]) {
    const figure = chartFigure(declared, `${EVERY_KIND.slug}/${id}`);
    await expect(figure.getByRole("checkbox", { name: "Compare" }), id).toHaveCount(0);
  }

  // The first paint reads no declared chart: the eval's detail, which holds its charts, is read
  // and its charts' items views subscribed only once every evals view has painted (plan D25).
  const painted = Math.max(
    ...evalsViews(record, DECLARED).map(
      (view) => snapshotsOf(record.received, view.sub)[0]?.at ?? Number.POSITIVE_INFINITY
    )
  );
  const detailPath = `/api/v1/projects/${DECLARED}/evals/${EVERY_KIND.slug}`;
  const details = record.requests.filter(({ url }) => url.pathname === detailPath);
  expect(details.length).toBeGreaterThan(0);
  expect(details.filter(({ at }) => at < painted).map(({ url }) => url.href)).toEqual([]);
  expect(
    subscribedViews(record.sent)
      .filter((view) => view.kind === "items" && view.slug === EVERY_KIND.slug && view.at < painted)
      .map((view) => view.query.toString())
  ).toEqual([]);
});

// SLOW(>=2s): writes two versions of an eval's charts and answer and opens its tab.
test("a second version of charts and answer stands beside the first @evals k21", async ({
  page,
}) => {
  const slug = "e2e-versioned";
  const first = {
    answer: "The first answer.",
    charts: [{ id: "v-chart", kind: "xy", title: "First chart", y: { series: "wait" } }],
  };
  const second = {
    answer: "The second answer.",
    charts: [{ id: "v-chart", kind: "xy", title: "Second chart", y: { series: "wait" } }],
  };
  await createProject({ key: DECLARED, name: "Evals declared charts" });
  await logReadings(
    DECLARED,
    slug,
    EVERY_KIND_READINGS.filter((reading) => reading.series === "wait")
  );
  await registerEval(DECLARED, { ...first, slug });
  await registerEval(DECLARED, { ...second, slug });

  const read = await getJson<EvalDetailResponse>(
    `/api/v1/projects/${DECLARED}/evals/${slug}?limit=10`
  );
  const versions = read.items ?? [];
  const holding = (answer: string) =>
    versions.find((version) => version.definition.answer === answer);
  expect(versions[0]?.definition.answer).toBe(second.answer);
  expect(versions[0]?.charts).toEqual(second.charts);
  expect(holding(first.answer)?.charts).toEqual(first.charts);
  expect(holding(first.answer)?.definition.version ?? 0).toBeLessThan(
    versions[0]?.definition.version ?? 0
  );

  // The tab draws the newest version's chart and answer.
  await openTab(page, DECLARED, `${windowQuery(EVERY_KIND_WINDOW)}&compare=off`);
  const declared = (await paintedSection(page, "logged")).locator(`[data-declared="${slug}"]`);
  await expect(declared.locator("[data-answer]")).toHaveText(second.answer);
  await expect(declared.locator('section[data-declared-chart="v-chart"]')).toHaveAttribute(
    "aria-label",
    second.charts[0].title
  );
});

/** A register write sent as alice with no check of its answer: its status and body. */
async function postRegister(
  body: object
): Promise<{ status: number; body: { code?: string; field?: string } }> {
  const written = await fetch(new URL(`/api/v1/projects/${DECLARED}/evals`, baseUrl), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method: "POST",
  });
  // Dispatch's refusal body (ErrorBody, with the field a chart refusal names), or its answer.
  const answer = (await written.json()) as { code?: string; field?: string };
  return { body: answer, status: written.status };
}

/** Specs the eval platform's rules refuse, each with the field its first refusal names (the
 *  validator corpus's cases of these names). */
const BAD_SPECS = [
  {
    charts: [
      {
        color: "status",
        graph: { source_prefix: "/abs/", team: "demo" },
        id: "network-chart",
        kind: "network",
        size: "weight",
        title: "A chart",
      },
    ],
    field: "charts[0].graph.source_prefix",
  },
  {
    charts: [
      {
        bins: [1, 2, 3],
        graph: { source_prefix: "a/" },
        id: "architecture-chart",
        kind: "architecture",
        title: "A chart",
        value_series: "risk",
      },
    ],
    field: "charts[0].graph.team",
  },
] as const;

// SLOW(>=2s): sends refused register writes of a new eval and of one that stands.
test("a spec the platform's rules refuse is refused naming its field, and nothing is written @evals k21", async ({
  page,
}) => {
  await createProject({ key: DECLARED, name: "Evals declared charts" });
  const standing = "e2e-standing";
  await logReadings(
    DECLARED,
    standing,
    EVERY_KIND_READINGS.filter((reading) => reading.series === "wait")
  );
  const before = await readEvalDetail(DECLARED, standing);
  for (const bad of BAD_SPECS) {
    for (const slug of ["e2e-never-written", standing]) {
      const refused = await postRegister({ charts: bad.charts, slug });
      expect(refused.status, `${slug} ${bad.field}`).toBe(400);
      expect(refused.body, `${slug} ${bad.field}`).toMatchObject({
        code: "CHART_SPEC_INVALID",
        field: bad.field,
      });
    }
  }
  expect((await readEvalDetail(DECLARED, "e2e-never-written")).status).toBe(404);
  expect((await readEvalDetail(DECLARED, standing)).body).toEqual(before.body);

  // The tab draws the standing eval as it was: no declared chart.
  await openTab(page, DECLARED, `${windowQuery(EVERY_KIND_WINDOW)}&compare=off`);
  const logged = await paintedSection(page, "logged");
  await expect(logged.locator(`[data-eval="${standing}"]`)).toBeVisible();
  await expect(logged.locator("[data-declared]")).toHaveCount(0);
});

// ---------------------------------------------------------------------------------------------
// A credential of another project (ledger item 59).

/** The one curve every DPoP proof is made with: ES256, the only one Dispatch accepts. */
const CURVE = { name: "ECDSA", namedCurve: "P-256" } as const;

function base64url(bytes: ArrayBuffer | string): string {
  return Buffer.from(typeof bytes === "string" ? bytes : new Uint8Array(bytes)).toString(
    "base64url"
  );
}

async function sha256(text: string): Promise<string> {
  return base64url(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text)));
}

/** A token the harness's broker (e2e/fake-broker.ts) answers live, traded for a session acting
 *  for alice and scoped to `project` alone (`project_scope` named), bound to a key of its own;
 *  and the headers that present it on one request, with a fresh proof of that key for the
 *  request's method and address (RFC 9449), as e2e/acceptance/broker-session.ts signs them. */
async function projectToken(
  project: string
): Promise<(method: string, url: URL) => Promise<Record<string, string>>> {
  const { privateKey } = await crypto.subtle.generateKey(CURVE, true, ["sign", "verify"]);
  const key = await crypto.subtle.exportKey("jwk", privateKey);
  const publicHalf = { crv: key.crv, kty: key.kty, x: key.x, y: key.y };
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 3600,
    jkt: await sha256(JSON.stringify(publicHalf)),
    person: "alice",
    project_scope: "named",
    projects: [project],
    scope: "dispatch.write",
    session: "e2e-evals-k21-scoped",
  });
  const signer = await crypto.subtle.importKey("jwk", key, CURVE, false, ["sign"]);
  return async (method, url) => {
    const target = new URL(url);
    target.search = "";
    const header = { alg: "ES256", jwk: publicHalf, typ: "dpop+jwt" };
    const claims = {
      ath: await sha256(token),
      htm: method,
      htu: target.toString(),
      iat: Math.floor(Date.now() / 1000),
      jti: randomUUID(),
    };
    const signing = `${base64url(JSON.stringify(header))}.${base64url(JSON.stringify(claims))}`;
    const signature = await crypto.subtle.sign(
      { hash: "SHA-256", name: "ECDSA" },
      signer,
      new TextEncoder().encode(signing)
    );
    return { Authorization: `DPoP ${token}`, DPoP: `${signing}.${base64url(signature)}` };
  };
}

// SLOW(>=2s): trades a project's token, writes its own project, and is refused another's.
test("a write with another project's token is refused PROJECT_SCOPE and writes nothing @evals k21", async ({
  page,
}) => {
  const slug = "e2e-scoped-widgets";
  await createProject({ key: NO_DAEMON, name: "Evals without a daemon" });
  await createProject({ key: DECLARED, name: "Evals declared charts" });
  // A named token's project narrows the private projects it does not name (project_scope.go).
  await sql(`UPDATE projects SET visibility = 'private' WHERE key = ${sqlLiteral(DECLARED)}`);
  const present = await projectToken(NO_DAEMON);
  const reading = EVERY_KIND_READINGS.filter((one) => one.series === "wait");
  const readingsUrl = (project: string) =>
    new URL(`/api/v1/projects/${project}/evals/${slug}/readings`, baseUrl);

  // The token writes its own project's eval: it is live and it writes.
  const own = await postReadings(
    NO_DAEMON,
    slug,
    reading,
    await present("POST", readingsUrl(NO_DAEMON))
  );
  expect(own.status, own.body).toBe(201);

  // The readings write and the register write of the other project are refused, and neither
  // stores a version or a reading.
  const refused = await postReadings(
    DECLARED,
    slug,
    reading,
    await present("POST", readingsUrl(DECLARED))
  );
  expect(refused.status, refused.body).toBe(403);
  expect(JSON.parse(refused.body)).toMatchObject({ code: "PROJECT_SCOPE" });
  const registerUrl = new URL(`/api/v1/projects/${DECLARED}/evals`, baseUrl);
  const register = await fetch(registerUrl, {
    body: JSON.stringify({ name: "Scoped widgets", slug }),
    headers: { "Content-Type": "application/json", ...(await present("POST", registerUrl)) },
    method: "POST",
  });
  expect(register.status).toBe(403);
  expect(await register.json()).toMatchObject({ code: "PROJECT_SCOPE" });
  const evalId = sqlLiteral(`${DECLARED}/${slug}`);
  expect(await sql(`SELECT count(*) FROM eval_versions WHERE eval_id = ${evalId}`)).toBe("0");
  expect(await sql(`SELECT count(*) FROM eval_readings WHERE eval_id = ${evalId}`)).toBe("0");

  // The private project's tab holds no such eval; its own project's does.
  await openTab(page, NO_DAEMON, `${windowQuery(EVERY_KIND_WINDOW)}&compare=off`);
  await expect(
    (await paintedSection(page, "logged")).locator(`[data-eval="${slug}"]`)
  ).toBeVisible();
  expect(await getJson<object>(`/api/v1/projects/${NO_DAEMON}/evals/${slug}`)).toBeDefined();
});
