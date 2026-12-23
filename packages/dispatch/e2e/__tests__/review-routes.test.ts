import { describe, expect, test } from "bun:test";

import { accessibilityExclusions } from "../accessibility-exclusions";
import { phoneShotRoutes, reviewRoutes, scannedRoutes, shotRoutes } from "../review-routes";
import { walkRoutes } from "../two-builds-routes";

const scanned = scannedRoutes.length;
const snapshots = shotRoutes.length * 2;

describe("the review layers' route list", () => {
  test("covers every route of the router, reviewed or excluded with a reason", () => {
    const covered = new Set<string>(reviewRoutes.map((route) => route.pattern));
    expect(
      walkRoutes.filter((route) => !covered.has(route.path)).map((route) => route.path)
    ).toEqual([]);
    const unexplained = reviewRoutes.filter(
      (route) => route.kind === "excluded" && route.reason.trim() === ""
    );
    expect(unexplained.map((route) => route.name)).toEqual([]);
  });

  test("scans at least 15 pages and shoots about 40 snapshots", () => {
    expect(scanned).toBeGreaterThanOrEqual(15);
    expect(snapshots).toBeGreaterThanOrEqual(36);
    expect(snapshots).toBeLessThanOrEqual(48);
  });

  test("gives every reviewed entry a layer, and every entry its own name", () => {
    const layerless = reviewRoutes.filter(
      (route) => route.kind === "reviewed" && route.layers.length === 0
    );
    expect(layerless.map((route) => route.name)).toEqual([]);

    const names = reviewRoutes.map((route) => route.name);
    expect(names.filter((name, index) => names.indexOf(name) !== index)).toEqual([]);
  });

  test("shoots on desktop every page it shoots on a phone", () => {
    const shot = new Set(shotRoutes.map((route) => route.name));
    const phoneOnly = phoneShotRoutes.filter((route) => !shot.has(route.name));
    expect(phoneOnly.map((route) => route.name)).toEqual([]);
  });

  test("names a scanned route in every accessibility exclusion", () => {
    const scannedNames = new Set(scannedRoutes.map((route) => route.name));
    const orphans = accessibilityExclusions
      .filter((exclusion) => !scannedNames.has(exclusion.route))
      .map(
        (exclusion) =>
          `${exclusion.rule} at ${exclusion.selector} names route ${exclusion.route}, which is ` +
          "no scanned entry of e2e/review-routes.ts"
      );
    expect(orphans).toEqual([]);
  });
});
