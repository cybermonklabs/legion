import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { type DetailsRow, useOpenDetailsAt } from "./details-rows";

export function Opener({ press = false, row }: { press?: boolean; row: DetailsRow }): ReactNode {
  const openAt = useOpenDetailsAt();
  return (
    <Button onClick={() => openAt(row, press)}>{`${press ? "Press at" : "Open at"} ${row}`}</Button>
  );
}
