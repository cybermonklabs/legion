import type { IssueSummary } from "@legion/contracts";
import type { PlanFacts } from "@legion/contracts/dispatch-api-v2";
import { http } from "msw";
import { issueListAnswer } from "./issue-list-answers";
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
    readonly pages?: Promise<void>;
    readonly projects?: Promise<void>;
    readonly wholes?: Promise<void>;
  };
  issues: IssueSummary[];
  older: boolean;
  readonly pages: URLSearchParams[];
  readonly projectReads: number[];
  refusesFacts: boolean;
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

const WHOLE_LIST_SORTS = ["created", "-created", "closed_at"];

export const pagesWithFacts = (server: DoneServer) =>
  server.pages.filter((params) => params.get("include") === "plan_facts");

export function answerDoneReads(
  initial: Partial<Omit<DoneServer, "pages" | "projectReads" | "trees" | "wholes">> = {}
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
    refusesFacts: false,
    ...initial,
    pages: [],
    projectReads: [],
    trees: [],
    wholes: [],
  };
  const broken = (status = 400) => Response.json({ code: "BROKEN", error: "broken" }, { status });
  const refusal = (params: URLSearchParams) => {
    if (params.get("project") !== CORE.key) return undefined;
    if (server.failing) return broken(server.failing === "refused" ? 400 : 401);
    return typeof server.access === "object"
      ? Response.json({ code: "PROJECT_NOT_FOUND", error: "no" }, { status: server.access.status })
      : undefined;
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
    http.get("/api/v2/dashboard-builds", () => {
      return Response.json({
        items: server.builds.map((entry, index) => ({ entry, serving: index === 0 })),
        limit: 50,
        offset: 0,
        total: server.builds.length,
      });
    }),
    http.get("/api/v2/issues", async ({ request }) => {
      const params = new URL(request.url).searchParams;
      const sort = params.get("sort") ?? "";
      const withFacts = params.get("include") === "plan_facts";
      server.pages.push(params);
      server.trees.push(request.headers.get("Dispatch-Trees"));
      const whole = WHOLE_LIST_SORTS.includes(sort);
      if (whole) server.wholes.push(params);
      await (withFacts ? server.hold.pages : whole ? server.hold.wholes : undefined);
      if (
        (withFacts && (server.older || server.refusesFacts)) ||
        (server.older && (whole || sort === "-closed_at"))
      ) {
        return Response.json({ code: "INVALID_QUERY", error: "unknown value" }, { status: 400 });
      }
      const refused = refusal(params);
      if (refused !== undefined) return refused;
      const page = issueListAnswer(server.access === "hidden" ? [] : server.issues, request.url);
      return Response.json(
        withFacts
          ? {
              ...page,
              items: page.items.map((row) => ({ ...row, plan_facts: server.facts(row.key) })),
            }
          : page
      );
    })
  );
  return server;
}
