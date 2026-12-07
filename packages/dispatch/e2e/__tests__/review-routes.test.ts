import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join, normalize } from "node:path";
import { fileURLToPath } from "node:url";

import type { Page } from "@playwright/test";
import * as ts from "typescript";

import { issueTabs } from "../../web/src/features/issue/issue-tab-list";
import { ROUTES } from "../../web/src/route-data";
import {
  ACCESSIBILITY_EXCLUSIONS_CEILING,
  type AccessibilityExclusion,
  accessibilityExclusions,
} from "../accessibility-exclusions";
import {
  phoneShotRoutes,
  type ReviewedRoute,
  type ReviewRoute,
  type ReviewSeed,
  type ReviewState,
  reviewRoutes,
  routeStateCovers,
  scannedRouteStates,
  scannedRoutes,
  shotRoutes,
} from "../review-routes";

// The review layers (an accessibility pass and a containerised visual review) open exactly the
// pages e2e/review-routes.ts lists, so a page the router adds without a row there is a page both
// layers would miss unseen. This holds the review table to the router's own route list, `ROUTES`
// of web/src/route-data.ts: every path of every entry, the redirect's too, which `walkRoutes`
// (e2e/two-builds-routes.ts) leaves out. The other direction - that an entry's `pattern` names a
// router route - is the type of that field (`WalkRoutePath`) and so a compile error, which is why
// no row below asserts it.

const scanned = scannedRoutes.length;
/** Each shot route is shot twice - the two themes - which is the "about 40" R2 counts. */
const snapshots = shotRoutes.length * 2;

const reviewed: readonly ReviewedRoute[] = reviewRoutes.filter(
  (route): route is ReviewedRoute => route.kind === "reviewed"
);

const reviewedByName: ReadonlyMap<string, ReviewedRoute> = new Map(
  reviewed.map((route) => [route.name, route])
);

/** The fewest words a reason takes: one shorter says too little for a reviewer to judge. */
const REASON_WORDS = 5;

function wordCount(text: string): number {
  return text.split(/\s+/u).filter((word) => word !== "").length;
}

/** The reason of a `{ none: "<reason>" }`, or undefined where `value` is not one. */
function noneReason(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null || !("none" in value)) return undefined;
  return typeof value.none === "string" ? value.none : undefined;
}

/** The states `route` names: none where it says why it has none, or names nothing at all. */
function statesOf(route: ReviewedRoute): readonly ReviewState[] {
  const { states } = route;
  return Array.isArray(states) ? states : [];
}

/** The selectors of a state's `covers`: none for a state that presses no opener. */
function selectorsOf(state: ReviewState): readonly string[] {
  const { covers } = state;
  return Array.isArray(covers) ? covers : [];
}

/** The entries `host`'s state `state` counts its `covers` on beside its own entry, by name. */
function coveredNames(host: ReviewedRoute, state: ReviewState): readonly string[] {
  const { coversOn } = state;
  if (coversOn === "every-route") {
    return scannedRoutes.map((route) => route.name).filter((name) => name !== host.name);
  }
  return Array.isArray(coversOn) ? coversOn : [];
}

/** The selectors that count on `route`: those of its own states, and those of every other
 *  entry's state whose `coversOn` names it or is `"every-route"`, which is what
 *  `routeStateCovers` must answer. */
function countedCovers(route: ReviewedRoute): readonly string[] {
  return [
    ...statesOf(route).flatMap(selectorsOf),
    ...reviewed
      .filter((host) => host !== route)
      .flatMap((host) =>
        statesOf(host)
          .filter((state) => coveredNames(host, state).includes(route.name))
          .flatMap(selectorsOf)
      ),
  ];
}

/** The seed a route's path is built from, with values no two fields share, so a path built from
 *  the wrong field reads wrong. */
const SEED: ReviewSeed = {
  broadcast: "seed-broadcast",
  deliveryQuery: "from=seed-from&to=seed-to",
  issue: "SEED-1",
  issueArtifactSlug: "seed-artifact",
  machine: "seed-machine",
  person: "seed-person",
  pipelineAt: "seed-pipeline-at",
  priority: "seed-priority",
  project: "SEED",
  projectDocumentSlug: "seed-document",
  readMarks: { agents: {}, documents: {} },
};

/** Each excluded entry's page, by the scanned entry that draws it: an excluded entry stays only
 *  as an alias of a page the scan reads, and its reason names that entry in backticks. */
const EXCLUDED_ALIASES: Readonly<Record<string, string>> = {
  credentials: "inbox",
  project: "project-issues",
  replies: "inbox",
};

/** The owner an exclusion names: this issue's parent or another Dispatch issue, by its link. */
const EXCLUSION_OWNER = /^dispatch:\/\/INFRA-[0-9]+$/u;

/** The architect's agreeing comment, which an exclusion's reason links. */
const AGREEING_COMMENT =
  /dispatch:\/\/INFRA-7681\/comment\/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/u;

/** The directory an exclusion's `conflictsWith.file` is named from. */
const PACKAGE_ROOT = fileURLToPath(new URL("../../", import.meta.url));

/** One `test(` call of a file: its title, the first argument written as a string, and the source
 *  text of its callback. */
interface TestCall {
  readonly title: string;
  readonly body: string;
}

/** Each `test(` call of `text`, read from its syntax tree, so a title in a comment or in a string
 *  some other call takes is no test, and an assertion is placed by the callback it stands in. */
function testCalls(path: string, text: string): readonly TestCall[] {
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  const calls: TestCall[] = [];
  const visit = (node: ts.Node): void => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "test"
    ) {
      const [title] = node.arguments;
      const callback = node.arguments
        .filter((argument) => ts.isArrowFunction(argument) || ts.isFunctionExpression(argument))
        .at(-1);
      if (title !== undefined && ts.isStringLiteralLike(title) && callback !== undefined) {
        calls.push({ body: callback.getText(source), title: title.text });
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return calls;
}

/** What is wrong with `exclusion`'s `conflictsWith`, the row of the suite whose claim the fix
 *  would change: its file, a test of that file by its title, and a literal of the assertion
 *  inside that test's callback. */
function conflictComplaints(label: string, exclusion: AccessibilityExclusion): string[] {
  const { conflictsWith } = exclusion;
  if (conflictsWith === undefined) {
    return [`${label}: names no row its fix would change (conflictsWith)`];
  }
  const { assertion, file, title } = conflictsWith;
  const path = join(PACKAGE_ROOT, file);
  if (!file.startsWith("e2e/") || normalize(file) !== file || !existsSync(path)) {
    return [`${label}: conflictsWith names ${file}, which is no file under e2e/`];
  }
  const calls = testCalls(path, readFileSync(path, "utf8"));
  const named = calls.filter((call) => call.title === title);
  if (named.length === 0) return [`${label}: ${file} holds no test titled "${title}"`];
  if (assertion.trim() === "") return [`${label}: conflictsWith names no assertion`];
  if (named.some((call) => call.body.includes(assertion))) return [];
  const holder = calls.find((call) => call.body.includes(assertion));
  return [
    `${label}: its assertion ${JSON.stringify(assertion)} is not inside the test "${title}" of ` +
      `${file}, ${holder === undefined ? "nor inside any test of it" : `but inside the test "${holder.title}"`}`,
  ];
}

describe("the review layers' route list", () => {
  // `/issues/:key/*` is one router route that ten entries stand for, so a router route needs
  // one entry and not one each, which is why this counts the patterns covered rather than the
  // entries written.
  test("covers every route of the router, reviewed or excluded with a reason", () => {
    const covered = new Set<string>(reviewRoutes.map((route) => route.pattern));
    const routerPaths = ROUTES.flatMap((route) => route.paths);
    expect(routerPaths.filter((path) => !covered.has(path))).toEqual([]);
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

  // A phone shot is the second shot of a page the desktop rows already took, which is what
  // makes the two baselines of one file name comparable. `layers: ["scan", "shoot-phone"]`
  // compiles, so only this holds the table to it.
  test("shoots on desktop every page it shoots on a phone", () => {
    const shot = new Set(shotRoutes.map((route) => route.name));
    const phoneOnly = phoneShotRoutes.filter((route) => !shot.has(route.name));
    expect(phoneOnly.map((route) => route.name)).toEqual([]);
  });

  // An issue tab no entry opens is a page of the router's `/issues/:key/*` that the coverage row
  // above counts as covered by the other tabs, and that neither layer ever opens.
  test("every issue tab has its entry", () => {
    const complaints = issueTabs(0).flatMap(({ id }) => {
      const route = reviewedByName.get(`issue-${id}`);
      if (route === undefined) return [`the issue tab ${id} has no reviewed entry issue-${id}`];
      const path = route.path(SEED);
      const tabPath = `/issues/${SEED.issue}/${id}`;
      return path === tabPath ? [] : [`issue-${id} opens ${path}, not its tab's ${tabPath}`];
    });
    expect(complaints).toEqual([]);
  });

  // R2: every route is scanned. An excluded entry stays only where its page is one a scanned entry
  // already draws, and says which in its reason.
  test("an excluded entry draws a scanned entry's page", () => {
    const scannedNames = new Set(scannedRoutes.map((route) => route.name));
    const excluded = reviewRoutes.filter(
      (route): route is Extract<ReviewRoute, { kind: "excluded" }> => route.kind === "excluded"
    );
    const complaints: string[] = [];
    for (const route of excluded) {
      const alias = EXCLUDED_ALIASES[route.name];
      if (alias === undefined) {
        complaints.push(
          `${route.name} is excluded, and only ${Object.keys(EXCLUDED_ALIASES).join(", ")} ` +
            "may be: its page is no scanned entry's"
        );
      } else if (!scannedNames.has(alias)) {
        complaints.push(`${route.name} stands for ${alias}, which is no scanned entry`);
      } else if (!route.reason.includes(`\`${alias}\``)) {
        complaints.push(
          `the reason of ${route.name} does not name, in backticks, the scanned entry ` +
            `\`${alias}\` that draws its page`
        );
      }
    }
    for (const name of Object.keys(EXCLUDED_ALIASES)) {
      if (!excluded.some((route) => route.name === name)) {
        complaints.push(`${name} is no excluded entry`);
      }
    }
    expect(complaints).toEqual([]);
  });
});

describe("the review states of the route entries", () => {
  // R2: each dialog, menu, drawer, picker or disclosure a page draws is a state of its entry,
  // or the entry says why it has none. A state names the openers it stands for (`covers`), and a
  // state of a part several pages draw the same is named once, on one entry, with the others in
  // its `coversOn`: the opener rows read every selector that counts on an entry through
  // `routeStateCovers`, and a selector that does not parse fails them in the browser.
  test("every reviewed entry names its states or why it has none", () => {
    const complaints: string[] = [];
    for (const route of reviewed) {
      const states = statesOf(route);
      const reason = noneReason(route.states);
      if (Array.isArray(route.states) && states.length === 0) {
        complaints.push(`${route.name} names an empty list of states`);
      } else if (states.length === 0 && reason === undefined) {
        complaints.push(`${route.name} names no states, and no { none } reason why it has none`);
      } else if (reason !== undefined && wordCount(reason) < REASON_WORDS) {
        complaints.push(`${route.name} says why it has no state in under five words: "${reason}"`);
      }
      const names = states.map((state) => state.name);
      for (const [index, name] of names.entries()) {
        if (name === "settled") {
          complaints.push(`${route.name} names a state "settled", its settled page's name`);
        } else if (names.indexOf(name) !== index) {
          complaints.push(`${route.name} names the state ${name} twice`);
        }
      }
      for (const state of states) {
        const key = `${route.name}/${state.name}`;
        const { covers, coversOn } = state;
        const coversReason = noneReason(covers);
        if (Array.isArray(covers)) {
          if (covers.length === 0) complaints.push(`${key} covers an empty list of openers`);
          if (covers.some((selector) => typeof selector !== "string" || selector.trim() === "")) {
            complaints.push(`${key} covers an empty selector`);
          }
        } else if (coversReason === undefined) {
          complaints.push(`${key} names no openers it covers, and no { none } reason`);
        } else if (wordCount(coversReason) < REASON_WORDS) {
          complaints.push(`${key} says why it covers no opener in under five words`);
        }
        if (coversOn !== undefined && coversOn !== "every-route" && !Array.isArray(coversOn)) {
          complaints.push(`${key}'s coversOn is neither "every-route" nor a list of entries`);
        }
        for (const name of coveredNames(route, state)) {
          const other = reviewedByName.get(name);
          if (other === undefined) {
            complaints.push(`${key}'s coversOn names ${name}, which is no reviewed entry`);
          } else if (statesOf(other).some((own) => own.name === state.name)) {
            complaints.push(
              `${key}'s coversOn names ${name}, which names a state ${state.name} of its own`
            );
          }
        }
      }
    }
    // A `{ none }` state credits no opener, and a shared state's openers count on every entry
    // its `coversOn` names, so the selectors the opener rows read are exactly these.
    for (const route of reviewed) {
      const answered = [...new Set(routeStateCovers(route))].sort();
      const counted = [...new Set(countedCovers(route))].sort();
      if (JSON.stringify(answered) !== JSON.stringify(counted)) {
        complaints.push(
          `routeStateCovers(${route.name}) answers ${JSON.stringify(answered)}, not the ` +
            `selectors of the states that count on it, ${JSON.stringify(counted)}`
        );
      }
    }
    expect(complaints).toEqual([]);
  });

  // The scan rows and the focus rows are one per item of `scannedRouteStates`. The keys expected
  // here are built from every reviewed entry rather than from `scannedRoutes`, so an entry that
  // loses its scan is a missing item, not a shorter list that still matches itself.
  test("the route-state list", () => {
    const complaints = reviewed
      .filter((route) => !route.layers.includes("scan"))
      .map((route) => `${route.name} does not carry the layer scan, and every route is scanned`);
    const expected = reviewed.flatMap((route) => [
      route.name,
      ...statesOf(route).map((state) => `${route.name}/${state.name}`),
    ]);
    const listed = scannedRouteStates.map((item) => item.key);
    for (const item of scannedRouteStates) {
      const key =
        item.state === undefined ? item.route.name : `${item.route.name}/${item.state.name}`;
      if (item.key !== key) complaints.push(`scannedRouteStates keys ${key} as ${item.key}`);
    }
    for (const key of expected) {
      if (!listed.includes(key)) complaints.push(`${key} is no item of scannedRouteStates`);
    }
    for (const [index, key] of listed.entries()) {
      if (!expected.includes(key)) {
        complaints.push(`scannedRouteStates holds ${key}, no reviewed entry's page or state`);
      } else if (listed.indexOf(key) !== index) {
        complaints.push(`scannedRouteStates holds ${key} twice`);
      }
    }
    expect(complaints).toEqual([]);
  });

  // A `MultiSelect` state's witness is the panel its open remembered on the page. With none
  // remembered, it fails naming the state by the key the scan reads it under, so no state writes
  // a name of its own there.
  test("a MultiSelect state's witness names the state by its key", () => {
    const page = {} as Page;
    const complaints = scannedRouteStates.flatMap(({ key, state }) => {
      if (state === undefined || !state.opens.includes("components/MultiSelect.tsx")) return [];
      try {
        state.opened(page);
        return [`${key}'s witness found a panel on a page that opened none`];
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        const expected = `${key}: no MultiSelect panel was opened on this page`;
        return message === expected ? [] : [`${key}'s witness failed with "${message}"`];
      }
    });
    expect(complaints).toEqual([]);
  });

  // R2: where some of the entries a shared part's state covers draw fixed or sticky parts of
  // their own, the state is named on one of them, so its focus row walks the part under them.
  test("a shared state is hosted where fixed or sticky parts are", () => {
    const complaints = reviewed
      .filter((route) => typeof route.ownFixedParts !== "boolean")
      .map(
        (route) =>
          `${route.name} does not say whether its settled page draws a fixed or sticky part of ` +
          "its own (ownFixedParts)"
      );
    for (const host of reviewed) {
      for (const state of statesOf(host)) {
        if (state.coversOn === undefined) continue;
        const covered = [host.name, ...coveredNames(host, state)];
        const drawing = covered.filter((name) => reviewedByName.get(name)?.ownFixedParts === true);
        if (drawing.length > 0 && host.ownFixedParts !== true) {
          complaints.push(
            `${host.name}/${state.name} is named on ${host.name}, which draws no fixed or sticky ` +
              `part of its own, though ${drawing.join(", ")}, which it covers, draws one`
          );
        }
      }
    }
    expect(complaints).toEqual([]);
  });
});

describe("the accessibility exclusions", () => {
  // R1: an entry is written only once the architect agrees, which its reason links; its owner is
  // a Dispatch issue; and it stands only where the fix would change what another row of the suite
  // claims, which `conflictsWith` names down to the assertion inside that row's callback, so an
  // entry cannot name one test and take the assertion of another. An entry whose route is no
  // scanned entry, or whose state its route lacks, would be inert: the scan matches a finding on
  // its rule, route, state and selector, so nothing could match it, and the stale check of
  // e2e/accessibility.e2e.ts judges only route states a worker really scanned, so nothing would
  // report it either, and a typo would accept a violation for ever, in silence.
  test("each exclusion entry names a route state and an agreeing comment", () => {
    const scannedNames = new Set(scannedRoutes.map((route) => route.name));
    const routeStateKeys = new Set(scannedRouteStates.map((item) => item.key));
    const complaints = accessibilityExclusions.flatMap((exclusion) => {
      const { owner, reason, route, rule, selector, state } = exclusion;
      const label = `${rule} on ${route}${state === undefined ? "" : ` in state ${state}`} at ${selector}`;
      const found: string[] = [];
      if (!scannedNames.has(route)) {
        found.push(`${label}: ${route} is no scanned entry of e2e/review-routes.ts`);
      } else if (state !== undefined && !routeStateKeys.has(`${route}/${state}`)) {
        found.push(`${label}: ${route} has no state ${state}`);
      }
      if (!EXCLUSION_OWNER.test(owner)) {
        found.push(`${label}: its owner ${owner} is no dispatch://INFRA-<number>`);
      }
      if (!AGREEING_COMMENT.test(reason)) {
        found.push(
          `${label}: its reason links no agreeing comment (dispatch://INFRA-7681/comment/<uuid>)`
        );
      }
      return [...found, ...conflictComplaints(label, exclusion)];
    });
    expect(complaints).toEqual([]);
  });

  // R1: after this child merges, the count of entries only goes down. This holds the count within
  // one revision; the file's header states the rule across pull requests, and review holds it.
  test("the exclusion list only shrinks", () => {
    const ceiling = ACCESSIBILITY_EXCLUSIONS_CEILING;
    const count = accessibilityExclusions.length;
    const complaints =
      !Number.isInteger(ceiling) || ceiling < 0
        ? [`ACCESSIBILITY_EXCLUSIONS_CEILING is ${ceiling}, which is no count of entries`]
        : count > ceiling
          ? [
              `e2e/accessibility-exclusions.ts holds more entries (${count}) than its ceiling ` +
                `ACCESSIBILITY_EXCLUSIONS_CEILING = ${ceiling}: an entry is only taken away`,
            ]
          : [];
    expect(complaints).toEqual([]);
  });
});
