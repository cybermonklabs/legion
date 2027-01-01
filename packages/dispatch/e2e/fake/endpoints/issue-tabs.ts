import type { PathsOf, Result } from "../../../web/src/api/paths";
import {
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  named,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import type { World } from "../world";
import { scenarioIssue } from "./issues";

export interface TabIssue {
  readonly key: string;
  readonly project: string;
  readonly spec: string;
}

type DocumentRead = Result<"/api/v1/me/documents/{id}/read", "get">;

export function issueTabReads(issue: TabIssue): readonly Endpoint[] {
  const documentReads = new WeakMap<World, DocumentRead>();

  function read<Path extends PathsOf<"get">>(
    path: Path,
    body: (world: World, ask: Ask) => Result<Path, "get">,
    queries: readonly string[] = [],
    owner = issue.key
  ): Endpoint {
    const endpoint = getEndpoint(
      path,
      (world, ask) => {
        if (Object.values(named(endpoint, ask))[0] !== owner) {
          throw new UnmodelledRequest(`${owner} is the one owner this read models`);
        }
        return body(world, ask);
      },
      queries
    );
    return endpoint;
  }

  const documentRead: Endpoint = {
    answer: (world, ask) => {
      if (named(documentRead, ask).id !== issue.spec) {
        throw new UnmodelledRequest(`${issue.spec} is the one document this write models`);
      }
      let version: unknown;
      try {
        ({ version } = JSON.parse(ask.body?.toString("utf8") ?? "") as { version?: unknown });
      } catch {
        throw new UnmodelledRequest("expected a JSON object body");
      }
      if (version !== null && (!Number.isSafeInteger(version) || (version as number) < 0)) {
        return answers(
          { code: "INVALID_STATE", error: "version must be null or a version number" },
          400
        );
      }
      const mark: DocumentRead = {
        artifact_id: issue.spec,
        read_at: new Date().toISOString(),
        version: version as number | null,
      };
      documentReads.set(world, mark);
      return answers(mark satisfies Result<"/api/v1/me/documents/{id}/read", "put">);
    },
    method: "PUT",
    path: "/api/v1/me/documents/{id}/read",
  };

  function specText(world: World): string {
    const text = scenarioIssue(world, issue.key)?.spec?.text;
    if (text === undefined) throw new UnmodelledRequest(`${issue.key} holds no spec document`);
    return text;
  }

  return [
    read(
      "/api/v1/artifacts/{id}/text",
      (world) => ({
        asks: [],
        markdown: specText(world),
        token: `${issue.spec}:1`,
        unsettled: false,
        version: 1,
      }),
      [],
      issue.spec
    ),
    read(
      "/api/v2/artifacts/{id}",
      (world, ask) => {
        if (ask.query.getAll("include").join(",") !== "blocks") {
          throw new UnmodelledQuery("expected include=blocks");
        }
        return {
          blocks: [],
          created_at: world.at,
          created_by: { id: world.signedInAs.login, kind: "user", proven: true },
          id: issue.spec,
          issue_key: issue.key,
          kind: "doc",
          latest_version: 1,
          latest_version_at: world.at,
          latest_version_size: Buffer.byteLength(specText(world)),
          name: "spec.md",
          primary: true,
          project: issue.project,
          ref_key: `${issue.key}/spec`,
          session_id: null,
          slug: "spec",
          unsettled: null,
          version_count: 1,
        };
      },
      ["include"],
      issue.spec
    ),
    read(
      "/api/v1/me/documents/{id}/read",
      (world) =>
        documentReads.get(world) ?? { artifact_id: issue.spec, read_at: null, version: null },
      [],
      issue.spec
    ),
    documentRead,
    read(
      "/api/v1/issues/{key}/comments",
      (_world, ask) => {
        if (
          singleQuery(ask, "artifact") !== issue.spec ||
          singleQuery(ask, "limit") !== "100" ||
          singleQuery(ask, "order") !== "activity"
        ) {
          throw new UnmodelledQuery("expected artifact=<the spec>, limit=100 and order=activity");
        }
        return [];
      },
      ["artifact", "limit", "order"]
    ),
    read("/api/v1/issues/{key}/handoffs", () => []),
    read(
      "/api/v1/issues/{key}/results",
      (_world, ask) => {
        if (
          singleQuery(ask, "results") !== "standing" ||
          singleQuery(ask, "comparisons") !== "none"
        ) {
          throw new UnmodelledQuery("expected results=standing and comparisons=none");
        }
        return { checks: [], issue: issue.key, verification_artifact_id: "" };
      },
      ["comparisons", "results"]
    ),
    read("/api/v1/issues/{key}/coverage", () => ({
      gaps: [],
      has_plan: false,
      issue: issue.key,
      requirements: [],
      spec_artifact_id: issue.spec,
    })),
    read(
      "/api/v1/issues/{key}/decisions",
      (_world, ask) => {
        const view = singleQuery(ask, "view");
        if (view !== undefined && view !== "spec-marks") {
          throw new UnmodelledQuery("expected no view or view=spec-marks");
        }
        return { decisions: [], document: null, entries: [], open_questions: [] };
      },
      ["view"]
    ),
    read("/api/v1/projects/{key}/architecture-sources", () => [], [], issue.project),
  ];
}
