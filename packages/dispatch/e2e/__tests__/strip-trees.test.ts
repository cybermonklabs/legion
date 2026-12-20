import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import type { BrowserContext } from "@playwright/test";

import { serveWithoutDisplayTrees, stripDisplayTreesBody } from "../strip-trees";

// `e2e/strip-trees.ts` rewrites the real server's answers, so these rows read answers the real
// server sent. Each fixture under `e2e/__fixtures__/strip-trees/` is one shape a display tree
// takes, read as alice with `Dispatch-Trees: 1` (the header `api/client.ts` sends on every read)
// from a harness at commit ed5c3990116e, which carries the server's `name_tree`. A throwaway
// spec, `e2e/capture-strip-trees.e2e.ts`, wrote them and was deleted; it used the API helpers of
// `e2e/api.ts` alone, no page, and ran from `packages/dispatch` as
//
//   bun run build:contracts
//   (cd ../envoy && go build -o "$scratch/dispatch-e2e" ./cmd/dispatch)
//   createdb -h 127.0.0.1 -p 5433 -U legion_test "e2e_$(date +%s)"
//   DATABASE_URL="postgres://legion_test@127.0.0.1:5433/e2e_<n>?sslmode=disable" \
//     DISPATCH_E2E_SERVER_BIN="$scratch/dispatch-e2e" \
//     bunx playwright test --config e2e/playwright.config.ts --project=chromium \
//     e2e/capture-strip-trees.e2e.ts --workers=1
//   bunx biome format --write e2e/__fixtures__/strip-trees/
//
// writing each read's `response.text()` (the picture: its bytes) and, for the live socket, the
// first `event` frame a Node `WebSocket` on `/ws/live`, signed in as alice and subscribed to the
// events view, was sent while alice wrote a comment. The format step lays the JSON out for the
// repository's formatter; every row parses it, so the layout is no part of what it holds.
//
// What the spec seeded: project CORE with an architecture source; issue CORE-1 whose spec is
// gated, with alice's changes-requested review reason "Name the **rollback** path before this gate
// opens.", and declared not architectural for "**Hiring**, not code."; a planner session's
// comment "A **comment** body, beside the target." and its twin, written in Postgres with the
// same first eight id characters and the body "The **twin** of that comment."; the message "A
// **message** body."; the ask "Which **instrument** takes the altitude?" with the options "The
// **brass** sextant" and "The *steel* astrolabe", answered by alice choosing the first, "Whichever
// is **nearest**, for now.", and her reply to it, "Which **mount** does it take?"; a comment whose
// second paragraph is "A **quoted** paragraph of its own."; the plan handoff
// `createHandoff(issue.key, "plan", { summary: "A **plan** summary.", note: "Check **order**." })`;
// a priority whose description holds "**page**"; `ONE_PIXEL_PNG` uploaded to the planner's
// conversation as `shot.png`; and, for the live frame, alice's comment "A **live** comment.".

/** Each fixture, the read it answers, and where that answer carries its display trees: a dotted
 *  path of members, `*` standing for every item of an array. */
const shapes = {
  "ambiguous-ref-v1.json": {
    read: "GET /api/v1/references?to=dispatch://CORE-1/comment/<eight characters> (409)",
    trees: ["candidates.*.first_line_tree"],
  },
  "answers-v1.json": {
    read: "GET /api/v1/me/answers",
    trees: [
      "rows.*.question_tree",
      "rows.*.answer.text_tree",
      "rows.*.answer.selected_trees",
      "rows.*.reply.body_tree",
    ],
  },
  "events-v1.json": { read: "GET /api/v1/issues/CORE-1/events", trees: ["*.trees"] },
  "handoff-bodies-v1.json": {
    read: "GET /api/v1/issues/CORE-1/handoffs/bodies?ids=<the plan handoff>",
    trees: ["bodies.*.field_trees"],
  },
  "issue-v1.json": {
    read: "GET /api/v1/issues/CORE-1",
    trees: ["components_reason_tree", "artifacts.*.approval.reason_tree"],
  },
  "issue-v2.json": {
    read: "GET /api/v2/issues/CORE-1",
    trees: ["components_reason_tree", "artifacts.*.approval.reason_tree"],
  },
  "live-event-ws.json": { read: "an event frame of /ws/live", trees: ["event.trees"] },
  "priorities-v1.json": {
    read: "GET /api/v1/priorities",
    trees: ["priorities.*.description_tree"],
  },
  "reference-targets-v1.json": {
    read: "GET /api/v1/reference-targets?ref=<the issue, the ask, a comment, the message, a block>",
    trees: ["targets.*.name_tree", "targets.*.text_tree"],
  },
} as const;
type Fixture = keyof typeof shapes;
const fixtures = Object.keys(shapes) as Fixture[];

function fixturePath(name: string): string {
  return fileURLToPath(new URL(`../__fixtures__/strip-trees/${name}`, import.meta.url));
}

/** The fixture's body as the server sent it, a string, and as the JSON it holds. */
function captured(name: Fixture): { raw: string; value: unknown } {
  const raw = readFileSync(fixturePath(name), "utf8");
  return { raw, value: JSON.parse(raw) };
}

/** A copy of `value` with the member at `path` deleted wherever the path reaches, and how many
 *  members it deleted. */
function deleting(value: unknown, path: readonly string[]): { value: unknown; deleted: number } {
  if (value === null || typeof value !== "object") return { deleted: 0, value };
  const [step, ...rest] = path;
  if (step === "*") {
    if (!Array.isArray(value)) return { deleted: 0, value };
    const items = value.map((item) => deleting(item, rest));
    return {
      deleted: items.reduce((total, item) => total + item.deleted, 0),
      value: items.map((item) => item.value),
    };
  }
  if (step === undefined || Array.isArray(value) || !Object.hasOwn(value, step)) {
    return { deleted: 0, value };
  }
  const copy: Record<string, unknown> = { ...value };
  if (rest.length === 0) {
    delete copy[step];
    return { deleted: 1, value: copy };
  }
  const inner = deleting(copy[step], rest);
  copy[step] = inner.value;
  return { deleted: inner.deleted, value: copy };
}

/** Every display tree left anywhere in `value`, by its path: a member whose name ends `_tree` or
 *  `_trees`, and a `trees` member beside a `payload`. */
function treesIn(value: unknown, at = ""): string[] {
  if (value === null || typeof value !== "object") return [];
  if (Array.isArray(value)) return value.flatMap((item, index) => treesIn(item, `${at}${index}.`));
  return Object.entries(value).flatMap(([key, member]) =>
    key.endsWith("_tree") || key.endsWith("_trees") || (key === "trees" && "payload" in value)
      ? [`${at}${key}`]
      : treesIn(member, `${at}${key}.`)
  );
}

describe("serving an answer with no display trees", () => {
  test.each(fixtures)(
    "each captured v1 and v2 fixture loses every display tree of every shape: %s",
    (name) => {
      const { raw, value } = captured(name);
      // The capture holds a tree at each place its shape carries one, so the row strips trees
      // that are there rather than passing over an answer that sent none.
      const absent = shapes[name].trees.filter(
        (path) => deleting(value, path.split(".")).deleted === 0
      );
      expect(absent).toEqual([]);
      expect(treesIn(JSON.parse(stripDisplayTreesBody(raw)))).toEqual([]);
    }
  );

  test.each(fixtures)("each stripped fixture keeps every other key and value: %s", (name) => {
    const { raw, value } = captured(name);
    const expected = shapes[name].trees.reduce(
      (current, path) => deleting(current, path.split(".")).value,
      value
    );
    expect(JSON.parse(stripDisplayTreesBody(raw))).toEqual(expected);
  });

  test("the handoff fixture contains `field_trees` keyed by JSON Pointer before stripping, and stripping removes `field_trees` while preserving `body`", () => {
    const { raw } = captured("handoff-bodies-v1.json");
    const before: { readonly bodies: readonly Record<string, unknown>[] } = JSON.parse(raw);
    const after: { readonly bodies: readonly Record<string, unknown>[] } = JSON.parse(
      stripDisplayTreesBody(raw)
    );
    expect(Object.keys(before.bodies[0].field_trees ?? {}).sort()).toEqual(["/note", "/summary"]);
    expect(Object.hasOwn(after.bodies[0], "field_trees")).toBe(false);
    expect(after.bodies[0].body).toBe(before.bodies[0].body);
  });

  test("the boolean flag beside a tree is kept", () => {
    const { raw } = captured("priorities-v1.json");
    const before: { readonly priorities: readonly Record<string, unknown>[] } = JSON.parse(raw);
    const after: { readonly priorities: readonly Record<string, unknown>[] } = JSON.parse(
      stripDisplayTreesBody(raw)
    );
    expect(before.priorities[0].description_tree_exact).toBe(true);
    expect(after.priorities[0].description_tree_exact).toBe(true);
    expect(Object.hasOwn(after.priorities[0], "description_tree")).toBe(false);
  });

  test.each([
    ["an empty body", ""],
    ["a proxy's error page", "<!doctype html><title>502 Bad Gateway</title>"],
    ["a body cut short", '{"question":"An **open** question?","question_tree":{"type":"doc"'],
  ])("a body that is not JSON is served unchanged: %s", (_what, body) => {
    expect(stripDisplayTreesBody(body)).toBe(body);
  });

  // The routing function's non-JSON path, run with no browser: a stand-in context records the
  // handler `serveWithoutDisplayTrees` routes the API through, and the handler is handed a
  // stand-in route whose fetched answer is the captured picture, served as Dispatch served it
  // (`image/png`). What the page is sent is what the handler fulfils the route with, or, for a
  // route it lets continue, the network's own answer.
  test("a picture's bytes pass through byte for byte", async () => {
    const picture = readFileSync(fixturePath("png-version.bin"));
    const url =
      "http://127.0.0.1:4310/api/v1/artifacts/28a310a8-c648-4767-b795-a820dd601cef/versions/1";
    const routes: { pattern: RegExp; handler: (route: unknown) => Promise<void> }[] = [];
    const context = {
      route: async (pattern: RegExp, handler: (route: unknown) => Promise<void>) => {
        routes.push({ handler, pattern });
      },
      routeWebSocket: async () => {},
    };
    // The stand-in has the two methods the function calls, which is all of a context it reaches.
    await serveWithoutDisplayTrees(context as unknown as BrowserContext);
    const api = routes.find(({ pattern }) => pattern.test(url));
    expect(api).toBeDefined();

    let sent: Buffer | undefined;
    const answer = {
      body: async () => Buffer.from(picture),
      headers: () => ({ "content-length": String(picture.length), "content-type": "image/png" }),
      status: () => 200,
      // What decoding the bytes as UTF-8 text gives, as a real answer's `text()` does.
      text: async () => new TextDecoder().decode(picture),
    };
    await api?.handler({
      continue: async () => {
        sent = Buffer.from(picture);
      },
      fetch: async () => answer,
      fulfill: async ({ body }: { body?: string | Buffer }) => {
        sent = typeof body === "string" ? Buffer.from(body, "utf8") : body;
      },
      request: () => ({ method: () => "GET", url: () => url }),
      url: () => url,
    });
    expect(sent?.toString("hex")).toBe(picture.toString("hex"));
  });
});
