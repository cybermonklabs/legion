import { describe, expect, test } from "bun:test";

import {
  issueReferenceOf,
  judgeGrowth,
  judgeIssueGeometry,
  judgeIssuePair,
  judgeWidths,
  layoutRowTimeoutMs,
  layoutWidthsOf,
  loadRetryingNetworkChange,
  requiredGroupsOf,
  waitForQuietRequests,
} from "../layout-check";
import type { IssueBoxEntry } from "../layout-issue-measure";
import type { WidthReading } from "../layout-measure";
import { layoutRoutes } from "../layout-routes";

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
  test("gives a route row a budget that follows its readings, 6 s each, and never under 60 s", () => {
    const state = { act: async () => undefined, name: "a state" };
    // Seven widths and three states: 28 readings, 168 s.
    expect(layoutRowTimeoutMs({ states: [state, state, state] })).toBe(168_000);
    // Seven widths and no state: 7 readings, which keep Playwright's 60 s.
    expect(layoutRowTimeoutMs({})).toBe(60_000);
  });

  test("reads the sorted union of common and route widths and budgets every extra reading", () => {
    const route = {
      extraWidths: [1664, 761, 1440, 762, 1279, 1024],
      states: [{ details: "open" as const, name: "details-open-new" }],
    };
    expect(layoutWidthsOf(route)).toEqual([
      360, 761, 762, 900, 1024, 1279, 1280, 1440, 1664, 1920, 2560, 3840,
    ]);
    expect(layoutRowTimeoutMs(route)).toBe(198_000);
    expect(
      layoutRowTimeoutMs({
        ...route,
        states: [...route.states, { details: "pinned-foot-pair", name: "the foot" }],
      })
    ).toBe(306_000);
  });

  test("budgets only the route widths selected by each state", () => {
    const act = async () => undefined;
    const route = { extraWidths: [1024] };
    expect(
      layoutRowTimeoutMs({
        ...route,
        states: [
          { act, details: "open", name: "open only", widths: [1024, 1280, 1440, 2000] },
          { act, details: "pair", name: "paired", widths: [360, 900] },
        ],
      })
    ).toBe(78_000); // Eight plain loads, three open-only loads and one pair.
  });

  test("matches the frame and the page width and changes only shell styles in the reference", () => {
    const pairs = [
      [768, 384, "--issue-rail-width: 3.5rem"],
      [900, 516, "--issue-rail-width: 3.5rem"],
      [1024, 640, "Open navigation"],
      [1279, 895, ""],
      [1280, 896, "revert-layer"],
      [1440, 1056, "revert-layer"],
      [1664, 1280, ""],
      [1920, 1536, ""],
      [2560, 2176, ""],
      [3840, 3456, ""],
    ] as const;
    for (const [open, closed, style] of pairs) {
      const reference = issueReferenceOf(open);
      expect(reference?.width).toBe(closed);
      if (style === "") expect(reference?.style).toBe("");
      else expect(reference?.style).toContain(style);
    }
    for (const width of [360, 761, 762]) expect(issueReferenceOf(width)).toBeUndefined();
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
    expect(judgeWidths(place, reading).map((failure) => failure.message)).toEqual([
      "issue-conversation-new in plain load at 1920 px: the column [data-page-column] is 1000 px wide where the space less the inset is 1816 px; edges are 84 px and 1084 px, expected 80 px and 1896 px",
      "issue-conversation-new in plain load at 1920 px: section is capped at 900 px in a parent with 1000 px of content width",
      "issue-conversation-new in plain load at 1920 px: footer is capped at 600 px in a parent with 1000 px of content width",
    ]);
  });

  test("accepts one pixel of inset error but refuses an equal-width column shifted farther", () => {
    const place = { route: "settings", width: 1280 };
    const space = { left: 320, right: 1280 };
    expect(
      judgeWidths(place, { ...empty, column: { content: { left: 345, right: 1257 }, space } })
    ).toEqual([]);
    expect(
      judgeWidths(place, { ...empty, column: { content: { left: 346, right: 1258 }, space } }).map(
        (failure) => failure.message
      )
    ).toEqual([
      "settings in plain load at 1280 px: the column [data-page-column] is 912 px wide where the space less the inset is 912 px; edges are 346 px and 1258 px, expected 344 px and 1256 px",
    ]);
  });

  test("reports the Details overlap below 1280 px and both edges", () => {
    const place = { route: "issue-spec-outline", state: "details-open-new", width: 762 };
    expect(
      judgeWidths(place, { ...empty, detailsOverlap: { columnRight: 762, detailsLeft: 0 } }).map(
        (failure) => failure.message
      )
    ).toEqual([
      "issue-spec-outline in details-open-new at 762 px: Details starts at 0 px but [data-page-column] ends at 762 px",
    ]);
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
  const place = { route: "issue-conversation-new", state: "details-open-new", width: 1440 };
  const a = { box: { height: 20, width: 30, x: 20, y: 10 }, selector: "#first" };
  const b = { box: { height: 20, width: 30, x: 48, y: 10 }, selector: "#second" };

  test("reports both boxes for intersecting controls and Details", () => {
    const panel = {
      box: { height: 900, width: 384, x: 77, y: 0 },
      selector: '[data-testid="desktop-margin-shell"][data-details]',
    };
    expect(
      judgeIssueGeometry(place, {
        missing: [],
        overlaps: [
          { first: a, height: 20, kind: "controls", second: b, width: 2 },
          { first: b, height: 20, kind: "details", second: panel, width: 1 },
        ],
      }).map((failure) => failure.message)
    ).toEqual([
      "issue-conversation-new in details-open-new at 1440 px: #first (x=20, y=10, width=30, height=20 px) overlaps #second (x=48, y=10, width=30, height=20 px) by 2 × 20 px",
      'issue-conversation-new in details-open-new at 1440 px: #second (x=48, y=10, width=30, height=20 px) reaches under [data-testid="desktop-margin-shell"][data-details] (x=77, y=0, width=384, height=900 px) by 1 × 20 px',
    ]);
  });

  test("reports only the first different box, with both window widths", () => {
    const original: IssueBoxEntry = { ...a, parent: -1 };
    const moved = { ...original, box: { ...a.box, x: 22 } };
    const reference = { elements: [moved] };
    expect(
      judgeIssuePair(place, 1056, { elements: [original, { ...b, parent: -1 }] }, reference).map(
        (failure) => failure.message
      )
    ).toEqual([
      "issue-conversation-new in details-open-new at 1440 px: drawn element 1 moved or changed size: #first (x=20, y=10, width=30, height=20 px) at 1440 px with Details open, #first (x=22, y=10, width=30, height=20 px) at 1056 px with Details closed",
    ]);
  });

  test("reports the element left out of one drawing", () => {
    expect(
      judgeIssuePair(place, 1056, { elements: [{ ...a, parent: -1 }] }, { elements: [] }).map(
        (failure) => failure.message
      )
    ).toEqual([
      "issue-conversation-new in details-open-new at 1440 px: drawn element 1 differs (1 vs 0 elements): #first (x=20, y=10, width=30, height=20 px) at 1440 px with Details open, no element at 1056 px with Details closed",
    ]);
  });
});
