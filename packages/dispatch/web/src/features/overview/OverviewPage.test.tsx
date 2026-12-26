import { describe, expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { OverviewView } from "./OverviewPage";
import type { Coverage, OverviewRead } from "./overview-shape";

const complete = (through: string): Coverage => ({
  detail: null,
  source: "Dispatch",
  state: "complete",
  through,
});

const CHECKPOINT = "2026-12-25T08:02:00.000Z";
const AS_OF = "2026-12-26T01:58:00.000Z";

function read(change: Partial<OverviewRead> = {}): OverviewRead {
  const claim = complete(AS_OF);
  return {
    asOf: AS_OF,
    checkpoint: CHECKPOINT,
    claims: {
      agentHours: claim,
      counts: claim,
      finished: claim,
      merged: claim,
      openPulls: claim,
      production: claim,
      shouldMove: claim,
    },
    done: { finished: 27, merged: 365 },
    doneByIssue: [{ done: true, href: "/issues/DEMO-1", key: "DEMO-1", merges: 3, title: "Root" }],
    doneHaveMore: false,
    notMerged: {
      groups: [
        {
          count: 862,
          hasMore: true,
          label: "Failing check",
          reason: "failing_check",
          rows: [
            {
              hold: "a check fails on its head",
              href: "https://example.invalid/pull/1",
              number: 1,
              reason: "failing_check",
              repository: "example/one",
              title: "Change one",
            },
          ],
        },
        { count: 160, hasMore: false, label: "Draft", reason: "draft", rows: [] },
      ],
      total: 1022,
    },
    openWork: { blocked: 7, open: 113 },
    production: {
      inProduction: 144,
      newestDeployAt: AS_OF,
      notKnown: 93,
      partly: 12,
      reasons: [{ merges: 93, reason: "no deploy record covers the change" }],
      waiting: 35,
    },
    rows: [
      {
        agentMs: 5_400_000,
        done: true,
        href: "/issues/DEMO-1",
        key: "DEMO-1",
        merges: 5,
        newestMerge: AS_OF,
        openByReason: [{ count: 4, label: "Draft", reason: "draft" }],
        pulls: [1, 2, 3, 4, 5].map((number) => ({
          href: `https://example.invalid/pull/${number}`,
          mergedAt: AS_OF,
          number,
          repository: "example/one",
          title: `Change ${number}`,
        })),
        title: "Root",
      },
    ],
    rowsHaveMore: true,
    rowsTotal: 382,
    shouldMove: { count: 382, unclaimed: 455 },
    ...change,
  };
}

const show = (value: OverviewRead) =>
  render(<OverviewView onMore={() => undefined} read={value} />).container;

const numbers = (text: string | null) =>
  (text?.match(/\d[\d,]*/g) ?? []).map((found) => found.replaceAll(",", ""));

describe("the Overview route's claim rules", () => {
  test("the cards come first, in order, then the rows, then Done beside Not merged", () => {
    const container = show(read());
    expect(
      [...container.querySelectorAll("[data-overview-card] dt")].map((node) => node.textContent)
    ).toEqual([
      "Done since the checkpoint",
      "In production",
      "Not merged",
      "Open work",
      "Should move, does not",
    ]);
    const order = [
      "[data-overview-cards]",
      "#overview-rows",
      "#overview-done",
      "#overview-not-merged",
    ].map((selector) => container.querySelector(selector) ?? expect.unreachable());
    for (const [before, after] of order
      .slice(0, -1)
      .map((node, i) => [node, order[i + 1]] as const)) {
      expect(before.compareDocumentPosition(after as Node) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
        Node.DOCUMENT_POSITION_FOLLOWING
      );
    }
    // Every section is shown whole: this page has no tab and no switch.
    expect(container.querySelectorAll('[role="tab"], [role="tablist"]')).toHaveLength(0);
  });

  test("the period and figure explanations are readable at a glance", () => {
    const base = read();
    const container = show(
      read({
        checkpoint: "2026-12-26T01:58:01.000Z",
        asOf: "2026-12-26T01:58:22.000Z",
        claims: {
          ...base.claims,
          agentHours: {
            ...base.claims.agentHours,
            state: "unknown",
            detail: "Agent hours are not available in Dispatch yet.",
          },
          merged: {
            ...base.claims.merged,
            state: "partial",
            detail:
              "A merge counts under the issue it belongs to now, even if it belonged to another issue when it merged.",
          },
          production: {
            ...base.claims.production,
            state: "unknown",
            detail: "Dispatch cannot tell yet which merged changes are running.",
          },
        },
        done: { merged: 2, finished: 1 },
        production: null,
        shouldMove: { count: 1, unclaimed: 2 },
      })
    );
    expect(container.querySelector("h1")?.textContent).toBe("Overview");
    expect(container.querySelector("[data-overview-period]")?.textContent).toBe(
      "26 Dec, 01:58 UTC"
    );
    expect(container.textContent).toContain("2 pull requests merged, 1 issue done");
    expect(container.textContent).toContain("1 critical or high issue nobody moves");
    expect(container.querySelector('[data-figure="production"]')?.textContent).toBe("Unknown");
    expect(container.querySelector("[data-production-gap]")?.textContent).toBe(
      "Dispatch cannot tell yet which merged changes are running."
    );
    expect(container.querySelector('[data-figure="agentHours"]')?.textContent).toBe(
      "Agent hours are not available in Dispatch yet."
    );
    expect(container.querySelector("details:has(> summary) > summary")?.textContent).toBe(
      "How these are counted"
    );
    expect(container.querySelector("details")?.open).toBe(false);
    expect(container.querySelector("details")?.textContent).toContain(
      "A merge counts under the issue it belongs to now"
    );
  });

  test("an empty hold does not add punctuation after a pull link", () => {
    const base = read();
    const open = base.notMerged ?? expect.unreachable();
    const group = open.groups[0] ?? expect.unreachable();
    const pull = group.rows[0] ?? expect.unreachable();
    const container = show(
      read({ notMerged: { ...open, groups: [{ ...group, rows: [{ ...pull, hold: "" }] }] } })
    );
    expect(container.querySelector("[data-open-pull]")?.textContent).toBe(
      "Change one example/one #1"
    );
    const untitled = show(
      read({
        notMerged: { ...open, groups: [{ ...group, rows: [{ ...pull, hold: "", title: null }] }] },
      })
    );
    expect(untitled.querySelector("[data-open-pull] a")?.textContent).toBe("example/one #1");
    expect(untitled.querySelector("[data-open-pull] [data-pull-number]")).toBeNull();
  });

  test("an unknown figure says Unknown and its reason, with no number and no time", () => {
    const detail = "The pull request data is not ready: its refresh failed.";
    const base = read();
    const container = show(
      read({
        claims: {
          ...base.claims,
          openPulls: { ...base.claims.openPulls, detail, state: "unknown" },
        },
        notMerged: null,
      })
    );
    const node = container.querySelector('[data-figure="openPulls"]') ?? expect.unreachable();
    expect(node.getAttribute("data-claim")).toBe("unknown");
    expect(node.textContent).toContain("Unknown");
    expect(node.textContent).toContain(detail);
    expect(node.textContent?.replace(detail, "")).not.toMatch(/\d/);
    expect(node.querySelector("time")).toBeNull();
  });

  test("a partial figure states its gap once, in the line under the cards", () => {
    const detail = "The work data is from 26 Dec 01:00 UTC: its refresh failed.";
    const base = read();
    const container = show(
      read({
        claims: { ...base.claims, counts: { ...base.claims.counts, detail, state: "partial" } },
      })
    );
    expect(container.querySelector("[data-gaps]")?.textContent).toContain(detail);
    expect((container.textContent ?? "").split(detail).length - 1).toBe(1);
    // A partial figure never carries its own gap where its value stands.
    expect(container.querySelector('[data-figure="counts"]')?.textContent).not.toContain(detail);
  });

  test("a partial production claim states its gap in its own card, not in the page's line", () => {
    const detail = "The production data is from 26 Dec 01:58 UTC: its refresh failed.";
    const base = read();
    const container = show(
      read({
        claims: {
          ...base.claims,
          production: { ...base.claims.production, detail, state: "partial" },
        },
      })
    );
    expect(container.querySelector("[data-production-gap]")?.textContent).toBe(detail);
    expect(container.querySelector("[data-gaps]")?.textContent ?? "").not.toContain(detail);
    expect((container.textContent ?? "").split(detail).length - 1).toBe(1);
  });

  test("no zero is shown as a fact: a tree with no measured hours names the figure and a reason", () => {
    const base = read();
    const container = show(
      read({ rows: [{ ...(base.rows?.[0] ?? expect.unreachable()), agentMs: null }] })
    );
    const cell = container.querySelector('[data-row-hours="none"]') ?? expect.unreachable();
    expect(cell.textContent?.toLowerCase()).toContain("agent hours");
    expect(cell.textContent).toContain("not known");
    expect(cell.textContent).not.toMatch(/\d/);
    expect(container.textContent).not.toContain("0 agent hours");
  });

  test("a row carries its own numbers, and folds its merge titles after the third", () => {
    const container = show(read());
    const row = container.querySelector("[data-issue-row]") ?? expect.unreachable();
    expect(row.querySelector("[data-row-open]")?.textContent).toContain("Draft 4");
    expect(row.querySelector('[data-row-hours="5400000"]')?.textContent).toContain(
      "1.5 agent hours"
    );
    const shown = row.querySelectorAll("[data-merged-pull]");
    const folded = row.querySelector("details")?.querySelectorAll("[data-merged-pull]") ?? [];
    expect(shown).toHaveLength(5);
    expect(shown.length - folded.length).toBe(3);
    const summary = row.querySelector("details > summary")?.textContent ?? "";
    expect(summary).toContain("2");
    expect(summary).not.toContain("5");
  });

  test("no figure's number is stated in two cards", () => {
    const container = show(read());
    let checked = 0;
    let linked = 0;
    for (const tile of container.querySelectorAll<HTMLElement>("[data-overview-card]")) {
      const href = tile.querySelector("a[href^='#']")?.getAttribute("href");
      const card =
        href === undefined || href === null ? null : container.querySelector<HTMLElement>(href);
      if (card === null) continue;
      linked++;
      const label = tile.querySelector("dt")?.textContent ?? "";
      const stated = new Set(numbers(tile.textContent));
      expect([label, stated.size]).not.toEqual([label, 0]);
      // A card holds its own rows; what its headings and controls may not do is carry a
      // number at all, because every total they could state is its summary card's.
      for (const node of card.querySelectorAll("h2, h3, button, summary")) {
        checked++;
        const found = numbers(node.textContent);
        expect([label, node.textContent, found.filter((n) => stated.has(n))]).toEqual([
          label,
          node.textContent,
          [],
        ]);
        expect([label, node.textContent, found]).toEqual([label, node.textContent, []]);
      }
    }
    // The sweep read something, and from more than one card: one that enumerated nothing, or
    // followed no card's link, would pass while saying nothing. This is the guard that caught
    // the first version of this test, which counted only the digits it found and so counted
    // none on a page whose lower cards carry no digit by design.
    expect(linked).toBeGreaterThan(1);
    expect(checked).toBeGreaterThan(1);
  });
  test("pull titles keep their searchable number and stale data is a warning", () => {
    const base = read();
    const container = show(
      read({
        claims: {
          ...base.claims,
          counts: {
            ...base.claims.counts,
            state: "partial",
            detail:
              "The issue data is out of date (last updated 26 Dec 01:00 UTC) because the latest refresh failed.",
          },
        },
      })
    );
    const merged = container.querySelector("[data-merged-pull]") ?? expect.unreachable();
    expect(merged.querySelector("a")?.textContent).toBe("Change 1");
    expect(merged.querySelector("[data-pull-number]")?.textContent).toBe("example/one #1");
    const open = container.querySelector("[data-open-pull]") ?? expect.unreachable();
    expect(open.querySelector("a")?.textContent).toBe("Change one");
    expect(open.querySelector("[data-pull-number]")?.textContent).toBe("example/one #1");
    expect(container.querySelector("[data-issue-row] p:nth-child(2)")?.textContent).toContain(
      "done ·"
    );
    const warning = container.querySelector('[role="alert"]') ?? expect.unreachable();
    expect(warning.textContent).toContain("out of date (last updated 26 Dec 01:00 UTC)");
    expect(warning.className).toContain("bg-callout-warning");
  });
  test("an unread list says it was not read; an empty one says there is nothing", () => {
    // Null is "nothing read this list"; an empty list is a source that answered and named no
    // row. The server tells them apart, so the page must too.
    const unread = show(read({ doneByIssue: null, rows: null, rowsTotal: null }));
    expect(unread.querySelector('[data-rows="unread"]')?.textContent).toContain("not read");
    expect(unread.querySelector('[data-done-list="unread"]')?.textContent).toContain("not read");
    expect(unread.querySelector("[data-issue-row]")).toBeNull();
    expect(unread.querySelector("[data-done-issue]")).toBeNull();
    // No empty-list text stands for a list nobody read.
    expect(unread.textContent).not.toContain("No merge or issue done recorded");
    expect(unread.textContent).not.toContain("Nothing reached done");

    const empty = show(read({ doneByIssue: [], rows: [], rowsTotal: 0 }));
    expect(empty.querySelector('[data-rows="unread"]')).toBeNull();
    expect(empty.querySelector('[data-done-list="unread"]')).toBeNull();
    expect(empty.textContent).toContain("No merge or issue done recorded");
    expect(empty.textContent).toContain("Nothing reached done");
  });
});
