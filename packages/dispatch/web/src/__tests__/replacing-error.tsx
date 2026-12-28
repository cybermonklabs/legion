import type { ReactNode } from "react";

import { useErrorControl } from "../components/PageError";

export function ReplacingError({ label = "Retry" }: { readonly label?: string }): ReactNode {
  return (
    <button ref={useErrorControl([])} type="button">
      {label}
    </button>
  );
}
