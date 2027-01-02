import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions } from "@tanstack/react-query";
import { nextPlace } from "./artifact-list";
import { api, heldBy } from "./client";

const PROJECT_DOCUMENT_PAGE_ROWS = 50;

export function projectDocumentsQuery(project: string) {
  return infiniteQueryOptions({
    queryKey: ["project", project, "artifacts"] as const,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      api.listArtifacts({
        ...heldBy({ project }),
        limit: PROJECT_DOCUMENT_PAGE_ROWS,
        page_token: pageParam,
      }),
    getNextPageParam: nextPlace,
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
  const { items } = await api.listArtifacts({
    ...heldBy({ project }),
    limit: sameIdOrTitle,
    reference: title,
  });
  return items?.find(({ slug }) => slug === title) ?? items?.find(({ name }) => name === title);
}
