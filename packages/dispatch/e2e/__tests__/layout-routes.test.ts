import { describe, expect, test } from "bun:test";

import { PRESET_ORDER } from "../../web/src/features/issue-page/page-words";
import { BODY_FRAME_TUPLES } from "../layout-issue-routes";
import { layoutReadsOf, layoutWidthsOf } from "../layout-reads";
import { layoutCases, layoutRoutes, layoutUnread } from "../layout-routes";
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

  test("covers every responsive sidebar boundary on all eight delivered new-page routes", () => {
    const routes = layoutRoutes.filter(({ newIssuePage }) => newIssuePage);
    expect(layoutRoutes).toHaveLength(46);
    expect(routes).toHaveLength(8);
    for (const route of routes) {
      expect(route.prepare).toBeDefined();
      expect(layoutWidthsOf(route)).toEqual([
        360, 390, 760, 761, 762, 768, 900, 1024, 1279, 1280, 1440, 1631, 1664, 1920, 2560, 3840,
      ]);
    }
    const document = routes.find(({ documentComments }) => documentComments);
    expect(document?.name).toBe("issue-document-new");
  });

  for (const preset of PRESET_ORDER) {
    test(`reads the ${preset} preset of the new issue page`, () => {
      expect(layoutRoutes.some((route) => route.issueView === preset)).toBe(true);
    });
  }

  test("emits 46 standard cases and exactly two additional default pair cases", () => {
    expect(layoutCases).toHaveLength(48);
    expect(new Set(layoutCases.map(({ title }) => title)).size).toBe(48);
    expect(layoutCases.every(({ title }) => title.endsWith(" @pr"))).toBe(true);
    expect(
      layoutCases.filter(({ scrollbar }) => scrollbar === "classic").map(({ route }) => route.name)
    ).toEqual(["issue-conversation-new", "issue-document-new"]);
    const paired = layoutCases.filter(({ mode }) => mode === "pairs");
    expect(paired.map(({ title }) => title)).toEqual([
      "issue-conversation-new matches equal-B layout @pr",
      "issue-document-new matches equal-B layout @pr",
    ]);
    expect(paired.every(({ scrollbar }) => scrollbar === "default")).toBe(true);
    for (const preset of ["plan", "verification", "conversation"]) {
      const route = layoutRoutes.find(({ issueView }) => issueView === preset);
      expect(route?.bodyStates?.length).toBeGreaterThan(0);
      const comparisons = layoutCases
        .filter((entry) => entry.route === route)
        .flatMap(layoutReadsOf)
        .filter(({ kind }) => kind === "pair");
      expect(
        comparisons.filter((read) => read.kind === "pair" && read.body !== undefined)
      ).toHaveLength((route?.bodyStates?.length ?? 0) * BODY_FRAME_TUPLES.length);
      if (preset === "conversation")
        expect(comparisons.some((read) => read.kind === "pair" && read.state.pinnedFoot)).toBe(
          true
        );
    }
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
    expect(states.get("inbox")).toEqual([
      "item-opened",
      "back-to-list",
      "approval-opened",
      "view-menu",
    ]);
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
