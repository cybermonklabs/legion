/** Job: the browser rows reach the served-body comparison only through Playwright's navigation,
 *  so these rows hand `measureBrowserResponse` (`e2e/browser-consumption.ts`) planted responses
 *  and hold its body hashes, its answering instance and its digest rules on their own. The real
 *  cross-build and two-build rows exercise that navigation against the test proxy. */
import { expect, test } from "bun:test";
import { createHash } from "node:crypto";

import { measureBrowserResponse } from "../browser-consumption";
import { type DispatchProcess, responseAttributionHeader } from "../harness-processes";
import type { ProxiedRequest } from "../round-robin-proxy";

const entry = "/assets/index-control.js";
const html = Buffer.from(
  `<html><head><title>é</title><script type="module" crossorigin src="${entry}"></script></head><body>é</body></html>`
);
const script = Buffer.from("export const build = 'earlier';");
const digest = (bytes: Buffer) => createHash("sha256").update(bytes).digest("hex");
const runtime = `<script id="dispatch-rum-config" type="application/json">${JSON.stringify({
  applicationId: "00000000-0000-4000-8000-000000000000",
  clientToken: `pub${"0".repeat(32)}`,
  site: "us3.datadoghq.com",
  env: "rolling-release-e2e",
  proxy: "/api/v2/rum/forward",
})}</script>\n`;

interface GivenResponse {
  readonly bytes?: Buffer;
  readonly expected?: string | null;
  readonly document?: boolean;
  readonly runtimeRum?: boolean;
  readonly upstream?: DispatchProcess;
  readonly header?: string | null;
  readonly before?: ReadonlySet<string>;
  readonly requests?: readonly ProxiedRequest[];
  readonly status?: number;
  readonly serviceWorker?: boolean;
}

async function measured(given: GivenResponse = {}) {
  const path = given.document ? "/issues/TEST-1" : entry;
  const problems: string[] = [];
  const record = await measureBrowserResponse(
    {
      body: async () => given.bytes ?? (given.document ? html : script),
      fromServiceWorker: () => given.serviceWorker ?? false,
      headerValue: async (name) => {
        expect(name).toBe(responseAttributionHeader);
        return given.header === undefined
          ? JSON.stringify({ id: "response-1", origin: "http://127.0.0.1:1234", process: "b" })
          : given.header;
      },
      status: () => given.status ?? 200,
      url: () => `http://127.0.0.1:4321${path}`,
    },
    {
      component: given.document ? "web/index.html" : `web${entry}`,
      sha256:
        given.expected === null
          ? undefined
          : (given.expected ?? digest(given.document ? html : script)),
      process: "b",
      runtimeRum: given.runtimeRum ?? false,
    },
    given.before ?? new Set(),
    given.requests ?? [{ id: "response-1", method: "GET", path, upstream: given.upstream ?? "b" }],
    problems
  );
  return { problems, record };
}

test("a raw entry response is hashed by body, with its answering instance and receipt component", async () => {
  const { problems, record } = await measured();
  expect(problems).toEqual([]);
  expect(record).toMatchObject({
    attribution: { id: "response-1", origin: "http://127.0.0.1:1234", process: "b" },
    body_bytes: script.length,
    component_sha256: digest(script),
    receipt_component_path: `web${entry}`,
    runtime_insertion: null,
    sha256: digest(script),
  });
});

test("an entry with the right filename but other bytes fails", async () => {
  const { problems } = await measured({ bytes: Buffer.from("export const build = 'current';") });
  expect(problems.some((problem) => problem.includes("component sha256"))).toBe(true);
});

test("a missing expected component digest cannot pass on a filename", async () => {
  const { problems } = await measured({ expected: null });
  expect(problems.some((problem) => problem.includes("component sha256"))).toBe(true);
});

test("a locally fulfilled legacy body has no server attribution", async () => {
  const { problems } = await measured({ document: true, header: null });
  expect(problems).toContain("web/index.html: no valid X-Dispatch-E2E-Response");
  expect(problems).toContain("web/index.html: no fresh server response from Dispatch b");
});

test("a cached response id, absent log entry, wrong process or service worker is not fresh served evidence", async () => {
  for (const given of [
    { before: new Set(["response-1"]) },
    { requests: [] },
    { upstream: "a" as const },
    { serviceWorker: true },
    { status: 304 },
  ]) {
    expect((await measured(given)).problems.length).toBeGreaterThan(0);
  }
});

test("a runtime document retains independently reconstructible raw and compiled body hashes", async () => {
  const bytes = Buffer.from(html.toString().replace("</head>", `${runtime}</head>`));
  const { problems, record } = await measured({ bytes, document: true, runtimeRum: true });
  expect(problems).toEqual([]);
  const raw = Buffer.from(record.body_base64 ?? "", "base64");
  expect(raw).toEqual(bytes);
  expect(digest(raw)).toBe(record.sha256);
  expect(record.sha256).not.toBe(record.component_sha256);
  const inserted = Buffer.from(record.runtime_insertion?.bytes_base64 ?? "", "base64");
  const offset = record.runtime_insertion?.offset ?? -1;
  expect(record.runtime_insertion?.format).toBe("dispatch-rum-config/application-json-v1");
  expect(raw.subarray(offset, offset + inserted.length)).toEqual(inserted);
  const compiled = Buffer.concat([raw.subarray(0, offset), raw.subarray(offset + inserted.length)]);
  expect(compiled).toEqual(html);
  expect(digest(compiled)).toBe(record.component_sha256);
  expect(record.expected_component_sha256).toBe(record.component_sha256);
});

test("the supported runtime insertion also works at the end of a document without a head closer", async () => {
  const compiled = Buffer.from(html.toString().replace("</head>", ""));
  const { problems } = await measured({
    bytes: Buffer.concat([compiled, Buffer.from(runtime)]),
    document: true,
    expected: digest(compiled),
    runtimeRum: true,
  });
  expect(problems).toEqual([]);
});

test("a runtime insertion never hides another document edit, duplicate, missing or unexpected script", async () => {
  const served = html.toString().replace("</head>", `${runtime}</head>`);
  for (const text of [
    served.replace("<body>é", "<body>changed"),
    served.replace(runtime, runtime + runtime),
    served.replace(runtime, ""),
    served.replace('type="application/json"', 'type="text/javascript"'),
    served.replace('"rolling-release-e2e"', '"other-environment"'),
    served.replace('"applicationId":', '"unexpected":true,"applicationId":'),
    served.replace('"clientToken":', '"clientToken":"duplicate","clientToken":'),
  ]) {
    const { problems } = await measured({
      bytes: Buffer.from(text),
      document: true,
      runtimeRum: true,
    });
    expect(problems.length).toBeGreaterThan(0);
  }
});
