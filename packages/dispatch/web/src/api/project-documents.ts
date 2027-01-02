import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { api } from "./client";
import { listAllProjectDocuments } from "./queries";

const PROJECT_DOCUMENT_PAGE_ROWS = 50;

export function projectDocumentsQuery(project: string) {
  return infiniteQueryOptions({
    queryKey: ["project", project, "artifacts"] as const,
    initialPageParam: 0,
    queryFn: ({ pageParam }) =>
      api.listProjectArtifacts(project, {
        issue: "none",
        limit: PROJECT_DOCUMENT_PAGE_ROWS,
        offset: pageParam,
      }),
    getNextPageParam: ({ limit, offset, total }) =>
      offset + limit < total ? offset + limit : undefined,
  });
}

interface DocumentPage {
  readonly items: readonly ArtifactV2[] | null;
  readonly total: number;
}

export function documentsIn(pages: readonly DocumentPage[]): ArtifactV2[] {
  const documents = pages.flatMap(({ items }) => items ?? []);
  return [...new Map(documents.map((document) => [document.id, document])).values()];
}

export function documentPagesDisagree(pages: readonly DocumentPage[]): boolean {
  return pages.some(({ total }) => total !== pages[0]?.total);
}

export async function projectDocumentHolding(
  project: string,
  title: string
): Promise<ArtifactV2 | undefined> {
  const sameIdOrTitle = 2;
  const { items } = await api.listProjectArtifacts(project, {
    issue: "none",
    limit: sameIdOrTitle,
    reference: title,
  });
  return items?.find(({ slug }) => slug === title) ?? items?.find(({ name }) => name === title);
}

const explorerName = /^stack-explorer\.([^.]+)\.(.+)\.json\.gz$/;
const sourceSuffix = ".source.json.gz";

export interface ExplorerFile {
  readonly id: string;
  readonly version: number;
}

export interface ExplorerRepository {
  readonly slug: string;
  readonly label: string;
  readonly data: ExplorerFile;
  readonly source: ExplorerFile | undefined;
}

function fileVersion(artifact: ArtifactV2 | undefined): ExplorerFile | undefined {
  return artifact?.kind === "file" && typeof artifact.latest_version === "number"
    ? { id: artifact.id, version: artifact.latest_version }
    : undefined;
}

export function projectExplorerArtifactsQuery(project: string) {
  return queryOptions({
    queryKey: ["project", project, "artifacts", "explorer"] as const,
    queryFn: async () => {
      const artifacts = await listAllProjectDocuments(project);
      const byName = new Map(artifacts.map((artifact) => [artifact.name, artifact]));
      const repositories: ExplorerRepository[] = [];
      for (const artifact of artifacts) {
        if (artifact.name.endsWith(sourceSuffix)) continue;
        const match = explorerName.exec(artifact.name);
        const data = fileVersion(artifact);
        if (match === null || data === undefined) continue;
        const sourceName = `stack-explorer.${match[1]}.${match[2]}${sourceSuffix}`;
        repositories.push({
          slug: artifact.slug,
          label: `${match[1]}/${match[2]}`,
          data,
          source: fileVersion(byName.get(sourceName)),
        });
      }
      return repositories;
    },
  });
}
