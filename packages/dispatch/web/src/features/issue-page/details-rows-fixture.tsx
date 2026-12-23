import type { ReactNode } from "react";

import { type DetailsRow, useOpenDetailsAt } from "./details-rows";

export function Opener({ press = false, row }: { press?: boolean; row: DetailsRow }): ReactNode {
  const openAt = useOpenDetailsAt();
  return (
    <button onClick={() => openAt(row, press)} type="button">
      {press ? "Press at" : "Open at"} {row}
    </button>
  );
}
