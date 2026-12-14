/** Job: no browser row reads real use, so these rows hand the expert-path timing report planted
 *  marks and request lines and hold how it attributes each part to a build: delivery parts follow
 *  the Send's pod, browser parts follow the asset, and only valid request evidence may use the
 *  unmapped-margin exception. */

import { expect, test } from "bun:test";
import {
  DAY,
  logsFromFile,
  type RequestRow,
  ROUTES,
  stamp,
} from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord, renderReport } from "../../scripts/expert-path/expert-path-record";
import { UNATTRIBUTED_BUILD } from "../../scripts/expert-path/expert-path-schema";
import {
  deliveryLogs,
  deliveryParts,
  figures,
  firstBuild,
  login,
  other,
  otherBuild,
  pods,
  required,
  secondBuild,
  twoBuilds,
  window,
} from "./expert-path-timing-fixtures";
import { makeReport } from "./expert-path-timing-report-fixture";

const spans = [
  { since: window.from - DAY / 2, until: window.from + 102_500 },
  { since: window.from + 102_500, until: undefined },
] as const;

test("delivery parts follow the Send pod, browser parts follow the asset, and joined listener Sends need no pod identity", () => {
  const input = twoBuilds(spans, () => false);
  const entries = Array.from({ length: 40 }, (_, i) => {
    const [send, accept, listener] = deliveryLogs(i + 41, {
      send: { caller: i < 20 ? login : other },
    });
    const second = (i + 1) % 4 === 0;
    return [
      { ...send, resource: { labels: { pod_name: pods[second ? 1 : 0] } } },
      { ...accept, resource: { labels: { pod_name: pods[second ? 0 : 1] } } },
      i % 2 === 0
        ? listener
        : { ...listener, resource: { labels: { pod_name: "unmapped-listener" } } },
    ];
  }).flat();
  const logs = logsFromFile(entries.map((entry) => JSON.stringify(entry)).join("\n"));
  const requests = input.requests.map((row) => {
    const n = Number(row.message?.slice(-12));
    if (row.kind === "send") return { ...row, pod: pods[n % 4 === 0 ? 1 : 0] };
    if (row.kind === "accept") return { ...row, pod: pods[n % 4 === 0 ? 0 : 1] };
    return row;
  });
  const marks = input.marks.map((mark) =>
    mark.name === "dispatch.display" && Number(mark.id.split("-").at(-1)) <= 10
      ? { ...mark, build: otherBuild }
      : mark
  );
  const summary = makeReport({
    ...input,
    marks,
    requests: [...requests, ...logs.requests],
    listeners: logs.listeners,
  });
  const { rows } = summary;
  for (const [cohort, total, first, second] of [
    ["configured", 20, 15, 5],
    ["all", 40, 30, 10],
  ] as const) {
    for (const part of [
      ...deliveryParts,
      "Whole step",
      "Send request handler elapsed",
      "Send press to recorded accept",
    ]) {
      expect(figures(rows, "delivery", cohort, part).count).toBe(total);
      expect(figures(rows, "delivery", cohort, part, firstBuild).count).toBe(first);
      expect(figures(rows, "delivery", cohort, part, secondBuild).count).toBe(second);
      expect(figures(rows, "delivery", cohort, part, UNATTRIBUTED_BUILD).count).toBe(0);
    }
    expect(
      figures(rows, "delivery", cohort, "Browser press to Send request", firstBuild).count
    ).toBe(total);
    expect(
      figures(rows, "delivery", cohort, "Browser press to Send request", secondBuild).count
    ).toBe(0);
  }
  for (const part of [
    "Whole step",
    "Publish to relay",
    "Half socket round trip",
    "Arrival to draw",
  ]) {
    expect(figures(rows, "display", "all", part, firstBuild).count).toBe(30);
    expect(figures(rows, "display", "all", part, secondBuild).count).toBe(10);
    expect(figures(rows, "display", "all", part, UNATTRIBUTED_BUILD).count).toBe(0);
  }
  expect(figures(rows, "inbox-first", "all", "Whole step", firstBuild).count).toBe(40);
  expect(figures(rows, "inbox-first", "all", "Whole step", secondBuild).count).toBe(0);
  expect(summary.coverage.deliveryLogs.all).toMatchObject({
    pairs: 40,
    missingListener: 0,
    unmatchedListener: 0,
    ambiguousListener: 0,
  });
  checkRecord(renderReport(summary, [], []));
});

function marginPress() {
  const input = twoBuilds(spans, () => false);
  const mark = required(input.marks.find(({ id }) => id === "inbox-open-1"));
  const request = required(input.requests.find(({ requestId }) => requestId === mark.requestId));
  const shift = window.from + 5 - mark.at;
  const margin = {
    ...request,
    at: request.at + shift,
    handlerTime: stamp(request.at + shift),
    pod: "unmapped-dispatch",
  };
  return {
    ...input,
    marks: input.marks.map((row) => (row === mark ? { ...row, at: row.at + shift } : row)),
    requests: input.requests.filter((row) => row !== request),
    margin,
  };
}

test("an unmapped pod request in the join margin keeps its valid RUM press but adds no server or unattributed part", () => {
  const { margin, ...input } = marginPress();
  expect(margin.at).toBe(window.from - 5);
  const summary = makeReport({ ...input, requests: [...input.requests, margin] });
  const { rows } = summary;
  const part = `Server GET ${ROUTES.ask}`;
  expect(figures(rows, "inbox-open", "configured").count).toBe(20);
  expect(figures(rows, "inbox-open", "all").count).toBe(40);
  expect(figures(rows, "inbox-open", "all", "Whole step", firstBuild).count).toBe(40);
  expect(figures(rows, "inbox-open", "all", "Browser request").count).toBe(40);
  expect(figures(rows, "inbox-open", "all", part).count).toBe(39);
  expect(figures(rows, "inbox-open", "all", part, firstBuild).count).toBe(39);
  expect(figures(rows, "inbox-open", "all", part, secondBuild).count).toBe(0);
  expect(figures(rows, "inbox-open", "all", part, UNATTRIBUTED_BUILD).count).toBe(0);
  expect(summary.coverage.namedPresses?.all.steps["inbox-open"]).toMatchObject({
    observed: 40,
    excluded: 0,
    withoutServer: 1,
  });
});

test("missing or invalid request evidence cannot use the unmapped-margin exception", () => {
  const { margin, ...input } = marginPress();
  const variants: readonly (readonly RequestRow[])[] = [
    [],
    [margin, { ...margin, pod: pods[0] }],
    [{ ...margin, route: ROUTES.issueMessages }],
    [{ ...margin, method: "POST" }],
    [{ ...margin, caller: other }],
    [{ ...margin, build: otherBuild }],
    [{ ...margin, elapsed: 1000 }],
    [{ ...margin, at: window.from - 10_000, handlerTime: stamp(window.from - 10_000) }],
  ];
  for (const extra of variants) {
    const summary = makeReport({ ...input, requests: [...input.requests, ...extra] });
    expect(figures(summary.rows, "inbox-open", "configured").count).toBe(19);
    expect(figures(summary.rows, "inbox-open", "all").count).toBe(39);
    expect(summary.coverage.namedPresses?.all.steps["inbox-open"]).toMatchObject({
      observed: 39,
      excluded: 1,
      withoutServer: 0,
    });
  }
});
