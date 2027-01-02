import { type ReactNode, useEffect, useRef, useState } from "react";

import { placeInView } from "../../../lib/readers-place";
import { DetailsRefusalReport } from "../../issue/HeaderDetails";
import { DETAILS_ROW_ATTRIBUTE, DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "../details-rows";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "../margin-slot";

export function OpensDetailsAt({ row }: { readonly row: DetailsRow }): null {
  const drawer = useMarginDrawer();
  const shut = drawer !== undefined && !drawer.open;
  const opened = useRef(false);
  const frame = useRef(0);
  useEffect(() => () => cancelAnimationFrame(frame.current), []);
  useEffect(() => {
    if (opened.current || drawer === undefined) return;
    opened.current = true;
    if (!shut) return;
    drawer.page?.leaveFocusOnNextOpen();
    drawer.setOpen(true, "refusal");
    const aside = document.querySelector<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`);
    aside?.dispatchEvent(new CustomEvent<DetailsRow>(DETAILS_ROW_REQUEST_EVENT, { detail: row }));
    frame.current = requestAnimationFrame(() => {
      const found = aside?.querySelector<HTMLElement>(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`);
      if (found) placeInView(found, { block: "nearest" });
    });
  }, [drawer, row, shut]);
  return null;
}

export function OpensDetailsOnRefusal({
  children,
  row,
}: {
  readonly children: ReactNode;
  readonly row: DetailsRow;
}): ReactNode {
  const [refusal, setRefusal] = useState<string | null>(null);
  return (
    <DetailsRefusalReport value={setRefusal}>
      {children}
      {refusal === null ? null : <OpensDetailsAt row={row} />}
    </DetailsRefusalReport>
  );
}
