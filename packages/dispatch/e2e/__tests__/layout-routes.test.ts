import { describe, expect, test } from "bun:test";

import { PRESET_ORDER } from "../../web/src/features/issue-page/page-words";
import { layoutRoutes, layoutUnread } from "../layout-routes";
import { reviewRoutes } from "../review-routes";

describe("the layout layer's route list", () => {
  test("reads every reviewed page, and every excluded one it does not leave out with a reason", () => {
    const read = new Set(layoutRoutes.map((route) => route.name));
    const missing = reviewRoutes
      .filter((route) => !read.has(route.name) && layoutUnread[route.name] === undefined)
      .map((route) => `${route.name} (${route.kind})`);
    expect(missing).toEqual([]);
    const reviewed = reviewRoutes.filter((route) => route.kind === "reviewed");
    expect(reviewed.filter((route) => layoutUnread[route.name] !== undefined)).toEqual([]);
    const leftOut = Object.entries(layoutUnread).filter(
      ([name, reason]) => read.has(name) || reason.trim() === ""
    );
    expect(leftOut).toEqual([]);
  });

  test("gives every route its own name", () => {
    const names = layoutRoutes.map((route) => route.name);
    expect(names.filter((name, index) => names.indexOf(name) !== index)).toEqual([]);
  });

  test("samples the Details boundary and wider widths on the new issue page routes", () => {
    const names = layoutRoutes
      .filter((route) => route.extraWidths !== undefined)
      .map((route) => route.name);
    expect(names).toEqual([
      "issue-spec-outline",
      "issue-dashboard-new",
      "issue-conversation-new",
      "issue-verification-new",
      "issue-plan-new",
      "issue-decisions-new",
      "issue-threads-new",
    ]);
    for (const name of names) {
      const route = layoutRoutes.find((candidate) => candidate.name === name);
      expect(route?.prepare).toBeDefined();
      expect(route?.extraWidths).toEqual([761, 762, 768, 1024, 1279, 1664]);
      expect(route?.states?.map((state) => state.name)).toContain("details-open-new");
    }
  });

  for (const preset of PRESET_ORDER) {
    test(`reads the ${preset} preset of the new issue page`, () => {
      expect(layoutRoutes.some((route) => route.issueView === preset)).toBe(true);
    });
  }

  test("reads the chart, the Verification rows and the pinned foot with and without Details", () => {
    const states = Object.fromEntries(
      layoutRoutes.flatMap((route) =>
        (route.states ?? [])
          .filter((state) => state.details === "pair" || state.details === "pinned-foot-pair")
          .map((state) => [route.issueView, state.name])
      )
    );
    expect(states).toEqual({
      conversation: "details-open-conversation-foot",
      plan: "details-open-plan-chart",
      verification: "details-open-verification-rows",
    });
  });

  test("keeps the reviewed states beside the width rule's new conditions", () => {
    const states = new Map(
      layoutRoutes.map((route) => [route.name, route.states?.map((state) => state.name)])
    );
    expect(states.get("issue-conversation")).toEqual([
      "details-open",
      "groups-expanded",
      "reference-preview",
    ]);
    expect(states.get("inbox")).toEqual(["item-opened", "back-to-list", "view-menu"]);
    expect(states.get("settings")).toEqual(["create-issue-dialog", "reconnecting"]);
    expect(states.get("credentials-machine")).toContain("code-looked-up");
    expect(states.get("pipeline")).toContain("both-tables");
    expect(states.has("delivery-not-set-up")).toBe(true);
    expect(layoutRoutes.find((route) => route.name === "sign-in")?.minElements).toMatchObject({
      count: 0,
      reason: expect.stringContaining("no shell main-content or page column"),
    });
    expect(
      layoutRoutes.find((route) => route.name === "sign-in")?.noColumn?.reason
    ).not.toBeEmpty();
  });
});
