import { expect, test } from "bun:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { laneMarks } from "../../../../shared/timeline";
import Minimap from "./minimap";
import { Lane, markerTone, Ruler } from "./plot";
import { words } from "./present";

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

test("a lane draws now on the left and shades an incomplete tail there without erasing activity", () => {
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
      now: true,
    })
  );
  expect(html.match(/<button\b/g)).toHaveLength(1);
  expect(html).toMatch(
    /^<button\b[^>]*aria-label="Inspect events for TEST-1"[^>]*aria-description="Up to 2 agents at once\. Activity coverage incomplete in the shaded area\."[^>]*>/
  );
  expect(html).toContain('<path class="lane-fill" d="M0 100V0H500V100Z"></path>');
  expect(html).toContain(
    '<span class="activity-coverage-tail" aria-hidden="true" style="width:25%"></span>'
  );
  expect(html).toContain('<span class="lane-now" aria-hidden="true"></span>');
  expect(html.match(/class="marker-tick"/g)).toHaveLength(1);
  expect(html).toMatch(
    /<span class="marker-tick" aria-hidden="true" data-tone="delivery" style="--marker-x:25%"><\/span><\/button>$/
  );
});

test("a lane's height follows the number of agents per bucket on the shared scale", () => {
  const html = renderToStaticMarkup(
    createElement(Lane, { ...lane, buckets: [1, 3, 0, 4], ceiling: 8, duration: 1_200_000 })
  );
  expect(html).toContain('d="M750 100V87.5H1000V100ZM500 100V62.5H750V100ZM0 100V50H250V100Z"');
  expect(html).toContain('aria-description="Up to 4 agents at once"');
});

test("a lane with agents the store cannot prove says so and draws no count", () => {
  const reason = "The store cannot verify that every session was linked to its issue.";
  const unknown = renderToStaticMarkup(
    createElement(Lane, { ...lane, buckets: [0, 0], unknown: reason })
  );
  expect(unknown).toContain(`aria-description="Agents not known. ${reason}"`);
  expect(unknown).toContain("data-unknown");
  expect(unknown).not.toContain("lane-fill");
  const partial = renderToStaticMarkup(createElement(Lane, { ...lane, atLeast: true }));
  expect(partial).toContain('aria-description="At least 2 agents at once"');
});

test("an agent's bar is solid while it works, pale while idle, taller with subagents, and marks compactions", () => {
  const agent = renderToStaticMarkup(
    createElement(Lane, {
      ...lane,
      buckets: [1, 0, 1, 0],
      duration: 1_200_000,
      agent: {
        from: 0,
        to: 900_000,
        subagents: [0, 0, 4, 0],
        subagentCeiling: 4,
        compactions: [2],
      },
    })
  );
  expect(agent).toContain('<path class="lane-idle" d="M500 100V76H750V100Z"></path>');
  expect(agent).toContain(
    '<path class="lane-fill" d="M750 100V76H1000V100ZM250 100V0H500V100Z"></path>'
  );
  expect(agent).toContain('aria-description="Up to 4 subagents at once. 1 compaction."');
  expect(agent).toMatch(/data-tone="alert" style="--marker-x:37\.5%"/);
  const unknown = renderToStaticMarkup(
    createElement(Lane, {
      ...lane,
      inspect: undefined,
      agent: {
        from: 0,
        to: 600_000,
        subagents: null,
        subagentsReason: "a batch of the host is still loading",
        subagentCeiling: 4,
        compactions: [],
      },
    })
  );
  expect(unknown).toMatch(/^<div class="lane" role="img"/);
  expect(unknown).toContain(
    'aria-label="Subagents not known: a batch of the host is still loading. 0 compactions."'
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
  expect(html).toContain("width:100%");
  expect(html).not.toContain("Up to 0");
});

test("a window covered through its end has no shading", () => {
  const html = renderToStaticMarkup(
    createElement(Lane, { ...lane, activityFrom: window.from, activityThrough: window.to })
  );
  expect(html).not.toContain("activity-coverage-tail");
});

test("the ruler reads from now on the left to the window's start on the right", () => {
  const rolling = renderToStaticMarkup(createElement(Ruler, { window, now: true }));
  expect(rolling).toBe(
    '<div class="ruler"><span class="ruler-now" title="00:10 UTC">Now</span><span>00:07</span><span>00:05</span><span>00:02</span><span>00:00</span></div>'
  );
  const fixed = renderToStaticMarkup(createElement(Ruler, { window, now: false }));
  expect(fixed).toContain("<span>00:10</span><span>00:07</span>");
});

test("the minimap shades from now to the frontier even when the last category is a short bucket", () => {
  const html = renderToStaticMarkup(
    createElement(Minimap, {
      window,
      bucketMs: 360_000,
      density: [0, 2],
      zoom: () => {},
      activityThrough: "2026-01-01T00:08:00.000Z",
    })
  );
  expect(html).toContain("width:25%");
  expect(html).toContain("Activity coverage incomplete");
});
