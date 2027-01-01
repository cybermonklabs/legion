import { memo, type ReactNode, useRef } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { useFootInset } from "../../../hooks/useFootInset";
import { type BoxPlace, IssueComposer, useComposerShown } from "../IssueComposer";
import { IssueReadMark } from "../IssueReadMark";
import { issueAddress } from "../issue-address";
import { useOutlineReads } from "../outline-reads";
import type { SlotProps } from "../slot-props";

export function FootSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const conversation = address.preset === "conversation";
  return (
    <FootContents
      documentOpen={address.document !== undefined}
      issue={issue}
      readMark={conversation && address.document === undefined}
      threads={address.preset === "threads"}
      viewOn={!conversation || address.target === undefined}
    />
  );
}

const FootContents = memo(function FootContents({
  documentOpen,
  issue,
  readMark,
  threads,
  viewOn,
}: Pick<SlotProps, "issue"> &
  BoxPlace & { readonly readMark: boolean; readonly threads: boolean }): ReactNode {
  const place: BoxPlace = { documentOpen, viewOn };
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  const shown = useComposerShown(place);
  const wrapper = useRef<HTMLDivElement>(null);
  useFootInset(wrapper, shown && !threads, "page");
  return (
    <>
      {readMark ? (
        <div className="relative order-1 top-[calc(var(--issue-composer-height,0px)-0.75rem)]">
          <IssueReadMark issueKey={issue.key} />
        </div>
      ) : null}
      {threads ? null : (
        <div
          className="sticky bottom-0 z-(--layer-page-bar) order-1 mx-auto mt-auto w-full max-w-[1000px] min-w-0 max-[761px]:-mx-1 max-[761px]:w-auto"
          ref={wrapper}
        >
          <IssueComposer
            documentOpen={place.documentOpen}
            isClosed={issue.closed_at !== null}
            issueKey={issue.key}
            tree={readsHeld && namesHeld ? root : undefined}
            viewOn={place.viewOn}
          />
        </div>
      )}
    </>
  );
});
