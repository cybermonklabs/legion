import type { IssueSummary } from "@legion/contracts";
import type { PlanFacts } from "@legion/contracts/dispatch-api-v2";
import { http } from "msw";
import { issueStatuses } from "../lib/issue-status";
import { issueSummary } from "./issue-picks";
import { answerRequests } from "./network";

const HOUR_MS = 3_600_000;
const NEWEST_CLOSE = Date.parse("2026-12-01T12:00:00Z");

export function doneIssue(number: number, overrides: Partial<IssueSummary> = {}): IssueSummary {
  return {
    ...issueSummary,
    closed_at: new Date(NEWEST_CLOSE + number * HOUR_MS).toISOString(),
    key: `CORE-${number}`,
    parent: null,
    status: "done",
    title: `Work ${number}`,
    ...overrides,
  };
}

export const doneIssues = (count: number): IssueSummary[] =>
  Array.from({ length: count }, (_, index) => doneIssue(index + 1));

export function planFacts(key: string, overrides: Partial<PlanFacts> = {}): PlanFacts {
  const plan = (generation: number, version: number | null, source: "default" | "owner") => ({
    artifact_id: null,
    generation,
    id: `${key}-run-${generation}`,
    issue: key,
    source,
    tasks: [{ deps: [], id: "verify", name: "verify", steps: ["implementer", "tester"] }],
    version,
  });
  return {
    attempts: 4,
    ended_at: "2026-12-01T12:30:00Z",
    experiment: null,
    failures: 1,
    fixes: 2,
    plans: [plan(2, 1, "owner"), plan(1, null, "default")] as unknown as PlanFacts["plans"],
    ratings: [
      { ended_at: null, rating: 4, reason: "The steps were clear.", step_id: `${key}-retro` },
    ],
    set_model_steps: { off: 0, on: 0, unknown: 0 },
    started_at: "2026-12-01T12:00:00Z",
    variant: null,
    ...overrides,
  };
}

export interface DoneServer {
  access: "granted" | "hidden" | { readonly status: 403 | 404 };
  builds: readonly string[];
  facts: (key: string) => PlanFacts;
  failing: boolean | "refused";
  failingProjects: boolean;
  hold: {
    readonly builds?: Promise<void>;
    readonly pages?: Promise<void>;
    readonly projects?: Promise<void>;
    readonly wholes?: Promise<void>;
  };
  issues: IssueSummary[];
  older: boolean;
  readonly pages: URLSearchParams[];
  readonly projectReads: number[];
  readonly signals: AbortSignal[];
  readonly trees: (string | null)[];
  readonly wholes: URLSearchParams[];
}

const projectOf = (key: string, name: string) => ({
  created_at: "2026-09-10T00:00:00Z",
  gated_steps: [],
  key,
  name,
  open_asks: 0,
  proven_sessions: false,
});
export const CORE = projectOf("CORE", "Core");
const OPS = projectOf("OPS", "Operations");

const inWindow = (at: string | null, from: string | null, to: string | null) =>
  (from === null || (at !== null && Date.parse(at) >= Date.parse(from))) &&
  (to === null || (at !== null && Date.parse(at) < Date.parse(to)));

const statusOrder: readonly string[] = issueStatuses;
const statusThenRank = (left: IssueSummary, right: IssueSummary) =>
  statusOrder.indexOf(left.status) - statusOrder.indexOf(right.status) ||
  left.rank.localeCompare(right.rank);
const newestCloseFirst = (left: IssueSummary, right: IssueSummary) =>
  Date.parse(right.closed_at ?? "") - Date.parse(left.closed_at ?? "");

export const pagesWithFacts = (server: DoneServer) =>
  server.pages.filter((params) => params.get("include") === "plan_facts");

export function answerDoneReads(
  initial: Partial<Omit<DoneServer, "pages" | "projectReads" | "signals" | "trees" | "wholes">> = {}
): DoneServer {
  const server: DoneServer = {
    access: "granted",
    builds: ["/assets/index-current.js"],
    facts: (key) => planFacts(key),
    failing: false,
    failingProjects: false,
    hold: {},
    issues: [],
    older: false,
    ...initial,
    pages: [],
    projectReads: [],
    signals: [],
    trees: [],
    wholes: [],
  };
  const broken = (status = 503) => Response.json({ code: "BROKEN", error: "broken" }, { status });
  const refusal = (params: URLSearchParams) => {
    if (params.get("project") !== CORE.key) return undefined;
    if (server.failing) return broken(server.failing === "refused" ? 400 : undefined);
    return typeof server.access === "object"
      ? Response.json({ code: "PROJECT_NOT_FOUND", error: "no" }, { status: server.access.status })
      : undefined;
  };
  const readable = (params: URLSearchParams) => {
    const statuses = params.getAll("status");
    const keys = params.getAll("key");
    const project = params.get("project");
    return server.access === "hidden"
      ? []
      : server.issues.filter(
          ({ key, status }) =>
            key.startsWith(`${project}-`) &&
            (statuses.length === 0 || statuses.includes(status)) &&
            (keys.length === 0 || keys.includes(key)) &&
            (params.get("open") !== "true" || status !== "done")
        );
  };
  answerRequests(
    http.get("/api/v1/projects", async () => {
      server.projectReads.push(Date.now());
      await server.hold.projects;
      if (server.failingProjects) return broken();
      return Response.json(server.access === "hidden" ? [OPS] : [CORE, OPS]);
    }),
    http.get("/api/v1/projects/:key/architecture-sources", () => Response.json([])),
    http.get("/api/v1/me/state", () => Response.json({})),
    http.get("/api/v2/dashboard-builds", async () => {
      await server.hold.builds;
      return Response.json({
        items: server.builds.map((entry, index) => ({ entry, serving: index === 0 })),
        limit: 50,
        offset: 0,
        total: server.builds.length,
      });
    }),
    http.get("/api/v1/issues", async ({ request }) => {
      const params = new URL(request.url).searchParams;
      server.wholes.push(params);
      await server.hold.wholes;
      return (
        refusal(params) ??
        Response.json(
          readable(params)
            .filter(({ closed_at: at }) =>
              inWindow(at, params.get("closed_since"), params.get("closed_before"))
            )
            .sort(statusThenRank)
        )
      );
    }),
    http.get("/api/v2/issues", async ({ request }) => {
      const params = new URL(request.url).searchParams;
      server.pages.push(params);
      server.trees.push(request.headers.get("Dispatch-Trees"));
      if (params.has("include")) {
        server.signals.push(request.signal);
        await server.hold.pages;
      }
      if (server.older && (params.has("include") || params.get("sort") === "-closed_at")) {
        return Response.json({ code: "INVALID_QUERY", error: "unknown value" }, { status: 400 });
      }
      const matching = readable(params)
        .filter(({ closed_at: at }) =>
          inWindow(at, params.get("closed_from"), params.get("closed_to"))
        )
        .sort(params.get("sort") === "-closed_at" ? newestCloseFirst : statusThenRank);
      const limit = Number(params.get("limit") ?? 50);
      const offset = Number(params.get("offset") ?? 0);
      return (
        refusal(params) ??
        Response.json({
          items: matching
            .slice(offset, offset + limit)
            .map((row) =>
              params.get("include") === "plan_facts"
                ? { ...row, plan_facts: server.facts(row.key) }
                : row
            ),
          limit,
          offset,
          total: matching.length,
        })
      );
    })
  );
  return server;
}
