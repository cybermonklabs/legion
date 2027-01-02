import { expect, test } from "bun:test";
import { createHash, generateKeyPairSync, type KeyObject, verify } from "node:crypto";
import { mkdtempSync, rmdirSync, rmSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { openModel } from "../model";
import { savedIssueTreeCheckpoint } from "../model/issue-tree";
import { scopeFilter } from "../selection";
import {
  createIssueTreeSource,
  type IssueTreeRead,
  type IssueTreeSource,
  publicIssueTreeWitnesses,
} from "./issue-tree";
import type { StoreReader } from "./store";
import type { Sources } from "./types";

const time = Date.UTC(2025, 2, 2);
const cut = { to: time, observedAt: time + 100, visibleProjects: ["SEMAPHORE"] };
const fixtureToken = "fixture-bearer";
const root = "SEMAPHORE-1";
const moved = "SEMAPHORE-8";
const other = "SEMAPHORE-15";

interface NativeIssueFixture {
  key: string;
  parent: string | null;
  title: string;
  status: string;
  created_at: string;
  updated_at: string;
  withheld?: string[];
}

function issue(key: string, parent: string | null, withheld?: string[]): NativeIssueFixture {
  return {
    key,
    parent,
    title: `Story ${key}`,
    status: "todo",
    created_at: "2025-02-01T18:19:00Z",
    updated_at: "2025-02-01T18:19:00Z",
    ...(withheld && { withheld }),
  };
}

function page(url: URL, issues: NativeIssueFixture[], total = issues.length) {
  const limit = Number(url.searchParams.get("limit"));
  const offset = Number(url.searchParams.get("offset"));
  const items = issues.slice(offset, offset + limit);
  const next =
    offset + items.length < total ? `/api/v2/issues?page_token=fixture-${offset + limit}` : null;
  return { items, limit, offset, total, next };
}

function response(
  url: URL,
  body: { items?: NativeIssueFixture[] } & Record<string, unknown>,
  absent = ""
) {
  const pointers = absent ? [absent] : [];
  const items = body.items?.map(({ withheld, ...row }, index) => {
    for (const field of withheld ?? []) {
      const member = field.replace(/^payload\./, "") as keyof typeof row;
      delete row[member];
      pointers.push(`/items/${index}/${member}`);
    }
    return row;
  });
  return Response.json(items === undefined ? body : { ...body, items }, {
    headers: {
      "Dispatch-As-Of": url.searchParams.get("as_of") ?? "",
      "Dispatch-As-Of-Absent": pointers.join(","),
    },
  });
}

function hasFixtureProof(request: Request, publicKey: KeyObject, token = fixtureToken): boolean {
  if (request.headers.get("Authorization") !== `DPoP ${token}`) return false;
  const [header, claims, signature] = (request.headers.get("DPoP") ?? "").split(".");
  if (!header || !claims || !signature) return false;
  const { alg, typ } = JSON.parse(Buffer.from(header, "base64url").toString()) as {
    alg?: string;
    typ?: string;
  };
  const { htm, htu, ath } = JSON.parse(Buffer.from(claims, "base64url").toString()) as {
    htm?: string;
    htu?: string;
    ath?: string;
  };
  const url = new URL(request.url);
  return (
    alg === "ES256" &&
    typ === "dpop+jwt" &&
    htm === request.method &&
    htu === `${url.origin}${url.pathname}` &&
    ath === createHash("sha256").update(token).digest("base64url") &&
    verify(
      "sha256",
      Buffer.from(`${header}.${claims}`),
      { key: publicKey, dsaEncoding: "ieee-p1363" },
      Buffer.from(signature, "base64url")
    )
  );
}

async function withNative(
  authorized: readonly string[] | StoreReader,
  witness: string | null,
  route: (url: URL) => Response,
  run: (source: IssueTreeSource) => Promise<void>,
  credential: "bearer" | "broker" | "invalid key" = "bearer"
) {
  const directory = mkdtempSync(join(tmpdir(), "activity-issue-tree-"));
  const tokenFile = join(directory, "token");
  writeFileSync(tokenFile, `${fixtureToken}\n`, { mode: 0o600 });
  const keyFile = join(directory, "key.pem");
  const pair = credential === "bearer" ? null : generateKeyPairSync("ec", { namedCurve: "P-256" });
  if (pair !== null)
    writeFileSync(
      keyFile,
      credential === "invalid key"
        ? "invalid fixture key"
        : pair.privateKey.export({ type: "pkcs8", format: "pem" }),
      { mode: 0o600 }
    );
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const authorize =
        pair === null
          ? request.headers.get("Authorization") === `Bearer ${fixtureToken}`
          : hasFixtureProof(request, pair.publicKey);
      if (!authorize) return new Response(null, { status: 401 });
      return route(new URL(request.url));
    },
  });
  const store: StoreReader =
    typeof authorized === "function"
      ? authorized
      : async function* (_sql, params, decode) {
          const eligible = params.projects
            ? witness === null
              ? []
              : [witness]
            : authorized.filter((key) => (params.keys as string[]).includes(key));
          for (const key of eligible) yield decode({ key, project: "SEMAPHORE" });
        };
  try {
    const source = createIssueTreeSource(
      {
        ACTIVITY_DISPATCH_URL: server.url.href,
        ACTIVITY_DISPATCH_TOKEN_FILE: tokenFile,
        ...(pair !== null && { ACTIVITY_DISPATCH_DPOP_KEY_FILE: keyFile }),
      },
      store
    );
    if (!source) throw new Error("The fixture needs a native source.");
    await run(source);
  } finally {
    await server.stop(true);
    unlinkSync(tokenFile);
    if (pair !== null) unlinkSync(keyFile);
    rmdirSync(directory);
  }
}

test("the historical source proves a full native tree only after the final authenticated page", async () => {
  const children = Array.from({ length: 256 }, (_, index) => issue(`SEMAPHORE-${index + 2}`, root));
  const rows = [issue(root, null), ...children];
  await withNative(
    rows.map(({ key }) => key),
    root,
    (url) =>
      url.pathname === "/api/v2/issues" &&
      url.searchParams.get("project") === "SEMAPHORE" &&
      url.searchParams.get("sort") === "created" &&
      url.searchParams.get("as_of") === "2025-03-01T23:59:59.999999Z"
        ? response(url, page(url, rows), "/items/*/route_status")
        : new Response(null, { status: 400 }),
    async (read) => {
      const result = await read(cut, null, new AbortController().signal);
      expect(result.state).toBe("complete");
      expect(result.issues).toHaveLength(257);
      expect(result.issues.at(-1)).toMatchObject({ key: "SEMAPHORE-257", parent: "SEMAPHORE-1" });
    }
  );
});

test.each([
  "empty",
  "failed page",
  "short page",
  "duplicate page",
  "next after the last page",
  "wrong cut",
] as const)("a historical listing with %s cannot certify a complete tree", async (fault) => {
  const rows = [
    issue(root, null),
    ...Array.from({ length: 256 }, (_, index) => issue(`SEMAPHORE-${index + 2}`, root)),
  ];
  await withNative(
    rows.map(({ key }) => key),
    root,
    (url) => {
      const offset = Number(url.searchParams.get("offset"));
      if (fault === "wrong cut")
        return Response.json(page(url, rows), {
          headers: { "Dispatch-As-Of": "2025-03-01T00:00:00Z" },
        });
      if (fault === "empty") return response(url, page(url, []));
      if (fault === "failed page" && offset > 0) return new Response(null, { status: 503 });
      if (fault === "short page" && offset > 0)
        return response(url, { ...page(url, rows), items: [] });
      if (fault === "next after the last page" && offset > 0)
        return response(url, { ...page(url, rows), next: "/api/v2/issues?page_token=fixture" });
      if (fault === "duplicate page" && offset > 0) {
        const tail = page(url, rows);
        tail.items[0] = issue(root, null);
        return response(url, tail);
      }
      return response(url, page(url, rows));
    },
    async (read) => {
      const result = await read(cut, null, new AbortController().signal);
      expect(result.state).toBe(fault === "empty" || fault === "wrong cut" ? "unknown" : "partial");
      expect(result.checkpoint).toBeNull();
      expect(result.issues.some(({ key }) => key === root)).toBe(result.state === "partial");
    }
  );
});

test("the source keeps public metadata without treating a withheld or unauthorized parent as an edge", async () => {
  const rows = [
    issue(root, null),
    issue(moved, root, ["payload.parent"]),
    issue(other, "SEMAPHORE-21"),
    issue("SEMAPHORE-21", root),
  ];
  await withNative(
    [root, moved, other],
    root,
    (url) => response(url, page(url, rows)),
    async (read) => {
      const result = await read(cut, null, new AbortController().signal);
      expect(result.state).toBe("partial");
      expect(result.issues).toMatchObject([
        { key: "SEMAPHORE-1", parent: null },
        { key: "SEMAPHORE-8", parent: null, title: "Story SEMAPHORE-8", status: "todo" },
        { key: "SEMAPHORE-15", parent: null, title: "Story SEMAPHORE-15", status: "todo" },
      ]);
      expect(JSON.stringify(result)).not.toContain("SEMAPHORE-21");
    }
  );
});

test("a native checkpoint without a visibility epoch requires a new census", async () => {
  const initial = [issue(root, null), issue(moved, root), issue(other, null)];
  const next = { ...cut, to: time + 60_000, observedAt: time + 60_100 };
  const afterMove = { ...cut, to: time + 120_000, observedAt: time + 120_100 };
  await withNative(
    [root, moved, other],
    root,
    (url) => {
      const { pathname, searchParams } = url;
      const asOf = searchParams.get("as_of");
      if (pathname !== "/api/v2/issues") return new Response(null, { status: 404 });
      if (asOf === "2025-03-01T23:59:59.999999Z") return response(url, page(url, initial));
      if (asOf === "2025-03-02T00:00:59.999999Z")
        return response(url, page(url, searchParams.has("updated_from") ? [] : initial));
      if (asOf === "2025-03-02T00:01:59.999999Z")
        return response(
          url,
          page(url, [issue(root, null), issue(moved, other), issue(other, null)])
        );
      return new Response(null, { status: 400 });
    },
    async (read) => {
      const signal = new AbortController().signal;
      const initialRead = await read(cut, null, signal);
      expect(initialRead).toMatchObject({
        state: "complete",
        checkpoint: { visibilityEpoch: null },
      });
      const unchanged = await read(next, initialRead.checkpoint, signal);
      expect(unchanged.issues.find(({ key }) => key === "SEMAPHORE-8")?.parent).toBe("SEMAPHORE-1");
      expect(unchanged).toMatchObject({
        state: "complete",
        base: null,
        checkpoint: { to: next.to, visibilityEpoch: null },
      });
      const updated = await read(afterMove, unchanged.checkpoint, signal);
      expect(updated.issues.find(({ key }) => key === "SEMAPHORE-8")?.parent).toBe("SEMAPHORE-15");
      expect(updated.state).toBe("complete");
    }
  );
});

test.each(["issue total", "response body"] as const)(
  "the native authorization census stops on an oversized %s and keeps only verified issues",
  async (excess) => {
    const project = "THISTLE";
    const candidate = `${project}-1`;
    const requests: Array<[string | null, string | null]> = [];
    const store: StoreReader = async function* (_sql, params, decode) {
      if (params.projects) yield decode({ project: "SEMAPHORE", key: root });
      else if ((params.keys as string[]).includes(root))
        yield decode({ project: "SEMAPHORE", key: root });
    };
    await withNative(
      store,
      null,
      (url) => {
        const current = url.searchParams.get("project");
        const offset = url.searchParams.get("offset");
        requests.push([current, offset]);
        if (current === "SEMAPHORE") return response(url, page(url, [issue(root, null)]));
        if (offset !== "0") return new Response(null, { status: 503 });
        const issues =
          excess === "issue total"
            ? Array.from({ length: 250 }, (_, index) => issue(`${project}-${index + 1}`, null))
            : [{ ...issue(candidate, null), title: "a".repeat(4 * 1024 * 1024) }];
        return response(url, page(url, issues, excess === "issue total" ? 50_001 : 1));
      },
      async (read) => {
        const result = await read(
          { ...cut, visibleProjects: ["SEMAPHORE", project] },
          null,
          AbortSignal.timeout(4_000)
        );
        expect(result).toMatchObject({
          state: "partial",
          reason: "limit",
          checkpoint: null,
          base: null,
          issues: [{ key: root }],
        });
        expect(result.issues).toHaveLength(1);
        expect(requests).toEqual([
          ["SEMAPHORE", "0"],
          [project, "0"],
        ]);
      }
    );
  }
);

// A census whose every project is witnessed and every listed key is authorized, so the only
// thing that can keep it from completing is a listing limit.
function authorizingStore(witnesses: readonly string[]): StoreReader {
  return async function* (_sql, params, decode) {
    const keys = params.projects ? witnesses : (params.keys as string[]);
    for (const key of keys) yield decode({ project: key.slice(0, key.lastIndexOf("-")), key });
  };
}

test("the native authorization census stops at its request limit and keeps only verified issues", async () => {
  // 256 projects (the most a census reads), one of them two pages long: 257 requests in all.
  const long = "THISTLE";
  const short = Array.from({ length: 254 }, (_, index) => `ZONE${String(index).padStart(3, "0")}`);
  const listing = new Map<string, NativeIssueFixture[]>([
    ["SEMAPHORE", [issue(root, null)]],
    [long, Array.from({ length: 251 }, (_, index) => issue(`${long}-${index + 1}`, null))],
    ...short.map((project): [string, NativeIssueFixture[]] => [
      project,
      [issue(`${project}-1`, null)],
    ]),
  ]);
  const projects = [...listing.keys()];
  expect(projects).toHaveLength(256);
  const requests: string[] = [];
  await withNative(
    authorizingStore(projects.map((project) => listing.get(project)?.[0]?.key ?? "")),
    null,
    (url) => {
      const project = url.searchParams.get("project") ?? "";
      requests.push(`${project}@${url.searchParams.get("offset")}`);
      return response(url, page(url, listing.get(project) ?? []));
    },
    async (read) => {
      const result = await read(
        { ...cut, visibleProjects: projects },
        null,
        AbortSignal.timeout(30_000)
      );
      const unread = short.at(-1) ?? "";
      expect(requests).toHaveLength(256);
      expect(requests.some((request) => request.startsWith(`${unread}@`))).toBe(false);
      expect(result).toMatchObject({ state: "partial", reason: "limit", checkpoint: null });
      const keys = result.issues.map(({ key }) => key);
      expect(keys).not.toContain(`${unread}-1`);
      expect(new Set(keys)).toEqual(
        new Set(
          [...listing.entries()]
            .filter(([project]) => project !== unread)
            .flatMap(([, issues]) => issues.map(({ key }) => key))
        )
      );
    }
  );
}, 60_000);

test("the native authorization census stops at its decoded total and keeps only whole verified pages", async () => {
  // Twenty pages of about 3.4 MiB each: every page fits the per-response limit, the sum does not
  // fit the 64 MiB the census may decode in all.
  const project = "THISTLE";
  const total = 64 * 1024 * 1024;
  const issues = Array.from({ length: 20 * 250 }, (_, index) => ({
    ...issue(`${project}-${1000 + index}`, null),
    title: "a".repeat(14_000),
  }));
  const served: Array<{ project: string; offset: number; bytes: number }> = [];
  await withNative(
    authorizingStore([root, `${project}-1000`]),
    null,
    (url) => {
      const current = url.searchParams.get("project") ?? "";
      const body = JSON.stringify(
        page(url, current === "SEMAPHORE" ? [issue(root, null)] : current === project ? issues : [])
      );
      served.push({
        project: current,
        offset: Number(url.searchParams.get("offset")),
        bytes: Buffer.byteLength(body),
      });
      return new Response(body, {
        headers: {
          "Content-Type": "application/json",
          "Dispatch-As-Of": url.searchParams.get("as_of") ?? "",
          "Dispatch-As-Of-Absent": "",
        },
      });
    },
    async (read) => {
      const result = await read(
        { ...cut, visibleProjects: ["SEMAPHORE", project] },
        null,
        AbortSignal.timeout(30_000)
      );
      // The pages read whole are the longest prefix of the served bodies whose sum fits the total.
      let used = 0;
      let whole = 0;
      for (const { project: current, bytes } of served) {
        if (used + bytes > total) break;
        used += bytes;
        if (current === project) whole++;
      }
      expect(served.every(({ bytes }) => bytes < 4 * 1024 * 1024)).toBe(true);
      expect(whole).toBeGreaterThan(0);
      expect(whole).toBeLessThan(20);
      expect(result).toMatchObject({ state: "partial", reason: "limit", checkpoint: null });
      expect(result.issues.map(({ key }) => key)).toEqual([
        root,
        ...issues.slice(0, whole * 250).map(({ key }) => key),
      ]);
    }
  );
}, 60_000);

test.each([
  "certified changes",
  "uncertified changed page",
  "incomplete changed page",
  "visible key missing structure",
  "empty visibility census",
  "retained parent withheld",
  "no complete checkpoint",
] as const)("native issue tree refresh with %s", async (scenario) => {
  const project = "SEMAPHORE";
  const branch = "SEMAPHORE-2";
  const grandchild = "SEMAPHORE-9";
  const removed = "SEMAPHORE-12";
  const newlyVisible = "SEMAPHORE-19";
  const first = { ...cut, from: time - 86_400_000 };
  const second = { ...first, to: time + 60_000, observedAt: time + 60_100 };
  const missingCheckpoint = scenario === "no complete checkpoint";
  const addVisible = scenario === "visible key missing structure";
  const initial = [
    issue(root, null),
    issue(branch, root),
    issue(moved, branch),
    issue(grandchild, moved),
    issue(removed, root, missingCheckpoint ? ["payload.parent"] : undefined),
    issue(other, null),
  ];
  const change = {
    ...issue(moved, other),
    updated_at: "2025-03-02T00:00:00Z",
    title: "Reparented story",
    status: "done",
  };
  const current = [
    issue(root, null),
    issue(branch, root),
    change,
    issue(grandchild, moved),
    issue(other, null),
    ...(addVisible ? [issue(newlyVisible, branch)] : []),
  ];
  const listings: Array<{ asOf: string; offset: number; since: number | null }> = [];
  const authorizationBounds: Array<number | undefined> = [];
  const reads: IssueTreeRead[] = [];
  const store: StoreReader = async function* (sql, params, decode, _signal, seconds) {
    if (params.to !== first.to && params.to !== second.to)
      throw new Error("Authorization must use the cut being refreshed.");
    const rows = params.to === first.to ? initial : [...current, issue(removed, root)];
    if (params.keys) {
      if (params.to === second.to) authorizationBounds.push(seconds);
      for (const { key } of rows)
        if ((params.keys as string[]).includes(key)) yield decode({ key, project });
      return;
    }
    if (
      sql !== publicIssueTreeWitnesses ||
      !Array.isArray(params.projects) ||
      params.projects.join() !== project
    )
      throw new Error("Expected an issue-tree visibility witness.");
    yield decode({ key: root, project });
  };
  await withNative(
    store,
    null,
    (url) => {
      const { searchParams } = url;
      const asOf = searchParams.get("as_of");
      if (asOf !== "2025-03-01T23:59:59.999999Z" && asOf !== "2025-03-02T00:00:59.999999Z")
        return new Response(null, { status: 400 });
      if (url.pathname !== "/api/v2/issues" || searchParams.get("project") !== project)
        return new Response(null, { status: 400 });
      const since = searchParams.get("updated_from");
      const offset = Number(searchParams.get("offset"));
      listings.push({ asOf, offset, since: since === null ? null : Date.parse(since) });
      if (asOf === "2025-03-01T23:59:59.999999Z") return response(url, page(url, initial));
      if (since === null) {
        if (scenario === "empty visibility census") return response(url, page(url, []));
        const absent =
          scenario === "retained parent withheld" ? "/items/3/parent,/items/3/title" : "";
        return response(url, page(url, current), absent);
      }
      if (Date.parse(since) !== first.to) return new Response(null, { status: 400 });
      if (scenario === "uncertified changed page")
        return Response.json(page(url, [issue(moved, branch)]));
      if (scenario === "incomplete changed page")
        return response(url, page(url, [issue(moved, branch)], 2));
      return response(
        url,
        page(url, scenario === "certified changes" ? [change, issue(branch, root)] : [change])
      );
    },
    async (issueTree) => {
      const sources: Sources = {
        async issueTree(...args) {
          const read = await issueTree(...args);
          reads.push(read);
          return read;
        },
        async visibleProjects() {
          return [{ project, issueKey: root }];
        },
        async *issues() {
          yield {
            key: removed,
            project,
            title: "Retained issue",
            status: "todo",
            ancestors: [root],
          };
        },
        async *memberships() {},
        async *activity() {},
        async *intervals() {},
        async *markers() {},
        async coverage() {
          return [];
        },
        async transcript() {
          throw new Error("A tree refresh must not read a transcript.");
        },
      };
      const model = openModel(":memory:");
      try {
        const signal = new AbortController().signal;
        const members = (rootKey: string, to: number) => {
          const { sql, bindings } = scopeFilter(
            { kind: "roots", roots: [rootKey] },
            { issue: "issue_key" },
            model.db
          );
          return model.db
            .query<{ issue_key: string }, [typeof bindings]>(
              `SELECT issue_key FROM issues WHERE ${sql} ORDER BY issue_key`
            )
            .all({ ...bindings, to })
            .map(({ issue_key }) => issue_key);
        };
        await model.refresh(sources, first, signal);
        const previous = savedIssueTreeCheckpoint(model.db);
        if (missingCheckpoint) {
          expect(previous).toBeNull();
        } else {
          expect(previous).toMatchObject({ to: first.to, visibilityEpoch: null });
          expect(members(root, first.to)).toEqual([
            "SEMAPHORE-1",
            "SEMAPHORE-12",
            "SEMAPHORE-2",
            "SEMAPHORE-8",
            "SEMAPHORE-9",
          ]);
        }
        await model.refresh(sources, second, signal);
        const refreshed = reads[1];
        expect(reads).toHaveLength(2);
        if (scenario === "empty visibility census") {
          expect(refreshed).toMatchObject({ state: "unknown", base: null, issues: [] });
          expect(savedIssueTreeCheckpoint(model.db)).toBeNull();
          expect(members(root, second.to)).toEqual([]);
        } else {
          expect(members(root, second.to)).toEqual(
            addVisible
              ? ["SEMAPHORE-1", "SEMAPHORE-19", "SEMAPHORE-2"]
              : ["SEMAPHORE-1", "SEMAPHORE-2"]
          );
          if (scenario === "retained parent withheld") {
            expect(members(other, second.to)).toEqual(["SEMAPHORE-15", "SEMAPHORE-8"]);
            expect(
              model.db.query("SELECT title FROM issues WHERE issue_key = ?").get(grandchild)
            ).toEqual({ title: null });
            expect(savedIssueTreeCheckpoint(model.db)).toBeNull();
          } else {
            expect(members(other, second.to)).toEqual([
              "SEMAPHORE-15",
              "SEMAPHORE-8",
              "SEMAPHORE-9",
            ]);
            expect(savedIssueTreeCheckpoint(model.db)).toMatchObject({
              to: second.to,
              visibilityEpoch: null,
            });
          }
          expect(
            model.db.query("SELECT title, status FROM issues WHERE issue_key = ?").get(moved)
          ).toEqual({ title: "Reparented story", status: "done" });
        }
        expect(members(removed, second.to)).toEqual([]);
        const full = { asOf: "2025-03-02T00:00:59.999999Z", offset: 0, since: null };
        const delta = { ...full, since: first.to };
        const firstListing = { asOf: "2025-03-01T23:59:59.999999Z", offset: 0, since: null };
        expect(listings[0]).toEqual(firstListing);
        const secondListings = listings.slice(1);
        expect(secondListings.filter(({ since }) => since === null)).toEqual([full]);
        if (missingCheckpoint) {
          expect(secondListings).toEqual([full]);
        } else if (
          scenario !== "empty visibility census" &&
          scenario !== "retained parent withheld"
        ) {
          expect(secondListings.filter(({ since }) => since !== null)).toEqual([delta]);
        }
        if (scenario === "certified changes") {
          expect(refreshed?.base).toBe(previous?.cursor);
          expect(refreshed?.issues).toEqual([
            {
              key: "SEMAPHORE-8",
              project: "SEMAPHORE",
              parent: "SEMAPHORE-15",
              title: "Reparented story",
              status: "done",
            },
          ]);
          expect(refreshed?.removed).toEqual(["SEMAPHORE-12"]);
          expect(refreshed?.freshAuthorizedKeys?.slice().sort()).toEqual([
            "SEMAPHORE-1",
            "SEMAPHORE-15",
            "SEMAPHORE-2",
            "SEMAPHORE-8",
            "SEMAPHORE-9",
          ]);
          expect(authorizationBounds).toHaveLength(1);
          expect(authorizationBounds[0]).toBeGreaterThan(0);
          expect(authorizationBounds[0]).toBeLessThanOrEqual(30);
        } else if (scenario !== "retained parent withheld") {
          expect(refreshed?.base).toBeNull();
        }
      } finally {
        model.close();
      }
    }
  );
});

test("the native reader sends a broker proof bound to the token and exact route", async () => {
  await withNative(
    [root],
    root,
    (url) => response(url, page(url, [issue(root, null)])),
    async (read) => {
      const result = await read(cut, null, new AbortController().signal);
      expect(result.state).toBe("complete");
      expect(result.issues.map(({ key }) => key)).toEqual(["SEMAPHORE-1"]);
    },
    "broker"
  );
});

test.each(["bearer", "broker"] as const)(
  "a %s census reads the token file before each request, so a token replaced between pages still reads",
  async (credential) => {
    const directory = mkdtempSync(join(tmpdir(), "activity-issue-tree-rotation-"));
    const tokenFile = join(directory, "token");
    const keyFile = join(directory, "key.pem");
    const pair = generateKeyPairSync("ec", { namedCurve: "P-256" });
    writeFileSync(keyFile, pair.privateKey.export({ type: "pkcs8", format: "pem" }), {
      mode: 0o600,
    });
    const rows = [
      issue(root, null),
      ...Array.from({ length: 250 }, (_, index) => issue(`SEMAPHORE-${index + 2}`, root)),
    ];
    let current = "token-first";
    writeFileSync(tokenFile, `${current}\n`, { mode: 0o600 });
    const used: string[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const authorized =
          credential === "bearer"
            ? request.headers.get("Authorization") === `Bearer ${current}`
            : hasFixtureProof(request, pair.publicKey, current);
        if (!authorized) return new Response(null, { status: 401 });
        const url = new URL(request.url);
        used.push(current);
        current = `token-after-${url.searchParams.get("offset")}`;
        writeFileSync(tokenFile, `${current}\n`, { mode: 0o600 });
        return response(url, page(url, rows));
      },
    });
    try {
      const read = createIssueTreeSource(
        {
          ACTIVITY_DISPATCH_URL: server.url.href,
          ACTIVITY_DISPATCH_TOKEN_FILE: tokenFile,
          ...(credential === "broker" && { ACTIVITY_DISPATCH_DPOP_KEY_FILE: keyFile }),
        },
        authorizingStore([root])
      );
      if (!read) throw new Error("The fixture needs a native source.");
      const result = await read(cut, null, new AbortController().signal);
      expect(used).toEqual(["token-first", "token-after-0"]);
      expect(result.state).toBe("complete");
      expect(result.issues).toHaveLength(251);
    } finally {
      await server.stop(true);
      rmSync(directory, { recursive: true });
    }
  }
);

test("a bad broker key leaves the historical issue read unknown", async () => {
  await withNative(
    [root],
    root,
    (url) => response(url, page(url, [issue(root, null)])),
    async (read) => {
      const result = await read(cut, null, new AbortController().signal);
      expect(result).toMatchObject({ state: "unknown", reason: "unavailable", issues: [] });
    },
    "invalid key"
  );
});

test("native reader configuration rejects a remote HTTP origin before reading credentials", () => {
  const store: StoreReader = () => {
    throw new Error("The source has not been called.");
  };
  expect(() =>
    createIssueTreeSource(
      {
        ACTIVITY_DISPATCH_URL: "http://dispatch.example.test",
        ACTIVITY_DISPATCH_TOKEN_FILE: "/fixture-token",
        ACTIVITY_DISPATCH_DPOP_KEY_FILE: "/fixture-key",
      },
      store
    )
  ).toThrow(/HTTPS/);
});

test("the native reader refuses a redirect without requesting its target", async () => {
  let redirected = false;
  await withNative(
    [root],
    root,
    (url) => {
      if (url.pathname === "/redirect-target") {
        redirected = true;
        return response(url, page(url, [issue(root, null)]));
      }
      return Response.redirect(new URL("/redirect-target", url));
    },
    async (read) => {
      const result = await read(cut, null, new AbortController().signal);
      expect(result).toMatchObject({ state: "unknown", issues: [] });
      expect(redirected).toBe(false);
    }
  );
});
