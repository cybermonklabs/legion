import { queryOptions, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { api, ApiError, apiErrorMessage, isReadRefusal } from "../../api/client";
import { useReadState } from "../../api/page-error";
import { ScrollingText } from "../../components/ScrollingText";
import { HANDOFF_DATA_TEXT_LABEL } from "../../components/scroller-labels";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { handoffFields } from "./conversation-model";

const handoffPre = `mt-1 max-h-64 overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

export const handoffQuery = (handoffId: string) =>
  queryOptions({
    queryKey: ["handoff", handoffId],
    queryFn: async () => {
      try {
        return await api.getHandoff(handoffId);
      } catch (error) {
        if (error instanceof ApiError && error.status === 404) return null;
        throw error;
      }
    },
    staleTime: (query) =>
      query.state.data === null || isReadRefusal(query.state.error) ? 0 : Number.POSITIVE_INFINITY,
  });

export function HandoffFields({ handoffId, id }: { handoffId: string; id: string }): ReactNode {
  const options = handoffQuery(handoffId);
  const handoff = useQuery(options);
  const read = useReadState(options.queryKey);
  const data = read.replaced ? undefined : handoff.data;
  const fields = useMemo(
    () => (data == null ? undefined : handoffFields(data.body)),
    [data]
  );
  if (read.kind === "loading") {
    return (
      <p className={`mt-2 text-sm ${textMutedOnSurface}`} id={id}>
        Loading handoff…
      </p>
    );
  }
  if (data == null) {
    return (
      <p className={`mt-2 text-sm ${dangerText}`} id={id}>
        {read.kind === "refused"
          ? apiErrorMessage(read.error, "Could not load the handoff.")
          : "Could not load the handoff."}
      </p>
    );
  }
  const trees = data.field_trees;
  if (fields === undefined) {
    return (
      <div className="mt-2 text-sm" data-handoff-raw id={id}>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={data.body}
          surface="conversation-handoff-body"
          tree={trees !== undefined && Object.hasOwn(trees, "") ? trees[""] : undefined}
          wholeText
        />
      </div>
    );
  }
  return (
    <dl className={`mt-2 flex flex-col gap-2 text-sm ${textPrimaryOnSurface}`} id={id}>
      {fields.map(({ field, label, path, shape, text }) => (
        <div data-handoff-field={field} key={`${field}/${label}`}>
          <dt className={`font-medium ${textMutedOnSurface}`}>{label}</dt>
          <dd className="min-w-0">
            {shape === "prose" ? (
              <MarkdownBody
                taskComments={WHOLE_TEXT}
                markdown={text}
                surface="conversation-handoff-body"
                tree={trees !== undefined && Object.hasOwn(trees, path) ? trees[path] : undefined}
                wholeText
              />
            ) : shape === "json" ? (
              <ScrollingText className={handoffPre} name={HANDOFF_DATA_TEXT_LABEL}>
                {text}
              </ScrollingText>
            ) : (
              <span className="break-words whitespace-pre-wrap">
                {}
                {text}
              </span>
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}
