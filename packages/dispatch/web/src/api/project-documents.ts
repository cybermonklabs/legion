import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions } from "@tanstack/react-query";
import { api } from "./client";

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
