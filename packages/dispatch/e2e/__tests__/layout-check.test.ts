import { describe, expect, test } from "bun:test";

import { loadRetryingNetworkChange } from "../layout-check";
import type { IssueBoxEntry, IssueSnapshot } from "../layout-issue-measure";
import { BODY_FRAME_TUPLES } from "../layout-issue-routes";
import {
  judgeGrowth,
  judgeIssueGeometry,
  judgeIssuePair,
  judgeListParts,
  judgeWidths,
  type LayoutFailure,
} from "../layout-judges";
import {
  countedReadsOf,
  layoutReadsOf,
  layoutRowTimeoutMs,
  layoutWidthsOf,
  requiredGroupsOf,
} from "../layout-reads";
import { type LayoutCase, layoutCases, layoutRoutes } from "../layout-routes";
import { waitForQuietRequests } from "../layout-settle";
import type { ListPart, WidthReading } from "../layout-width-measure";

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
    // The document route counts its real work as reads: each load and the document's opening,
    // a route read's press on the mark, and each waiting step of the comment preservation of its
    // plain reads at 390, 900 and 1440 px: the four counted-list presses, History and the
    // collaborators, beside the phone's sidebar exercise and inert sheet, and the middle band's
    // fold by press, by Shift+M and open again.
    const document = layoutRoutes.find(({ documentComments }) => documentComments);
    if (document === undefined) throw new Error("No route with document comments");
    expect(document.name).toBe("issue-document-new");
    expect(
      Object.fromEntries(
        [360, 390, 761, 900, 1280, 1440, 3840].map((width) => [
          width,
          countedReadsOf(document, { kind: "route", width }),
        ])
      )
    ).toEqual({ 360: 3, 390: 11, 761: 3, 900: 12, 1280: 3, 1440: 9, 3840: 3 });
    const [resized] = document.states ?? [];
    const [body] = document.bodyStates ?? [];
    if (resized === undefined || body === undefined)
      throw new Error(`${document.name} lacks a reader state or a body state`);
    expect(countedReadsOf(document, { kind: "route", state: resized, width: 1440 })).toBe(3);
    expect(countedReadsOf(document, { kind: "pair", state: body, width: 1440 })).toBe(4);
    expect(countedReadsOf(document, { kind: "inset", width: 896, body: 544 })).toBe(2);
    expect(
      Object.fromEntries(
        layoutCases
          .filter((entry) => entry.route === document)
          .map((entry) => [
            entry.mode,
            {
              reads: layoutReadsOf(entry).reduce(
                (sum, read) => sum + countedReadsOf(document, read),
                0
              ),
              timeoutMs: layoutRowTimeoutMs(entry),
            },
          ])
      )
    ).toEqual({
      pairs: { reads: 54, timeoutMs: 324_000 },
      unmodified: { reads: 86, timeoutMs: 516_000 },
    });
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
        // A route without document comments counts one read per load, a pair's two; the budget
        // row holds the document route's own count.
        if (route.documentComments === true) continue;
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

  // The Inbox reads its list's own elements in `item-opened` at 3840 px in two loads, the second
  // after a drag of the divider (`readWidestList`), so that read alone counts both beside its own.
  test("counts the Inbox list's widest load and its drag in item-opened at 3840 px alone", () => {
    const inbox = layoutRoutes.find(({ name }) => name === "inbox");
    const opened = inbox?.states?.find(({ name }) => name === "item-opened");
    if (inbox === undefined || opened === undefined)
      throw new Error("No Inbox route with an item-opened state");
    expect(countedReadsOf(inbox, { kind: "route", state: opened, width: 3840 })).toBe(3);
    expect(countedReadsOf(inbox, { kind: "route", state: opened, width: 2560 })).toBe(1);
    expect(countedReadsOf(inbox, { kind: "route", width: 3840 })).toBe(1);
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

// The width rule's `c-width` reading: the Inbox list keeps the width the reader sets,
// so its own elements are read in their place, and one is named only where the rule's conditions
// say so.
describe("the Inbox list's parts", () => {
  const place = { route: "inbox", state: "item-opened", width: 3840 };
  const load = "with the list at the width it opens at";
  const row = "[data-inbox-row]";
  const said = "inbox in item-opened at 3840 px, with the list at the width it opens at: ";
  const listRow: ListPart = {
    key: "/div:0/section:0/div:0/div:0",
    parentWidth: 496,
    passes: "parent",
    row: true,
    selector: "div.row",
    width: 496,
  };
  const reading = (...parts: ListPart[]): WidthReading => ({
    blocks: [],
    caps: [],
    missing: [],
    overlays: [],
    parts: [listRow, ...parts],
  });
  const title: ListPart = {
    key: "/div:0/section:0/div:0/div:0/p:1",
    parentWidth: 496,
    row: false,
    selector: "p.title",
    width: 320,
  };
  const fixed = { length: 320, property: "max-width" };
  const messages = (judged: readonly LayoutFailure[]) => judged.map(({ message }) => message);

  test.each([320, 321])(
    "does not name a part held at a fixed length whose content is %i px wide",
    (contentWidth) => {
      expect(judgeListParts(place, load, reading({ ...title, contentWidth, fixed }), row)).toEqual(
        []
      );
    }
  );

  test("names a part a fixed length holds more than 1 px narrower than its content, even on a full line", () => {
    const held = { ...title, contentWidth: 321.5, fixed };
    const message = `${said}p.title is 320 px wide in a parent with 496 px of content width, content width 321.5 px, held by its max-width of 320 px (at /div:0/section:0/div:0/div:0/p:1)`;
    expect(judgeListParts(place, load, reading(held), row)).toEqual([
      { message, place, type: "width-rule" },
    ]);
    expect(
      messages(judgeListParts(place, load, reading({ ...held, passes: "line" }), row))
    ).toEqual([message]);
  });

  test.each(["parent", "line"] as const)("does not name a part that fills its %s", (passes) => {
    expect(judgeListParts(place, load, reading({ ...title, passes }), row)).toEqual([]);
  });

  test.each([319, 320, 321])(
    "does not name a part that fills neither, whose content is %i px wide",
    (contentWidth) => {
      expect(judgeListParts(place, load, reading({ ...title, contentWidth }), row)).toEqual([]);
    }
  );

  test.each([318.5, 321.5])(
    "names a part that fills neither, whose content is %s px wide",
    (contentWidth) => {
      expect(
        messages(judgeListParts(place, load, reading({ ...title, contentWidth }), row))
      ).toEqual([
        `${said}p.title is 320 px wide in a parent with 496 px of content width, content width ${contentWidth} px (at /div:0/section:0/div:0/div:0/p:1)`,
      ]);
    }
  );

  test("fails a load that reads no row of the list", () => {
    const noRow = { ...reading(), parts: [{ ...listRow, row: false }] };
    const failed = [`${said}reads no row of the list ([data-inbox-row])`];
    expect(messages(judgeListParts(place, load, noRow, row))).toEqual(failed);
    expect(messages(judgeListParts(place, load, { ...noRow, parts: undefined }, row))).toEqual(
      failed
    );
  });

  test("names a list it found nothing of and a part whose copy is invalid", () => {
    const invalid = { ...title, intrinsicError: "invalid intrinsic copy" };
    expect(
      messages(
        judgeListParts(
          place,
          load,
          { ...reading(invalid), missing: ['[data-testid="inbox-list"]'] },
          row
        )
      )
    ).toEqual([
      `${said}no visible [data-testid="inbox-list"] to measure`,
      `${said}p.title: invalid intrinsic copy (at /div:0/section:0/div:0/div:0/p:1)`,
    ]);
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
    // A plain load names itself as every other judge names it.
    expect(failures[0]?.message).toStartWith("issue-conversation-new in plain load at 1440 px: ");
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
    expect(failures[0]?.message).toStartWith("issue-conversation-new in plain load at 1440 px: ");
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

  test("adds the first differing descendant through height-only ancestors without replacing the frame", () => {
    const frame: IssueBoxEntry = {
      selector: "[data-body-frame]",
      parent: -1,
      box: { x: 0, y: 0, width: 640, height: 200 },
    };
    const wrapper = { ...frame, selector: "#wrapper", parent: 0 };
    const child: IssueBoxEntry = {
      selector: 'section[aria-label="Referenced by"]',
      parent: 1,
      box: { x: 24, y: 100, width: 592, height: 20 },
    };
    const sibling = { ...child, selector: "#later-sibling", box: { ...child.box, y: 150 } };
    const reference = snapshot([frame, wrapper, child, sibling], 1056);
    const candidate = snapshot(
      [
        { ...frame, box: { ...frame.box, height: 212 } },
        { ...wrapper, box: { ...wrapper.box, height: 212 } },
        { ...child, box: { ...child.box, y: 112 } },
        { ...sibling, box: { ...sibling.box, y: 162 } },
      ],
      1440
    );
    const prefix =
      "issue-conversation-new in plain load at 1440 px: drawn element 1 moved or changed size: " +
      "[data-body-frame] (x=0, y=0, width=640, height=212 px) at viewport 1440 px / B=640 px, " +
      "[data-body-frame] (x=0, y=0, width=640, height=200 px) at viewport 1056 px (declared 1056) / B=640 px";
    const failures = judgeIssuePair(place, 1056, candidate, reference);
    expect(failures).toHaveLength(1);
    expect(failures[0]?.message).toBe(
      `${prefix}; inside it, drawn element 3 differs: ` +
        'section[aria-label="Referenced by"] (x=24, y=112, width=592, height=20 px) at viewport 1440 px, ' +
        'section[aria-label="Referenced by"] (x=24, y=100, width=592, height=20 px) at viewport 1056 px'
    );
    const leaf = judgeIssuePair(
      place,
      1056,
      { ...candidate, elements: candidate.elements.slice(0, 1) },
      { ...reference, elements: [frame] }
    );
    expect(leaf).toHaveLength(1);
    expect(leaf[0]?.message).toBe(prefix);
  });

  const snapshot = (elements: readonly IssueBoxEntry[], viewport = 1024): IssueSnapshot => ({
    elements,
    viewport,
    frameWidth: 640,
  });
  const entry: IssueBoxEntry = { ...a, parent: -1 };
  const bottom = {
    selector: "#sticky-foot",
    kind: "sticky",
    edge: "bottom",
    atEdge: true,
    y: -20,
  } as const;

  test("compares right edges as well as left and width, and rejects invalid samples", () => {
    expect(
      judgeIssuePair(
        place,
        640,
        snapshot([entry]),
        snapshot([{ ...entry, box: { ...entry.box, x: 20.75, width: 30.75 } }], 640)
      )
    ).toHaveLength(1);
    for (const box of [
      { ...entry.box, x: Number.NaN },
      { ...entry.box, height: Number.POSITIVE_INFINITY },
      { ...entry.box, width: -1 },
    ]) {
      const failures = judgeIssuePair(
        place,
        640,
        snapshot([entry]),
        snapshot([{ ...entry, box }], 640)
      );
      expect(failures).toHaveLength(1);
      expect(failures[0]?.message).toContain("invalid");
    }
    const broken = { ...snapshot([entry]), problems: ["Referenced by probe moved scroll"] };
    expect(judgeIssuePair(place, 640, broken, snapshot([entry], 640))[0]?.message).toContain(
      "Referenced by probe moved scroll"
    );
  });

  test("anchors sticky/fixed boxes and descendants only when both loads meet their edge", () => {
    for (const kind of ["sticky", "fixed"] as const) {
      const foot = { ...entry, anchor: { ...bottom, kind } };
      const child = { ...foot, selector: "#foot-child", parent: 0 };
      const moved = [foot, child].map((el) => ({ ...el, box: { ...el.box, y: 400 } }));
      expect(judgeIssuePair(place, 640, snapshot([foot, child]), snapshot(moved, 640))).toEqual([]);
      expect(
        judgeIssuePair(
          place,
          640,
          snapshot([foot, child]),
          snapshot(
            [
              { ...foot, box: { ...foot.box, y: 400 } },
              { ...child, anchor: { ...bottom, kind, y: -18 } },
            ],
            640
          )
        )[0]?.message
      ).toContain("#foot-child");
      const rest = { ...foot, anchor: { ...bottom, kind, atEdge: false } };
      expect(judgeIssuePair(place, 640, snapshot([rest]), snapshot([rest], 640))).toEqual([]);
      expect(
        judgeIssuePair(place, 640, snapshot([rest]), snapshot([foot], 640))[0]?.message
      ).toContain("at rest vs at edge");
      expect(
        judgeIssuePair(
          place,
          640,
          snapshot([rest]),
          snapshot([{ ...rest, box: { ...rest.box, y: rest.box.y + 2 } }], 640)
        )
      ).toHaveLength(1);
      expect(
        judgeIssuePair(
          place,
          640,
          snapshot([foot]),
          snapshot([{ ...foot, box: { ...foot.box, width: foot.box.width + 2 } }], 640)
        )
      ).toHaveLength(1);
    }
  });

  test("checks Contents against its own resolved height and reads descendants from its top", () => {
    const pane: IssueBoxEntry = {
      ...entry,
      selector: "#contents",
      box: { ...entry.box, height: 800 },
      contentsHeight: 800,
      anchor: { ...bottom, selector: "#contents", edge: "top", y: 0 },
    };
    const child = {
      ...entry,
      selector: "#contents-child",
      parent: 0,
      paneY: 12,
      anchor: pane.anchor,
    };
    const referencePane = {
      ...pane,
      box: { ...pane.box, y: 50, height: 850 },
      contentsHeight: 850,
    };
    const referenceChild = { ...child, box: { ...child.box, y: 62 } };
    const open = snapshot([pane, child], 1440);
    const reference = snapshot([referencePane, referenceChild], 1088);
    expect(judgeIssuePair(place, 1088, open, reference)).toEqual([]);
    expect(
      judgeIssuePair(place, 1088, open, {
        ...reference,
        elements: [
          { ...referencePane, box: { ...referencePane.box, height: 848 } },
          referenceChild,
        ],
      })[0]?.message
    ).toContain("Contents height");
    expect(
      judgeIssuePair(place, 1088, open, {
        ...reference,
        elements: [referencePane, { ...referenceChild, paneY: 14 }],
      })[0]?.message
    ).toContain("#contents-child");
    expect(
      judgeIssuePair(place, 1088, open, { ...reference, elements: [referencePane] })
    ).toHaveLength(1);
    expect(
      judgeIssuePair(place, 1088, open, {
        ...reference,
        elements: [
          {
            ...referencePane,
            anchor: { ...bottom, selector: "#contents", edge: "top", y: 0, atEdge: false },
          },
          referenceChild,
        ],
      })
    ).toHaveLength(1);
  });

  test("relocates Referenced by only across declared bands with measured ancestor height", () => {
    for (const contribution of [0, 48]) {
      const ancestors = ["[data-body-frame]", "#inner-row", "#issue-column"].map(
        (selector, index): IssueBoxEntry => ({
          ...entry,
          selector,
          parent: index - 1,
          box: { x: 0, y: 0, width: 640, height: 900 + contribution },
          heightWithoutReferences: 900,
        })
      );
      const references: IssueBoxEntry = {
        ...entry,
        selector: "#references",
        parent: 2,
        referencesRoot: true,
        referenceOffset: { x: 0, y: 0 },
      };
      const child: IssueBoxEntry = {
        ...entry,
        selector: "#reference-child",
        parent: 3,
        referenceOffset: { x: 2, y: 4 },
      };
      const open = snapshot([...ancestors, references, child], 1024);
      const reference = snapshot(
        [
          ...ancestors.map((el) => ({
            ...el,
            heightWithoutReferences: undefined,
            box: { ...el.box, height: 900 },
          })),
          { ...references, parent: -1, box: { ...references.box, y: 1000 } },
          { ...child, box: { ...child.box, y: 1004 } },
        ],
        640
      );
      expect(judgeIssuePair(place, 640, open, reference)).toEqual([]);
      for (const index of [0, 1, 2, 3, 4]) {
        const elements = reference.elements.map((el, at) =>
          at === index
            ? {
                ...el,
                box: { ...el.box, height: el.box.height + 2 },
              }
            : el
        );
        expect(judgeIssuePair(place, 640, open, { ...reference, elements })).toHaveLength(1);
      }
      expect(
        judgeIssuePair(place, 640, open, {
          ...reference,
          elements: reference.elements.map((el) =>
            el === reference.elements[4] ? { ...el, referenceOffset: { x: 4, y: 4 } } : el
          ),
        })[0]?.message
      ).toContain("#reference-child");
      expect(
        judgeIssuePair(place, 640, open, {
          ...reference,
          elements: reference.elements.slice(0, -1),
        })
      ).toHaveLength(1);
      // The same rendered locations do not license a relocation on two declared wide viewports.
      expect(judgeIssuePair(place, 900, open, { ...reference, viewport: 900 })).toHaveLength(1);
      expect(
        judgeIssuePair(
          place,
          900,
          snapshot([references, child], 1024),
          snapshot(
            [{ ...references, box: { ...references.box, y: references.box.y + 12 } }, child],
            900
          )
        )
      ).toHaveLength(1);
      expect(
        judgeIssuePair(
          place,
          640,
          snapshot([references], 760),
          snapshot([{ ...references, box: { ...references.box, y: 1000 } }], 640)
        )
      ).toHaveLength(1);
    }
  });
});
