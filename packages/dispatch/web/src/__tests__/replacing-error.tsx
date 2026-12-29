import type { ReactNode } from "react";

import type { ReadState } from "../api/page-error";
import { useErrorControl } from "../components/PageError";
import { refusal } from "./kept-page";

const refused: ReadState = { error: refusal(), kind: "refused", replaced: true };
const READS = [{ hash: "the page's read", replaced: true, stateNow: () => refused }];

export function ReplacingError({ label = "Retry" }: { readonly label?: string }): ReactNode {
  return (
    <button ref={useErrorControl(READS)} type="button">
      {label}
    </button>
  );
}
