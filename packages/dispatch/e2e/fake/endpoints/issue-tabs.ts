import type { Actor, ArtifactWithTrees } from "@legion/contracts";
import type { Result } from "../../../web/src/api/paths";
import type { DocumentBlock } from "../documents";
import {
  answers,
  type Endpoint,
  getEndpoint,
  MAX_INTEGER_COLUMN,
  named,
  refusal,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import { specDocuments } from "../spec-documents";
import { type Issue, issuesOf, type World } from "../world";

type DocumentRead = Result<"/api/v1/me/documents/{id}/read", "get">;

interface SpecVersion {
  readonly authors: readonly Actor[];
  readonly number: number;
  readonly size: number;
  readonly created_at: string;
}

export type SpecArtifact = Omit<ArtifactWithTrees, "version_count" | "versions"> & {
  readonly version_count: number;
  readonly versions: readonly SpecVersion[];
};

interface HeldSpec {
  readonly issue: Issue;
  readonly artifact: SpecArtifact;
  readonly blocks: readonly DocumentBlock[];
  readonly latest: SpecVersion;
  readonly text: string;
}

const documentReads = new WeakMap<World, Map<string, DocumentRead>>();
const DEPENDENCY_KINDS = ["build", "runtime"];
const SPEC_REFERENCE = /^dispatch:\/\/([A-Z][A-Z0-9]*-[0-9]+)\/spec$/u;

function goTrimmed(value: string): string {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
}

function goEventId(value: string): boolean {
  if (!/^[+-]?[0-9]+$/u.test(value)) return false;
  const id = BigInt(value);
  return id >= 0n && id <= 9_223_372_036_854_775_807n;
}

function issueOf(world: World, key: string | undefined): Issue {
  const issue = issuesOf(world).find((held) => held.key === key);
  if (issue === undefined) throw new UnmodelledRequest("issue absent from the fixture");
  return issue;
}

export function issueTabReads(
  artifactOf: (world: World, issue: Issue) => SpecArtifact | undefined
): readonly Endpoint[] {
  function held(world: World, issue: Issue | undefined): HeldSpec | undefined {
    const artifact = issue === undefined ? undefined : artifactOf(world, issue);
    const latest = artifact?.versions.at(-1);
    if (issue?.spec === undefined || artifact === undefined || latest === undefined) {
      return undefined;
    }
    const { blocks, markdown } = specDocuments().read(world, issue.spec);
    return { artifact, blocks, issue, latest, text: markdown };
  }

  function specOfIssue(world: World, key: string | undefined): HeldSpec {
    const issue = issueOf(world, key);
    const spec = held(world, issue);
    if (spec === undefined)
      throw new UnmodelledRequest(`${issue.key} holds no spec in the fixture`);
    return spec;
  }

  function document(world: World, id: string | undefined): HeldSpec {
    const spec = held(
      world,
      issuesOf(world).find((issue) => id !== undefined && issue.spec?.id === id)
    );
    if (spec === undefined) throw new UnmodelledRequest("document absent from the fixture");
    return spec;
  }

  const text: Endpoint = getEndpoint("/api/v1/artifacts/{id}/text", (world, ask) => {
    const { artifact, latest, text: markdown } = document(world, named(text, ask).id);
    return {
      asks: [],
      markdown,
      token: `${artifact.id}:${latest.number}`,
      unsettled: false,
      version: latest.number,
    };
  });

  const blocks: Endpoint = getEndpoint(
    "/api/v2/artifacts/{id}",
    (world, ask) => {
      if (ask.query.getAll("include").join(",") !== "blocks") {
        throw new UnmodelledQuery("expected include=blocks");
      }
      const spec = document(world, named(blocks, ask).id);
      const { artifact, latest } = spec;
      return {
        blocks: spec.blocks.map(({ from, id, to, token, type }) => ({
          from,
          id,
          references: { asks: 0, comments: 0 },
          to,
          token,
          type,
        })),
        created_at: artifact.created_at,
        created_by: artifact.created_by,
        id: artifact.id,
        issue_key: artifact.issue_key,
        kind: artifact.kind,
        latest_version: latest.number,
        latest_version_at: latest.created_at,
        latest_version_size: latest.size,
        name: artifact.name,
        primary: artifact.primary,
        project: artifact.project,
        ref_key: artifact.ref_key,
        session_id: artifact.session_id,
        slug: artifact.slug,
        unsettled: null,
        version_count: artifact.version_count,
      };
    },
    ["include"]
  );

  const readMark: Endpoint = getEndpoint("/api/v1/me/documents/{id}/read", (world, ask) => {
    const { artifact } = document(world, named(readMark, ask).id);
    return (
      documentReads.get(world)?.get(artifact.id) ?? {
        artifact_id: artifact.id,
        read_at: null,
        version: null,
      }
    );
  });

  const markRead: Endpoint = {
    answer: (world, ask) => {
      let input: unknown;
      try {
        input = JSON.parse(ask.body?.toString("utf8") ?? "");
      } catch {
        throw new UnmodelledRequest("expected a JSON body");
      }
      if (typeof input !== "object" || input === null || Array.isArray(input)) {
        throw new UnmodelledRequest("expected a JSON object");
      }
      const { version } = input as { version?: unknown };
      if (version !== undefined && version !== null && !Number.isSafeInteger(version)) {
        throw new UnmodelledRequest("expected version as a whole number");
      }
      if (typeof version !== "number" || version < 0 || version > MAX_INTEGER_COLUMN) {
        return refusal(
          "INVALID_STATE",
          `version must be a whole number from 0 to ${MAX_INTEGER_COLUMN}`,
          400
        );
      }
      const { artifact } = document(world, named(markRead, ask).id);
      const mark: DocumentRead = {
        artifact_id: artifact.id,
        read_at: new Date().toISOString(),
        version,
      };
      const marks = documentReads.get(world) ?? new Map<string, DocumentRead>();
      documentReads.set(world, marks);
      marks.set(artifact.id, mark);
      return answers(mark satisfies Result<"/api/v1/me/documents/{id}/read", "put">);
    },
    method: "PUT",
    path: "/api/v1/me/documents/{id}/read",
  };

  const coverage: Endpoint = getEndpoint("/api/v1/issues/{key}/coverage", (world, ask) => {
    const spec = specOfIssue(world, named(coverage, ask).key);
    if (spec.text.includes(":::requirement")) {
      throw new UnmodelledRequest("the fake reads no requirement block of a spec");
    }
    return {
      gaps: ["the spec marks no requirements"],
      has_plan: false,
      issue: spec.issue.key,
      requirements: [],
      spec_artifact_id: spec.artifact.id,
    };
  });

  const specMarks: Endpoint = {
    answer: (world, ask) => {
      const view = ask.query.getAll("view");
      if (view.length === 0) {
        throw new UnmodelledQuery("expected view=spec-marks");
      }
      if (view.length > 1 || view[0] !== "spec-marks") {
        return refusal("INVALID_QUERY", "view must be given once, as spec-marks", 400);
      }
      issueOf(world, named(specMarks, ask).key);
      return answers({
        decisions: [],
        document: null,
        entries: [],
        open_questions: [],
      } satisfies Result<"/api/v1/issues/{key}/decisions", "get">);
    },
    method: "GET",
    path: "/api/v1/issues/{key}/decisions",
    queries: ["view"],
  };

  const handoffs: Endpoint = getEndpoint("/api/v1/issues/{key}/handoffs", (world, ask) => {
    issueOf(world, named(handoffs, ask).key);
    return [];
  });

  const results: Endpoint = getEndpoint(
    "/api/v1/issues/{key}/results",
    (world, ask) => {
      if (
        singleQuery(ask, "results") !== "standing" ||
        singleQuery(ask, "comparisons") !== "none"
      ) {
        throw new UnmodelledQuery("expected results=standing and comparisons=none");
      }
      const issue = issueOf(world, named(results, ask).key);
      return { checks: [], issue: issue.key, verification_artifact_id: "" };
    },
    ["comparisons", "results"]
  );

  const architectureSources: Endpoint = getEndpoint(
    "/api/v1/projects/{key}/architecture-sources",
    (world, ask) => {
      const { key } = named(architectureSources, ask);
      if (!world.projects.some((project) => project.key === key)) {
        throw new UnmodelledRequest("project absent from the fixture");
      }
      return [];
    }
  );

  const references: Endpoint = {
    answer: (world, ask) => {
      const to = goTrimmed(ask.query.get("to") ?? "");
      const from = goTrimmed(ask.query.get("from") ?? "");
      if ((to === "") === (from === "")) {
        return refusal("INVALID_REFERENCE", "exactly one of to or from is required", 400);
      }
      const key = SPEC_REFERENCE.exec(to)?.[1];
      if (key === undefined)
        throw new UnmodelledQuery("the fake reads only to=dispatch://KEY/spec");
      const dependency = ask.query.getAll("dependency_kind");
      if (dependency.length > 1) {
        return refusal(
          "INVALID_QUERY",
          `dependency_kind is given ${dependency.length} times; it takes one value`,
          400
        );
      }
      const [given] = dependency;
      if (given !== undefined && !DEPENDENCY_KINDS.includes(given)) {
        if (!/^[\x20-\x7e]*$/u.test(given)) throw new UnmodelledQuery("dependency_kind");
        return refusal(
          "INVALID_QUERY",
          `dependency_kind takes ${DEPENDENCY_KINDS.join(", ")}; ${JSON.stringify(given)} is none of them`,
          400
        );
      }
      const since = goTrimmed(ask.query.get("since") ?? "");
      if (since !== "" && !goEventId(since)) {
        return refusal("INVALID_SINCE", "since must be an event id", 400);
      }
      const view = ask.query.getAll("view");
      if (view.length > 1 || (view.length === 1 && view[0] !== "node")) {
        return refusal("INVALID_QUERY", "view must be given once, as node", 400);
      }
      if (given !== undefined || since !== "") {
        throw new UnmodelledQuery("dependency_kind and since");
      }
      const kinds = ask.query.getAll("kind").join("&");
      if (kinds !== "part_of" && (view.length === 0 || kinds !== "")) {
        throw new UnmodelledQuery("expected kind=part_of");
      }
      const spec = specOfIssue(world, key);
      const { artifact, latest } = spec;
      const specRef = `dispatch://${spec.issue.key}/spec`;
      const trees = ask.headers.get("dispatch-trees") === "1";
      const edges = [...spec.blocks]
        .sort((left, right) => (left.id < right.id ? -1 : left.id > right.id ? 1 : 0))
        .map((block) => ({
          created_at: latest.created_at,
          direction: "in",
          excerpt: {
            block_id: block.id,
            text: block.text,
            ...(trees ? { text_tree: { content: [block.tree], type: "doc" } } : {}),
          },
          kind: "part_of",
          node: {
            block_id: block.id,
            changed_at: latest.created_at,
            changed_by: [...latest.authors],
            changed_version: latest.number,
            document: specRef,
            id: `${spec.issue.key}/spec#${block.id}`,
            issue_key: spec.issue.key,
            kind: "block" as const,
            made_at: latest.created_at,
            made_by: [...latest.authors],
            parent: {
              id: artifact.id,
              kind: "artifact",
              question_document: artifact.id,
              ref: specRef,
            },
            parent_version: latest.number,
            project: artifact.project,
            ref: `${specRef}#b-${block.id}`,
            state: "live" as const,
            visibility: "project" as const,
          },
          source_seq: null,
        }));
      return answers({
        edges: view.length === 1 ? [] : edges,
        node: {
          changed_at: latest.created_at,
          changed_by: [...latest.authors],
          id: artifact.id,
          issue_key: spec.issue.key,
          kind: "artifact",
          made_at: artifact.created_at,
          made_by: [artifact.created_by],
          parent: {
            id: spec.issue.key,
            kind: "issue",
            question_document: null,
            ref: `dispatch://${spec.issue.key}`,
          },
          parent_version: null,
          project: artifact.project,
          question_document: artifact.id,
          ref: specRef,
          state: "live",
          visibility: "project",
        },
      } satisfies Result<"/api/v1/references", "get">);
    },
    method: "GET",
    path: "/api/v1/references",
    queries: ["dependency_kind", "from", "kind", "since", "to", "view"],
  };

  return [
    text,
    blocks,
    references,
    readMark,
    markRead,
    coverage,
    specMarks,
    handoffs,
    results,
    architectureSources,
  ];
}
