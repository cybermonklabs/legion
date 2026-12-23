import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  DAY,
  projectMark,
  projectRequest,
  ROUTES,
  stamp,
} from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord, renderReport } from "../../scripts/expert-path/expert-path-record";
import { OVER_BOUND } from "../../scripts/expert-path/expert-path-schema";
import type { InboxOpenMissedPaint } from "../../web/src/lib/timing-contract";
import {
  allSteps,
  build,
  cli,
  figures,
  login,
  markEnvelope,
  other,
  otherBuild,
  required,
  scope,
  scopeFlags,
  twoBuilds,
  window,
} from "./expert-path-timing-fixtures";
import { makeReport } from "./expert-path-timing-report-fixture";

const dirs = temporaryDirectories("expert-path-inbox");
const repairCommit = "c".repeat(40);
const olderAsset = "/assets/index-Older.js";
const unknownAsset = "/assets/index-Unproven.js";
const repair = {
  commit: repairCommit,
  since: window.from,
  proof: "https://release.example.test/repair-serving",
  cause: {
    record: "https://record.example.test/earlier",
    cause: "Content had no native paint observation",
    evidence: "https://trace.example.test/cause",
  },
  assets: [
    {
      browser: build,
      commit: repairCommit,
      containsRepair: true,
      buildEvidence: "https://ci.example.test/build/1",
      buildRecordSha256: "a".repeat(64),
    },
    {
      browser: otherBuild,
      commit: "d".repeat(40),
      containsRepair: true,
      buildEvidence: "https://ci.example.test/build/2",
      buildRecordSha256: "b".repeat(64),
    },
    {
      browser: olderAsset,
      commit: "e".repeat(40),
      containsRepair: false,
      buildEvidence: "https://ci.example.test/build/old",
      buildRecordSha256: "e".repeat(64),
    },
  ],
  previous: [],
  bounds: [],
  external: [],
};

function open(
  id: string,
  patch: Record<string, unknown> = {},
  asset = build,
  at = window.from + 1000,
  user = login
) {
  return required(
    projectMark(
      markEnvelope(id, at, "dispatch.inbox.open", "/", user, {
        web_build: asset,
        duration_ms: 100,
        press_to_mark_ms: 100,
        render_source: "element",
        element_timing: "supported",
        ...patch,
      }),
      { ...scope, builds: [build, otherBuild, olderAsset, unknownAsset] }
    )
  );
}
function fast(n = 20) {
  return Array.from({ length: n }, (_, i) => open(`fast-${i}`));
}
function estimated(id: string, support: unknown = "supported", asset = build) {
  return open(
    id,
    { render_source: "frame_bound", render_bound_ms: 16, element_timing: support },
    asset
  );
}
function boundOpen(id: string, support = "supported") {
  return required(
    projectMark(
      markEnvelope(id, window.from + 15001, "dispatch.inbox.open", "/", login, {
        over_bound_ms: 15000,
        press_to_mark_ms: 15001,
        element_timing: support,
      }),
      scope
    )
  );
}
/** A missing observation's page record, in the shape its page writes. */
const missedPaint: InboxOpenMissedPaint = {
  changes: [{ at_ms: 12, change: "added", id: "body" }],
  checked_ms: 90,
  checks: { before_insertion: 1, no_render_time: 1, not_visible: 1 },
  commit_ms: 9,
  entries: [
    { check: "before_insertion", id: "body", render_ms: 20 },
    { check: "not_visible", id: "body", render_ms: 30.5 },
    { check: "no_render_time", id: "body" },
  ],
  incomplete: "target_unpainted",
  layout_changes: 3,
  lower_bound: { hold: "pending_markdown", kept_view: true, ms: 80 },
  targets: 1,
  unpainted: ["body"],
};
const heldPastTarget: Pick<InboxOpenMissedPaint, "lower_bound"> = {
  lower_bound: { hold: "pending_markdown", kept_view: true, ms: 300 },
};
/** An open that ended at a frame estimate 320 ms after its press, with the page's record. */
function frameEstimate(id: string, record?: unknown) {
  return open(id, {
    duration_ms: 320,
    press_to_mark_ms: 330,
    render_source: "frame_bound",
    render_bound_ms: 16,
    ...(record === undefined ? {} : { missed_paint: record }),
  });
}
/** `markdown` with its Inbox open event evidence changed by `change`. */
function withEvidence(
  markdown: string,
  change: (events: Record<string, unknown>[]) => void
): string {
  const json = required(/```inbox-open-evidence\n(.*)\n```/.exec(markdown)?.[1]);
  const evidence = JSON.parse(json);
  change(evidence.events);
  return markdown.replace(json, () => JSON.stringify(evidence));
}
function input(marks = fast()) {
  return { ...allSteps(), marks, requests: [], inboxRepair: repair };
}
function judged(marks = fast(), patch = {}) {
  return required(makeReport({ ...input(marks), ...patch }).inboxOpen);
}

test("manifest-free #9336 single and cross-build fixture rows remain identical", async () => {
  const cross = twoBuilds(
    [
      { since: window.from - DAY / 2, until: window.to },
      { since: window.from + 1000, until: undefined },
    ],
    (n) => n % 2 === 0
  );
  for (const [name, source] of [
    ["single", allSteps()],
    ["cross", cross],
  ] as const) {
    const baseline = await Bun.file(
      join(import.meta.dir, "fixtures", `expert-path-${name}-9336.json`)
    ).json();
    expect(JSON.parse(JSON.stringify(makeReport(source).rows))).toEqual(baseline);
  }
});

test("valid unjoined native presses stay judged and can turn a passing cohort into a miss without inventing server time", () => {
  const slow = Array.from({ length: 3 }, (_, i) =>
    open(`slow-${i}`, {
      duration_ms: 300,
      press_to_mark_ms: 300,
      request_id: `00000000-0000-4000-8000-00000000000${i}`,
      request_route: ROUTES.ask,
      request_ms: 50,
    })
  );
  const summary = makeReport(input([...fast(), ...slow]));
  expect(figures(summary.rows, "inbox-open", "configured")).toEqual({
    count: 23,
    median: 100,
    p90: 300,
    max: 300,
  });
  expect(figures(summary.rows, "inbox-open", "configured", `Server GET ${ROUTES.ask}`).count).toBe(
    0
  );
  expect(required(summary.inboxOpen).cohorts.configured).toMatchObject({
    verdict: "miss",
    judged: 23,
    withoutServer: 23,
    measuredP90: 300,
  });
  const markdown = renderReport(summary, [], []);
  checkRecord(markdown);
  const row = required(
    markdown
      .split("\n")
      .find((line) => line.startsWith("| Inbox open row | Whole step | Configured login |"))
  );
  expect(() =>
    checkRecord(
      markdown.replace(row, row.replace("| 23 | 100 | 300 | 300 |", "| 20 | 100 | 100 | 100 |"))
    )
  ).toThrow(/Inbox open/);
});

test("an ambiguous server join keeps valid whole and browser timing but supplies no handler attribution", () => {
  const base = allSteps();
  const mark = required(base.marks.find((m) => m.id === "inbox-open-1"));
  const request = required(base.requests.find((r) => r.requestId === mark.requestId));
  const summary = makeReport({
    ...input([mark]),
    requests: [request, { ...request, insertId: "duplicate" }],
  });
  expect(figures(summary.rows, "inbox-open", "configured").count).toBe(1);
  expect(figures(summary.rows, "inbox-open", "configured", "Browser request").count).toBe(1);
  expect(figures(summary.rows, "inbox-open", "configured", `Server GET ${ROUTES.ask}`).count).toBe(
    0
  );
});

test("support is independent of observation and unsupported estimates retain available browser metadata", () => {
  const unsupported = markEnvelope(
    "unsupported",
    window.from + 1000,
    "dispatch.inbox.open",
    "/",
    login,
    {
      duration_ms: 100,
      press_to_mark_ms: 100,
      render_source: "frame_bound",
      element_timing: "unsupported",
    }
  );
  Object.assign(unsupported.attributes.attributes, {
    browser: { name: "Firefox", version: "145.0" },
    os: { name: "Linux" },
    device: { type: "Desktop" },
  });
  const result = judged([
    ...fast(),
    ...["supported", "unknown", undefined, false].map((value, i) =>
      estimated(`missing-${i}`, value)
    ),
    required(projectMark(unsupported, scope)),
  ]);
  expect(result.cohorts.configured).toMatchObject({
    missing: 4,
    unsupported: 1,
    unknownTime: 5,
    judged: 20,
    verdict: "unknown",
  });
  expect(result.browsers).toContainEqual({
    browser: "Firefox 145.0",
    support: "unsupported",
    count: 1,
  });
});

test("an estimate's support class comes from its page's element_timing, never from the browser its event names", () => {
  const estimate = (id: string, support: unknown, browser: string) => {
    const event = markEnvelope(id, window.from + 1000, "dispatch.inbox.open", "/", login, {
      duration_ms: 100,
      press_to_mark_ms: 100,
      render_source: "frame_bound",
      render_bound_ms: 16,
      ...(support === undefined ? {} : { element_timing: support }),
    });
    Object.assign(event.attributes.attributes, { browser: { name: browser, version: "145.0" } });
    return required(projectMark(event, scope));
  };
  const result = judged([
    ...fast(),
    estimate("supported-firefox", "supported", "Firefox"),
    estimate("absent-firefox", undefined, "Firefox"),
    estimate("false-safari", false, "Safari"),
    estimate("bogus-firefox", "bogus", "Firefox"),
    estimate("unsupported-chrome", "unsupported", "Chrome"),
  ]);
  expect(
    Object.fromEntries(
      result.events
        .filter((event) => event.observation !== "native")
        .map((event) => [event.id, event.observation])
    )
  ).toEqual({
    "absent-firefox": "missing",
    "bogus-firefox": "missing",
    "false-safari": "missing",
    "supported-firefox": "missing",
    "unsupported-chrome": "unsupported",
  });
  expect(result.cohorts.configured).toMatchObject({ missing: 4, unsupported: 1 });
});

test("forwarder metadata does not replace page support or invalidate native timing without support data", () => {
  const marks = Array.from({ length: 22 }, (_, i) => {
    const support = i < 20 ? undefined : i === 20 ? "supported" : "unsupported";
    const event = markEnvelope(
      `forwarded-${i}`,
      window.from + 1000 + i,
      "dispatch.inbox.open",
      "/",
      login,
      {
        duration_ms: 100,
        press_to_mark_ms: 100,
        render_source: i < 20 ? "element" : "frame_bound",
        ...(support === undefined ? {} : { element_timing: support, render_bound_ms: 16 }),
      }
    );
    Object.assign(event.attributes.attributes, {
      browser: { name: "Go-http-client", version: "2.0" },
    });
    return required(projectMark(event, scope));
  });
  const summary = makeReport(input(marks));
  const result = required(summary.inboxOpen);
  expect(result.cohorts.configured).toMatchObject({
    native: 20,
    missing: 1,
    unsupported: 1,
    unknownTime: 2,
    judged: 20,
    measuredP90: 100,
    verdict: "pass",
  });
  expect(result.events.slice(0, 20).every((event) => event.observation === "native")).toBe(true);
  expect(marks.slice(0, 20).every((mark) => mark.elementTiming === "unknown")).toBe(true);
  const markdown = renderReport(summary, [], []);
  expect(markdown).toContain("Inbox forwarding client Go-http-client 2.0");
  expect(markdown).toContain("cannot identify a person's browser or platform");
  checkRecord(markdown);
});

test("unsupported estimates alone can change the p90 verdict and never pass by removal", () => {
  expect(
    judged([
      ...fast(),
      ...Array.from({ length: 3 }, (_, i) => estimated(`unsupported-${i}`, "unsupported")),
    ]).cohorts.configured.verdict
  ).toBe("unknown");
});

test("two unknown-time groups harmless alone change the verdict jointly", () => {
  const missing = [estimated("missing-1"), estimated("missing-2")];
  const unsupported = [
    estimated("unsupported-1", "unsupported"),
    estimated("unsupported-2", "unsupported"),
  ];
  expect(judged([...fast(), ...missing]).cohorts.configured.verdict).toBe("pass");
  expect(judged([...fast(), ...unsupported]).cohorts.configured.verdict).toBe("pass");
  expect(judged([...fast(), ...missing, ...unsupported]).cohorts.configured.verdict).toBe(
    "unknown"
  );
});

test("uncertain provenance and unknown result times combine in one eligibility and p90 computation", () => {
  const uncertain = [
    open("unproven-1", { duration_ms: 300, press_to_mark_ms: 300 }, unknownAsset),
    open("unproven-2", { duration_ms: 300, press_to_mark_ms: 300 }, unknownAsset),
  ];
  const missing = [estimated("missing-1"), estimated("missing-2")];
  expect(judged([...fast(), ...uncertain]).cohorts.configured.verdict).toBe("pass");
  expect(judged([...fast(), ...missing]).cohorts.configured.verdict).toBe("pass");
  expect(judged([...fast(), ...uncertain, ...missing]).cohorts.configured).toMatchObject({
    verdict: "unknown",
    uncertain: 2,
    unknownTime: 2,
    total: 24,
  });
});

test("an event uncertain in both provenance and timing is counted once, including duplicate source copies", () => {
  const both = [
    estimated("both-1", "supported", unknownAsset),
    estimated("both-2", "supported", unknownAsset),
  ];
  expect(judged([...fast(), ...both, ...both]).cohorts.configured).toMatchObject({
    verdict: "pass",
    total: 22,
    uncertain: 2,
    unknownTime: 2,
  });
});

test("unusable own timing remains unknown evidence rather than a favourable exclusion", () => {
  const invalid = Array.from({ length: 3 }, (_, i) =>
    open(`invalid-${i}`, { press_to_mark_ms: 10 })
  );
  expect(judged([...fast(), ...invalid]).cohorts.configured).toMatchObject({
    verdict: "unknown",
    unusable: 3,
    unknownTime: 3,
    total: 23,
  });
});

test("bounds rank above native durations on every support class and exact visible-before-bound evidence yields unknown time", () => {
  const bounds = ["supported", "unsupported", "unknown"].map((support, i) =>
    boundOpen(`bound-${i}`, support)
  );
  const configured = judged([...fast(), ...bounds]).cohorts.configured;
  expect(configured).toMatchObject({
    judged: 23,
    bound: 3,
    measuredP90: OVER_BOUND,
    verdict: "miss",
    unexplainedBounds: 3,
    speed: "pending",
  });
  const explained = {
    ...repair,
    bounds: bounds.map((mark) => ({
      event: mark.id,
      classification: "missing-observation",
      visibleBeforeBound: true,
      visibleAtMs: 100,
      evidence: "https://trace.example.test/exact-bound",
    })),
  };
  expect(
    judged([...fast(), ...bounds], { inboxRepair: explained }).cohorts.configured
  ).toMatchObject({ judged: 20, bound: 0, unknownTime: 3, verdict: "unknown" });
});

test("the sampling floor applies independently and bound-only cohorts cannot establish native speed", () => {
  expect(
    judged([
      ...fast(19),
      ...fast(20).map((mark) => ({ ...mark, id: `other-${mark.id}`, login: other })),
    ]).cohorts.configured.verdict
  ).toBe("pending");
  const bounds = fast().map((mark) => ({
    ...mark,
    overBound: true as const,
    elapsed: undefined,
    render: undefined,
    pressToMark: 15001,
  }));
  expect(judged(bounds).cohorts.configured).toMatchObject({
    judged: 20,
    native: 0,
    verdict: "pending",
  });
});

test("original repaired asset readings pool even outside deployment assets, while known pre-repair opens are diagnostics", () => {
  const marks = [
    ...fast(10),
    ...fast(10).map((mark) => ({ ...mark, id: `earlier-${mark.id}`, build: otherBuild })),
    ...fast(5).map((mark) => ({ ...mark, id: `old-${mark.id}`, build: olderAsset })),
  ];
  const result = judged(marks);
  expect(result.cohorts.configured).toMatchObject({ judged: 20, preRepair: 5, verdict: "pass" });
  expect(result.assets.map(({ browser, count, p90 }) => [browser, count, p90])).toEqual([
    [build, 10, undefined],
    [otherBuild, 10, undefined],
  ]);
});

test("only judged repaired events extend the fixed window one day at a time for both cohorts", () => {
  const marks = [
    ...fast(19),
    open("twentieth", {}, otherBuild, window.from + 2 * DAY + 1000),
    ...Array.from({ length: 30 }, (_, i) => estimated(`estimate-${i}`)),
  ];
  const source = { ...input(marks), window: { from: window.from, to: window.from + 7 * DAY } };
  const summary = makeReport(source);
  expect(required(summary.inboxOpen).window).toEqual({
    from: window.from,
    to: window.from + 3 * DAY,
  });
  for (const row of summary.rows.filter((row) => row.step === "inbox-open"))
    expect(row.window.to).toBe(window.from + 3 * DAY);
});

test("request-start and frame-estimate diagnostics never replace native latency or decide the verdict", () => {
  const marks = fast().map((mark) => open(mark.id, { request_start_ms: 250, estimate_ms: 500 }));
  const summary = makeReport(input(marks));
  expect(figures(summary.rows, "inbox-open", "configured", "Press to request start").p90).toBe(250);
  expect(figures(summary.rows, "inbox-open", "configured", "Press to frame estimate").p90).toBe(
    500
  );
  expect(required(summary.inboxOpen).cohorts.configured).toMatchObject({
    measuredP90: 100,
    verdict: "pass",
  });
  expect(
    summary.rows.some((row) => row.step === "inbox-open" && row.part === "Draw estimate width")
  ).toBeFalse();
});

test("a missing observation keeps its page's missed-paint record as event evidence, and a record out of its shape is left out", () => {
  const estimate = { render_source: "frame_bound", render_bound_ms: 16 };
  const scrolled = { ...missedPaint, reader_scroll: { at_ms: 60 } };
  const resized = { ...missedPaint, reader_resize: { at_ms: 70 } };
  const ambiguous = {
    ...missedPaint,
    ambiguous_scroll: { at_ms: 80, limit: "mixed_frame" as const },
  };
  const moved = { ...missedPaint, moved_unpainted: ["body"] };
  const left = { ...missedPaint, left: { holding: false } };
  const garbled = [
    { ...missedPaint, incomplete: "elsewhere" },
    { ...missedPaint, lower_bound: undefined },
    { ...missedPaint, lower_bound: { ...missedPaint.lower_bound, kept_view: "yes" } },
    { ...missedPaint, lower_bound: { ...missedPaint.lower_bound, hold: "elsewhere" } },
    { ...missedPaint, reader_scroll: { at_ms: "soon" } },
    { ...missedPaint, reader_resize: { at_ms: "soon" } },
    { ...missedPaint, ambiguous_scroll: { at_ms: 80, limit: "elsewhere" } },
    { ...missedPaint, ambiguous_scroll: { at_ms: "soon", limit: "first_scroll" } },
    { ...missedPaint, moved_unpainted: "body" },
    { ...moved, moved_unpainted_more: -1 },
    { ...missedPaint, left: { holding: "yes" } },
    { ...missedPaint, left: true },
  ];
  const marks = [
    ...fast(),
    open("missed", { ...estimate, missed_paint: missedPaint }),
    open("scrolled", { ...estimate, missed_paint: scrolled }),
    open("resized", { ...estimate, missed_paint: resized }),
    open("ambiguous", { ...estimate, missed_paint: ambiguous }),
    open("moved", { ...estimate, missed_paint: moved }),
    open("left", { ...estimate, missed_paint: left }),
    ...garbled.map((record, i) => open(`garbled-${i}`, { ...estimate, missed_paint: record })),
    open("native", { missed_paint: missedPaint }),
    open("unsupported", { ...estimate, element_timing: "unsupported", missed_paint: missedPaint }),
  ];
  const summary = makeReport(input(marks));
  const result = required(summary.inboxOpen);
  const kept = new Map(result.events.map((event) => [event.id, event.missedPaint]));
  expect(kept.get("missed")).toEqual(missedPaint);
  expect(kept.get("scrolled")).toEqual(scrolled);
  expect(kept.get("resized")).toEqual(resized);
  expect(kept.get("ambiguous")).toEqual(ambiguous);
  expect(kept.get("moved")).toEqual(moved);
  expect(kept.get("left")).toEqual(left);
  for (const id of [...garbled.map((_, i) => `garbled-${i}`), "native", "unsupported"])
    expect(kept.get(id)).toBeUndefined();
  expect(result.cohorts.configured).toMatchObject({ missing: 18, native: 21, unsupported: 1 });
  const markdown = renderReport(summary, [], []);
  const lines = markdown.split("\n");
  const line = required(lines.find((each) => each.startsWith("Inbox missing observation missed:")));
  for (const named of [
    "target_unpainted",
    "before_insertion 1",
    "Lower bound: 80 ms, at the release of pending_markdown",
  ]) {
    expect(line).toContain(named);
  }
  expect(lines.find((each) => each.startsWith("Inbox missing observation scrolled:"))).toContain(
    "The reader scrolled before completion, 60 ms after the press."
  );
  expect(lines.find((each) => each.startsWith("Inbox missing observation ambiguous:"))).toContain(
    "A scroll before completion, 80 ms after the press, could not be told from the page's own (mixed_frame)."
  );
  expect(lines.find((each) => each.startsWith("Inbox missing observation resized:"))).toContain(
    "The reader resized the window before completion, 70 ms after the press."
  );
  expect(lines.find((each) => each.startsWith("Inbox missing observation moved:"))).toContain(
    "1 unpainted, 1 of them moved into view by the page's layout in a frame that painted no entry of the open."
  );
  expect(lines.some((each) => each.startsWith("Inbox missing observation garbled"))).toBeFalse();
  checkRecord(markdown);
  for (const [from, to] of [
    ['"incomplete":"target_unpainted"', '"incomplete":"elsewhere"'],
    ['"kept_view":true', '"kept_view":"true"'],
    ['"kept_view":true', '"kept_view":false'],
    ['"kept_view":true,"ms":80', '"kept_view":true,"ms":-1'],
    ['"reader_scroll":{"at_ms":60}', '"reader_scroll":{"at_ms":"60"}'],
    ['"reader_resize":{"at_ms":70}', '"reader_resize":{"at_ms":"70"}'],
    ['"limit":"mixed_frame"', '"limit":"elsewhere"'],
    ['"left":{"holding":false}', '"left":{"holding":"false"}'],
  ])
    expect(() => checkRecord(markdown.replace(from, to))).toThrow(/missed-paint record/);
});

// A record's lower bound is held to the rule its page writes it by: its hold says whether it kept
// that part of the view (`KEPT_VIEW`), and it lies between the press and the mark (here 330 ms).
test("a missed-paint record whose lower bound breaks its hold's kept_view or lies outside its open is left out, and one within both is kept", () => {
  const bound = (lower_bound: InboxOpenMissedPaint["lower_bound"]) => ({
    ...missedPaint,
    lower_bound,
  });
  const refused = [
    ["names-kept", bound({ hold: "names_pending", kept_view: true, ms: 80 })],
    ["pending-delayed", bound({ hold: "pending_markdown", kept_view: false, ms: 80 })],
    ["before-press", bound({ hold: "pending_markdown", kept_view: true, ms: -1 })],
    ["after-mark", bound({ hold: "pending_markdown", kept_view: true, ms: 331 })],
  ] as const;
  const read = [
    ["at-press", bound({ hold: "pending_markdown", kept_view: true, ms: 0 })],
    ["at-mark", bound({ hold: "names_pending", kept_view: false, ms: 330 })],
  ] as const;
  const summary = makeReport(
    input([...fast(), ...[...refused, ...read].map(([id, record]) => frameEstimate(id, record))])
  );
  const kept = new Map(
    required(summary.inboxOpen).events.map((event) => [event.id, event.missedPaint])
  );
  for (const [id] of refused) expect({ id, kept: kept.get(id) }).toEqual({ id, kept: undefined });
  for (const [id, record] of read) expect({ id, kept: kept.get(id) }).toEqual({ id, kept: record });
});

test("a missing observation whose hold kept its view past 200 ms counts above the target in the p90 verdict alone, apart from over-the-bound presses", () => {
  const held = [1, 2, 3].map((i) =>
    frameEstimate(`held-${i}`, { ...missedPaint, ...heldPastTarget })
  );
  const summary = makeReport(input([...fast(), boundOpen("over-bound"), ...held]));
  for (const cohort of ["configured", "all"] as const)
    expect(required(summary.inboxOpen).cohorts[cohort]).toMatchObject({
      verdict: "miss",
      judged: 21,
      native: 20,
      bound: 1,
      byLowerBound: 3,
      missing: 3,
      unknownTime: 3,
      measuredP90: 100,
      favourableP90: "unbounded",
      unfavourableP90: "unbounded",
    });
  // Never a measured time: every row and every asset's figures are those the same opens give
  // with no record.
  const plain = makeReport(
    input([...fast(), boundOpen("over-bound"), ...[1, 2, 3].map((i) => frameEstimate(`held-${i}`))])
  );
  expect(summary.rows).toEqual(plain.rows);
  expect(required(summary.inboxOpen).assets).toEqual(required(plain.inboxOpen).assets);
});

test("a lower bound of 200 ms or less, or one whose hold only delayed the mark, leaves its open's time unknown", () => {
  for (const lower_bound of [
    { hold: "pending_markdown", kept_view: true, ms: 200 },
    { hold: "names_pending", kept_view: false, ms: 300 },
  ] as const) {
    const held = [1, 2, 3].map((i) => frameEstimate(`held-${i}`, { ...missedPaint, lower_bound }));
    expect(judged([...fast(), ...held]).cohorts.configured).toMatchObject({
      verdict: "unknown",
      judged: 20,
      missing: 3,
      unknownTime: 3,
      measuredP90: 100,
    });
  }
});

/** A missing observation with `lower_bound` whose reader left it, a hold still holding then where
 *  `holding` says so; one with no `left`, as a page before that field writes it, where `holding`
 *  is undefined. */
function leftOpen(id: string, lower_bound: InboxOpenMissedPaint["lower_bound"], holding?: boolean) {
  return frameEstimate(id, {
    ...missedPaint,
    lower_bound,
    ...(holding === undefined ? {} : { left: { holding } }),
  });
}
const leftEarly = [
  leftOpen("left-1", { hold: "pending_markdown", kept_view: true, ms: 200 }, true),
  leftOpen("left-2", { hold: "names_pending", kept_view: false, ms: 150 }, true),
  leftOpen("left-3", { hold: "later_shown", kept_view: true, ms: 80 }, true),
];

// A reader who left an open while a hold still held, by the 200 ms target, waited no longer than
// the target for a result never complete: the open says nothing of the target either way. One
// left later while a hold kept the view waited past the target, and one left once its result was
// complete is a completed open of unknown time.
//
// Control: judgeInboxCohort without its left-before-target rule counts the first row's opens as
// missing observations of unknown time, so its verdict is unknown, not pass.
test.each([
  {
    case: "its reader left while a hold still held, at or before 200 ms, leaves the population and is counted apart",
    opens: leftEarly,
    want: {
      verdict: "pass",
      total: 20,
      missing: 0,
      unknownTime: 0,
      byLowerBound: 0,
      leftBeforeTarget: 3,
      favourableP90: 100,
      unfavourableP90: 100,
    },
  },
  {
    case: "its reader left while a hold kept its view past 200 ms counts above the target",
    opens: [1, 2, 3].map((i) =>
      leftOpen(`left-${i}`, { hold: "pending_markdown", kept_view: true, ms: 201 }, true)
    ),
    want: {
      verdict: "miss",
      total: 23,
      missing: 3,
      unknownTime: 3,
      byLowerBound: 3,
      leftBeforeTarget: 0,
      favourableP90: "unbounded",
      unfavourableP90: "unbounded",
    },
  },
  {
    case: "its reader left once its result was complete keeps unknown time",
    opens: [1, 2, 3].map((i) =>
      leftOpen(`left-${i}`, { hold: "pending_markdown", kept_view: true, ms: 150 }, false)
    ),
    want: {
      verdict: "unknown",
      total: 23,
      missing: 3,
      unknownTime: 3,
      byLowerBound: 0,
      leftBeforeTarget: 0,
      favourableP90: 100,
      unfavourableP90: "unbounded",
    },
  },
  {
    case: "whose page names no end reason keeps unknown time at a lower bound of 200 ms or less",
    opens: [1, 2, 3].map((i) =>
      leftOpen(`left-${i}`, { hold: "pending_markdown", kept_view: true, ms: 200 })
    ),
    want: {
      verdict: "unknown",
      total: 23,
      missing: 3,
      unknownTime: 3,
      byLowerBound: 0,
      leftBeforeTarget: 0,
      favourableP90: 100,
      unfavourableP90: "unbounded",
    },
  },
])("a missing observation $case", ({ opens, want }) => {
  const summary = makeReport(input([...fast(), ...opens]));
  for (const cohort of ["configured", "all"] as const)
    expect(required(summary.inboxOpen).cohorts[cohort]).toMatchObject({
      ...want,
      judged: 20,
      native: 20,
      measuredP90: 100,
    });
  checkRecord(renderReport(summary, [], []));
});

test("each cohort's record gives how many opens left before the target it leaves out of the population, and each such open's line says so", () => {
  const summary = makeReport(input([...fast(), ...leftEarly]));
  expect(required(summary.inboxOpen).events.map((event) => event.id)).toEqual(
    expect.arrayContaining(["left-1", "left-2", "left-3"])
  );
  const markdown = renderReport(summary, [], []);
  const lines = markdown.split("\n");
  for (const cohort of ["configured", "all"]) {
    expect(lines).toContain(
      `Inbox open ${cohort} opens left before the target: 3 missing observations their reader left while a hold still held, at or before 200 ms after the press, each out of the population.`
    );
    expect(
      lines.find((line) => line.startsWith(`Inbox open ${cohort} lower bounds and view changes:`))
    ).toContain("0 of 20 eligible opens scrolled by the reader");
  }
  expect(lines.find((line) => line.startsWith("Inbox missing observation left-1:"))).toEndWith(
    "Its reader left it while pending_markdown still held, at or before the 200 ms target, so it is out of the population."
  );
  checkRecord(markdown);
  expect(() =>
    checkRecord(markdown.replace("before the target: 3 missing", "before the target: 0 missing"))
  ).toThrow(/Inbox open opens left before the target/);
});

test("a missing observation's line names its reader's leaving, with the hold still holding or after its result was complete", () => {
  const markdown = renderReport(
    makeReport(
      input([
        ...fast(),
        leftOpen("held-left", { hold: "pending_markdown", kept_view: true, ms: 300 }, true),
        leftOpen("complete-left", { hold: "pending_markdown", kept_view: true, ms: 150 }, false),
      ])
    ),
    [],
    []
  );
  const line = (id: string) =>
    required(
      markdown.split("\n").find((each) => each.startsWith(`Inbox missing observation ${id}:`))
    );
  expect(line("held-left")).toContain(
    "Its reader left it while pending_markdown still held. Its lower bound counts it above the 200 ms target in the p90 verdict only; its time is unknown."
  );
  expect(line("complete-left")).toContain(
    "Its reader left it once its result was complete. Its time is unknown."
  );
});

/** The mark the app sends for an open it estimated in the last second before the press bound: its
 *  watch waits past the bound for the native paint, so the open is decided after it. */
function estimatedPastBound(id: string, record?: unknown) {
  return open(id, {
    duration_ms: 14_832,
    press_to_mark_ms: 15_832,
    render_source: "frame_bound",
    render_bound_ms: 16,
    ...(record === undefined ? {} : { missed_paint: record }),
  });
}
const pastBoundRecord: InboxOpenMissedPaint = {
  changes: [],
  checked_ms: 15_832,
  checks: { past_bound: 1 },
  commit_ms: 14_800,
  entries: [{ check: "past_bound", id: "root", render_ms: 15_100 }],
  incomplete: "target_unpainted",
  layout_changes: 0,
  lower_bound: { hold: "target_unpainted", kept_view: false, ms: 14_816 },
  targets: 1,
  unpainted: ["root"],
};

test("an estimate the app decides after the press bound is a missing observation with its lower bound, never unusable timing, with or without its page's record", () => {
  const held: InboxOpenMissedPaint = {
    ...pastBoundRecord,
    lower_bound: { hold: "pending_markdown", kept_view: true, ms: 14_816 },
  };
  const summary = makeReport(
    input([
      ...fast(),
      estimatedPastBound("past-bound", pastBoundRecord),
      estimatedPastBound("held-past-bound", held),
      estimatedPastBound("unrecorded-past-bound"),
    ])
  );
  const result = required(summary.inboxOpen);
  for (const cohort of ["configured", "all"] as const)
    expect(result.cohorts[cohort]).toMatchObject({
      judged: 20,
      missing: 3,
      unusable: 0,
      byLowerBound: 1,
      unknownTime: 3,
    });
  const kept = new Map(result.events.map((event) => [event.id, event.missedPaint]));
  expect(kept.get("past-bound")).toEqual(pastBoundRecord);
  expect(kept.get("held-past-bound")).toEqual(held);
  const markdown = renderReport(summary, [], []);
  const lines = markdown.split("\n");
  expect(lines.find((each) => each.startsWith("Inbox missing observation past-bound:"))).toContain(
    "Lower bound: 14816 ms, at the release of target_unpainted, which only delayed the mark."
  );
  expect(
    lines.find((each) => each.startsWith("Inbox missing observation held-past-bound:"))
  ).toContain("Its lower bound counts it above the 200 ms target in the p90 verdict only");
  checkRecord(markdown);
});

test("a native end the app decides after the press bound keeps its time in the whole step and the record, and an end at the bound has none", () => {
  const summary = makeReport(
    input([
      ...fast(),
      open("native-past-bound", { duration_ms: 14_900, press_to_mark_ms: 15_400 }),
      open("native-at-bound", { duration_ms: 15_000, press_to_mark_ms: 15_400 }),
    ])
  );
  const result = required(summary.inboxOpen);
  expect(result.events.find((event) => event.id === "native-past-bound")).toMatchObject({
    observation: "native",
    ms: 14_900,
  });
  expect(result.cohorts.configured).toMatchObject({
    judged: 21,
    native: 21,
    unusable: 1,
    measuredP90: 100,
  });
  expect(figures(summary.rows, "inbox-open", "configured")).toMatchObject({
    count: 21,
    max: 14_900,
  });
  checkRecord(renderReport(summary, [], []));
});

test.each([
  ["scrolled by the reader", "reader_scroll", { at_ms: 60 }, "readerScroll"],
  ["resized by the reader", "reader_resize", { at_ms: 70 }, "readerResize"],
  [
    "scrolled in a way the page could not tell from its own",
    "ambiguous_scroll",
    { at_ms: 80, limit: "first_scroll" },
    "ambiguousScroll",
  ],
] as const)(
  "opens %s before completion stay counted with unknown time, each cohort gives their share, and a verdict they could change is unknown",
  (_, field, act, share) => {
    const acted = (n: number, lower_bound = missedPaint.lower_bound) =>
      Array.from({ length: n }, (_, i) =>
        frameEstimate(`acted-${i}`, { ...missedPaint, lower_bound, [field]: act })
      );
    const none = { ambiguousScroll: 0, readerResize: 0, readerScroll: 0 };
    expect(judged([...fast(), ...acted(2)]).cohorts.configured).toMatchObject({
      ...none,
      [share]: 2,
      verdict: "pass",
      total: 22,
      missing: 2,
      unknownTime: 2,
    });
    expect(judged([...fast(), ...acted(3)]).cohorts.all).toMatchObject({
      ...none,
      [share]: 3,
      verdict: "unknown",
      total: 23,
      missing: 3,
      unknownTime: 3,
    });
    expect(
      judged([...fast(), ...acted(3, heldPastTarget.lower_bound)]).cohorts.configured
    ).toMatchObject({ verdict: "miss", [share]: 3, byLowerBound: 3 });
  }
);

test.each([
  ["unknown", "unknown", { verdict: "miss", byLowerBound: 3, missing: 3, unsupported: 0 }],
  ["absent", undefined, { verdict: "miss", byLowerBound: 3, missing: 3, unsupported: 0 }],
  [
    "unsupported",
    "unsupported",
    { verdict: "unknown", byLowerBound: 0, missing: 0, unsupported: 3 },
  ],
] as const)(
  "the lower bound of a missing observation whose page measured Element Timing support as %s decides as a supported one's does, and a valid unsupported estimate stays unknown time",
  (_, support, expected) => {
    const held = [1, 2, 3].map((i) =>
      open(`held-${i}`, {
        duration_ms: 320,
        press_to_mark_ms: 330,
        render_source: "frame_bound",
        render_bound_ms: 16,
        element_timing: support,
        missed_paint: { ...missedPaint, ...heldPastTarget },
      })
    );
    const summary = makeReport(input([...fast(), ...held]));
    for (const cohort of ["configured", "all"] as const)
      expect(required(summary.inboxOpen).cohorts[cohort]).toMatchObject({
        ...expected,
        judged: 20,
        unknownTime: 3,
      });
    checkRecord(renderReport(summary, [], []));
  }
);

const movedBody = [{ entered_ms: 90.5, id: "body:root", paint_id: "turn:2", render_ms: 99.5 }];
/** A native open of `elapsed` ms whose page took its end from the frame that moved an element
 *  painted out of view into view. */
function credited(id: string, elapsed = 100, movedIntoView: unknown = movedBody) {
  return open(id, {
    duration_ms: elapsed,
    press_to_mark_ms: elapsed,
    moved_into_view: movedIntoView,
  });
}

test("a credited end counts as a native end, and each cohort's record gives how many native ends were credited", () => {
  const marks = [...fast(18), credited("credited-1"), credited("credited-2", 300)];
  const summary = makeReport(input(marks));
  const result = required(summary.inboxOpen);
  for (const cohort of ["configured", "all"] as const)
    expect(result.cohorts[cohort]).toMatchObject({
      credited: 2,
      judged: 20,
      native: 20,
      measuredP90: 100,
      unknownTime: 0,
      verdict: "pass",
    });
  expect(result.events.find((event) => event.id === "credited-1")?.movedIntoView).toEqual({
    moved_into_view: movedBody,
  });
  const markdown = renderReport(summary, [], []);
  for (const cohort of ["configured", "all"])
    expect(markdown).toContain(
      `Inbox open ${cohort} credited ends: 2 of 20 native ends took their time from the frame whose layout moved an element painted out of view into view, and each counts as a native end.`
    );
  checkRecord(markdown);
  expect(() =>
    checkRecord(
      markdown.replace("credited ends: 2 of 20 native ends", "credited ends: 0 of 20 native ends")
    )
  ).toThrow(/Inbox open credited ends/);
  expect(() =>
    checkRecord(
      withEvidence(markdown, (events) => {
        for (const event of events) delete event.movedIntoView;
      })
    )
  ).toThrow(/Inbox open credited ends/);
});

test("a record written before the lower-bound, credited-ends and left-before-target lines still checks while none of its ends is credited and none of its opens is left out, and fails once one is", () => {
  const older = (marks: ReturnType<typeof fast>) =>
    renderReport(makeReport(input(marks)), [], [])
      .split("\n")
      .filter(
        (line) =>
          !/^Inbox open \w+ (lower bounds and view changes|credited ends|opens left before the target): /.test(
            line
          )
      )
      .join("\n");
  expect(() => checkRecord(older(fast()))).not.toThrow();
  expect(() => checkRecord(older([...fast(19), credited("credited-1")]))).toThrow(
    /Inbox open credited ends/
  );
  expect(() => checkRecord(older([...fast(), ...leftEarly]))).toThrow(
    /Inbox open opens left before the target/
  );
});

test("a native mark whose credit is out of its shape has unknown time, never a direct native end", () => {
  const garbled = [
    "body:root",
    [],
    [{ ...movedBody[0], entered_ms: "soon" }],
    [{ ...movedBody[0], paint_id: undefined }],
    Array.from({ length: 21 }, () => movedBody[0]),
  ];
  const result = judged([
    ...fast(),
    ...garbled.map((movedIntoView, i) => credited(`garbled-${i}`, 300, movedIntoView)),
  ]);
  expect(result.cohorts.configured).toMatchObject({
    credited: 0,
    native: 20,
    unusable: 5,
    unknownTime: 5,
    verdict: "unknown",
  });
});

test("a missing observation's line says what the verdict does with its lower bound, by the open's provenance", () => {
  const held = (id: string, asset: string) =>
    open(
      id,
      {
        duration_ms: 320,
        press_to_mark_ms: 330,
        render_source: "frame_bound",
        render_bound_ms: 16,
        missed_paint: { ...missedPaint, ...heldPastTarget },
      },
      asset
    );
  const markdown = renderReport(
    makeReport(
      input([
        ...fast(),
        held("repaired", build),
        held("pre-repair", olderAsset),
        held("uncertain", unknownAsset),
      ])
    ),
    [],
    []
  );
  const line = (id: string) =>
    required(
      markdown.split("\n").find((each) => each.startsWith(`Inbox missing observation ${id}:`))
    );
  expect(line("repaired")).toEndWith(
    "Its lower bound counts it above the 200 ms target in the p90 verdict only; its time is unknown."
  );
  expect(line("pre-repair")).toEndWith(
    "It is a known pre-repair open, so neither its lower bound nor its time decides anything."
  );
  expect(line("uncertain")).toEndWith(
    "Its provenance is uncertain, so its lower bound counts it above the 200 ms target only in the miss-favouring p90; its time is unknown."
  );
});

test("the record check refuses an event whose Element Timing support contradicts its observation", () => {
  const markdown = renderReport(
    makeReport(input([...fast(), estimated("missing"), estimated("unsupported", "unsupported")])),
    [],
    []
  );
  checkRecord(markdown);
  const changed = (id: string, patch: Record<string, unknown>) =>
    withEvidence(markdown, (events) => {
      Object.assign(required(events.find((event) => event.id === id)), patch);
    });
  for (const [id, patch] of [
    ["missing", { observation: "unsupported" }],
    ["missing", { support: "unsupported" }],
    ["unsupported", { support: "supported" }],
    ["unsupported", { observation: "missing" }],
  ] as const)
    expect(() => checkRecord(changed(id, patch))).toThrow(
      /Inbox open event's Element Timing support contradicts its observation/
    );
  for (const support of ["sometimes", undefined])
    expect(() => checkRecord(changed("fast-0", { support }))).toThrow(
      /Inbox open record has invalid or duplicated event evidence/
    );
});

test("format 7 gives the lower-bound count and the reader-scroll, reader-resize and ambiguous-scroll shares a line of their own, and no row of formats 3 to 6 changes", () => {
  const records = [
    ...[1, 2, 3].map((i) => [`held-${i}`, { ...missedPaint, ...heldPastTarget }] as const),
    ...[1, 2].map(
      (i) => [`scrolled-${i}`, { ...missedPaint, reader_scroll: { at_ms: 60 } }] as const
    ),
    ["resized-1", { ...missedPaint, reader_resize: { at_ms: 70 } }] as const,
    [
      "ambiguous-1",
      { ...missedPaint, ambiguous_scroll: { at_ms: 80, limit: "text_anchor" } },
    ] as const,
  ];
  const summary = makeReport(
    input([...fast(), ...records.map(([id, record]) => frameEstimate(id, record))])
  );
  const plain = makeReport(input([...fast(), ...records.map(([id]) => frameEstimate(id))]));
  expect(summary.rows).toEqual(plain.rows);
  const markdown = renderReport(summary, [], []);
  expect(markdown).toContain("Timing report format: 7.");
  for (const cohort of ["configured", "all"])
    expect(markdown).toContain(
      `Inbox open ${cohort} lower bounds and view changes: 3 missing observations over 200 ms by their lower bound, counted above the target in the p90 verdict only; 2 of 27 eligible opens scrolled by the reader before completion, 1 of 27 resized by the reader before completion and 1 of 27 scrolled in a way the page could not tell from its own, each with unknown time.`
    );
  checkRecord(markdown);
  for (const [from, to] of [
    ["3 missing observations over 200 ms", "2 missing observations over 200 ms"],
    ["2 of 27 eligible opens", "0 of 27 eligible opens"],
    ["1 of 27 resized", "0 of 27 resized"],
    ["and 1 of 27 scrolled", "and 0 of 27 scrolled"],
  ])
    expect(() => checkRecord(markdown.replace(from, to))).toThrow(/Inbox open lower bounds/);
});

// Main's format 6 is the current report, and the Inbox open's R1 production record is format 7.
// The record check reads each by its own rule, so neither passes under the other's line.
//
// Control: FORMATS reading "7" by format 6's rule (CURRENT in place of INBOX_R1) passes the plain
// report relabelled 7 and refuses the R1 record under its own line.
test("the record check reads a format 6 report and the format 7 R1 record, each only under its own line", () => {
  const plain = renderReport(makeReport(allSteps()), [], []);
  expect(plain).toContain("Timing report format: 6.");
  checkRecord(plain);
  const r1 = renderReport(
    makeReport(input([...fast(), frameEstimate("held-1", { ...missedPaint, ...heldPastTarget })])),
    [],
    []
  );
  expect(r1).toContain("Timing report format: 7.\n\nInbox open R1 production record.");
  checkRecord(r1);
  expect(() =>
    checkRecord(plain.replace("Timing report format: 6.", "Timing report format: 7."))
  ).toThrow(`Inbox open row: missing Server GET ${ROUTES.issueMessage} row.`);
  expect(() =>
    checkRecord(
      r1.replace(
        "Timing report format: 7.\n\nInbox open R1 production record.",
        "Timing report format: 6."
      )
    )
  ).toThrow("Inbox open R1 evidence belongs to format 7, not format 6.");
});

// Format 6 holds no R1 server row, so taking them out leaves rows it reads; the evidence still
// belongs to format 7.
//
// Control: checkRecord reading Inbox open R1 evidence whatever the format line says passes the
// relabelled record.
test("the record check refuses the R1 record's evidence under format 6, even with its R1 server rows taken out", () => {
  const r1 = renderReport(
    makeReport(input([...fast(), frameEstimate("held-1", { ...missedPaint, ...heldPastTarget })])),
    [],
    []
  );
  const r1Parts = [ROUTES.issueMessage, ROUTES.readiness].map((route) => `| Server GET ${route} |`);
  const r1Rows = r1.split("\n").filter((line) => r1Parts.some((part) => line.includes(part)));
  expect(r1Rows).toHaveLength(4);
  const relabelled = r1
    .replace(
      "Timing report format: 7.\n\nInbox open R1 production record.",
      "Timing report format: 6."
    )
    .split("\n")
    .filter((line) => !r1Rows.includes(line))
    .join("\n");
  expect(() => checkRecord(relabelled)).toThrow(
    "Inbox open R1 evidence belongs to format 7, not format 6."
  );
});

// Only a read with the repair manifest writes the Inbox open's diagnostic rows, and it writes
// format 7.
//
// Control: partAllowed allowing those parts on the Inbox open of any format passes the format 6
// report.
test("the record check reads the Inbox open's diagnostic rows only under format 7", () => {
  const marks = fast().map((mark) => open(mark.id, { request_start_ms: 250, estimate_ms: 500 }));
  const r1 = renderReport(makeReport(input(marks)), [], []);
  expect(r1).toContain("| Inbox open row | Press to request start | Configured login |");
  checkRecord(r1);
  const plain = renderReport(makeReport(allSteps()), [], []);
  const whole = required(
    plain
      .split("\n")
      .find((line) => line.startsWith("| Inbox open row | Whole step | Configured login |"))
  );
  const cells = whole.split(" | ");
  cells[1] = "Press to request start";
  cells[9] = "RUM dispatch.inbox.open: diagnostic only";
  expect(() => checkRecord(plain.replace(whole, `${whole}\n${cells.join(" | ")}`))).toThrow(
    "Inbox open row: invalid timing part."
  );
});

test("a missing observation keeps an act its page marked as made before the out-of-view paint, says it is no cause, and a mark other than true is out of shape", () => {
  const estimate = { render_source: "frame_bound", render_bound_ms: 16 };
  const before = {
    ...missedPaint,
    ambiguous_scroll: { at_ms: 80, before_paint: true as const, limit: "mixed_frame" as const },
    reader_resize: { at_ms: 70, before_paint: true as const },
    reader_scroll: { at_ms: 60, before_paint: true as const },
  };
  const garbled = [
    { ...missedPaint, reader_scroll: { at_ms: 60, before_paint: false } },
    { ...missedPaint, reader_resize: { at_ms: 70, before_paint: "yes" } },
    { ...missedPaint, ambiguous_scroll: { at_ms: 80, before_paint: 1, limit: "mixed_frame" } },
  ];
  const summary = makeReport(
    input([
      ...fast(),
      open("before", { ...estimate, missed_paint: before }),
      ...garbled.map((record, i) => open(`garbled-${i}`, { ...estimate, missed_paint: record })),
    ])
  );
  const kept = new Map(
    required(summary.inboxOpen).events.map((event) => [event.id, event.missedPaint])
  );
  expect(kept.get("before")).toEqual(before);
  for (const id of garbled.map((_, i) => `garbled-${i}`)) expect(kept.get(id)).toBeUndefined();
  const markdown = renderReport(summary, [], []);
  const line = required(
    markdown.split("\n").find((each) => each.startsWith("Inbox missing observation before:"))
  );
  for (const named of [
    "The reader scrolled 60 ms after the press, before Chromium painted an element in view out of view, so that scroll is no cause.",
    "The reader resized the window 70 ms after the press, before Chromium painted an element in view out of view, so that resize is no cause.",
    "A scroll 80 ms after the press could not be told from the page's own (mixed_frame); it came before Chromium painted an element in view out of view, so it is no cause.",
  ]) {
    expect(line).toContain(named);
  }
  expect(line).not.toContain("before completion");
  checkRecord(markdown);
  expect(() =>
    checkRecord(markdown.replace('"before_paint":true', '"before_paint":false'))
  ).toThrow(/missed-paint record/);
});

test("format 6's reader-scroll, reader-resize and ambiguous-scroll shares leave out an act made before the out-of-view paint", () => {
  const records = [
    ["scrolled", { ...missedPaint, reader_scroll: { at_ms: 60 } }],
    ["scrolled-before", { ...missedPaint, reader_scroll: { at_ms: 60, before_paint: true } }],
    ["resized-before", { ...missedPaint, reader_resize: { at_ms: 70, before_paint: true } }],
    [
      "ambiguous-before",
      {
        ...missedPaint,
        ambiguous_scroll: { at_ms: 80, before_paint: true, limit: "text_anchor" },
      },
    ],
  ] as const;
  const summary = makeReport(
    input([...fast(), ...records.map(([id, record]) => frameEstimate(id, record))])
  );
  for (const cohort of ["configured", "all"] as const)
    expect(required(summary.inboxOpen).cohorts[cohort]).toMatchObject({
      ambiguousScroll: 0,
      missing: 4,
      readerResize: 0,
      readerScroll: 1,
      unknownTime: 4,
    });
  const markdown = renderReport(summary, [], []);
  for (const cohort of ["configured", "all"])
    expect(markdown).toContain(
      `Inbox open ${cohort} lower bounds and view changes: 0 missing observations over 200 ms by their lower bound, counted above the target in the p90 verdict only; 1 of 24 eligible opens scrolled by the reader before completion, 0 of 24 resized by the reader before completion and 0 of 24 scrolled in a way the page could not tell from its own, each with unknown time.`
    );
  checkRecord(markdown);
  for (const [from, to] of [
    ["1 of 24 eligible opens", "2 of 24 eligible opens"],
    ["0 of 24 resized", "1 of 24 resized"],
    ["and 0 of 24 scrolled", "and 1 of 24 scrolled"],
  ])
    expect(() => checkRecord(markdown.replace(from, to))).toThrow(/Inbox open lower bounds/);
});

test("a read without the repair manifest gives the same rows whatever an open's missed-paint record says", () => {
  const base = allSteps();
  const records = [
    { ...missedPaint, ...heldPastTarget },
    { ...missedPaint, reader_scroll: { at_ms: 60 } },
    { ...missedPaint, reader_resize: { at_ms: 70 } },
    { ...missedPaint, ambiguous_scroll: { at_ms: 80, limit: "first_scroll" } },
  ];
  const read = (record: (i: number) => unknown) =>
    makeReport({
      ...base,
      marks: [...base.marks, ...records.map((_, i) => frameEstimate(`recorded-${i}`, record(i)))],
    });
  const recorded = read((i) => records[i]);
  expect(recorded.inboxOpen).toBeUndefined();
  expect(recorded.rows).toEqual(read(() => undefined).rows);
  const markdown = renderReport(recorded, [], []);
  expect(markdown).toContain("Timing report format: 6.");
  expect(markdown).not.toContain("view changes");
  checkRecord(markdown);
});

test("one cohort's external cause cannot excuse another cohort and measurement gaps never qualify", () => {
  const external = [
    {
      cohort: "configured",
      kind: "external-latency",
      cause: "Provider transport delay",
      owner: "Network provider",
      evidence: "https://trace.example.test/latency",
      whyUnchangeable: "The provider controls this transit path outside reachable repositories",
      unchangeableEvidence: "https://trace.example.test/ownership",
    },
  ];
  const slow = fast().map((mark) => ({ ...mark, elapsed: 300, pressToMark: 300 }));
  const result = judged(slow, { inboxRepair: { ...repair, external } });
  expect(result.cohorts.configured).toMatchObject({ verdict: "miss", speed: "external" });
  expect(result.cohorts.all).toMatchObject({ verdict: "miss", speed: "miss" });
  expect(
    judged([...fast(), estimated("gap-1"), estimated("gap-2"), estimated("gap-3")], {
      inboxRepair: { ...repair, external },
    }).cohorts.configured
  ).toMatchObject({ verdict: "unknown", speed: "unknown" });
  expect(
    judged(slow, {
      inboxRepair: { ...repair, external: [{ ...external[0], kind: "measurement-limitation" }] },
    }).cohorts.configured.speed
  ).toBe("miss");
});

test("repair-mode CLI reads all Inbox assets only from RUM and logs, proves build provenance and validates its record offline", async () => {
  const directory = dirs();
  const manifest = join(directory, "repair.json");
  const deployments = join(directory, "deployments.json");
  const buildRecord = JSON.stringify({
    commit: repairCommit,
    assets: [{ path: otherBuild, sha256: "f".repeat(64) }],
  });
  const provenance = join(directory, "build-record.json");
  const logs = join(directory, "requests.jsonl");
  const preload = join(directory, "read-only.js");
  const raw = Array.from({ length: 20 }, (_, i) =>
    markEnvelope(`native-${i}`, window.from + 1000, "dispatch.inbox.open", "/", login, {
      web_build: otherBuild,
      duration_ms: 100,
      press_to_mark_ms: 100,
      render_source: "element",
      element_timing: "supported",
    })
  );
  await Bun.write(provenance, buildRecord);
  await Bun.write(logs, "");
  await Bun.write(
    manifest,
    JSON.stringify({
      ...repair,
      since: stamp(window.from),
      assets: [
        {
          browser: otherBuild,
          commit: repairCommit,
          buildRecord: provenance,
          buildRecordSha256: new Bun.CryptoHasher("sha256").update(buildRecord).digest("hex"),
          buildEvidence: "https://ci.example.test/build",
        },
      ],
    })
  );
  await Bun.write(
    deployments,
    JSON.stringify({
      deployments: [
        {
          ...allSteps().selection.deployments[0],
          since: stamp(window.from),
          until: stamp(window.to),
          server: repairCommit,
        },
      ],
    })
  );
  await Bun.write(
    preload,
    `Bun.spawn = (args) => { if (args[0] !== 'git' || args[1] !== 'merge-base') throw new Error('Unexpected command'); return { stdout: new Response('').body, stderr: new Response('').body, exited: Promise.resolve(0) }; };
globalThis.fetch = async (url, options) => { if (url.href !== 'https://api.datadoghq.com/api/v2/rum/events/search' || options.method !== 'POST') throw new Error('Not a RUM read'); const query = JSON.parse(options.body).filter.query; if (!query.includes('version:') && !query.includes('dispatch.inbox.open')) throw new Error('Broadened another step'); return Response.json({ data: ${JSON.stringify(raw)}, meta: {status:'done'} }); };
`
  );
  const flags = [
    ...scopeFlags,
    "--rum",
    "--rum-site",
    scope.site,
    "--rum-application",
    scope.application,
    "--rum-environment",
    scope.environment,
    "--merge",
    repairCommit,
    "--deployments",
    deployments,
    "--inbox-repair",
    manifest,
    "--to",
    stamp(window.to),
    "--log-file",
    logs,
  ];
  const run = await cli(
    flags,
    { DATADOG_DISPATCH_RUM_READ: "fixture", DISPATCH_URL: "https://must-not-read.example.test" },
    preload
  );
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(run.stdout).toContain("Inbox open configured verdict: pass");
  expect(run.stdout).toContain("Inbox open all verdict: pass");
  expect(run.stdout).toContain("https://ci.example.test/build");
  checkRecord(run.stdout);
  const record = join(directory, "record.md");
  await Bun.write(record, run.stdout);
  expect((await cli(["--check-record", record])).status).toBe(0);
  const proved = JSON.parse(await Bun.file(manifest).text());
  for (const mismatch of ["digest", "asset-membership", "unreadable-record"]) {
    const changed = structuredClone(proved);
    if (mismatch === "digest") changed.assets[0].buildRecordSha256 = "0".repeat(64);
    else if (mismatch === "asset-membership") {
      const wrong = JSON.stringify({
        commit: repairCommit,
        assets: [{ path: build, sha256: "f".repeat(64) }],
      });
      await Bun.write(provenance, wrong);
      changed.assets[0].buildRecordSha256 = new Bun.CryptoHasher("sha256")
        .update(wrong)
        .digest("hex");
    } else changed.assets[0].buildRecord = join(directory, "unavailable-build-record.json");
    await Bun.write(manifest, JSON.stringify(changed));
    const read = await cli(flags, { DATADOG_DISPATCH_RUM_READ: "fixture" }, preload);
    expect(read.status).toBe(0);
    expect(read.stdout).toContain("uncertain provenance: 20");
    expect(read.stdout).toContain("Inbox open speed condition: pending.");
  }
  await Bun.write(provenance, buildRecord);
  await Bun.write(manifest, JSON.stringify(proved));
  const incomplete = JSON.parse(await Bun.file(manifest).text());
  delete incomplete.assets[0].buildRecord;
  await Bun.write(manifest, JSON.stringify(incomplete));
  const unknown = await cli(flags, { DATADOG_DISPATCH_RUM_READ: "fixture" }, preload);
  expect(unknown.status).toBe(0);
  expect(unknown.stdout).toContain("Inbox open configured verdict: pending");
  expect(unknown.stdout).toContain("uncertain provenance: 20");
  await Bun.write(manifest, JSON.stringify(proved));
  const journal = await cli(
    [...flags, "--dispatch-url", "https://dispatch.example.test"],
    { DATADOG_DISPATCH_RUM_READ: "fixture" },
    preload
  );
  expect(journal).toMatchObject({ status: 2, stdout: "" });
  expect(journal.stderr).toContain("omit --dispatch-url and --tq");
  await Bun.write(
    manifest,
    JSON.stringify({
      ...proved,
      previous: [
        {
          repair: repairCommit,
          from: stamp(window.from - 2 * DAY),
          to: stamp(window.from - DAY),
          verdict: "unknown",
          record: "https://record.example.test/old",
        },
      ],
    })
  );
  const reset = await cli(flags, { DATADOG_DISPATCH_RUM_READ: "fixture" }, preload);
  expect(reset).toMatchObject({ status: 2, stdout: "" });
  expect(reset.stderr).toContain("different repair");
});

test("a bound without exact visible-before-bound evidence never becomes an unknown-time exception", () => {
  const bounds = [boundOpen("bound-a"), boundOpen("bound-b"), boundOpen("bound-c")];
  for (const proof of [
    { classification: "missing-observation", visibleBeforeBound: true },
    {
      classification: "missing-observation",
      visibleBeforeBound: true,
      evidence: "https://trace.example.test/no-time",
    },
    {
      classification: "missing-observation",
      visibleBeforeBound: true,
      visibleAtMs: 15000,
      evidence: "https://trace.example.test/too-late",
    },
  ]) {
    const result = judged([...fast(), ...bounds], {
      inboxRepair: { ...repair, bounds: bounds.map((mark) => ({ event: mark.id, ...proof })) },
    });
    expect(result.cohorts.configured).toMatchObject({
      judged: 23,
      bound: 3,
      measuredP90: OVER_BOUND,
    });
  }
});

test("missing or inconsistent raw client identity remains unknown provenance in the R1 population", () => {
  const marks = [undefined, null, "invalid"].map((asset, i) => {
    const raw = markEnvelope(
      `identity-${i}`,
      window.from + 1000,
      "dispatch.inbox.open",
      "/",
      login,
      { web_build: asset, duration_ms: 100, press_to_mark_ms: 100, render_source: "element" }
    );
    return required(projectMark(raw, { ...scope, everyInboxAsset: true }));
  });
  expect(judged([...fast(), ...marks]).cohorts.configured).toMatchObject({
    uncertain: 3,
    total: 23,
  });
});

test("membership uncertainty may change a numeric miss to a pass and must be evaluated in both directions", () => {
  const native = [
    ...fast(17),
    ...fast(3).map((mark) => ({ ...mark, id: `slow-${mark.id}`, elapsed: 300, pressToMark: 300 })),
  ];
  const uncertainFast = fast(10).map((mark) => ({
    ...mark,
    id: `optional-${mark.id}`,
    build: unknownAsset,
  }));
  expect(judged(native).cohorts.configured.verdict).toBe("miss");
  expect(judged([...native, ...uncertainFast]).cohorts.configured.verdict).toBe("unknown");
});

test("record verdict and server split mutations contradicting event evidence are rejected", () => {
  const summary = makeReport(
    input([...fast(), estimated("one"), estimated("two"), estimated("three")])
  );
  const markdown = renderReport(summary, [], []);
  expect(markdown).toContain("Inbox open speed condition: unknown.");
  expect(() =>
    checkRecord(
      markdown.replace(
        "Inbox open configured verdict: unknown.",
        "Inbox open configured verdict: pass."
      )
    )
  ).toThrow(/Inbox open verdict/);
  const server = required(
    markdown
      .split("\n")
      .find((line) =>
        line.startsWith(`| Inbox open row | Server GET ${ROUTES.ask} | Configured login |`)
      )
  );
  expect(() => checkRecord(markdown.replace(server, server.replace("| 0 |", "| 1 |")))).toThrow(
    /Inbox open server/
  );
});

test("scoped comment and issue-message GETs join their exact press without changing published format-five requirements", () => {
  const routes = ["/api/v1/comments/{id}", "/api/v1/issues/{key}/messages/{id}"];
  const marks = [];
  const requests = [];
  for (const [routeIndex, route] of routes.entries()) {
    for (let i = 0; i < 20; ++i) {
      const id = `00000000-0000-4000-8000-${String(routeIndex * 100 + i).padStart(12, "0")}`;
      marks.push(
        open(`scoped-${routeIndex}-${i}`, { request_id: id, request_route: route, request_ms: 25 })
      );
      requests.push(
        required(
          projectRequest({
            timestamp: stamp(window.from + 995),
            jsonPayload: {
              msg: "dispatch: request",
              caller: login,
              caller_kind: "user",
              method: "GET",
              status: 200,
              route,
              path: route.replace("{key}", "EXAMPLE-12").replace("{id}", id),
              request_id: id,
              web_build: build,
              elapsed_ms: 10,
            },
          })
        )
      );
    }
  }
  const summary = makeReport({ ...input(marks), requests });
  for (const route of routes)
    expect(figures(summary.rows, "inbox-open", "configured", `Server GET ${route}`).count).toBe(20);
  const markdown = renderReport(summary, [], []);
  expect(markdown).toContain("Timing report format: 7.");
  checkRecord(markdown);
});

test("an owner-list comment read its mark names leaves the speed condition pending with no log line joined, and a scoped read does not", () => {
  for (const [route, ownerListReads, speed] of [
    [ROUTES.issueComments, 1, "pending"],
    [ROUTES.artifactComments, 1, "pending"],
    [ROUTES.comment, 0, "pass"],
  ] as const) {
    const summary = makeReport(
      input([...fast(), open("listed", { request_route: route, request_ms: 25 })])
    );
    for (const cohort of ["configured", "all"] as const)
      expect(required(summary.inboxOpen).cohorts[cohort]).toMatchObject({
        verdict: "pass",
        withoutServer: 21,
        ownerListReads,
        speed,
      });
    const markdown = renderReport(summary, [], []);
    expect(markdown).toContain(`Inbox open speed condition: ${speed}.`);
    checkRecord(markdown);
    if (ownerListReads === 0) continue;
    const unnamed = withEvidence(markdown, (events) => {
      for (const event of events) delete event.serverPart;
    });
    expect(() => checkRecord(unnamed)).toThrow("Inbox open verdict disagrees");
  }
});

test("joint uncertainty agrees with exhaustive eligibility and time assignments at the target boundary", () => {
  for (const slowCount of [0, 1, 2, 3, 4]) {
    const native = fast().map((mark, i) =>
      i < slowCount ? { ...mark, elapsed: 300, pressToMark: 300 } : mark
    );
    const optional = [
      open("optional-fast", {}, unknownAsset),
      open("optional-slow", { duration_ms: 300, press_to_mark_ms: 300 }, unknownAsset),
      estimated("optional-unknown", "unsupported", unknownAsset),
    ];
    const requiredUnknown = [estimated("required-unknown")];
    let assignments: number[][] = [
      Array.from({ length: 20 }, (_, i) => (i < slowCount ? 300 : 100)),
    ];
    for (const choices of [[100], [300], [0, 300]]) {
      assignments = assignments.flatMap((values) => [
        values,
        ...choices.map((value) => [...values, value]),
      ]);
    }
    assignments = assignments.flatMap((values) => [
      [...values, 0],
      [...values, 300],
    ]);
    const answers = new Set(
      assignments.map((values) =>
        values.filter((ms) => ms > 200).length * 10 <= values.length ? "pass" : "miss"
      )
    );
    const expected = answers.size === 1 ? [...answers][0] : "unknown";
    expect(judged([...native, ...optional, ...requiredUnknown]).cohorts.configured.verdict).toBe(
      expected
    );
  }
});

test("pooled p90 uses original readings, not an average of per-asset figures, with each asset's own sampling floor", () => {
  const marks = [
    ...fast(),
    ...fast().map((mark) => ({
      ...mark,
      id: `second-${mark.id}`,
      build: otherBuild,
      elapsed: 300,
      pressToMark: 300,
    })),
  ];
  const result = judged(marks);
  expect(result.cohorts.configured).toMatchObject({
    judged: 40,
    measuredP90: 300,
    verdict: "miss",
  });
  expect(result.assets.map((asset) => asset.cohorts.configured)).toEqual([
    { count: 20, median: 100, p90: 100, max: 100 },
    { count: 20, median: 300, p90: 300, max: 300 },
  ]);
});

test("offline checking binds the window to its repair and event eligibility to independent asset provenance", () => {
  const markdown = renderReport(makeReport(input()), [], []);
  expect(() =>
    checkRecord(markdown.replace(`"since":${window.from}`, `"since":${window.from - DAY}`))
  ).toThrow(/Inbox open/);
  expect(() =>
    checkRecord(markdown.replace('"containsRepair":true', '"containsRepair":false'))
  ).toThrow(/Inbox open/);
});
