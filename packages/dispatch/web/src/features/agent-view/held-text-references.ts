import type { QueryClient, QueryKey } from "@tanstack/react-query";

import type { ReferenceName, ReferenceNameLookup } from "../refs/markdown-engine";
import {
  architectureQuery,
  documentSummaryQuery,
  issueSummaryQuery,
} from "../refs/reference-target";
import { issueOfRoute, parseNodeReference } from "../refs/routes";

/**
 * The names a held turn draws its references by (`heldWords`), read from the page's query cache
 * as it stands (`getQueryData`), with no read and no subscription. A reference is named only by
 * the read the full form's link names it from (`useReferenceData`), under that read's own key, so
 * the held text never shows a name the full form would not: an issue, by its own address or a tab
 * of its page, once its summary is cached, which the projection then draws as its key alone
 * (`standingName`); a project document by the name its summary cached; and a component by the
 * title its project's architecture cached. Any other reference - a post, a block, a session, a
 * role, a person, an issue's document - and one whose read is not cached, has not answered, or
 * last failed, has no name here, and the held text keeps the words its author wrote, as the full
 * form does while its read is out.
 */
export function cachedReferenceNames(client: QueryClient): ReferenceNameLookup {
  return { get: (reference) => cachedName(client, reference) };
}

function cachedName(client: QueryClient, reference: string): ReferenceName | undefined {
  const route = parseNodeReference(reference);
  if (route === undefined || ("block" in route && route.block !== undefined)) return undefined;
  let title: string | undefined;
  const issue = issueOfRoute(route);
  if (issue !== undefined) {
    const { queryKey } = issueSummaryQuery(issue);
    title = failed(client, queryKey) ? undefined : client.getQueryData(queryKey)?.title;
  } else if (route.kind === "document" && route.item === undefined) {
    const { queryKey } = documentSummaryQuery(route.project, route.slug);
    title = failed(client, queryKey) ? undefined : client.getQueryData(queryKey)?.name;
  } else if (route.kind === "component") {
    const { queryKey } = architectureQuery(route.project);
    const components = failed(client, queryKey) ? [] : client.getQueryData(queryKey)?.components;
    title = (components ?? []).find((component) => component.id === route.id)?.title;
  }
  return title === undefined || title === ""
    ? undefined
    : { mention: undefined, name: title, pointer: title };
}

/** Whether the last read under `queryKey` failed: the full form then draws no name from data
 *  TanStack keeps through the failure (a deleted document's summary, a missing issue). */
function failed(client: QueryClient, queryKey: QueryKey): boolean {
  return client.getQueryState(queryKey)?.error != null;
}
