/** Static invariants over the visual section inventory (`e2e/visual-sections.ts`), the review
 *  route table (`e2e/review-routes.ts`), and the baseline directories on disk.
 *
 *  Job: the check neither Playwright nor `bun test` can do alone. Playwright runs visual
 *  comparisons one row at a time inside its container and has no whole-inventory view across
 *  every shot route, feature owner, scan-only reason, full-page layout restriction, and orphan
 *  baseline PNG on disk, while `bun test` cannot open a browser or render pages. This harness
 *  test holds those cross-route and on-disk invariants on every pull request in
 *  `dispatch-ui-harness`. */
import { describe, expect, test } from "bun:test";
import { existsSync, readdirSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

import { SHARED_CONTROL_HOLDERS } from "../../web/src/__tests__/shared-control-holders";
import { phoneShotRoutes, reviewRoutes, shotRoutes } from "../review-routes";
import {
  coveredIn,
  expectedShotsOf,
  fullPageLayouts,
  type ShotSection,
  sectionShotPath,
  shotSections,
  unshotParts,
  type VisualProject,
} from "../visual-sections";

const dispatchRoot = fileURLToPath(new URL("../..", import.meta.url));
const featuresRoot = join(dispatchRoot, "web", "src", "features");
const legacyScreenshotsRoot = join(dispatchRoot, "e2e", "__screenshots__");

const KEBAB_CASE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;
const VISUAL_PROJECTS: readonly VisualProject[] = ["visual", "visual-phone"];
const SCAN_ONLY_ROUTES = [
  "issue-conversation",
  "issue-decisions",
  "project-issues",
  "machines",
  "machine",
  "credentials-machine",
] as const;

function requireNonEmpty(count: number, what: string): void {
  if (count === 0) {
    throw new Error(`UNKNOWN: counted 0 ${what}`);
  }
}

function failIfAny(problems: readonly string[], heading: string): void {
  if (problems.length > 0) {
    throw new Error(`${heading}:\n${problems.map((problem) => `  - ${problem}`).join("\n")}`);
  }
}

function walkPngs(directory: string): string[] {
  if (!existsSync(directory)) return [];
  const found: string[] = [];
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    const full = join(directory, entry.name);
    if (entry.isDirectory()) {
      found.push(...walkPngs(full));
    } else if (entry.isFile() && entry.name.endsWith(".png")) {
      found.push(full);
    }
  }
  return found;
}

function sectionsShotOn(
  sections: readonly ShotSection[],
  project: VisualProject
): readonly ShotSection[] {
  return sections.filter(
    (section) => section.projects === undefined || section.projects.includes(project)
  );
}

describe("the visual review's section inventory", () => {
  // V1
  test("gives every shot route its sections in each project that shoots it", () => {
    requireNonEmpty(shotRoutes.length, "shotRoutes");
    requireNonEmpty(phoneShotRoutes.length, "phoneShotRoutes");
    const listedKeys = Object.keys(shotSections);
    requireNonEmpty(listedKeys.length, "shotSections routes");

    const shotRouteNames = new Set(shotRoutes.map((route) => route.name));
    const phoneShotRouteNames = new Set(phoneShotRoutes.map((route) => route.name));
    const layoutKeys = new Set(
      fullPageLayouts.map((layout) => `${layout.route} (${layout.project})`)
    );
    const problems: string[] = [];

    for (const route of shotRoutes) {
      const sections = shotSections[route.name];
      if (sections === undefined) {
        problems.push(`${route.name} (visual): missing key in shotSections`);
        continue;
      }
      if (
        !layoutKeys.has(`${route.name} (visual)`) &&
        sectionsShotOn(sections, "visual").length === 0
      ) {
        problems.push(`${route.name} (visual): has no section shot on visual and no layout`);
      }
    }

    for (const route of phoneShotRoutes) {
      const sections = shotSections[route.name];
      if (sections === undefined) {
        problems.push(`${route.name} (visual-phone): missing key in shotSections`);
        continue;
      }
      if (
        !layoutKeys.has(`${route.name} (visual-phone)`) &&
        sectionsShotOn(sections, "visual-phone").length === 0
      ) {
        problems.push(
          `${route.name} (visual-phone): has no section shot on visual-phone and no layout`
        );
      }
    }

    for (const route of listedKeys) {
      if (!shotRouteNames.has(route)) {
        problems.push(`${route}: listed in shotSections but not in shotRoutes`);
        continue;
      }
      for (const section of shotSections[route] ?? []) {
        if (section.projects?.includes("visual-phone") && !phoneShotRouteNames.has(route)) {
          problems.push(
            `${route}/${section.id}: declares visual-phone but ${route} is not in phoneShotRoutes`
          );
        }
      }
    }

    failIfAny(problems, "shotSections does not match shotRoutes and phoneShotRoutes");
  });

  // V2
  test("names a directory of web/src/features as the owner of each section and each unshot part", () => {
    const featureDirs = new Set(
      readdirSync(featuresRoot, { withFileTypes: true })
        .filter((entry) => entry.isDirectory())
        .map((entry) => entry.name)
    );
    requireNonEmpty(featureDirs.size, "directories under web/src/features");

    const sectionEntries = Object.entries(shotSections).flatMap(([route, sections]) =>
      sections.map((section) => ({ route, section }))
    );
    const unshotEntries = Object.entries(unshotParts).flatMap(([route, parts]) =>
      parts.map((part) => ({ part, route }))
    );
    requireNonEmpty(sectionEntries.length, "sections in shotSections");
    requireNonEmpty(unshotEntries.length, "parts in unshotParts");

    const problems: string[] = [];
    for (const { route, section } of sectionEntries) {
      if (!featureDirs.has(section.owner)) {
        problems.push(
          `${route}/${section.id}: owner "${section.owner}" is not a directory under web/src/features`
        );
      }
    }
    for (const { route, part } of unshotEntries) {
      if (!featureDirs.has(part.owner)) {
        problems.push(
          `unshotParts.${route}/${part.id}: owner "${part.owner}" is not a directory under web/src/features`
        );
      }
    }
    if (!featureDirs.has("shell")) {
      problems.push('fullPageLayouts: owner "shell" is not a directory under web/src/features');
    }

    failIfAny(problems, "section or unshot-part owners do not match web/src/features directories");
  });

  // V3
  test("gives each section of a route its own id, and each baseline its own path", () => {
    const sectionEntries = Object.entries(shotSections).flatMap(([route, sections]) =>
      sections.map((section) => ({ route, section }))
    );
    const expected = expectedShotsOf(shotSections, fullPageLayouts);
    requireNonEmpty(sectionEntries.length, "sections in shotSections");
    requireNonEmpty(expected.length, "expected shots");

    const problems: string[] = [];
    for (const [route, sections] of Object.entries(shotSections)) {
      const seenIds = new Set<string>();
      for (const section of sections) {
        if (!KEBAB_CASE.test(section.id)) {
          problems.push(`${route}/${section.id}: section id must be kebab-case`);
        }
        if (seenIds.has(section.id)) {
          problems.push(`${route}/${section.id}: duplicate section id within route`);
        }
        seenIds.add(section.id);
      }
    }

    const seenPaths = new Map<string, string>();
    for (const shot of expected) {
      const joined = shot.path.join("/");
      const label = `${shot.project} ${shot.route} ${shot.id} ${shot.scheme}`;
      const existing = seenPaths.get(joined);
      if (existing !== undefined) {
        problems.push(`${joined}: shared by "${existing}" and "${label}"`);
      } else {
        seenPaths.set(joined, label);
      }
    }

    failIfAny(problems, "duplicate section ids or colliding baseline paths");
  });

  // V4
  test("commits a baseline for each section and layout in each scheme of each project that shoots it", () => {
    const expected = expectedShotsOf(shotSections, fullPageLayouts);
    requireNonEmpty(expected.length, "expected shots");

    const missing = expected
      .map((shot) => shot.path.join("/"))
      .filter((path) => !existsSync(join(featuresRoot, path)))
      .map((path) => `web/src/features/${path}: no committed baseline`);

    failIfAny(missing, `${missing.length} of ${expected.length} expected baselines are missing`);
  });

  // V5
  test("holds no baseline that the list does not name", () => {
    const expected = expectedShotsOf(shotSections, fullPageLayouts);
    requireNonEmpty(expected.length, "expected shots");

    const expectedPaths = new Set(expected.map((shot) => shot.path.join("/")));
    const featureDirs = readdirSync(featuresRoot, { withFileTypes: true }).filter((entry) =>
      entry.isDirectory()
    );
    requireNonEmpty(featureDirs.length, "directories under web/src/features");

    const problems: string[] = [];
    for (const dir of featureDirs) {
      for (const project of VISUAL_PROJECTS) {
        const projectDir = join(featuresRoot, dir.name, "__screenshots__", project);
        for (const png of walkPngs(projectDir)) {
          const rel = relative(featuresRoot, png).replaceAll("\\", "/");
          if (!expectedPaths.has(rel)) {
            problems.push(`web/src/features/${rel}: not named by expectedShots()`);
          }
        }
      }
    }

    for (const project of VISUAL_PROJECTS) {
      const legacyDir = join(legacyScreenshotsRoot, project);
      for (const png of walkPngs(legacyDir)) {
        const rel = relative(dispatchRoot, png).replaceAll("\\", "/");
        problems.push(`${rel}: legacy whole-page baseline must not exist`);
      }
    }

    failIfAny(problems, "orphan or legacy screenshot baselines found on disk");
  });

  // V6
  test("keeps the two shell layouts and no other full-page shot", () => {
    requireNonEmpty(fullPageLayouts.length, "fullPageLayouts");

    const expectedLayouts = ["not-found (visual)", "not-found (visual-phone)"];
    const expectedSet = new Set(expectedLayouts);
    const actualList = fullPageLayouts.map((layout) => `${layout.route} (${layout.project})`);
    const seen = new Set<string>();
    const problems: string[] = [];

    for (const layout of fullPageLayouts) {
      const key = `${layout.route} (${layout.project})`;
      if (!expectedSet.has(key)) {
        problems.push(`unexpected full-page layout: ${key}`);
      }
      if (seen.has(key)) {
        problems.push(`duplicate full-page layout: ${key}`);
      }
      seen.add(key);
      if (layout.shows.trim() === "") {
        problems.push(`${key}: shows description is blank`);
      }
    }

    const actualSet = new Set(actualList);
    for (const required of expectedLayouts) {
      if (!actualSet.has(required)) {
        problems.push(`missing full-page layout: ${required}`);
      }
    }

    failIfAny(problems, "fullPageLayouts must contain exactly the two not-found shell layouts");
  });

  // V7
  test("gives every issue route its own issue-header baseline", () => {
    const issueDesktopRoutes = shotRoutes.filter((route) => route.name.startsWith("issue-"));
    const issuePhoneRoutes = phoneShotRoutes.filter((route) => route.name.startsWith("issue-"));
    requireNonEmpty(issueDesktopRoutes.length, "issue-* routes in shotRoutes");
    requireNonEmpty(issuePhoneRoutes.length, "issue-* routes in phoneShotRoutes");

    const expected = expectedShotsOf(shotSections, fullPageLayouts);
    requireNonEmpty(expected.length, "expected shots");

    const problems: string[] = [];
    const checkRoute = (routeName: string, project: VisualProject): void => {
      const sections = sectionsShotOn(shotSections[routeName] ?? [], project);
      const headerSection = sections.find((section) => section.id === "issue-header");
      if (headerSection === undefined) {
        problems.push(`${routeName} (${project}): missing issue-header section`);
        return;
      }
      if (headerSection.owner !== "issue") {
        problems.push(
          `${routeName} (${project}): issue-header owner is "${headerSection.owner}", expected "issue"`
        );
      }
      for (const scheme of ["light", "dark"] as const) {
        const expectedPath = `issue/__screenshots__/${project}/${routeName}-issue-header-${scheme}.png`;
        const match = expected.find(
          (shot) =>
            shot.kind === "section" &&
            shot.project === project &&
            shot.route === routeName &&
            shot.id === "issue-header" &&
            shot.scheme === scheme
        );
        if (match === undefined || match.path.join("/") !== expectedPath) {
          problems.push(
            `${routeName} (${project}, ${scheme}): expected issue-header path ${expectedPath}, got ${match?.path.join("/") ?? "none"}`
          );
        }
      }
    };

    for (const route of issueDesktopRoutes) checkRoute(route.name, "visual");
    for (const route of issuePhoneRoutes) checkRoute(route.name, "visual-phone");

    // No section of any route may point at another route's PNG.
    for (const shot of expected) {
      if (shot.kind !== "section") continue;
      const file = shot.path.at(-1) ?? "";
      const expectedFile = `${shot.route}-${shot.id}-${shot.scheme}.png`;
      if (file !== expectedFile) {
        problems.push(
          `${shot.project} ${shot.route}/${shot.id} (${shot.scheme}): path file "${file}" does not match "${expectedFile}"`
        );
      }
    }

    failIfAny(problems, "issue-header baselines or route-owned PNG names are invalid");
  });

  // V8
  test("gives each unshot part a reason and a locator", () => {
    const entries = Object.entries(unshotParts);
    requireNonEmpty(entries.length, "routes in unshotParts");

    const allParts = entries.flatMap(([route, parts]) => parts.map((part) => ({ part, route })));
    requireNonEmpty(allParts.length, "unshotParts entries");

    const problems: string[] = [];
    for (const [route, parts] of entries) {
      if (!(route in shotSections)) {
        problems.push(`unshotParts.${route}: not a route in shotSections`);
      }
      if (parts.length === 0) {
        problems.push(`unshotParts.${route}: lists 0 parts`);
      }
      const seenIds = new Set<string>();
      for (const part of parts) {
        if (part.id.trim() === "" || !KEBAB_CASE.test(part.id)) {
          problems.push(`unshotParts.${route}/${part.id}: id must be non-blank kebab-case`);
        }
        if (seenIds.has(part.id)) {
          problems.push(`unshotParts.${route}/${part.id}: duplicate unshot part id`);
        }
        seenIds.add(part.id);
        if (part.reason.trim() === "") {
          problems.push(`unshotParts.${route}/${part.id}: reason is blank`);
        }
        if (typeof part.locate !== "function") {
          problems.push(`unshotParts.${route}/${part.id}: missing locate function`);
        }
      }
    }

    failIfAny(problems, "unshotParts entries are invalid");
  });

  // V9
  test("names a listed section for each `shot` entry of the classification", () => {
    const shotEntries = Object.entries(SHARED_CONTROL_HOLDERS).filter(
      (entry): entry is [string, Extract<(typeof entry)[1], { kind: "shot" }>] =>
        entry[1].kind === "shot"
    );
    requireNonEmpty(shotEntries.length, "shot entries in SHARED_CONTROL_HOLDERS");

    const problems: string[] = [];
    for (const [key, entry] of shotEntries) {
      const slash = entry.section.indexOf("/");
      if (slash <= 0 || slash === entry.section.length - 1) {
        problems.push(`${key}: section "${entry.section}" must be "<route>/<id>"`);
        continue;
      }
      const route = entry.section.slice(0, slash);
      const id = entry.section.slice(slash + 1);
      const sections = shotSections[route];
      if (sections === undefined) {
        problems.push(`${key}: route "${route}" in "${entry.section}" is not in shotSections`);
        continue;
      }
      if (!sections.some((section) => section.id === id)) {
        problems.push(`${key}: section "${id}" is not listed under shotSections["${route}"]`);
      }
    }

    failIfAny(problems, "shot entries in shared-control-holders.ts name unlisted sections");
  });
  // V10
  test("keeps each scan-only page unshot with its reason", () => {
    requireNonEmpty(SCAN_ONLY_ROUTES.length, "required scan-only routes");
    requireNonEmpty(reviewRoutes.length, "reviewRoutes");

    const reviewed = reviewRoutes.filter((route) => route.kind === "reviewed");
    requireNonEmpty(reviewed.length, "reviewed routes");
    const reviewedByName = new Map(reviewed.map((route) => [route.name, route]));

    const problems: string[] = [];
    for (const name of SCAN_ONLY_ROUTES) {
      const entry = reviewedByName.get(name);
      if (entry === undefined) {
        problems.push(`${name}: missing from reviewed routes in e2e/review-routes.ts`);
        continue;
      }
      if (entry.layers.includes("shoot") || entry.layers.includes("shoot-phone")) {
        problems.push(
          `${name}: scan-only route must not be shot (layers: ${entry.layers.join(", ")})`
        );
      }
      if ((entry.notShot ?? "").trim() === "") {
        problems.push(`${name}: scan-only route has a missing or blank notShot reason`);
      }
    }

    for (const entry of reviewed) {
      const isShot = entry.layers.includes("shoot") || entry.layers.includes("shoot-phone");
      if (!isShot && (entry.notShot ?? "").trim() === "") {
        problems.push(`${entry.name}: unshot reviewed route has a missing or blank notShot reason`);
      }
      if (isShot && entry.notShot !== undefined) {
        problems.push(`${entry.name}: shot route must not carry a notShot reason`);
      }
    }

    failIfAny(problems, "scan-only routes in e2e/review-routes.ts failed notShot invariants");
  });

  // V11
  test("lists the Delivery and Pipeline headers as sections with their baselines", () => {
    const routes = ["delivery", "pipeline"] as const;
    requireNonEmpty(routes.length, "header routes");

    const problems: string[] = [];
    for (const route of routes) {
      const sections = shotSections[route] ?? [];
      if (sections.length === 0) {
        problems.push(`${route}: UNKNOWN, shotSections lists 0 sections`);
      }
      const headerSection = sections.find((section) => section.id === "header");
      if (headerSection === undefined) {
        problems.push(`${route}/header: missing section (owner "delivery")`);
      } else if (headerSection.owner !== "delivery") {
        problems.push(`${route}/header: owner is "${headerSection.owner}", expected "delivery"`);
      }
      if ((unshotParts[route] ?? []).some((part) => part.id === "header")) {
        problems.push(`${route}/header: listed as an unshot part`);
      }
      for (const scheme of ["light", "dark"] as const) {
        const path = sectionShotPath("delivery", "visual", route, "header", scheme).join("/");
        if (!existsSync(join(featuresRoot, path))) {
          problems.push(`web/src/features/${path}: no committed baseline`);
        }
      }
    }

    failIfAny(problems, "the Delivery and Pipeline headers are not sections with baselines");
  });

  // V12
  test("lists the Project documents create control, upload area and document list as three sections with their baselines", () => {
    const sections = shotSections["project-documents"] ?? [];
    requireNonEmpty(sections.length, "project-documents sections");

    const required: Readonly<Record<string, string>> = {
      create: "artifacts",
      header: "project",
      list: "project",
      upload: "project",
    };
    const byId = new Map(sections.map((section) => [section.id, section]));
    const problems: string[] = [];

    for (const [id, owner] of Object.entries(required)) {
      const found = byId.get(id);
      if (found === undefined) {
        problems.push(`project-documents: missing section "${id}" (owner "${owner}")`);
      } else if (found.owner !== owner) {
        problems.push(`project-documents/${id}: owner is "${found.owner}", expected "${owner}"`);
      }
    }
    for (const section of sections) {
      if (!(section.id in required)) {
        problems.push(`project-documents: unexpected extra section "${section.id}"`);
      }
    }

    failIfAny(problems, "project-documents must list header, create, upload and list only");
  });

  // V13
  test("splits the parts that change apart on issue-spec and Delivery", () => {
    const issueSpecSections = shotSections["issue-spec"] ?? [];
    const deliverySections = shotSections.delivery ?? [];
    requireNonEmpty(issueSpecSections.length, "issue-spec sections");
    requireNonEmpty(deliverySections.length, "delivery sections");

    const problems: string[] = [];
    for (const project of VISUAL_PROJECTS) {
      const active = sectionsShotOn(issueSpecSections, project);
      for (const id of ["decisions", "document"] as const) {
        const found = active.find((section) => section.id === id);
        if (found === undefined) {
          problems.push(`issue-spec (${project}): missing section "${id}" (owner "doc")`);
        } else if (found.owner !== "doc") {
          problems.push(`issue-spec/${id} (${project}): owner is "${found.owner}", expected "doc"`);
        }
      }
    }

    const deliveryDesktop = sectionsShotOn(deliverySections, "visual");
    for (const id of ["kpis", "strip"] as const) {
      const found = deliveryDesktop.find((section) => section.id === id);
      if (found === undefined) {
        problems.push(`delivery (visual): missing section "${id}" (owner "delivery")`);
      } else if (found.owner !== "delivery") {
        problems.push(`delivery/${id} (visual): owner is "${found.owner}", expected "delivery"`);
      }
    }
    if (deliverySections.some((section) => section.id === "measures")) {
      problems.push('delivery: must not combine kpis and strip into a "measures" section');
    }

    failIfAny(problems, "issue-spec and delivery must split independent sections");
  });

  // V14
  test("gives each `whole` section a reason", () => {
    const requiredWhole: readonly {
      readonly route: string;
      readonly id: string;
      readonly project: VisualProject;
    }[] = [
      { id: "page", project: "visual", route: "inbox" },
      { id: "page", project: "visual", route: "priorities" },
      { id: "page", project: "visual", route: "priorities-in-flight" },
      { id: "page", project: "visual", route: "priorities-backlog" },
      { id: "main", project: "visual", route: "priority" },
    ];
    requireNonEmpty(requiredWhole.length, "required whole sections");

    const wholeSections = Object.entries(shotSections).flatMap(([route, sections]) =>
      sections
        .filter((section) => section.whole !== undefined)
        .map((section) => ({ route, section }))
    );
    requireNonEmpty(wholeSections.length, "whole sections in shotSections");

    const problems: string[] = [];
    for (const { route, section } of wholeSections) {
      if ((section.whole ?? "").trim() === "") {
        problems.push(`${route}/${section.id}: whole reason is blank`);
      }
    }

    for (const { route, id, project } of requiredWhole) {
      const found = sectionsShotOn(shotSections[route] ?? [], project).find(
        (section) => section.id === id
      );
      if (found === undefined) {
        problems.push(`${route}/${id} (${project}): section not found`);
      } else if ((found.whole ?? "").trim() === "") {
        problems.push(`${route}/${id} (${project}): missing non-blank whole reason`);
      }
    }

    failIfAny(problems, "whole section reasons are missing or blank");
  });

  // V15
  test("shoots a dark-only section in the dark scheme alone", () => {
    const fixtureSections: Readonly<Record<string, readonly ShotSection[]>> = {
      "dark-only-fixture": [
        {
          id: "header",
          locate: (page) => page.getByRole("heading"),
          owner: "doc",
        },
        {
          id: "article",
          locate: (page) => page.getByRole("article"),
          owner: "doc",
          schemes: ["dark"],
        },
      ],
    };

    const shots = expectedShotsOf(fixtureSections, []);
    requireNonEmpty(shots.length, "fixture expected shots");

    const articleShots = shots.filter((shot) => shot.id === "article");
    requireNonEmpty(articleShots.length, "fixture article shots");

    expect(articleShots.map((shot) => ({ path: shot.path, scheme: shot.scheme }))).toEqual([
      {
        path: ["doc", "__screenshots__", "visual", "dark-only-fixture-article-dark.png"],
        scheme: "dark",
      },
    ]);

    const routeSections = fixtureSections["dark-only-fixture"] ?? [];
    const lightCovered = coveredIn(routeSections, "visual", "light").map((section) => section.id);
    const darkCovered = coveredIn(routeSections, "visual", "dark").map((section) => section.id);
    requireNonEmpty(lightCovered.length, "fixture light covered sections");
    requireNonEmpty(darkCovered.length, "fixture dark covered sections");

    expect(lightCovered).not.toContain("article");
    expect(darkCovered).toContain("article");
  });
});
