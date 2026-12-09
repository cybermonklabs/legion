import { describe, expect, test } from "bun:test";

import {
  judgeGrowth,
  judgeIssueGeometry,
  judgeIssuePair,
  judgeWidths,
  layoutReadsOf,
  layoutRowTimeoutMs,
  layoutWidthsOf,
  loadRetryingNetworkChange,
  requiredGroupsOf,
  waitForQuietRequests,
} from "../layout-check";
import type { IssueBoxEntry } from "../layout-issue-measure";
import type { WidthReading } from "../layout-measure";
import { BODY_FRAME_TUPLES, type LayoutCase, layoutCases, layoutRoutes } from "../layout-routes";

/** A load that fails with each of `failures` in turn, then succeeds, and counts its calls. */
function scriptedLoad(failures: readonly string[]): {
  load: () => Promise<void>;
  calls: () => number;
} {
  let calls = 0;
  return {
    calls: () => calls,
    load: async () => {
      const failure = failures[calls];
      calls += 1;
      if (failure !== undefined)
        throw new Error(`page.goto: ${failure} at http://127.0.0.1:4377/agents`);
    },
  };
}

// The layout rows load each page through this loop: Chromium cancels a load in flight when it
// sees the host's network addresses change (`net::ERR_NETWORK_CHANGED`), and nothing was drawn
// then, so that load alone is issued again, at most twice.
describe("the layout rows' load retry", () => {
  test("loads again after one and after two network changes", async () => {
    for (const changes of [1, 2]) {
      const scripted = scriptedLoad(
        Array.from({ length: changes }, () => "net::ERR_NETWORK_CHANGED")
      );
      await loadRetryingNetworkChange(scripted.load);
      expect(scripted.calls()).toBe(changes + 1);
    }
  });

  test("throws a third network change, after three loads", async () => {
    const scripted = scriptedLoad(Array.from({ length: 3 }, () => "net::ERR_NETWORK_CHANGED"));
    await expect(loadRetryingNetworkChange(scripted.load)).rejects.toThrow(
      "net::ERR_NETWORK_CHANGED"
    );
    expect(scripted.calls()).toBe(3);
  });

  test("throws any other failure at the first load", async () => {
    for (const failure of [
      "net::ERR_CONNECTION_REFUSED",
      "net::ERR_INTERNET_DISCONNECTED",
      "Timeout 30000ms exceeded.",
    ]) {
      const scripted = scriptedLoad([failure]);
      await expect(loadRetryingNetworkChange(scripted.load)).rejects.toThrow(failure);
      expect(scripted.calls()).toBe(1);
    }
  });

  // Playwright reports some loads a network change cancelled only as a navigation to Chromium's
  // error page that interrupted them; the document request's own failure then says why.
  const interrupted =
    'Navigation to "http://127.0.0.1:4377/agents" is interrupted by another navigation to "chrome-error://chromewebdata/"';
  test("loads again after an interrupted load whose document request a network change failed", async () => {
    const scripted = scriptedLoad([interrupted]);
    await loadRetryingNetworkChange(scripted.load, async () => "net::ERR_NETWORK_CHANGED");
    expect(scripted.calls()).toBe(2);
  });

  test("throws an interrupted load whose document request failed for another reason, or none", async () => {
    for (const documentFailure of ["net::ERR_CONNECTION_REFUSED", undefined]) {
      const scripted = scriptedLoad([interrupted]);
      await expect(
        loadRetryingNetworkChange(scripted.load, async () => documentFailure)
      ).rejects.toThrow("chrome-error://chromewebdata/");
      expect(scripted.calls()).toBe(1);
    }
  });
});

describe("the layout rows' recording wait", () => {
  test("keeps checking while the current document has any pending read", async () => {
    const samples = [
      ["/api/v1/references", "/api/github/rest/actions/runs"],
      ["/api/github/rest/actions/runs"],
      [],
    ];
    await waitForQuietRequests(async () => samples.shift() ?? []);
    expect(samples).toEqual([]);
  });

  // A pull request's workflow runs are read once its check runs have answered, so the document
  // has nothing in flight for a moment between the two.
  test("waits out a moment with nothing in flight before a chained read starts", async () => {
    const samples = [["/api/github/rest/check-runs"], [], ["/api/github/rest/actions/runs"]];
    await waitForQuietRequests(async () => samples.shift() ?? []);
    expect(samples).toEqual([]);
  });

  test("ends at the bound even if a read is still pending", async () => {
    let reads = 0;
    await waitForQuietRequests(async () => {
      reads += 1;
      return ["/api/v1/references"];
    }, 0);
    expect(reads).toBe(1);
  });
});

describe("the layout rows' budget and required groups", () => {
  test("budgets actual loads at 6 s each, never under 60 s", () => {
    const route = layoutRoutes[0];
    if (route === undefined) throw new Error("No route to exercise");
    const state = { act: async () => undefined, name: "reader action" };
    const single: LayoutCase = {
      route: { ...route, states: [], extraWidths: [] },
      mode: "all",
      scrollbar: "default",
      title: "budget",
    };
    expect(layoutRowTimeoutMs(single)).toBe(60_000);
    expect(
      layoutRowTimeoutMs({ ...single, route: { ...single.route, states: [state, state, state] } })
    ).toBe(168_000);
    const selected = {
      ...single,
      route: {
        ...single.route,
        extraWidths: [1024],
        states: [{ ...state, widths: [1024, 1280, 1440, 2000] }],
      },
    };
    expect(layoutReadsOf(selected)).toHaveLength(11);
    expect(layoutRowTimeoutMs(selected)).toBe(66_000);
  });

  test("reads the sorted union of shared and route widths", () => {
    expect(layoutWidthsOf({ extraWidths: [1664, 761, 1440, 762, 1279, 1024] })).toEqual([
      360, 761, 762, 900, 1024, 1279, 1280, 1440, 1664, 1920, 2560, 3840,
    ]);
  });

  test("partitions each real route's pair loads once, entirely in the default context", () => {
    for (const route of layoutRoutes.filter(({ newIssuePage }) => newIssuePage)) {
      const cases = layoutCases.filter((entry) => entry.route === route);
      const pairs = cases.flatMap((entry) =>
        layoutReadsOf(entry).filter((read) => read.kind === "pair")
      );
      expect(pairs).toHaveLength((route.bodyStates?.length ?? 0) * 13);
      const keys = pairs.map((read) => JSON.stringify(read));
      expect(new Set(keys).size).toBe(keys.length);
      for (const entry of cases) {
        const reads = layoutReadsOf(entry);
        if (entry.scrollbar === "classic")
          expect(reads.every(({ kind }) => kind === "route")).toBe(true);
        if (entry.mode === "pairs") expect(reads.every(({ kind }) => kind !== "route")).toBe(true);
        const loads = reads.reduce((sum, read) => sum + (read.kind === "pair" ? 2 : 1), 0);
        expect(layoutRowTimeoutMs(entry)).toBe(Math.max(60_000, loads * 6_000));
      }
      for (const state of route.bodyStates ?? []) {
        expect(
          pairs
            .filter(
              (read) => read.kind === "pair" && read.state === state && read.body !== undefined
            )
            .map((read) => (read.kind === "pair" ? [read.width, read.body] : []))
        ).toEqual(BODY_FRAME_TUPLES.map(({ viewport, body }) => [viewport, body]));
      }
    }
  });

  // A state draws on the page its route loads, so a state reading requires the route's groups as
  // well as its own: a rule where the state's list replaced the route's would let the Agents rows
  // go unmarked in both states. The issues table's Labels cell is required where the table is
  // searched for the stress issue, whose row the plain load's window does not draw.
  test("requires a route's groups in each of its states, and the state's own beside them", () => {
    expect(
      requiredGroupsOf({ requiredGroups: ["labels"] }, { requiredGroups: ["chosen"] })
    ).toEqual(["labels", "chosen"]);
    expect(requiredGroupsOf({ requiredGroups: ["labels"] }, {})).toEqual(["labels"]);
    expect(requiredGroupsOf({})).toEqual([]);
    const groupsIn = (routeName: string, stateName: string) => {
      const route = layoutRoutes.find((candidate) => candidate.name === routeName);
      const state = route?.states?.find((candidate) => candidate.name === stateName);
      if (route === undefined || state === undefined) throw new Error(`${routeName}#${stateName}`);
      return requiredGroupsOf(route, state);
    };
    expect(groupsIn("agents", "peek-drawer")).toEqual(["roles"]);
    expect(groupsIn("agents", "all-agents-selected")).toEqual(["roles", "chosen-agents"]);
    expect(groupsIn("project-issues", "two-rows-selected")).toEqual([]);
    expect(groupsIn("project-issues", "stress-row-searched")).toEqual(["labels"]);
  });
});

describe("the width readings' failures", () => {
  const empty: WidthReading = { blocks: [], caps: [], missing: [], overlays: [] };

  test("reports both column edges and every capped block on the same reading", () => {
    const place = { route: "issue-conversation-new", width: 1920 };
    const reading = {
      ...empty,
      caps: [
        { parentWidth: 1000, selector: "section", width: 900 },
        { parentWidth: 1000, selector: "footer", width: 600 },
      ],
      column: { content: { left: 84, right: 1084 }, space: { left: 56, right: 1920 } },
    };
    const failures = judgeWidths(place, reading);
    expect(failures).toHaveLength(3);
    expect(failures.every(({ type }) => type === "width-rule")).toBe(true);
    for (const number of ["1000 px", "1816 px", "84 px", "1084 px", "80 px", "1896 px"])
      expect(failures[0]?.message).toContain(number);
    expect(failures[1]?.message).toContain("section");
    expect(failures[2]?.message).toContain("footer");
  });

  test("accepts one pixel of inset error but refuses an equal-width column shifted farther", () => {
    const place = { route: "settings", width: 1280 };
    const space = { left: 320, right: 1280 };
    expect(
      judgeWidths(place, { ...empty, column: { content: { left: 345, right: 1257 }, space } })
    ).toEqual([]);
    const failures = judgeWidths(place, {
      ...empty,
      column: { content: { left: 346, right: 1258 }, space },
    });
    expect(failures).toHaveLength(1);
    for (const edge of ["346 px", "1258 px", "344 px", "1256 px"])
      expect(failures[0]?.message).toContain(edge);
  });

  test("reports an external sidebar overlap and both measured edges", () => {
    const failures = judgeWidths(
      { route: "issue-spec-outline", width: 1440 },
      {
        ...empty,
        panelOverlaps: [
          { selector: "[data-issue-sidebar-slot]", columnRight: 1088, panelLeft: 1000 },
        ],
      }
    );
    expect(failures).toHaveLength(1);
    for (const value of ["[data-issue-sidebar-slot]", "1088 px", "1000 px"])
      expect(failures[0]?.message).toContain(value);
  });

  test("rejects a body-selected 14 px inset at independent P=896 / B=544", () => {
    const failures = judgeWidths(
      { route: "issue-conversation-new", width: 896 },
      {
        ...empty,
        column: { space: { left: 56, right: 544 }, content: { left: 70, right: 530 }, inset: 24 },
      }
    );
    expect(failures).toHaveLength(1);
    for (const edge of ["70 px", "530 px", "80 px", "520 px"])
      expect(failures[0]?.message).toContain(edge);
  });

  test("reports only matched overlays that grow at 3840 px", () => {
    const reading = {
      ...empty,
      overlays: [
        { selector: "#grows", width: 1000 },
        { selector: "#fixed", width: 384 },
        { selector: "#only-wide", width: 800 },
      ],
    };
    const baseline = [
      { selector: "#grows", width: 500 },
      { selector: "#fixed", width: 384 },
    ];
    const place = { route: "settings", state: "create-issue-dialog", width: 3840 };
    expect(judgeWidths(place, reading, baseline).map((failure) => failure.message)).toEqual([
      "settings in create-issue-dialog at 3840 px: #grows is 1000 px wide, more than its 500 px at 1440 px",
    ]);
    expect(judgeWidths({ ...place, width: 2560 }, reading, baseline)).toEqual([]);
  });

  const widePlace = { route: "settings", state: "expanded", width: 3840 };
  const block = { key: "/div:0", selector: '[id="block"]', width: 600 };
  const narrow = { ...empty, blocks: [block] };

  test("accepts a matching block that grows by at least one pixel", () => {
    const wide = { ...empty, blocks: [{ ...block, width: 601 }] };
    expect(judgeGrowth(widePlace, narrow, wide)).toEqual([]);
  });

  test("reports both widths of a matching block that grows by less than one pixel", () => {
    const wide = { ...empty, blocks: [{ ...block, width: 600.5 }] };
    expect(judgeGrowth(widePlace, narrow, wide)).toEqual([
      {
        message:
          'settings in expanded at 3840 px: [id="block"] is 600 px wide at 2560 px and 600.5 px wide at 3840 px',
        place: widePlace,
        type: "width-rule",
      },
    ]);
  });

  test("a constrained intrinsic copy cannot excuse a non-growing block", () => {
    const wide = {
      ...empty,
      blocks: [
        {
          ...block,
          contentWidth: block.width,
          intrinsicError: "invalid intrinsic copy",
        },
      ],
    };
    const failures = judgeGrowth(widePlace, narrow, wide);
    expect(failures).toHaveLength(1);
    expect(failures[0]?.message).toContain("invalid intrinsic copy");
  });

  test.each([599, 600, 601])(
    "accepts a 600 px block with a content width of %i px",
    (contentWidth) => {
      const wide = { ...empty, blocks: [{ ...block, contentWidth }] };
      expect(judgeGrowth(widePlace, narrow, wide)).toEqual([]);
    }
  );

  test.each([598.5, 601.5])(
    "reports a 600 px block with a content width of %s px, with the path for a class selector",
    (contentWidth) => {
      const namedByClass = { ...block, selector: "div.block" };
      const wide = { ...empty, blocks: [{ ...namedByClass, contentWidth }] };
      expect(
        judgeGrowth(widePlace, { ...empty, blocks: [namedByClass] }, wide).map(
          (failure) => failure.message
        )
      ).toEqual([
        `settings in expanded at 3840 px: div.block is 600 px wide at 2560 px and 600 px wide at 3840 px, content width ${contentWidth} px (at /div:0)`,
      ]);
    }
  );

  const child = { key: `${block.key}/div:0`, selector: '[id="child"]', width: 600 };
  const fillingParent = { autoWidth: true, blockFlow: true, key: block.key, noMaxWidth: true };
  const fillingChild = { ...child, contentWidth: 500, fillingParent };

  test("reports the measured parent instead of its filling child", () => {
    const narrow = { ...empty, blocks: [block, child] };
    const wide = { ...empty, blocks: [{ ...block, contentWidth: 500 }, fillingChild] };
    expect(judgeGrowth(widePlace, narrow, wide).map((failure) => failure.message)).toEqual([
      'settings in expanded at 3840 px: [id="block"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
    ]);
  });

  test("reports a filling child when its parent is absent from the wide reading", () => {
    const narrow = { ...empty, blocks: [block, child] };
    const wide = { ...empty, blocks: [fillingChild] };
    expect(judgeGrowth(widePlace, narrow, wide).map((failure) => failure.message)).toEqual([
      'settings in expanded at 3840 px: [id="child"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
    ]);
  });

  test.each([
    { ...fillingParent, autoWidth: false, reason: "has a width of its own" },
    { ...fillingParent, noMaxWidth: false, reason: "has a max-width of its own" },
    { ...fillingParent, blockFlow: false, reason: "is a flex item" },
  ])("reports a filling child that $reason", ({ reason: _, ...parent }) => {
    const narrow = { ...empty, blocks: [block, child] };
    const wide = {
      ...empty,
      blocks: [
        { ...block, contentWidth: block.width },
        { ...fillingChild, fillingParent: parent },
      ],
    };
    expect(judgeGrowth(widePlace, narrow, wide).map((failure) => failure.message)).toEqual([
      'settings in expanded at 3840 px: [id="child"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
    ]);
  });

  test("reports a block that does not fill its wider parent", () => {
    const capped = { ...child, width: 1000 };
    const narrow = { ...empty, blocks: [{ ...block, width: 1200 }, capped] };
    const wide = {
      ...empty,
      blocks: [
        { ...block, width: 2480 },
        { ...capped, contentWidth: 800 },
      ],
    };
    expect(judgeGrowth(widePlace, narrow, wide).map((failure) => failure.message)).toEqual([
      'settings in expanded at 3840 px: [id="child"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
    ]);
  });

  test("does not judge a block absent from the wide reading", () => {
    const wide = { ...empty, blocks: [{ ...block, key: "/div:1" }] };
    expect(judgeGrowth(widePlace, narrow, wide)).toEqual([]);
  });
});

describe("the issue geometry readings' failures", () => {
  const place = { route: "issue-conversation-new", width: 1440 };
  const a = { box: { height: 20, width: 30, x: 20, y: 10 }, selector: "#first" };
  const b = { box: { height: 20, width: 30, x: 48, y: 10 }, selector: "#second" };
  test("reports every intersecting control and sidebar box", () => {
    const failures = judgeIssueGeometry(place, {
      missing: [],
      overlaps: [
        { first: a, height: 20, kind: "controls", second: b, width: 2 },
        {
          first: b,
          height: 20,
          kind: "sidebar",
          second: {
            box: { height: 900, width: 352, x: 77, y: 0 },
            selector: "[data-issue-sidebar-slot]",
          },
          width: 1,
        },
      ],
    });
    expect(failures).toHaveLength(2);
    expect(failures[0]?.message).toContain("#first");
    expect(failures[0]?.message).toContain("#second");
    expect(failures[1]?.message).toContain("[data-issue-sidebar-slot]");
    expect(failures[1]?.message).toContain("352");
  });
  test("reports only the first moved element with both actual viewport and B inputs", () => {
    const original: IssueBoxEntry = { ...a, parent: -1 };
    const candidate = {
      elements: [original, { ...b, parent: -1 }],
      viewport: 1440,
      frameWidth: 1088,
    };
    const reference = {
      elements: [{ ...original, box: { ...a.box, x: 22 } }],
      viewport: 1088,
      frameWidth: 1088,
    };
    const failures = judgeIssuePair(place, 1088, candidate, reference);
    expect(failures).toHaveLength(1);
    for (const input of ["#first", "1440", "1088", "x=20", "x=22"])
      expect(failures[0]?.message).toContain(input);
    expect(
      judgeIssuePair(
        place,
        1088,
        { ...candidate, elements: [original] },
        { ...reference, elements: [{ ...original, box: { ...a.box, x: 21 } }] }
      )
    ).toEqual([]);
    expect(judgeIssuePair(place, 1088, candidate, { ...reference, elements: [] })).toHaveLength(1);
  });
});
