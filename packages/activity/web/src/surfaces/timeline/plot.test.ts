import { expect, test } from "bun:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { laneMarks } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import { Lane, markerTone } from "./plot";
import { words } from "./present";

await registerDom("http://activity.test/timeline");
// echarts must load after the DOM registration: zrender keeps what it finds when it loads.
const { default: Minimap } = await import("./minimap");

test("native pull request markers use the delivery tone and a readable label", () => {
  expect(markerTone("pull.opened")).toBe("delivery");
  expect(markerTone("pull.merged")).toBe("delivery");
  expect(markerTone("issue.claimed")).toBe("other");
  expect(words("pull.opened")).toBe("Pull request opened");
});

test("a lane gets one mark per bucket: a pull request event over an alert, and no other event", () => {
  expect(
    laneMarks([
      { bucket: 2, kind: "issue.claimed" },
      { bucket: 1, kind: "session.compaction" },
      { bucket: 1, kind: "pull.merged" },
      { bucket: 1, kind: "pull.opened" },
      { bucket: 0, kind: "check.failed" },
      { bucket: 0, kind: "session.compaction" },
    ])
  ).toEqual([
    { bucket: 0, kind: "check.failed" },
    { bucket: 1, kind: "pull.merged" },
  ]);
});

const window = { from: "2026-01-01T00:00:00.000Z", to: "2026-01-01T00:10:00.000Z" };
const frontier = "2026-01-01T00:07:30.000Z";
const lane = {
  buckets: [0, 2],
  ceiling: 2,
  inspect: () => {},
  label: "TEST-1",
  bucketMs: 300_000,
  duration: 600_000,
};

test("a lane shades an incomplete tail without erasing recorded activity there", () => {
  const html = renderToStaticMarkup(
    createElement(Lane, {
      ...lane,
      marks: [
        { bucket: 1, kind: "pull.opened" },
        { bucket: 1, kind: "pull.merged" },
        { bucket: 0, kind: "issue.claimed" },
      ],
      activityFrom: window.from,
      activityThrough: frontier,
    })
  );
  expect(html.match(/<button\b/g)).toHaveLength(1);
  expect(html).toMatch(
    /^<button\b[^>]*aria-label="Inspect events for TEST-1"[^>]*aria-description="Peak 2 sessions with recorded activity per bucket\. Activity coverage incomplete in the shaded area\."[^>]*>/
  );
  expect(html).toContain("var(--activity-high) 50% 100%");
  expect(html).toContain(
    '<span class="activity-coverage-tail" aria-hidden="true" style="inset-inline-start:75%"></span>'
  );
  expect(html.match(/class="marker-tick"/g)).toHaveLength(1);
  expect(html).toMatch(
    /<span class="marker-tick" aria-hidden="true" data-tone="delivery" style="--marker-x:75%"><\/span><\/button>$/
  );
});

test("an unknown frontier shades the whole lane without reporting a zero peak", () => {
  const html = renderToStaticMarkup(
    createElement(Lane, {
      ...lane,
      buckets: [0, 0],
      activityFrom: window.from,
      activityThrough: null,
    })
  );
  expect(html).toContain("inset-inline-start:0%");
  expect(html).not.toContain("Peak 0");
});

test("a window covered through its end has no shading", () => {
  const html = renderToStaticMarkup(
    createElement(Lane, { ...lane, activityFrom: window.from, activityThrough: window.to })
  );
  expect(html).not.toContain("activity-coverage-tail");
});

test("the minimap shades at the frontier even when the last category is a short bucket", () => {
  const html = renderToStaticMarkup(
    createElement(Minimap, {
      window,
      bucketMs: 360_000,
      density: [0, 2],
      zoom: () => {},
      activityThrough: "2026-01-01T00:08:00.000Z",
    })
  );
  expect(html).toContain("inset-inline-start:75%");
  expect(html).toContain("Activity coverage incomplete");
});
