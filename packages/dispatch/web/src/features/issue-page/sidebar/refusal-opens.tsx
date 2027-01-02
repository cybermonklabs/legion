import { type ReactNode, useEffect, useRef, useState } from "react";

import { useRetryHandOff } from "../../../hooks/useFocusHandOff";
import { placeInView } from "../../../lib/readers-place";
import type { AssigneeControlFailure } from "../../issue/AssigneeControl";
import { RowFailureReport } from "../../issue/HeaderDetails";
import { DetailsErrorLine } from "../details-error";
import { DETAILS_ROW_ATTRIBUTE, DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "../details-rows";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "../margin-slot";
import { firstUsable, firstUsableIn } from "../usable-control";
import { closedStoppedNote, groupHeading, groupId } from "./group-parts";

export function OpensDetailsAt({ row }: { readonly row: DetailsRow }): null {
  const drawer = useMarginDrawer();
  const shut = drawer !== undefined && !drawer.open;
  const opened = useRef(false);
  const frame = useRef(0);
  useEffect(() => () => cancelAnimationFrame(frame.current), []);
  useEffect(() => {
    if (opened.current || drawer === undefined) return;
    opened.current = true;
    if (shut) {
      drawer.page?.leaveFocusOnNextOpen();
      drawer.setOpen(true, "refusal");
    }
    const aside = document.querySelector<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`);
    aside?.dispatchEvent(new CustomEvent<DetailsRow>(DETAILS_ROW_REQUEST_EVENT, { detail: row }));
    frame.current = requestAnimationFrame(() => {
      const found = aside?.querySelector<HTMLElement>(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`);
      if (found) placeInView(found, { block: "nearest" });
    });
  }, [drawer, row, shut]);
  return null;
}

export function useAssigneeRefusal(
  issueKey: string,
  isClosed: boolean
): (failure: AssigneeControlFailure) => ReactNode {
  const retry = useRetryHandOff(() =>
    firstUsable(
      firstUsableIn(
        document
          .getElementById(groupId("people"))
          ?.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="assignee"]`) ?? null
      ),
      groupHeading("people")
    )
  );
  return (failure) => (
    <>
      <OpensDetailsAt row="assignee" />
      <DetailsErrorLine
        message={
          closedStoppedNote(
            { error: failure.stopped, isClosed },
            `the assignee of ${issueKey}`,
            "assignee"
          ) ?? failure.message
        }
        onRetry={isClosed ? undefined : failure.retry}
        retrying={failure.retrying}
        {...retry}
      />
    </>
  );
}

export function OpensDetailsOnRefusal({
  children,
  row,
}: {
  readonly children: ReactNode;
  readonly row: DetailsRow;
}): ReactNode {
  const [failure, setFailure] = useState<string | null>(null);
  return (
    <RowFailureReport onFailure={setFailure}>
      {children}
      {failure === null ? null : <OpensDetailsAt row={row} />}
    </RowFailureReport>
  );
}
