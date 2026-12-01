import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";

/* The issue's reads that the tree takes (`useIssueTree`) and that views beside it observe. Each is
 * defined once here, so a view that observes the same read takes the key from here and cannot
 * drift from it; such a view, like the tree, adds how it is kept fresh (`EVENT_FRESH`). This module
 * imports none of the tree's model, so a page outside today's issue page reads them without its
 * chunk (`web/scripts/today-chunks.ts`): the spec document reads the issue's asks
 * (`ownerAsksQueryOptions`). */

/** The issue's asks as the tree reads them: every ask, open or closed (`listIssueAsks` with
 *  `all`), under the key the margin, a document's ask blocks and the feed's ask rules read and
 *  refresh (`["asks", key]`). */
export const issueAsksQuery = (key: string) =>
  queryOptions({
    queryKey: ["asks", key],
    queryFn: () => api.listIssueAsks(key, "all"),
  });

/** The issue's comments as the tree reads them (`listComments`), under the key the feed's rules
 *  refresh (`["comments", key]`). */
export const issueCommentsQuery = (key: string) =>
  queryOptions({
    queryKey: ["comments", key],
    queryFn: () => api.listComments(key),
  });

/** The issue's messages as the tree reads them (`listIssueMessages`), under the key the feed's
 *  rules refresh (`["issue-messages", key]`). */
export const issueMessagesQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-messages", key],
    queryFn: () => api.listIssueMessages(key),
  });
