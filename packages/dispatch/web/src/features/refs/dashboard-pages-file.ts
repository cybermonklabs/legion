import type { Artifact, DocumentRole, IssueDetails } from "../../api/types";
import { addressPath } from "../../lib/page-address";
import { ROUTES } from "../../route-data";
import { issueDocuments } from "../issue/issue-documents";
import {
  buildIssuePath,
  buildProjectPath,
  ISSUE_DOCUMENT_SEGMENTS,
  ISSUE_TABS,
  type IssueRoute,
  type IssueTab,
  parseIssuePath,
} from "./page-routes";
import {
  buildDispatchReference,
  buildReferencePath,
  CONVERSATION_REFERENCE_SEGMENT,
  referencedArtifact,
  referenceRouteFromHref,
} from "./routes";

export const DASHBOARD_PAGES_FILE = new URL(
  "../../../../../contracts/src/dashboard-pages.json",
  import.meta.url
);

const origin = "http://dispatch.test";
const key = "CORE-1";
const roles: readonly Extract<DocumentRole, "verification" | "plan">[] = ["verification", "plan"];

const documents = [
  { id: "a-spec", slug: "spec", kind: "primary" },
  ...roles.map((role) => ({ id: `a-${role}`, slug: `${role}-md`, kind: role })),
  { id: "a-notes", slug: "notes-md", kind: "issue" },
] as const;

const issue = {
  artifacts: documents.map(
    ({ id, slug, kind }) => ({ id, slug, kind: "doc", primary: kind === "primary" }) as Artifact
  ),
  primary_artifact_id: "a-spec",
  verification_artifact_id: "a-verification",
  plan_artifact_id: "a-plan",
} as Pick<
  IssueDetails,
  "artifacts" | "primary_artifact_id" | "verification_artifact_id" | "plan_artifact_id"
>;

function drawnDocument(route: IssueRoute): Artifact | undefined {
  if (route.kind === "steps") return undefined;
  const { activeTab, drawn } = issueDocuments(route, issue);
  const byTab: Partial<Record<IssueTab, Artifact | undefined>> = drawn;
  return byTab[activeTab];
}

const issuePages = [
  `/issues/${key}`,
  ...ISSUE_TABS.map((tab) => `/issues/${key}/${tab}`),
  ...ISSUE_DOCUMENT_SEGMENTS.flatMap((segment) =>
    documents.map(({ slug }) => `/issues/${key}/${segment}/${slug}`)
  ),
];

const issueItems: readonly IssueRoute[] = [
  { id: "{id}", key, kind: "ask" },
  { id: "{id}", key, kind: "comment" },
  { id: "{id}", key, kind: "message" },
  { handoffId: "{id}", key, kind: "handoff" },
  { key, kind: "threads" },
  { key, kind: "threads", record: "{id}" },
];

function pagePatterns(): string[] {
  const routed = ROUTES.flatMap(({ paths }): readonly string[] => paths)
    .filter((path) => path !== "*")
    .map((path) => path.replace(/\/\*$/, "").replace(/:([a-z]+)(?:Id)?/g, "{$1}"));
  const issues = [
    ...ISSUE_TABS.map((tab) => `/issues/${key}/${tab}`),
    ...ISSUE_DOCUMENT_SEGMENTS.map((segment) => `/issues/${key}/${segment}/{slug}`),
    ...issueItems.map((route) => decodeURIComponent(buildIssuePath(route))),
  ].map((page) => page.replace(`/issues/${key}`, "/issues/{key}"));
  return [...new Set([...routed, ...issues])].sort();
}

function template(page: string, slug: string): string {
  const pattern = page.replace(`/issues/${key}`, "/issues/{key}");
  const bySlug = ISSUE_DOCUMENT_SEGMENTS.some((segment) => pattern.endsWith(`/${segment}/${slug}`));
  return bySlug ? `${pattern.slice(0, -slug.length)}{slug}` : pattern;
}

function referenceOf(href: string): string {
  const route = referenceRouteFromHref(href, [origin]);
  if (route === undefined) {
    throw new Error(`the dashboard reads ${href} as no reference`);
  }
  return buildDispatchReference(route);
}

export function renderDashboardPages(): string {
  const tabs = ISSUE_TABS.flatMap((tab) => {
    const href = `/issues/${key}/${tab}`;
    const route = referenceRouteFromHref(href, [origin]);
    if (route === undefined && parseIssuePath(href)?.kind === tab) {
      return [];
    }
    if (route === undefined) {
      throw new Error(`the dashboard reads the page of the tab ${tab}, ${href}, as no reference`);
    }
    if (route.kind === "spec" || referencedArtifact(route) !== undefined) {
      return [];
    }
    return [
      { page: tab, reference: tab === "conversation" ? CONVERSATION_REFERENCE_SEGMENT : tab },
    ];
  });
  const documentPages: Record<string, string[]> = {};
  for (const document of documents) {
    documentPages[document.kind] = issuePages
      .filter((page) => {
        const route = parseIssuePath(page);
        return route !== undefined && drawnDocument(route)?.id === document.id;
      })
      .map((page) => template(page, document.slug));
  }
  documentPages.project = [
    buildProjectPath({ kind: "document", project: "CORE", slug: "handbook-md" })
      .replace("/CORE/", "/{project}/")
      .replace(/handbook-md$/, "{slug}"),
  ];
  documentPages.agent = [
    buildReferencePath({ kind: "agent-artifact", session: "s-1", slug: "notes-md" })
      .replace("/s-1/", "/{session}/")
      .replace(/notes-md$/, "{slug}"),
  ];
  const references = [
    ...tabs.map(({ page, reference }) => ({
      href: `/issues/${key}/${page}`,
      ref: `dispatch://${key}/${reference}`,
    })),
    ...ISSUE_DOCUMENT_SEGMENTS.flatMap((segment) => [
      `/issues/${key}/${segment}/notes-md`,
      addressPath(`/issues/${key}/${segment}/notes-md`, new URLSearchParams({ v: "2" })),
    ]).map((href) => ({ href, ref: referenceOf(href) })),
  ];
  const file = {
    about:
      "Generated from the dashboard's route table by packages/dispatch/web/src/features/refs/dashboard-pages-file.ts; do not edit.",
    pages: pagePatterns(),
    tabs,
    document_segments: [...ISSUE_DOCUMENT_SEGMENTS],
    document_pages: documentPages,
    references,
  };
  return `${JSON.stringify(file, null, 2)}\n`;
}

if (import.meta.main) {
  if (!process.argv.includes("--write")) {
    throw new Error("run with --write to write the dashboard's pages file");
  }
  await Bun.write(DASHBOARD_PAGES_FILE, renderDashboardPages());
}
