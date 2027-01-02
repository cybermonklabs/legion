import type { ReferenceTarget } from "../../api/types";
import { plainHeadlineText } from "../refs/markdown-engine";
import { postDeletion } from "../refs/post-marks";
import { useReferenceHeadline, useReferenceLabel } from "../refs/reference-target";
import { parseNodeReference } from "../refs/routes";

export function useBlockWords(
  reference: string,
  target: ReferenceTarget | undefined
): string | undefined {
  const route = parseNodeReference(reference);
  const pinned = route !== undefined && "block" in route && route.block?.pin !== undefined;
  const present = target?.gone ? undefined : target;
  const headline = useReferenceHeadline(
    route,
    pinned ? target?.pin?.text_tree : present?.text_tree,
    pinned ? target?.pin?.text : present?.name
  );
  return useReferenceLabel(
    route,
    {
      cited: undefined,
      deleted: postDeletion(target),
      edited: target?.edited_at ?? null,
      missing: target?.gone ?? false,
      refused: false,
      title: plainHeadlineText(headline),
    },
    true
  ).text;
}
