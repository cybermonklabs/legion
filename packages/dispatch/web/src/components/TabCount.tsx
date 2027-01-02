import type { ReactNode } from "react";

import { Pill } from "./Pill";

const TWO_FIGURES = "min-w-[calc(2ch+1rem)]! justify-center tabular-nums";

export function TabCount({ count }: { count: number | undefined }): ReactNode {
  return (
    <>
      {" "}
      {count === undefined ? (
        <Pill
          aria-hidden="true"
          className={`invisible ${TWO_FIGURES} before:content-['00']`}
          data-count-room=""
        >
          {null}
        </Pill>
      ) : (
        <Pill className={TWO_FIGURES}>{count}</Pill>
      )}
    </>
  );
}
